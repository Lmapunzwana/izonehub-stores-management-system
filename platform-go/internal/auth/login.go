package auth

import (
	"crypto/hmac"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/izonehub/platform/internal/platform/db"
	"github.com/izonehub/platform/internal/platform/httpx"
	"github.com/izonehub/platform/internal/platform/ids"
	"github.com/izonehub/platform/internal/platform/outbox"
	"github.com/jackc/pgx/v5"
)

var errBadCode = httpx.Unauthorized("Invalid or expired code")

// otpRequest always answers 202 so it cannot be used to discover which emails have accounts.
func (s *Server) otpRequest(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Email string }
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	email := normEmail(req.Email)
	ip := s.clientIP(r)
	if !strings.Contains(email, "@") || len(email) > 320 {
		return httpx.BadRequest("A valid email is required")
	}
	if !s.reqLimit.Allow(ip) {
		return httpx.Errf(http.StatusTooManyRequests, "Too many requests, try again shortly")
	}
	ctx := r.Context()
	err := db.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		var uid string
		var recent int
		err := tx.QueryRow(ctx, `SELECT id::text FROM app_users WHERE lower(email)=$1 AND active`, email).Scan(&uid)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM auth_challenge WHERE email=$1 AND created_at > now() - interval '1 hour'`, email).Scan(&recent); err != nil {
			return err
		}
		if recent >= 6 {
			return nil // silently throttled
		}
		id, code, link := ids.NewUUID(), ids.Digits(6), ids.Token(32)
		if _, err := tx.Exec(ctx, `INSERT INTO auth_challenge (id,user_id,email,code_hash,link_hash,expires_at,ip)
			VALUES ($1::uuid,$2::uuid,$3,$4,$5,$6,$7)`, id, uid, email, s.mac(id, code), sha(link), time.Now().Add(s.cfg.ChallengeTTL), ip); err != nil {
			return err
		}
		text := fmt.Sprintf("Your sign-in code is %s\n\nIt expires in %d minutes. You can also sign in by opening this link:\n%s/api/auth/magic?token=%s\n\nIf you did not ask for this, ignore this email.",
			code, int(s.cfg.ChallengeTTL.Minutes()), strings.TrimRight(s.cfg.PublicURL, "/"), link)
		return outbox.Enqueue(ctx, tx, email, "Your Stores sign-in code", text, 1, "")
	})
	if err != nil {
		return err
	}
	s.event(ctx, "otp_requested", "", email, ip, "")
	httpx.JSON(w, http.StatusAccepted, map[string]string{"status": "sent"})
	return nil
}

// consume finds the challenge, enforces expiry/attempts and (if the secret matches) consumes it and starts a session.
func (s *Server) consume(r *http.Request, where string, arg any, check func(id, codeHash string) bool, device string) (*tokens, error) {
	ctx := r.Context()
	ip := s.clientIP(r)
	var out *tokens
	var bad bool
	err := db.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		var id, uid, email, codeHash string
		var attempts int
		err := tx.QueryRow(ctx, `SELECT c.id::text, c.user_id::text, c.email, c.attempts, c.code_hash FROM auth_challenge c
			JOIN app_users u ON u.id=c.user_id AND u.active
			WHERE `+where+` AND c.consumed_at IS NULL AND c.expires_at > now()
			ORDER BY c.created_at DESC LIMIT 1 FOR UPDATE OF c`, arg).Scan(&id, &uid, &email, &attempts, &codeHash)
		if errors.Is(err, pgx.ErrNoRows) {
			bad = true
			return nil
		}
		if err != nil {
			return err
		}
		if attempts >= 5 {
			_, err = tx.Exec(ctx, `UPDATE auth_challenge SET consumed_at=now() WHERE id=$1::uuid`, id)
			bad = true
			return err
		}
		if !check(id, codeHash) {
			_, err = tx.Exec(ctx, `UPDATE auth_challenge SET attempts=attempts+1 WHERE id=$1::uuid`, id)
			bad = true
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE auth_challenge SET consumed_at=now() WHERE id=$1::uuid`, id); err != nil {
			return err
		}
		t, _, err := s.issue(ctx, tx, uid, "", time.Time{}, device, ip)
		out = t
		return err
	})
	if err != nil {
		return nil, err
	}
	if bad {
		s.event(ctx, "login_failed", "", "", ip, "")
		return nil, errBadCode
	}
	s.event(ctx, "login", out.user.ID, out.user.Email, ip, "")
	return out, nil
}

func (s *Server) otpVerify(w http.ResponseWriter, r *http.Request) error {
	var req struct{ Email, Code, Device string }
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if !s.verLimit.Allow(s.clientIP(r)) {
		return httpx.Errf(http.StatusTooManyRequests, "Too many attempts, try again shortly")
	}
	email, code := normEmail(req.Email), strings.TrimSpace(req.Code)
	t, err := s.consume(r, `c.email=$1`, email, func(id, stored string) bool {
		return hmac.Equal([]byte(s.mac(id, code)), []byte(stored))
	}, firstNonEmpty(req.Device, r.UserAgent()))
	if err != nil {
		return err
	}
	s.setCookies(w, t)
	httpx.JSON(w, http.StatusOK, map[string]any{"user": t.user, "csrfToken": t.xsrf})
	return nil
}

func firstNonEmpty(a ...string) string {
	for _, v := range a {
		if v != "" {
			return v
		}
	}
	return ""
}

// magicPage never consumes the link: mail scanners fetch URLs, so a human must press the button (POST).
func (s *Server) magicPage(w http.ResponseWriter, r *http.Request) error {
	tok := r.URL.Query().Get("token")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'")
	fmt.Fprintf(w, `<!doctype html><meta charset=utf-8><meta name=viewport content="width=device-width,initial-scale=1"><title>Sign in</title>
<style>body{font-family:system-ui,sans-serif;display:grid;place-items:center;min-height:100vh;margin:0;background:#f5f6f8}
form{background:#fff;padding:2rem;border-radius:12px;box-shadow:0 2px 12px #0001;text-align:center}
button{font-size:1rem;padding:.7rem 1.6rem;border:0;border-radius:8px;background:#0b5fff;color:#fff;cursor:pointer}</style>
<form method=post action="/api/auth/magic/confirm"><h2>Sign in to Stores</h2><p>Press the button to finish signing in.</p>
<input type=hidden name=token value="%s"><button type=submit>Sign in</button></form>`, html.EscapeString(tok))
	return nil
}

func (s *Server) magicConfirm(w http.ResponseWriter, r *http.Request) error {
	if !s.verLimit.Allow(s.clientIP(r)) {
		return httpx.Errf(http.StatusTooManyRequests, "Too many attempts, try again shortly")
	}
	if err := r.ParseForm(); err != nil {
		return httpx.BadRequest("Invalid form")
	}
	tok := r.PostForm.Get("token")
	if tok == "" || len(tok) > 100 {
		return errBadCode
	}
	t, err := s.consume(r, `c.link_hash=$1`, sha(tok), func(string, string) bool { return true }, r.UserAgent())
	if err != nil {
		return err
	}
	s.setCookies(w, t)
	http.Redirect(w, r, s.cfg.FrontendURL, http.StatusSeeOther)
	return nil
}

func (s *Server) refresh(w http.ResponseWriter, r *http.Request) error {
	ck, err := r.Cookie("refresh_token")
	if err != nil || ck.Value == "" {
		return httpx.Unauthorized("No refresh token")
	}
	ctx, ip := r.Context(), s.clientIP(r)
	var out *tokens
	var failure error
	err = db.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		var id, family, uid string
		var revoked, rotatedAt *time.Time
		var expires, started time.Time
		err := tx.QueryRow(ctx, `SELECT id::text, family_id::text, user_id::text, revoked_at, expires_at, family_started_at
			FROM auth_session WHERE refresh_hash=$1 FOR UPDATE`, sha(ck.Value)).Scan(&id, &family, &uid, &revoked, &expires, &started)
		if errors.Is(err, pgx.ErrNoRows) {
			failure = httpx.Unauthorized("Invalid refresh token")
			return nil
		}
		if err != nil {
			return err
		}
		rotatedAt = revoked
		if rotatedAt != nil {
			// A rotated/revoked token came back. Within 10s it is a benign tab race; later it means theft.
			if time.Since(*rotatedAt) > 10*time.Second {
				if _, err := tx.Exec(ctx, `UPDATE auth_session SET revoked_at=now() WHERE family_id=$1::uuid AND revoked_at IS NULL`, family); err != nil {
					return err
				}
				s.event(ctx, "refresh_reuse_detected", uid, "", ip, family)
			}
			failure = httpx.Unauthorized("Refresh token no longer valid")
			return nil
		}
		if time.Now().After(expires) || time.Now().After(started.Add(s.cfg.FamilyMax)) {
			failure = httpx.Unauthorized("Session expired")
			return nil
		}
		t, newID, err := s.issue(ctx, tx, uid, family, started, r.UserAgent(), ip)
		if errors.Is(err, pgx.ErrNoRows) { // user deactivated
			_, err = tx.Exec(ctx, `UPDATE auth_session SET revoked_at=now() WHERE family_id=$1::uuid AND revoked_at IS NULL`, family)
			failure = httpx.Unauthorized("Account is not active")
			return err
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE auth_session SET revoked_at=now(), replaced_by=$2::uuid, last_used_at=now() WHERE id=$1::uuid`, id, newID); err != nil {
			return err
		}
		out = t
		return nil
	})
	if err != nil {
		return err
	}
	if failure != nil {
		s.clearCookies(w)
		return failure
	}
	s.setCookies(w, out)
	httpx.JSON(w, http.StatusOK, map[string]any{"user": out.user, "csrfToken": out.xsrf})
	return nil
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) error {
	if ck, err := r.Cookie("refresh_token"); err == nil && ck.Value != "" {
		_, _ = s.pool.Exec(r.Context(), `UPDATE auth_session SET revoked_at=now() WHERE family_id=(SELECT family_id FROM auth_session WHERE refresh_hash=$1) AND revoked_at IS NULL`, sha(ck.Value))
	}
	s.clearCookies(w)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) error {
	c := securityClaims(r)
	grants, roles, err := s.loadGrants(r.Context(), s.pool, c.Sub)
	if err != nil {
		return err
	}
	httpx.JSON(w, http.StatusOK, userView{ID: c.Sub, Name: c.Name, Email: c.Email, Grants: grants, Roles: roles})
	return nil
}

var _ = url.QueryEscape
