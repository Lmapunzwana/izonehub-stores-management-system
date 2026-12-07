package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/izonehub/platform/internal/platform/ids"
	"github.com/izonehub/platform/internal/platform/security"
	"github.com/jackc/pgx/v5"
)

func jsonEncode(w http.ResponseWriter, v any) error { return json.NewEncoder(w).Encode(v) }

type userView struct {
	ID     string           `json:"id"`
	Name   string           `json:"fullName"`
	Email  string           `json:"email"`
	Grants []security.Grant `json:"grants"`
	Roles  []string         `json:"roles"`
}

type tokens struct {
	access, refresh, xsrf string
	user                  userView
}

func (s *Server) loadGrants(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, userID string) ([]security.Grant, []string, error) {
	rows, err := q.Query(ctx, `SELECT module, role, COALESCE(site_id::text,'*') FROM access_grant WHERE user_id=$1::uuid ORDER BY module, role`, userID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var gs []security.Grant
	seen := map[string]bool{}
	var roles []string
	for rows.Next() {
		var g security.Grant
		if err := rows.Scan(&g.Module, &g.Role, &g.Site); err != nil {
			return nil, nil, err
		}
		gs = append(gs, g)
		if !seen[g.Role] {
			seen[g.Role] = true
			roles = append(roles, g.Role)
		}
	}
	return gs, roles, rows.Err()
}

// issue creates a session row (new family unless familyID given) and the matching tokens.
func (s *Server) issue(ctx context.Context, tx pgx.Tx, userID, familyID string, familyStarted time.Time, device, ip string) (*tokens, string, error) {
	var name, email string
	var tv int
	if err := tx.QueryRow(ctx, `SELECT full_name, email, token_version FROM app_users WHERE id=$1::uuid AND active`, userID).Scan(&name, &email, &tv); err != nil {
		return nil, "", err
	}
	grants, roles, err := s.loadGrants(ctx, tx, userID)
	if err != nil {
		return nil, "", err
	}
	sid := ids.NewUUID()
	if familyID == "" {
		familyID, familyStarted = ids.NewUUID(), time.Now()
	}
	refresh := ids.Token(32)
	if len(device) > 200 {
		device = device[:200]
	}
	if _, err := tx.Exec(ctx, `INSERT INTO auth_session (id, family_id, user_id, refresh_hash, device, ip, family_started_at, expires_at)
		VALUES ($1::uuid,$2::uuid,$3::uuid,$4,$5,$6,$7,$8)`,
		sid, familyID, userID, sha(refresh), device, ip, familyStarted, time.Now().Add(s.cfg.RefreshTTL)); err != nil {
		return nil, "", err
	}
	now := time.Now()
	access, err := s.signer.Sign(&security.Claims{Sub: userID, SID: sid, Email: email, Name: name, Grants: grants, TV: tv,
		Iat: now.Unix(), Exp: now.Add(s.cfg.AccessTTL).Unix()})
	if err != nil {
		return nil, "", err
	}
	return &tokens{access: access, refresh: refresh, xsrf: ids.Token(24),
		user: userView{ID: userID, Name: name, Email: email, Grants: grants, Roles: roles}}, sid, nil
}

func (s *Server) setCookies(w http.ResponseWriter, t *tokens) {
	mk := func(name, val, path string, maxAge time.Duration, httpOnly bool) {
		http.SetCookie(w, &http.Cookie{Name: name, Value: val, Path: path, Domain: s.cfg.CookieDomain,
			MaxAge: int(maxAge.Seconds()), HttpOnly: httpOnly, Secure: s.cfg.CookieSecure, SameSite: http.SameSiteLaxMode})
	}
	mk("access_token", t.access, "/", s.cfg.AccessTTL, true)
	mk("refresh_token", t.refresh, "/api/auth", s.cfg.RefreshTTL, true)
	mk("XSRF-TOKEN", t.xsrf, "/", s.cfg.RefreshTTL, false)
}

func (s *Server) clearCookies(w http.ResponseWriter) {
	for _, c := range []struct{ n, p string }{{"access_token", "/"}, {"refresh_token", "/api/auth"}, {"XSRF-TOKEN", "/"}} {
		http.SetCookie(w, &http.Cookie{Name: c.n, Value: "", Path: c.p, Domain: s.cfg.CookieDomain, MaxAge: -1, Secure: s.cfg.CookieSecure, HttpOnly: c.n != "XSRF-TOKEN"})
	}
}
