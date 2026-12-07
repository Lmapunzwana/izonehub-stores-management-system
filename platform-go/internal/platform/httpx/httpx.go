// Package httpx holds HTTP helpers shared by all services: errors, JSON, paging and middleware.
package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"time"

	"github.com/izonehub/platform/internal/platform/ids"
	"github.com/jackc/pgx/v5/pgconn"
)

// Error is an error carrying an HTTP status. Handlers return it; Wrap renders it.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

func Errf(status int, format string, a ...any) *Error {
	return &Error{Status: status, Message: fmt.Sprintf(format, a...)}
}
func BadRequest(f string, a ...any) *Error    { return Errf(400, f, a...) }
func Unauthorized(f string, a ...any) *Error  { return Errf(401, f, a...) }
func Forbidden(f string, a ...any) *Error     { return Errf(403, f, a...) }
func NotFound(f string, a ...any) *Error      { return Errf(404, f, a...) }
func Conflict(f string, a ...any) *Error      { return Errf(409, f, a...) }
func Unprocessable(f string, a ...any) *Error { return Errf(422, f, a...) }

// HandlerFunc is an http handler that returns an error.
type HandlerFunc func(w http.ResponseWriter, r *http.Request) error

// Wrap converts a HandlerFunc into an http.HandlerFunc, rendering errors as JSON.
func Wrap(h HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := h(w, r); err != nil {
			WriteError(w, r, err)
		}
	}
}

func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	var he *Error
	var pe *pgconn.PgError
	if !errors.As(err, &he) && errors.As(err, &pe) && (pe.Code == "22P02" || pe.Code == "22007") {
		he = &Error{Status: 400, Message: "Invalid identifier or value"} // malformed uuid / date in the request
	}
	if he == nil && !errors.As(err, &he) {
		slog.Error("unhandled error", "err", err, "path", r.URL.Path, "request_id", RequestID(r.Context()))
		he = &Error{Status: 500, Message: "Internal server error"}
	}
	JSON(w, he.Status, map[string]any{
		"timestamp": time.Now().UTC().Format(time.RFC3339),
		"status":    he.Status,
		"error":     http.StatusText(he.Status),
		"message":   he.Message,
		"path":      r.URL.Path,
	})
}

func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

// Decode reads a JSON body (max 1 MiB).
func Decode(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		return BadRequest("Invalid JSON body: %v", err)
	}
	return nil
}

// Page mirrors Spring's Page JSON so the existing frontend keeps working.
type Page[T any] struct {
	Content          []T  `json:"content"`
	TotalElements    int  `json:"totalElements"`
	TotalPages       int  `json:"totalPages"`
	Number           int  `json:"number"`
	Size             int  `json:"size"`
	First            bool `json:"first"`
	Last             bool `json:"last"`
	NumberOfElements int  `json:"numberOfElements"`
	Empty            bool `json:"empty"`
}

func NewPage[T any](content []T, total, page, size int) Page[T] {
	if content == nil {
		content = []T{}
	}
	pages := 0
	if size > 0 {
		pages = (total + size - 1) / size
	}
	return Page[T]{content, total, pages, page, size, page == 0, page+1 >= pages, len(content), len(content) == 0}
}

// PageParams reads page/size with an enforced cap.
func PageParams(r *http.Request) (page, size int) {
	page, _ = strconv.Atoi(r.URL.Query().Get("page"))
	size, _ = strconv.Atoi(r.URL.Query().Get("size"))
	if page < 0 {
		page = 0
	}
	if size <= 0 {
		size = 20
	}
	if size > 200 {
		size = 200
	}
	return
}

type ctxKey int

const requestIDKey ctxKey = 1

func RequestID(ctx context.Context) string {
	s, _ := ctx.Value(requestIDKey).(string)
	return s
}

// WithRequestID assigns (or propagates) X-Request-ID.
func WithRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if id == "" || len(id) > 64 {
			id = ids.Token(9)
		}
		w.Header().Set("X-Request-ID", id)
		r.Header.Set("X-Request-ID", id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestIDKey, id)))
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (s *statusWriter) WriteHeader(c int) { s.status = c; s.ResponseWriter.WriteHeader(c) }
func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = 200
	}
	n, err := s.ResponseWriter.Write(b)
	s.bytes += n
	return n, err
}
func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }
func (s *statusWriter) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Recover turns panics into 500s and logs the stack.
func Recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				slog.Error("panic", "value", v, "stack", string(debug.Stack()), "request_id", RequestID(r.Context()))
				WriteError(w, r, &Error{Status: 500, Message: "Internal server error"})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// AccessLog writes one structured line per request.
func AccessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		if sw.status == 0 {
			sw.status = 200
		}
		slog.Info("request", "method", r.Method, "path", r.URL.Path, "status", sw.status,
			"bytes", sw.bytes, "ms", time.Since(start).Milliseconds(), "request_id", RequestID(r.Context()))
	})
}

func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		next.ServeHTTP(w, r)
	})
}

// Chain applies middleware so the first listed is outermost.
func Chain(h http.Handler, mw ...func(http.Handler) http.Handler) http.Handler {
	for i := len(mw) - 1; i >= 0; i-- {
		h = mw[i](h)
	}
	return h
}
