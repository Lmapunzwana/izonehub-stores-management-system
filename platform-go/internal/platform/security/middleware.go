package security

import (
	"context"
	"crypto/subtle"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/izonehub/platform/internal/platform/httpx"
	"github.com/jackc/pgx/v5/pgxpool"
)

type ctxKey int

const claimsKey ctxKey = 1

// FromContext returns the authenticated claims, or nil.
func FromContext(ctx context.Context) *Claims { c, _ := ctx.Value(claimsKey).(*Claims); return c }

// WithClaims is used by tests.
func WithClaims(ctx context.Context, c *Claims) context.Context {
	return context.WithValue(ctx, claimsKey, c)
}

// UserState lets services reject tokens of deactivated users or a stale token version quickly.
type UserState interface {
	Check(ctx context.Context, sub string, tv int) bool
}

type userRow struct {
	ok      bool
	tv      int
	expires time.Time
}

// PoolUserState reads app_users with a short in-process cache (default 15s).
type PoolUserState struct {
	Pool  *pgxpool.Pool
	TTL   time.Duration
	mu    sync.Mutex
	cache map[string]userRow
}

func (p *PoolUserState) Check(ctx context.Context, sub string, tv int) bool {
	if p.TTL == 0 {
		p.TTL = 15 * time.Second
	}
	p.mu.Lock()
	if p.cache == nil {
		p.cache = map[string]userRow{}
	}
	row, hit := p.cache[sub]
	p.mu.Unlock()
	if !hit || time.Now().After(row.expires) {
		var active bool
		var ver int
		err := p.Pool.QueryRow(ctx, `SELECT active, token_version FROM app_users WHERE id = $1::uuid`, sub).Scan(&active, &ver)
		row = userRow{ok: err == nil && active, tv: ver, expires: time.Now().Add(p.TTL)}
		p.mu.Lock()
		p.cache[sub] = row
		p.mu.Unlock()
	}
	return row.ok && row.tv == tv
}

// Forget drops a cached user (used after local admin changes).
func (p *PoolUserState) Forget(sub string) { p.mu.Lock(); delete(p.cache, sub); p.mu.Unlock() }

func tokenFrom(r *http.Request) string {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimPrefix(h, "Bearer ")
	}
	if c, err := r.Cookie("access_token"); err == nil {
		return c.Value
	}
	return ""
}

// Authenticate verifies the access token and stores the claims in the request context.
func Authenticate(v Verifier, st UserState) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tok := tokenFrom(r)
			if tok == "" {
				httpx.WriteError(w, r, httpx.Unauthorized("Authentication required"))
				return
			}
			c, err := v.Verify(tok)
			if err != nil {
				httpx.WriteError(w, r, httpx.Unauthorized("Invalid or expired token"))
				return
			}
			if st != nil && !st.Check(r.Context(), c.Sub, c.TV) {
				httpx.WriteError(w, r, httpx.Unauthorized("Session no longer valid"))
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), claimsKey, c)))
		})
	}
}

// Router wraps ServeMux and records the permission every route requires.
type Router struct {
	Mux    *http.ServeMux
	Routes []RouteInfo
	authn  func(http.Handler) http.Handler
}

type RouteInfo struct{ Pattern, Perm string }

func NewRouter(authn func(http.Handler) http.Handler) *Router {
	return &Router{Mux: http.NewServeMux(), authn: authn}
}

// Handle registers a route. perm must be a permission, Public or Authenticated; an empty perm panics at startup.
func (rt *Router) Handle(pattern, perm string, h httpx.HandlerFunc) {
	if perm == "" {
		panic("route " + pattern + " has no permission declared")
	}
	rt.Routes = append(rt.Routes, RouteInfo{pattern, perm})
	var handler http.Handler = httpx.Wrap(h)
	if perm != Public {
		inner := handler
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c := FromContext(r.Context())
			if c == nil {
				httpx.WriteError(w, r, httpx.Unauthorized("Authentication required"))
				return
			}
			if perm != Authenticated && !c.Can(perm, "") {
				httpx.WriteError(w, r, httpx.Forbidden("You do not have permission to do this"))
				return
			}
			inner.ServeHTTP(w, r)
		})
		handler = rt.authn(handler)
	}
	rt.Mux.Handle(pattern, handler)
}

func unsafe(m string) bool {
	return m != http.MethodGet && m != http.MethodHead && m != http.MethodOptions && m != http.MethodTrace
}

// CSRF enforces (1) Origin allow-list when an Origin header is present and (2) the double-submit
// XSRF-TOKEN cookie / X-XSRF-TOKEN header pair used by the existing frontend, except for exempt prefixes.
func CSRF(allowedOrigins []string, exemptPrefixes []string) func(http.Handler) http.Handler {
	allowed := map[string]bool{}
	for _, o := range allowedOrigins {
		allowed[strings.TrimRight(o, "/")] = true
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !unsafe(r.Method) {
				next.ServeHTTP(w, r)
				return
			}
			if o := r.Header.Get("Origin"); o != "" && len(allowed) > 0 {
				if u, err := url.Parse(o); err != nil || !allowed[u.Scheme+"://"+u.Host] {
					httpx.WriteError(w, r, httpx.Forbidden("Origin not allowed"))
					return
				}
			}
			for _, p := range exemptPrefixes {
				if strings.HasPrefix(r.URL.Path, p) {
					next.ServeHTTP(w, r)
					return
				}
			}
			ck, err := r.Cookie("XSRF-TOKEN")
			hd := r.Header.Get("X-XSRF-TOKEN")
			if err != nil || ck.Value == "" || subtle.ConstantTimeCompare([]byte(ck.Value), []byte(hd)) != 1 {
				httpx.WriteError(w, r, httpx.Forbidden("Missing or invalid CSRF token"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
