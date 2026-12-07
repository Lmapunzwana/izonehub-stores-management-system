package gateway

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/izonehub/platform/internal/platform/security"
)

func token(t *testing.T, s *security.Signer, exp time.Duration) string {
	tok, err := s.Sign(&security.Claims{Sub: "u", Iat: time.Now().Unix(), Exp: time.Now().Add(exp).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

type seen struct {
	path, realIP, xff, reqID, proto string
}

func setup(t *testing.T, mut func(*Config)) (*Gateway, *security.Signer, *seen, *seen) {
	s, _ := security.NewSigner("", "test")
	var authSeen, storesSeen seen
	mk := func(name string, into *seen) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			*into = seen{r.URL.Path, r.Header.Get("X-Real-IP"), r.Header.Get("X-Forwarded-For"), r.Header.Get("X-Request-ID"), r.Header.Get("X-Forwarded-Proto")}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"from":"` + name + `","pad":"` + strings.Repeat("x", 2000) + `"}`))
		}))
	}
	a, st := mk("auth", &authSeen), mk("stores", &storesSeen)
	t.Cleanup(a.Close)
	t.Cleanup(st.Close)
	cfg := Config{Routes: "/api/auth=" + a.URL + ",/api=" + st.URL, AllowedOrigins: []string{"https://app.test"}, Verifier: security.LocalVerifier{S: s}}
	if mut != nil {
		mut(&cfg)
	}
	g, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return g, s, &authSeen, &storesSeen
}

func call(g *Gateway, method, path string, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	r.RemoteAddr = "203.0.113.7:5555"
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	g.Handler().ServeHTTP(w, r)
	return w
}

func from(t *testing.T, w *httptest.ResponseRecorder) string {
	var m map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	return m["from"]
}

func TestLongestPrefixRoutingAndEdgeAuthentication(t *testing.T) {
	g, s, authSeen, storesSeen := setup(t, nil)
	bearer := map[string]string{"Authorization": "Bearer " + token(t, s, time.Minute)}

	if w := call(g, "GET", "/api/items", nil); w.Code != 401 {
		t.Fatalf("no token must be stopped at the edge: %d", w.Code)
	}
	if w := call(g, "GET", "/api/items", map[string]string{"Authorization": "Bearer " + token(t, s, -time.Hour)}); w.Code != 401 {
		t.Fatalf("expired token: %d", w.Code)
	}
	if w := call(g, "GET", "/api/items", bearer); w.Code != 200 || from(t, w) != "stores" || storesSeen.path != "/api/items" {
		t.Fatalf("stores route: %d %+v", w.Code, storesSeen)
	}
	if w := call(g, "GET", "/api/auth/me", bearer); from(t, w) != "auth" || authSeen.path != "/api/auth/me" {
		t.Fatalf("/api/auth must beat /api: %+v", authSeen)
	}
	if w := call(g, "POST", "/api/auth/otp/request", nil); w.Code != 200 || from(t, w) != "auth" {
		t.Fatalf("sign-in endpoints are public: %d", w.Code)
	}
	if w := call(g, "GET", "/api/authors", bearer); from(t, w) != "stores" {
		t.Fatal("prefix matching must respect path segments (/api/authors is not /api/auth)")
	}
	if w := call(g, "GET", "/healthz", nil); w.Code != 200 {
		t.Fatal("healthz")
	}
}

func TestSpoofedForwardingHeadersAreReplaced(t *testing.T) {
	g, s, _, storesSeen := setup(t, nil)
	call(g, "GET", "/api/items", map[string]string{"Authorization": "Bearer " + token(t, s, time.Minute),
		"X-Real-IP": "6.6.6.6", "X-Forwarded-For": "6.6.6.6", "X-Request-ID": "abc"})
	if storesSeen.realIP != "203.0.113.7" || storesSeen.xff != "203.0.113.7" {
		t.Fatalf("clients must not choose their own address: %+v", storesSeen)
	}
	if storesSeen.reqID != "abc" || storesSeen.proto != "https" {
		t.Fatalf("%+v", storesSeen)
	}
	g2, s2, _, seen2 := setup(t, func(c *Config) { c.TrustedIPHeader = "CF-Connecting-IP" })
	call(g2, "GET", "/api/items", map[string]string{"Authorization": "Bearer " + token(t, s2, time.Minute), "CF-Connecting-IP": "198.51.100.9"})
	if seen2.realIP != "198.51.100.9" {
		t.Fatalf("behind a trusted proxy header the real client address is used: %+v", seen2)
	}
}

func TestCORSPreflightAndCSRF(t *testing.T) {
	g, s, _, _ := setup(t, nil)
	pre := call(g, "OPTIONS", "/api/items", map[string]string{"Origin": "https://app.test", "Access-Control-Request-Method": "POST"})
	if pre.Code != 204 || pre.Header().Get("Access-Control-Allow-Origin") != "https://app.test" || pre.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("preflight: %d %v", pre.Code, pre.Header())
	}
	if !strings.Contains(pre.Header().Get("Access-Control-Allow-Headers"), "X-XSRF-TOKEN") {
		t.Fatal("the frontend's CSRF header must be allowed")
	}
	if w := call(g, "OPTIONS", "/api/items", map[string]string{"Origin": "https://evil.test"}); w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("unknown origins get no CORS headers")
	}
	bearer := "Bearer " + token(t, s, time.Minute)
	if w := call(g, "POST", "/api/items", map[string]string{"Authorization": bearer}); w.Code != 403 {
		t.Fatalf("unsafe request without the CSRF pair: %d", w.Code)
	}
	r := httptest.NewRequest("POST", "/api/items", nil)
	r.Header.Set("Authorization", bearer)
	r.Header.Set("Origin", "https://app.test")
	r.Header.Set("X-XSRF-TOKEN", "t")
	r.AddCookie(&http.Cookie{Name: "XSRF-TOKEN", Value: "t"})
	r.RemoteAddr = "203.0.113.7:1"
	w := httptest.NewRecorder()
	g.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("a correct CSRF pair passes: %d", w.Code)
	}
}

func TestGzipAndRateLimit(t *testing.T) {
	g, s, _, _ := setup(t, func(c *Config) { c.PerMinute, c.Burst = 60, 5 })
	r := httptest.NewRequest("GET", "/api/items", nil)
	r.Header.Set("Authorization", "Bearer "+token(t, s, time.Minute))
	r.Header.Set("Accept-Encoding", "gzip")
	r.RemoteAddr = "198.51.100.1:1"
	w := httptest.NewRecorder()
	g.Handler().ServeHTTP(w, r)
	if w.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("JSON should be compressed for the long London-Harare path: %v", w.Header())
	}
	zr, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(zr)
	if !strings.Contains(string(body), `"from":"stores"`) || w.Body.Len() > 500 {
		t.Fatalf("decoded %d bytes", len(body))
	}
	limited := 0
	for i := 0; i < 20; i++ {
		rr := httptest.NewRequest("GET", "/healthz", nil)
		rr.RemoteAddr = "192.0.2.50:1"
		rec := httptest.NewRecorder()
		_ = rec
		if c := call(g, "GET", "/api/items", map[string]string{"Authorization": "Bearer " + token(t, s, time.Minute)}); c.Code == 429 {
			limited++
		}
	}
	if limited == 0 {
		t.Fatal("a burst beyond the limit must be answered with 429")
	}
}

func TestUpstreamDownIsA502NotAHang(t *testing.T) {
	s, _ := security.NewSigner("", "test")
	g, err := New(Config{Routes: "/api=http://127.0.0.1:1", Verifier: security.LocalVerifier{S: s}})
	if err != nil {
		t.Fatal(err)
	}
	if w := call(g, "GET", "/api/items", map[string]string{"Authorization": "Bearer " + token(t, s, time.Minute)}); w.Code != 502 {
		t.Fatalf("%d", w.Code)
	}
	if _, err := New(Config{Routes: "nonsense"}); err == nil {
		t.Fatal("bad route config must be rejected at startup")
	}
}
