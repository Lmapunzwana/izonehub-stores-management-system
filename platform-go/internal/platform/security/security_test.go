package security

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func mint(t *testing.T, s *Signer, mutate func(*Claims)) string {
	c := &Claims{Sub: "u1", Email: "a@b.c", Iat: time.Now().Unix(), Exp: time.Now().Add(time.Minute).Unix(),
		Grants: []Grant{{ModStores, RoleSite, "site-a"}}}
	if mutate != nil {
		mutate(c)
	}
	tok, err := s.Sign(c)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestSignVerifyRoundTripAndTamper(t *testing.T) {
	s, _ := NewSigner("", "iss")
	v := LocalVerifier{s}
	tok := mint(t, s, nil)
	c, err := v.Verify(tok)
	if err != nil || c.Sub != "u1" || len(c.Grants) != 1 {
		t.Fatalf("verify: %v %+v", err, c)
	}
	parts := strings.Split(tok, ".")
	forged := parts[0] + "." + b64.EncodeToString([]byte(`{"sub":"admin","exp":9999999999,"iss":"iss"}`)) + "." + parts[2]
	if _, err := v.Verify(forged); err == nil {
		t.Fatal("tampered claims must not verify")
	}
	other, _ := NewSigner("", "iss")
	if _, err := (LocalVerifier{other}).Verify(tok); err == nil {
		t.Fatal("token from another key must not verify")
	}
}

func TestExpiredAndWrongIssuerRejected(t *testing.T) {
	s, _ := NewSigner("", "iss")
	v := LocalVerifier{s}
	if _, err := v.Verify(mint(t, s, func(c *Claims) { c.Exp = time.Now().Add(-time.Hour).Unix() })); err == nil {
		t.Fatal("expired token accepted")
	}
	bad := &Signer{Key: s.Key, KID: s.KID, Iss: "evil"}
	tok, _ := bad.Sign(&Claims{Sub: "x", Iat: time.Now().Unix(), Exp: time.Now().Add(time.Minute).Unix()})
	if _, err := v.Verify(tok); err == nil {
		t.Fatal("wrong issuer accepted")
	}
	if _, err := v.Verify("a.b.c"); err == nil {
		t.Fatal("garbage accepted")
	}
	none := b64.EncodeToString([]byte(`{"alg":"none","kid":"`+s.KID+`"}`)) + "." + b64.EncodeToString([]byte(`{"sub":"x","exp":9999999999}`)) + "."
	if _, err := v.Verify(none); err == nil {
		t.Fatal("alg=none accepted")
	}
}

func TestRemoteVerifierFetchesJWKS(t *testing.T) {
	s, _ := NewSigner("", "iss")
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_ = json.NewEncoder(w).Encode(s.JWKS())
	}))
	defer srv.Close()
	rv := NewRemoteVerifier(srv.URL, "iss")
	for i := 0; i < 3; i++ {
		if _, err := rv.Verify(mint(t, s, nil)); err != nil {
			t.Fatal(err)
		}
	}
	if hits != 1 {
		t.Fatalf("keys should be cached, fetched %d times", hits)
	}
	other, _ := NewSigner("", "iss")
	if _, err := rv.Verify(mint(t, other, nil)); err == nil {
		t.Fatal("unknown key accepted")
	}
}

func TestPermissionsAndSiteScoping(t *testing.T) {
	site := &Claims{Grants: []Grant{{ModStores, RoleSite, "A"}}}
	if !site.Can(PermRequestsApprove, "A") || site.Can(PermRequestsApprove, "B") {
		t.Fatal("site manager must be limited to their site")
	}
	if site.Can(PermItemsWrite, "A") || site.Can(PermUsersAdmin, "") {
		t.Fatal("site manager must not write items or administer users")
	}
	all, sites := site.SitesFor(PermInventoryRead)
	if all || len(sites) != 1 || sites[0] != "A" {
		t.Fatalf("scope: %v %v", all, sites)
	}
	central := &Claims{Grants: []Grant{{ModStores, RoleCentral, "*"}}}
	if all, _ := central.SitesFor(PermInventoryRead); !all || !central.Can(PermReceiptsConfirm, "anything") {
		t.Fatal("central manager spans all sites")
	}
	none := &Claims{}
	if all, sites := none.SitesFor(PermInventoryRead); all || len(sites) != 0 || none.Can(PermItemsRead, "") {
		t.Fatal("a user without grants has no access")
	}
	omOnly := &Claims{Grants: []Grant{{ModOM, RoleAdmin, "*"}}}
	if omOnly.Can(PermItemsRead, "") {
		t.Fatal("an O&M grant must not open Stores")
	}
}

func TestRouterRefusesUndeclaredPermission(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("a route without a declared permission must panic at startup")
		}
	}()
	NewRouter(func(h http.Handler) http.Handler { return h }).Handle("GET /x", "", nil)
}

func TestCSRFDoubleSubmitAndOrigin(t *testing.T) {
	h := CSRF([]string{"https://app.example"}, []string{"/api/auth/otp/"})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	do := func(method, path, origin, cookie, header string) int {
		r := httptest.NewRequest(method, path, nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "XSRF-TOKEN", Value: cookie})
		}
		if header != "" {
			r.Header.Set("X-XSRF-TOKEN", header)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	cases := []struct {
		name                         string
		method, path, origin, ck, hd string
		want                         int
	}{
		{"GET needs nothing", "GET", "/api/x", "", "", "", 204},
		{"POST without token", "POST", "/api/x", "", "", "", 403},
		{"POST mismatched token", "POST", "/api/x", "", "a", "b", 403},
		{"POST matching token", "POST", "/api/x", "https://app.example", "a", "a", 204},
		{"POST from evil origin", "POST", "/api/x", "https://evil.example", "a", "a", 403},
		{"exempt path needs no token", "POST", "/api/auth/otp/request", "https://app.example", "", "", 204},
		{"exempt path still checks origin", "POST", "/api/auth/otp/request", "https://evil.example", "", "", 403},
	}
	for _, c := range cases {
		if got := do(c.method, c.path, c.origin, c.ck, c.hd); got != c.want {
			t.Errorf("%s: got %d want %d", c.name, got, c.want)
		}
	}
}
