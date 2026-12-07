package auth

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/izonehub/platform/internal/platform/ids"
	"github.com/izonehub/platform/internal/platform/security"
	"github.com/izonehub/platform/internal/testutil"
	"github.com/jackc/pgx/v5/pgxpool"
)

type env struct {
	t      *testing.T
	pool   *pgxpool.Pool
	srv    *Server
	signer *security.Signer
}

func newEnv(t *testing.T) *env {
	pool := testutil.NewDB(t)
	signer, _ := testutil.Signer(t)
	srv := New(pool, signer, Config{PublicURL: "https://api.test", FrontendURL: "https://app.test", Pepper: []byte("pepper"), TrustProxy: true})
	return &env{t, pool, srv, signer}
}

func (e *env) req(method, path string, body any, cookies []*http.Cookie, form url.Values) *httptest.ResponseRecorder {
	var rd *bytes.Reader
	ct := "application/json"
	if form != nil {
		rd, ct = bytes.NewReader([]byte(form.Encode())), "application/x-www-form-urlencoded"
	} else if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	r := httptest.NewRequest(method, path, rd)
	r.Header.Set("Content-Type", ct)
	r.Header.Set("X-Real-IP", "10.0.0."+ids.Digits(3)) // a fresh client each call keeps the per-IP limiter out of the way
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, r)
	return w
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("%v\n%s", err, sql)
	}
}
func (e *env) scalar(sql string, args ...any) string {
	e.t.Helper()
	var s string
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&s); err != nil {
		e.t.Fatalf("%v\n%s", err, sql)
	}
	return s
}

func (e *env) admin(email string) {
	if err := CreateAdmin(context.Background(), e.pool, email, "Admin"); err != nil {
		e.t.Fatal(err)
	}
}

var codeRe = regexp.MustCompile(`sign-in code is (\d{6})`)
var linkRe = regexp.MustCompile(`token=([A-Za-z0-9_-]+)`)

func (e *env) lastMail(to string) (code, link string) {
	to = strings.ToLower(strings.TrimSpace(to))
	text := e.scalar(`SELECT body_text FROM email_outbox WHERE to_address=$1 ORDER BY created_at DESC LIMIT 1`, to)
	return codeRe.FindStringSubmatch(text)[1], linkRe.FindStringSubmatch(text)[1]
}

func (e *env) login(email string) []*http.Cookie {
	e.t.Helper()
	if w := e.req("POST", "/api/auth/otp/request", map[string]string{"email": email}, nil, nil); w.Code != 202 {
		e.t.Fatalf("request: %d %s", w.Code, w.Body.String())
	}
	code, _ := e.lastMail(email)
	w := e.req("POST", "/api/auth/otp/verify", map[string]string{"email": email, "code": code}, nil, nil)
	if w.Code != 200 {
		e.t.Fatalf("verify: %d %s", w.Code, w.Body.String())
	}
	return w.Result().Cookies()
}

func cookie(cs []*http.Cookie, name string) *http.Cookie {
	for _, c := range cs {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestOTPLoginIssuesSessionAndVerifiableToken(t *testing.T) {
	e := newEnv(t)
	e.admin("boss@x.com")
	cs := e.login("BOSS@x.com ") // email is normalised
	for _, n := range []string{"access_token", "refresh_token", "XSRF-TOKEN"} {
		if cookie(cs, n) == nil {
			t.Fatalf("missing cookie %s", n)
		}
	}
	if !cookie(cs, "access_token").HttpOnly || !cookie(cs, "refresh_token").HttpOnly || cookie(cs, "XSRF-TOKEN").HttpOnly {
		t.Fatal("access/refresh must be HttpOnly; the XSRF cookie must be readable by the frontend")
	}
	claims, err := security.LocalVerifier{S: e.signer}.Verify(cookie(cs, "access_token").Value)
	if err != nil || claims.Email != "boss@x.com" || len(claims.Grants) != 1 || claims.Grants[0].Role != security.RoleAdmin || claims.Grants[0].Site != "*" {
		t.Fatalf("claims: %v %+v", err, claims)
	}
	w := e.req("GET", "/api/auth/me", nil, []*http.Cookie{cookie(cs, "access_token")}, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "boss@x.com") {
		t.Fatalf("me: %d %s", w.Code, w.Body.String())
	}
}

func TestUnknownEmailGetsTheSameAnswerAndNoMail(t *testing.T) {
	e := newEnv(t)
	e.admin("boss@x.com")
	w := e.req("POST", "/api/auth/otp/request", map[string]string{"email": "stranger@x.com"}, nil, nil)
	if w.Code != 202 || strings.TrimSpace(w.Body.String()) != `{"status":"sent"}` {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if n := e.scalar(`SELECT count(*)::text FROM email_outbox`); n != "0" {
		t.Fatal("no email may be sent to an address without an account")
	}
	e.exec(`UPDATE app_users SET active=false WHERE email='boss@x.com'`)
	e.req("POST", "/api/auth/otp/request", map[string]string{"email": "boss@x.com"}, nil, nil)
	if n := e.scalar(`SELECT count(*)::text FROM email_outbox`); n != "0" {
		t.Fatal("no code for a deactivated account")
	}
}

func TestCodeIsSingleUseAndBruteForceIsStopped(t *testing.T) {
	e := newEnv(t)
	e.admin("boss@x.com")
	e.req("POST", "/api/auth/otp/request", map[string]string{"email": "boss@x.com"}, nil, nil)
	code, _ := e.lastMail("boss@x.com")
	wrong := "000000"
	if code == wrong {
		wrong = "111111"
	}
	for i := 0; i < 5; i++ {
		if w := e.req("POST", "/api/auth/otp/verify", map[string]string{"email": "boss@x.com", "code": wrong}, nil, nil); w.Code != 401 {
			t.Fatalf("wrong code: %d", w.Code)
		}
	}
	if w := e.req("POST", "/api/auth/otp/verify", map[string]string{"email": "boss@x.com", "code": code}, nil, nil); w.Code != 401 {
		t.Fatal("after 5 failures even the right code must be refused")
	}
	// a fresh code works once, then never again
	e.req("POST", "/api/auth/otp/request", map[string]string{"email": "boss@x.com"}, nil, nil)
	code, _ = e.lastMail("boss@x.com")
	if w := e.req("POST", "/api/auth/otp/verify", map[string]string{"email": "boss@x.com", "code": code}, nil, nil); w.Code != 200 {
		t.Fatalf("fresh code: %d", w.Code)
	}
	if w := e.req("POST", "/api/auth/otp/verify", map[string]string{"email": "boss@x.com", "code": code}, nil, nil); w.Code != 401 {
		t.Fatal("a code must be single use")
	}
	// hashes only: the plaintext code is never stored
	if n := e.scalar(`SELECT count(*)::text FROM auth_challenge WHERE code_hash = $1 OR link_hash = $1`, code); n != "0" {
		t.Fatal("codes must be stored hashed")
	}
}

func TestMagicLinkIsNotConsumedByScannersOnlyByAHumanPost(t *testing.T) {
	e := newEnv(t)
	e.admin("boss@x.com")
	e.req("POST", "/api/auth/otp/request", map[string]string{"email": "boss@x.com"}, nil, nil)
	_, link := e.lastMail("boss@x.com")
	page := e.req("GET", "/api/auth/magic?token="+link, nil, nil, nil)
	if page.Code != 200 || !strings.Contains(page.Body.String(), "<button") || len(page.Result().Cookies()) != 0 {
		t.Fatal("GET must only render a confirmation page")
	}
	if n := e.scalar(`SELECT count(*)::text FROM auth_challenge WHERE consumed_at IS NOT NULL`); n != "0" {
		t.Fatal("a GET (mail scanner) must not burn the link")
	}
	ok := e.req("POST", "/api/auth/magic/confirm", nil, nil, url.Values{"token": {link}})
	if ok.Code != 303 || cookie(ok.Result().Cookies(), "access_token") == nil {
		t.Fatalf("confirm: %d", ok.Code)
	}
	if again := e.req("POST", "/api/auth/magic/confirm", nil, nil, url.Values{"token": {link}}); again.Code != 401 {
		t.Fatalf("second use: %d", again.Code)
	}
}

func TestRefreshRotatesAndReuseKillsTheSession(t *testing.T) {
	e := newEnv(t)
	e.admin("boss@x.com")
	cs := e.login("boss@x.com")
	r1 := cookie(cs, "refresh_token")
	w := e.req("POST", "/api/auth/refresh", nil, []*http.Cookie{r1}, nil)
	if w.Code != 200 {
		t.Fatalf("refresh: %d %s", w.Code, w.Body.String())
	}
	r2 := cookie(w.Result().Cookies(), "refresh_token")
	if r2 == nil || r2.Value == r1.Value {
		t.Fatal("refresh token must rotate")
	}
	// immediate re-use of the old token: benign tab race, refused but the family survives
	if w := e.req("POST", "/api/auth/refresh", nil, []*http.Cookie{r1}, nil); w.Code != 401 {
		t.Fatalf("old token: %d", w.Code)
	}
	if w := e.req("POST", "/api/auth/refresh", nil, []*http.Cookie{r2}, nil); w.Code != 200 {
		t.Fatal("the family must survive a race inside the grace window")
	}
	// later re-use means the token leaked: the whole family is revoked
	e.exec(`UPDATE auth_session SET revoked_at = now() - interval '1 minute' WHERE refresh_hash = $1`, sha(r1.Value))
	if w := e.req("POST", "/api/auth/refresh", nil, []*http.Cookie{r1}, nil); w.Code != 401 {
		t.Fatal("stale token")
	}
	if n := e.scalar(`SELECT count(*)::text FROM auth_session WHERE revoked_at IS NULL`); n != "0" {
		t.Fatalf("theft response must revoke every session in the family, %s still live", n)
	}
	if n := e.scalar(`SELECT count(*)::text FROM auth_event WHERE type='refresh_reuse_detected'`); n != "1" {
		t.Fatal("reuse must be logged")
	}
}

func TestLogoutRevokesServerSide(t *testing.T) {
	e := newEnv(t)
	e.admin("boss@x.com")
	cs := e.login("boss@x.com")
	e.req("POST", "/api/auth/logout", nil, []*http.Cookie{cookie(cs, "refresh_token")}, nil)
	if w := e.req("POST", "/api/auth/refresh", nil, []*http.Cookie{cookie(cs, "refresh_token")}, nil); w.Code != 401 {
		t.Fatal("a logged-out refresh token must be dead on the server, not just deleted in the browser")
	}
}

func TestAdministrationRules(t *testing.T) {
	e := newEnv(t)
	e.admin("boss@x.com")
	e.exec(`INSERT INTO site (id,code,name) VALUES ('00000000-0000-0000-0000-0000000000a1','S-A','A'),('00000000-0000-0000-0000-0000000000b1','S-B','B')`)
	boss := e.login("boss@x.com")
	at := cookie(boss, "access_token")

	// invite a central manager (admin may)
	w := e.req("POST", "/api/users", map[string]any{"fullName": "Cee", "email": "cee@x.com", "grants": []map[string]any{{"role": "CENTRAL_STORE_MANAGER"}}}, []*http.Cookie{at}, nil)
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	if n := e.scalar(`SELECT count(*)::text FROM email_outbox WHERE to_address='cee@x.com' AND body_text NOT LIKE '%password%'`); n != "1" {
		t.Fatal("an invitation (never a password) must be queued")
	}
	if w := e.req("POST", "/api/users", map[string]any{"fullName": "Cee", "email": "CEE@x.com"}, []*http.Cookie{at}, nil); w.Code != 409 {
		t.Fatalf("duplicate email: %d", w.Code)
	}
	// the invited central manager can sign in but cannot mint administrators or touch other sites' roles
	cee := e.login("cee@x.com")
	cat := cookie(cee, "access_token")
	if w := e.req("POST", "/api/users", map[string]any{"fullName": "Evil", "email": "evil@x.com", "grants": []map[string]any{{"role": "SYSTEM_ADMINISTRATOR"}}}, []*http.Cookie{cat}, nil); w.Code != 403 {
		t.Fatalf("privilege escalation must be refused: %d", w.Code)
	}
	w = e.req("POST", "/api/users", map[string]any{"fullName": "Site A", "email": "a@x.com", "grants": []map[string]any{{"role": "SITE_STORE_MANAGER", "siteId": "00000000-0000-0000-0000-0000000000a1"}}}, []*http.Cookie{cat}, nil)
	if w.Code != 201 {
		t.Fatalf("central may invite site managers: %d %s", w.Code, w.Body.String())
	}
	if w := e.req("POST", "/api/users", map[string]any{"fullName": "X", "email": "x@x.com", "grants": []map[string]any{{"role": "SITE_STORE_MANAGER"}}}, []*http.Cookie{cat}, nil); w.Code != 400 {
		t.Fatalf("a site manager without a site would silently mean ALL sites: %d", w.Code)
	}
	// a site manager cannot administer anyone
	a := e.login("a@x.com")
	if w := e.req("GET", "/api/users", nil, []*http.Cookie{cookie(a, "access_token")}, nil); w.Code != 403 {
		t.Fatalf("site manager listing users: %d", w.Code)
	}
}

func TestLastAdministratorCannotBeRemovedAndDeactivationBitesImmediately(t *testing.T) {
	e := newEnv(t)
	e.admin("boss@x.com")
	boss := e.login("boss@x.com")
	at := cookie(boss, "access_token")
	bossID := e.scalar(`SELECT id::text FROM app_users WHERE email='boss@x.com'`)
	if w := e.req("POST", "/api/users/"+bossID+"/deactivate", nil, []*http.Cookie{at}, nil); w.Code != 409 {
		t.Fatalf("last admin: %d", w.Code)
	}
	if w := e.req("PUT", "/api/users/"+bossID+"/grants", map[string]any{"grants": []any{}}, []*http.Cookie{at}, nil); w.Code != 409 {
		t.Fatalf("removing the last admin's grants: %d", w.Code)
	}
	e.admin("second@x.com")
	second := e.login("second@x.com")
	secondID := e.scalar(`SELECT id::text FROM app_users WHERE email='second@x.com'`)
	if w := e.req("POST", "/api/users/"+secondID+"/deactivate", nil, []*http.Cookie{at}, nil); w.Code != 200 {
		t.Fatalf("with two admins one can be deactivated: %d", w.Code)
	}
	if w := e.req("GET", "/api/auth/me", nil, []*http.Cookie{cookie(second, "access_token")}, nil); w.Code != 401 {
		t.Fatalf("a deactivated user's live token must stop working at once: %d", w.Code)
	}
	if w := e.req("POST", "/api/auth/refresh", nil, []*http.Cookie{cookie(second, "refresh_token")}, nil); w.Code != 401 {
		t.Fatal("and so must their refresh token")
	}
	before := e.scalar(`SELECT count(*)::text FROM email_outbox WHERE to_address='second@x.com'`)
	e.req("POST", "/api/auth/otp/request", map[string]string{"email": "second@x.com"}, nil, nil)
	if n := e.scalar(`SELECT count(*)::text FROM email_outbox WHERE to_address='second@x.com'`); n != before {
		t.Fatal("no sign-in code for a deactivated user")
	}
}

func TestGrantChangeInvalidatesOldTokensUntilRefresh(t *testing.T) {
	e := newEnv(t)
	e.admin("boss@x.com")
	boss := cookie(e.login("boss@x.com"), "access_token")
	e.req("POST", "/api/users", map[string]any{"fullName": "Cee", "email": "cee@x.com", "grants": []map[string]any{{"role": "CENTRAL_STORE_MANAGER"}}}, []*http.Cookie{boss}, nil)
	cee := e.login("cee@x.com")
	ceeID := e.scalar(`SELECT id::text FROM app_users WHERE email='cee@x.com'`)
	e.req("PUT", "/api/users/"+ceeID+"/grants", map[string]any{"grants": []map[string]any{{"role": "VIEWER"}}}, []*http.Cookie{boss}, nil)
	if w := e.req("GET", "/api/auth/me", nil, []*http.Cookie{cookie(cee, "access_token")}, nil); w.Code != 401 {
		t.Fatalf("the old, more powerful token must die when grants change: %d", w.Code)
	}
	w := e.req("POST", "/api/auth/refresh", nil, []*http.Cookie{cookie(cee, "refresh_token")}, nil)
	if w.Code != 200 {
		t.Fatalf("refresh after a grant change: %d", w.Code)
	}
	c, _ := security.LocalVerifier{S: e.signer}.Verify(cookie(w.Result().Cookies(), "access_token").Value)
	if len(c.Grants) != 1 || c.Grants[0].Role != "VIEWER" {
		t.Fatalf("new token must carry the new grants: %+v", c.Grants)
	}
}

func TestCreateAdminIsIdempotentAndHasNoHardcodedAccount(t *testing.T) {
	e := newEnv(t)
	if n := e.scalar(`SELECT count(*)::text FROM app_users`); n != "0" {
		t.Fatal("a fresh system must not contain any built-in account")
	}
	e.admin("boss@x.com")
	e.admin("boss@x.com")
	if n := e.scalar(`SELECT count(*)::text FROM access_grant WHERE role='SYSTEM_ADMINISTRATOR'`); n != "1" {
		t.Fatal("create-admin must be repeatable")
	}
}

// ---------- OIDC id_token verification ----------

func idToken(t *testing.T, key *rsa.PrivateKey, kid string, claims map[string]any) string {
	h, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": kid})
	c, _ := json.Marshal(claims)
	in := b64.EncodeToString(h) + "." + b64.EncodeToString(c)
	d := sha256.Sum256([]byte(in))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, d[:])
	if err != nil {
		t.Fatal(err)
	}
	return in + "." + b64.EncodeToString(sig)
}

func TestOIDCIdTokenVerification(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	p := GoogleProvider("client-1", "secret")
	keyFor := func(kid string) (*rsa.PublicKey, error) { return &key.PublicKey, nil }
	now := time.Now()
	good := func(m map[string]any) map[string]any {
		base := map[string]any{"iss": "https://accounts.google.com", "aud": "client-1", "exp": now.Add(time.Hour).Unix(), "nonce": "n1", "email": "Boss@X.com", "email_verified": true}
		for k, v := range m {
			if v == nil {
				delete(base, k)
			} else {
				base[k] = v
			}
		}
		return base
	}
	if em, err := p.verifyIDToken(idToken(t, key, "k", good(nil)), "n1", now, keyFor); err != nil || em != "boss@x.com" {
		t.Fatalf("valid token: %v %q", err, em)
	}
	bad := map[string]struct {
		tok   string
		nonce string
	}{
		"wrong signature":  {idToken(t, other, "k", good(nil)), "n1"},
		"wrong nonce":      {idToken(t, key, "k", good(nil)), "other"},
		"wrong audience":   {idToken(t, key, "k", good(map[string]any{"aud": "someone-else"})), "n1"},
		"wrong issuer":     {idToken(t, key, "k", good(map[string]any{"iss": "https://evil.example"})), "n1"},
		"expired":          {idToken(t, key, "k", good(map[string]any{"exp": now.Add(-time.Hour).Unix()})), "n1"},
		"unverified email": {idToken(t, key, "k", good(map[string]any{"email_verified": false})), "n1"},
		"no email":         {idToken(t, key, "k", good(map[string]any{"email": nil})), "n1"},
		"empty nonce":      {idToken(t, key, "k", good(map[string]any{"nonce": ""})), ""},
	}
	for name, c := range bad {
		if _, err := p.verifyIDToken(c.tok, c.nonce, now, keyFor); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	ms := MicrosoftProvider("tenant-1", "client-1", "s")
	if _, err := ms.verifyIDToken(idToken(t, key, "k", good(map[string]any{"iss": "https://login.microsoftonline.com/another-tenant/v2.0"})), "n1", now, keyFor); err == nil {
		t.Error("a token from a different Microsoft tenant must be refused")
	}
}
