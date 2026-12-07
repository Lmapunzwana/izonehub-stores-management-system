// Package idem implements Idempotency-Key handling for unsafe requests.
package idem

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"

	"github.com/izonehub/platform/internal/platform/httpx"
	"github.com/izonehub/platform/internal/platform/security"
	"github.com/jackc/pgx/v5/pgxpool"
)

type recorder struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (r *recorder) WriteHeader(c int) { r.status = c; r.ResponseWriter.WriteHeader(c) }
func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = 200
	}
	r.body.Write(b)
	return r.ResponseWriter.Write(b)
}

// Middleware replays the stored response when the same key + same request is seen again.
// A request carrying a key that was used for different content is rejected with 422.
func Middleware(pool *pgxpool.Pool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key := r.Header.Get("Idempotency-Key")
			c := security.FromContext(r.Context())
			if key == "" || c == nil || r.Method == http.MethodGet || r.Method == http.MethodHead || len(key) > 128 {
				next.ServeHTTP(w, r)
				return
			}
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
			if err != nil {
				httpx.WriteError(w, r, httpx.BadRequest("Request body too large"))
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			sum := sha256.Sum256(append([]byte(r.Method+" "+r.URL.RequestURI()+"\n"), body...))
			hash := hex.EncodeToString(sum[:])
			ctx := r.Context()

			tag, err := pool.Exec(ctx, `INSERT INTO idempotency_key (user_id, key, route, request_hash)
				VALUES ($1::uuid,$2,$3,$4) ON CONFLICT DO NOTHING`, c.Sub, key, r.Method+" "+r.URL.Path, hash)
			if err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			if tag.RowsAffected() == 0 {
				var h string
				var status *int
				var resp []byte
				if err := pool.QueryRow(ctx, `SELECT request_hash, response_status, response_body::text FROM idempotency_key
					WHERE user_id=$1::uuid AND key=$2`, c.Sub, key).Scan(&h, &status, &resp); err != nil {
					httpx.WriteError(w, r, err)
					return
				}
				if h != hash {
					httpx.WriteError(w, r, httpx.Unprocessable("Idempotency-Key was already used with a different request"))
					return
				}
				if status == nil {
					httpx.WriteError(w, r, httpx.Conflict("A request with this Idempotency-Key is still in progress"))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Idempotent-Replay", "true")
				w.WriteHeader(*status)
				_, _ = w.Write(resp)
				return
			}

			rec := &recorder{ResponseWriter: w}
			done := false
			defer func() {
				if done {
					return
				}
				_, _ = pool.Exec(ctx, `DELETE FROM idempotency_key WHERE user_id=$1::uuid AND key=$2`, c.Sub, key) // panic path
			}()
			next.ServeHTTP(rec, r)
			done = true
			if rec.status == 0 {
				rec.status = 200
			}
			if rec.status >= 500 {
				_, _ = pool.Exec(ctx, `DELETE FROM idempotency_key WHERE user_id=$1::uuid AND key=$2`, c.Sub, key)
				return
			}
			var stored any
			if json.Valid(rec.body.Bytes()) {
				stored = rec.body.String()
			}
			_, _ = pool.Exec(ctx, `UPDATE idempotency_key SET response_status=$3, response_body=$4::jsonb
				WHERE user_id=$1::uuid AND key=$2`, c.Sub, key, rec.status, stored)
		})
	}
}

// Cleanup removes expired keys.
func Cleanup(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `DELETE FROM idempotency_key WHERE expires_at < now()`)
	return err
}
