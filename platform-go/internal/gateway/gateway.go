// Package gateway is a thin edge proxy: routing, CORS, CSRF, rate limits, edge JWT check and compression.
// It makes no business decisions; every upstream service verifies tokens itself.
package gateway

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/izonehub/platform/internal/platform/httpx"
	"github.com/izonehub/platform/internal/platform/ratelimit"
	"github.com/izonehub/platform/internal/platform/security"
)

type Config struct {
	Routes           string // "/api/auth=http://auth:8081,/api=http://stores:8082" (longest prefix wins)
	AllowedOrigins   []string
	TrustedIPHeader  string // e.g. CF-Connecting-IP when behind Cloudflare; empty = use the socket address
	PerMinute, Burst int
	Verifier         security.Verifier
	MaxBody          int64
}

type route struct {
	prefix string
	target *url.URL
	proxy  *httputil.ReverseProxy
}

type Gateway struct {
	cfg      Config
	routes   []route
	general  *ratelimit.Limiter
	strict   *ratelimit.Limiter
	handler  http.Handler
	upstream map[string]*url.URL
}

var publicPrefixes = []string{"/healthz", "/readyz", "/.well-known/", "/api/auth/otp/", "/api/auth/magic", "/api/auth/refresh", "/api/auth/logout", "/api/auth/oidc/"}
var strictPrefixes = []string{"/api/auth/otp/", "/api/auth/magic", "/api/auth/oidc/"}
var csrfExempt = []string{"/api/auth/otp/", "/api/auth/magic/confirm", "/api/auth/refresh", "/api/auth/logout"}

func New(cfg Config) (*Gateway, error) {
	if cfg.PerMinute == 0 {
		cfg.PerMinute, cfg.Burst = 600, 120
	}
	if cfg.MaxBody == 0 {
		cfg.MaxBody = 4 << 20
	}
	g := &Gateway{cfg: cfg, general: ratelimit.New(cfg.PerMinute, cfg.Burst), strict: ratelimit.New(20, 10), upstream: map[string]*url.URL{}}
	tr := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 3 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:          512,
		MaxIdleConnsPerHost:   256,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ForceAttemptHTTP2:     false,
	}
	for _, spec := range strings.Split(cfg.Routes, ",") {
		spec = strings.TrimSpace(spec)
		if spec == "" {
			continue
		}
		p, u, ok := strings.Cut(spec, "=")
		if !ok {
			return nil, fmt.Errorf("bad route %q (want prefix=url)", spec)
		}
		target, err := url.Parse(u)
		if err != nil || target.Host == "" {
			return nil, fmt.Errorf("bad upstream url in %q", spec)
		}
		rp := &httputil.ReverseProxy{
			Rewrite: func(r *httputil.ProxyRequest) {
				r.SetURL(target)
				ip := g.clientIP(r.In)
				r.Out.Header.Del("X-Forwarded-For")
				r.Out.Header.Set("X-Forwarded-For", ip)
				r.Out.Header.Set("X-Real-IP", ip)
				r.Out.Header.Set("X-Forwarded-Proto", "https")
				r.Out.Host = r.In.Host
			},
			Transport: tr,
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				httpx.WriteError(w, r, httpx.Errf(http.StatusBadGateway, "Upstream unavailable"))
			},
		}
		g.routes = append(g.routes, route{strings.TrimRight(p, "/"), target, rp})
		g.upstream[p] = target
	}
	if len(g.routes) == 0 {
		return nil, errors.New("no routes configured")
	}
	sort.Slice(g.routes, func(i, j int) bool { return len(g.routes[i].prefix) > len(g.routes[j].prefix) })
	g.handler = httpx.Chain(http.HandlerFunc(g.serve),
		httpx.WithRequestID, httpx.Recover, httpx.AccessLog, httpx.SecurityHeaders, g.cors,
		security.CSRF(cfg.AllowedOrigins, csrfExempt), gzipMiddleware)
	return g, nil
}

func (g *Gateway) Handler() http.Handler { return g.handler }

func (g *Gateway) clientIP(r *http.Request) string {
	if h := g.cfg.TrustedIPHeader; h != "" {
		if v := strings.TrimSpace(strings.Split(r.Header.Get(h), ",")[0]); v != "" {
			return v
		}
	}
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

func hasPrefix(path string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}

func (g *Gateway) cors(next http.Handler) http.Handler {
	allowed := map[string]bool{}
	for _, o := range g.cfg.AllowedOrigins {
		allowed[strings.TrimRight(o, "/")] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o := r.Header.Get("Origin"); o != "" && allowed[o] {
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", o)
			h.Set("Access-Control-Allow-Credentials", "true")
			h.Add("Vary", "Origin")
			if r.Method == http.MethodOptions {
				h.Set("Access-Control-Allow-Methods", "GET,POST,PUT,PATCH,DELETE,OPTIONS")
				h.Set("Access-Control-Allow-Headers", "Content-Type,X-XSRF-TOKEN,Idempotency-Key,X-Request-ID")
				h.Set("Access-Control-Max-Age", "600")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (g *Gateway) serve(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	switch path {
	case "/healthz":
		w.Write([]byte("ok")) //nolint:errcheck
		return
	case "/readyz":
		g.ready(w, r)
		return
	}
	ip := g.clientIP(r)
	if hasPrefix(path, strictPrefixes) && !g.strict.Allow(ip) || !g.general.Allow(ip) {
		w.Header().Set("Retry-After", "5")
		httpx.WriteError(w, r, httpx.Errf(http.StatusTooManyRequests, "Too many requests"))
		return
	}
	if !hasPrefix(path, publicPrefixes) && g.cfg.Verifier != nil {
		tok := ""
		if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
			tok = strings.TrimPrefix(h, "Bearer ")
		} else if c, err := r.Cookie("access_token"); err == nil {
			tok = c.Value
		}
		if tok == "" {
			httpx.WriteError(w, r, httpx.Unauthorized("Authentication required"))
			return
		}
		if _, err := g.cfg.Verifier.Verify(tok); err != nil {
			httpx.WriteError(w, r, httpx.Unauthorized("Invalid or expired token"))
			return
		}
	}
	for _, rt := range g.routes {
		if path == rt.prefix || strings.HasPrefix(path, rt.prefix+"/") || rt.prefix == "" {
			r.Body = http.MaxBytesReader(w, r.Body, g.cfg.MaxBody)
			rt.proxy.ServeHTTP(w, r)
			return
		}
	}
	httpx.WriteError(w, r, httpx.NotFound("No route"))
}

func (g *Gateway) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	var mu sync.Mutex
	status, ok := map[string]string{}, true
	var wg sync.WaitGroup
	for p, u := range g.upstream {
		wg.Add(1)
		go func(p string, u *url.URL) {
			defer wg.Done()
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u.String()+"/healthz", nil)
			resp, err := http.DefaultClient.Do(req)
			mu.Lock()
			defer mu.Unlock()
			if err != nil || resp.StatusCode != 200 {
				status[p], ok = "down", false
			} else {
				status[p] = "up"
			}
			if resp != nil {
				resp.Body.Close()
			}
		}(p, u)
	}
	wg.Wait()
	code := 200
	if !ok {
		code = 503
	}
	httpx.JSON(w, code, status)
}

var gzPool = sync.Pool{New: func() any { return gzip.NewWriter(nil) }}

type gzWriter struct {
	http.ResponseWriter
	gz   *gzip.Writer
	init bool
}

func (g *gzWriter) start() {
	if g.init {
		return
	}
	g.init = true
	h := g.Header()
	ct := h.Get("Content-Type")
	if h.Get("Content-Encoding") == "" && (strings.HasPrefix(ct, "application/json") || strings.HasPrefix(ct, "text/")) {
		h.Set("Content-Encoding", "gzip")
		h.Del("Content-Length")
		h.Add("Vary", "Accept-Encoding")
		g.gz = gzPool.Get().(*gzip.Writer)
		g.gz.Reset(g.ResponseWriter)
	}
}
func (g *gzWriter) WriteHeader(c int) {
	if c == http.StatusNoContent || c == http.StatusNotModified || c < 200 {
		g.init = true
	} else {
		g.start()
	}
	g.ResponseWriter.WriteHeader(c)
}
func (g *gzWriter) Write(b []byte) (int, error) {
	g.start()
	if g.gz != nil {
		return g.gz.Write(b)
	}
	return g.ResponseWriter.Write(b)
}
func (g *gzWriter) Flush() {
	if g.gz != nil {
		_ = g.gz.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
func (g *gzWriter) close() {
	if g.gz != nil {
		_ = g.gz.Close()
		gzPool.Put(g.gz)
	}
}

func gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") || r.Method == http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzWriter{ResponseWriter: w}
		defer gw.close()
		next.ServeHTTP(gw, r)
	})
}
