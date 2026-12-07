// Package auth is the identity service: passwordless sign-in, sessions, users and grants.
package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/izonehub/platform/internal/platform/ids"
	"github.com/izonehub/platform/internal/platform/ratelimit"
	"github.com/izonehub/platform/internal/platform/security"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Config struct {
	PublicURL      string // externally visible base URL of the API (used in magic links)
	FrontendURL    string // where to send the browser after sign-in
	CookieDomain   string
	CookieSecure   bool
	Pepper         []byte
	AccessTTL      time.Duration
	RefreshTTL     time.Duration
	FamilyMax      time.Duration
	ChallengeTTL   time.Duration
	AllowedOrigins []string
	TrustProxy     bool
	OIDC           map[string]*OIDCProvider
}

func (c *Config) defaults() {
	if c.AccessTTL == 0 {
		c.AccessTTL = 10 * time.Minute
	}
	if c.RefreshTTL == 0 {
		c.RefreshTTL = 30 * 24 * time.Hour
	}
	if c.FamilyMax == 0 {
		c.FamilyMax = 90 * 24 * time.Hour
	}
	if c.ChallengeTTL == 0 {
		c.ChallengeTTL = 10 * time.Minute
	}
}

type Server struct {
	pool      *pgxpool.Pool
	signer    *security.Signer
	cfg       Config
	reqLimit  *ratelimit.Limiter // OTP requests per IP
	verLimit  *ratelimit.Limiter // OTP/link verification per IP
	userState *security.PoolUserState
	Router    *security.Router
}

func New(pool *pgxpool.Pool, signer *security.Signer, cfg Config) *Server {
	cfg.defaults()
	us := &security.PoolUserState{Pool: pool, TTL: 5 * time.Second}
	s := &Server{pool: pool, signer: signer, cfg: cfg, userState: us,
		reqLimit: ratelimit.New(10, 5), verLimit: ratelimit.New(30, 10)}
	s.Router = security.NewRouter(security.Authenticate(security.LocalVerifier{S: signer}, us))
	s.routes()
	return s
}

func (s *Server) routes() {
	r := s.Router
	r.Handle("GET /.well-known/jwks.json", security.Public, s.jwks)
	r.Handle("GET /healthz", security.Public, func(w http.ResponseWriter, _ *http.Request) error {
		_, _ = w.Write([]byte("ok"))
		return nil
	})
	r.Handle("POST /api/auth/otp/request", security.Public, s.otpRequest)
	r.Handle("POST /api/auth/otp/verify", security.Public, s.otpVerify)
	r.Handle("GET /api/auth/magic", security.Public, s.magicPage)
	r.Handle("POST /api/auth/magic/confirm", security.Public, s.magicConfirm)
	r.Handle("POST /api/auth/refresh", security.Public, s.refresh)
	r.Handle("POST /api/auth/logout", security.Public, s.logout)
	r.Handle("GET /api/auth/me", security.Authenticated, s.me)
	r.Handle("GET /api/auth/oidc/{provider}/start", security.Public, s.oidcStart)
	r.Handle("GET /api/auth/oidc/{provider}/callback", security.Public, s.oidcCallback)

	r.Handle("GET /api/users", security.PermUsersAdmin, s.listUsers)
	r.Handle("POST /api/users", security.PermUsersAdmin, s.createUser)
	r.Handle("GET /api/users/{id}", security.PermUsersAdmin, s.getUser)
	r.Handle("PUT /api/users/{id}/grants", security.PermUsersAdmin, s.setGrants)
	r.Handle("PUT /api/users/{id}/store/{storeId}", security.PermUsersAdmin, s.assignStore)
	r.Handle("POST /api/users/{id}/deactivate", security.PermUsersAdmin, s.setActive(false))
	r.Handle("POST /api/users/{id}/activate", security.PermUsersAdmin, s.setActive(true))
	r.Handle("POST /api/users/{id}/sessions/revoke", security.PermUsersAdmin, s.revokeSessions)
}

// Handler returns the full http handler with the authentication-service middleware chain.
func (s *Server) Handler(mw ...func(http.Handler) http.Handler) http.Handler {
	var h http.Handler = s.Router.Mux
	for i := len(mw) - 1; i >= 0; i-- {
		h = mw[i](h)
	}
	return h
}

func (s *Server) jwks(w http.ResponseWriter, _ *http.Request) error {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=300")
	return jsonEncode(w, s.signer.JWKS())
}

func (s *Server) clientIP(r *http.Request) string {
	if s.cfg.TrustProxy {
		if ip := r.Header.Get("X-Real-IP"); ip != "" {
			return ip
		}
	}
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

func (s *Server) mac(parts ...string) string {
	m := hmac.New(sha256.New, s.cfg.Pepper)
	m.Write([]byte(strings.Join(parts, ":")))
	return hex.EncodeToString(m.Sum(nil))
}

func sha(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func normEmail(e string) string { return strings.ToLower(strings.TrimSpace(e)) }

func (s *Server) event(ctx context.Context, typ, userID, email, ip, detail string) {
	var uid any
	if userID != "" {
		uid = userID
	}
	_, _ = s.pool.Exec(ctx, `INSERT INTO auth_event (type,user_id,email,ip,detail) VALUES ($1,$2::uuid,$3,$4,$5)`, typ, uid, email, ip, detail)
}

var _ = ids.Token
