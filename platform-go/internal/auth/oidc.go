package auth

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/izonehub/platform/internal/platform/db"
	"github.com/izonehub/platform/internal/platform/httpx"
	"github.com/izonehub/platform/internal/platform/ids"
	"github.com/jackc/pgx/v5"
)

var b64 = base64.RawURLEncoding

// OIDCProvider describes an OpenID Connect identity provider. It only proves who someone is: sign-in
// still requires an existing, active, admin-invited user with that email.
type OIDCProvider struct {
	Name, ClientID, ClientSecret string
	AuthURL, TokenURL, JWKSURL   string
	Issuers                      []string
	RequireEmailVerified         bool
	mu                           sync.Mutex
	keys                         map[string]*rsa.PublicKey
	fetched                      time.Time
	HTTP                         *http.Client
}

func GoogleProvider(id, secret string) *OIDCProvider {
	return &OIDCProvider{Name: "google", ClientID: id, ClientSecret: secret,
		AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token",
		JWKSURL: "https://www.googleapis.com/oauth2/v3/certs", Issuers: []string{"https://accounts.google.com", "accounts.google.com"},
		RequireEmailVerified: true}
}

// MicrosoftProvider is restricted to ONE tenant: multi-tenant "common" logins allow unverified emails.
func MicrosoftProvider(tenant, id, secret string) *OIDCProvider {
	base := "https://login.microsoftonline.com/" + tenant
	return &OIDCProvider{Name: "microsoft", ClientID: id, ClientSecret: secret, AuthURL: base + "/oauth2/v2.0/authorize",
		TokenURL: base + "/oauth2/v2.0/token", JWKSURL: base + "/discovery/v2.0/keys", Issuers: []string{base + "/v2.0"}}
}

func (p *OIDCProvider) client() *http.Client {
	if p.HTTP != nil {
		return p.HTTP
	}
	return &http.Client{Timeout: 8 * time.Second}
}

func (p *OIDCProvider) key(kid string) (*rsa.PublicKey, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if k := p.keys[kid]; k != nil && time.Since(p.fetched) < time.Hour {
		return k, nil
	}
	if time.Since(p.fetched) > 10*time.Second || p.keys == nil {
		resp, err := p.client().Get(p.JWKSURL)
		p.fetched = time.Now()
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		var doc struct {
			Keys []struct{ Kty, Kid, N, E string }
		}
		if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
			return nil, err
		}
		p.keys = map[string]*rsa.PublicKey{}
		for _, k := range doc.Keys {
			nb, e1 := b64.DecodeString(k.N)
			eb, e2 := b64.DecodeString(k.E)
			if k.Kty == "RSA" && e1 == nil && e2 == nil {
				p.keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: int(new(big.Int).SetBytes(eb).Int64())}
			}
		}
	}
	if k := p.keys[kid]; k != nil {
		return k, nil
	}
	return nil, errors.New("unknown signing key")
}

// verifyIDToken checks signature, issuer, audience, expiry, nonce and email, returning the lower-cased email.
func (p *OIDCProvider) verifyIDToken(raw, nonce string, now time.Time, keyFor func(kid string) (*rsa.PublicKey, error)) (string, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return "", errors.New("malformed id_token")
	}
	hb, err := b64.DecodeString(parts[0])
	if err != nil {
		return "", errors.New("bad header")
	}
	var hdr struct{ Alg, Kid string }
	if json.Unmarshal(hb, &hdr) != nil || hdr.Alg != "RS256" {
		return "", errors.New("unsupported alg")
	}
	pub, err := keyFor(hdr.Kid)
	if err != nil {
		return "", err
	}
	sig, err := b64.DecodeString(parts[2])
	if err != nil {
		return "", errors.New("bad signature encoding")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig) != nil {
		return "", errors.New("bad signature")
	}
	cb, err := b64.DecodeString(parts[1])
	if err != nil {
		return "", errors.New("bad claims")
	}
	var c struct {
		Iss, Nonce, Email, PreferredUsername string
		Aud                                  json.RawMessage
		Exp                                  int64
		EmailVerified                        any `json:"email_verified"`
	}
	if json.Unmarshal(cb, &c) != nil {
		return "", errors.New("bad claims")
	}
	okIss := false
	for _, i := range p.Issuers {
		okIss = okIss || c.Iss == i
	}
	if !okIss {
		return "", errors.New("issuer mismatch")
	}
	var auds []string
	if json.Unmarshal(c.Aud, &auds) != nil {
		var one string
		_ = json.Unmarshal(c.Aud, &one)
		auds = []string{one}
	}
	okAud := false
	for _, a := range auds {
		okAud = okAud || a == p.ClientID
	}
	if !okAud {
		return "", errors.New("audience mismatch")
	}
	if now.Unix() > c.Exp+30 {
		return "", errors.New("token expired")
	}
	if !hmac.Equal([]byte(c.Nonce), []byte(nonce)) || nonce == "" {
		return "", errors.New("nonce mismatch")
	}
	email := strings.ToLower(firstNonEmpty(c.Email, c.PreferredUsername))
	if !strings.Contains(email, "@") {
		return "", errors.New("no email in token")
	}
	if p.RequireEmailVerified {
		v, _ := c.EmailVerified.(bool)
		if s, ok := c.EmailVerified.(string); ok {
			v = s == "true"
		}
		if !v {
			return "", errors.New("email not verified")
		}
	}
	return email, nil
}

func (s *Server) provider(r *http.Request) (*OIDCProvider, error) {
	p := s.cfg.OIDC[r.PathValue("provider")]
	if p == nil {
		return nil, httpx.NotFound("Unknown sign-in provider")
	}
	return p, nil
}

func (s *Server) redirectURI(p *OIDCProvider) string {
	return strings.TrimRight(s.cfg.PublicURL, "/") + "/api/auth/oidc/" + p.Name + "/callback"
}

type oidcTx struct {
	P, S, N, V string
	Exp        int64
}

func (s *Server) oidcStart(w http.ResponseWriter, r *http.Request) error {
	p, err := s.provider(r)
	if err != nil {
		return err
	}
	if !s.verLimit.Allow(s.clientIP(r)) {
		return httpx.Errf(http.StatusTooManyRequests, "Too many attempts")
	}
	tx := oidcTx{P: p.Name, S: ids.Token(16), N: ids.Token(16), V: ids.Token(32), Exp: time.Now().Add(10 * time.Minute).Unix()}
	blob, _ := json.Marshal(tx)
	enc := b64.EncodeToString(blob)
	http.SetCookie(w, &http.Cookie{Name: "oidc_tx", Value: enc + "." + s.mac("oidc", enc), Path: "/api/auth/oidc", MaxAge: 600,
		HttpOnly: true, Secure: s.cfg.CookieSecure, SameSite: http.SameSiteLaxMode})
	ch := sha256.Sum256([]byte(tx.V))
	q := url.Values{"client_id": {p.ClientID}, "redirect_uri": {s.redirectURI(p)}, "response_type": {"code"}, "scope": {"openid email profile"},
		"state": {tx.S}, "nonce": {tx.N}, "code_challenge": {b64.EncodeToString(ch[:])}, "code_challenge_method": {"S256"}}
	http.Redirect(w, r, p.AuthURL+"?"+q.Encode(), http.StatusFound)
	return nil
}

func (s *Server) oidcCallback(w http.ResponseWriter, r *http.Request) error {
	p, err := s.provider(r)
	if err != nil {
		return err
	}
	fail := func(reason string) error {
		http.Redirect(w, r, strings.TrimRight(s.cfg.FrontendURL, "/")+"/login?error="+url.QueryEscape(reason), http.StatusSeeOther)
		return nil
	}
	ck, err := r.Cookie("oidc_tx")
	if err != nil {
		return fail("session_expired")
	}
	enc, mac, ok := strings.Cut(ck.Value, ".")
	if !ok || !hmac.Equal([]byte(mac), []byte(s.mac("oidc", enc))) {
		return fail("invalid_state")
	}
	blob, _ := b64.DecodeString(enc)
	var tx oidcTx
	if json.Unmarshal(blob, &tx) != nil || tx.P != p.Name || time.Now().Unix() > tx.Exp || !hmac.Equal([]byte(tx.S), []byte(r.URL.Query().Get("state"))) {
		return fail("invalid_state")
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {r.URL.Query().Get("code")}, "redirect_uri": {s.redirectURI(p)},
		"client_id": {p.ClientID}, "client_secret": {p.ClientSecret}, "code_verifier": {tx.V}}
	resp, err := p.client().PostForm(p.TokenURL, form)
	if err != nil {
		return fail("provider_unreachable")
	}
	defer resp.Body.Close()
	var tok struct {
		IDToken string `json:"id_token"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&tok) != nil || tok.IDToken == "" {
		return fail("provider_rejected")
	}
	email, err := p.verifyIDToken(tok.IDToken, tx.N, time.Now(), p.key)
	if err != nil {
		s.event(r.Context(), "oidc_failed", "", "", s.clientIP(r), err.Error())
		return fail("invalid_token")
	}
	var out *tokens
	ip := s.clientIP(r)
	err = db.Tx(r.Context(), s.pool, func(pt pgx.Tx) error {
		var uid string
		if err := pt.QueryRow(r.Context(), `SELECT id::text FROM app_users WHERE lower(email)=$1 AND active`, email).Scan(&uid); err != nil {
			return err
		}
		t, _, err := s.issue(r.Context(), pt, uid, "", time.Time{}, "oidc:"+p.Name, ip)
		out = t
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		s.event(r.Context(), "oidc_not_invited", "", email, ip, p.Name)
		return fail("not_invited")
	}
	if err != nil {
		return err
	}
	s.event(r.Context(), "login", out.user.ID, email, ip, "oidc:"+p.Name)
	s.setCookies(w, out)
	http.SetCookie(w, &http.Cookie{Name: "oidc_tx", Value: "", Path: "/api/auth/oidc", MaxAge: -1})
	http.Redirect(w, r, s.cfg.FrontendURL, http.StatusSeeOther)
	return nil
}

var (
	_ = rand.Reader
	_ = fmt.Sprint
	_ context.Context
)
