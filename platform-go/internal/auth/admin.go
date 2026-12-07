package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/izonehub/platform/internal/platform/audit"
	"github.com/izonehub/platform/internal/platform/db"
	"github.com/izonehub/platform/internal/platform/httpx"
	"github.com/izonehub/platform/internal/platform/ids"
	"github.com/izonehub/platform/internal/platform/outbox"
	"github.com/izonehub/platform/internal/platform/security"
	"github.com/jackc/pgx/v5"
)

func securityClaims(r *http.Request) *security.Claims { return security.FromContext(r.Context()) }

type grantIn struct {
	Module string `json:"module"`
	Role   string `json:"role"`
	SiteID string `json:"siteId"`
}

func (s *Server) guardGrants(c *security.Claims, gs []grantIn) error {
	for i := range gs {
		g := &gs[i]
		if g.Module == "" {
			g.Module = security.ModStores
		}
		if g.Module != security.ModStores && g.Module != security.ModOM {
			return httpx.BadRequest("Unknown module %q", g.Module)
		}
		if !security.KnownRole(g.Role) {
			return httpx.BadRequest("Unknown role %q", g.Role)
		}
		global := g.Role == security.RoleAdmin || g.Role == security.RoleCentral
		if global && g.SiteID != "" {
			return httpx.BadRequest("%s applies to all sites", g.Role)
		}
		if global && !c.HasRole(security.RoleAdmin) {
			return httpx.Forbidden("Only a system administrator can grant %s", g.Role)
		}
		if g.Role == security.RoleSite && g.SiteID == "" {
			// a null site means "all sites": a site manager must always be tied to a specific site
			return httpx.BadRequest("%s requires a siteId", g.Role)
		}
		if g.SiteID != "" && !c.Can(security.PermUsersAdmin, g.SiteID) {
			return httpx.Forbidden("You cannot manage access for that site")
		}
	}
	return nil
}

// lastAdminGuard stops the final active administrator from being removed.
func lastAdminGuard(ctx context.Context, tx pgx.Tx, userID string) error {
	var others int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM access_grant g JOIN app_users u ON u.id=g.user_id
		WHERE g.role='SYSTEM_ADMINISTRATOR' AND u.active AND u.id <> $1::uuid`, userID).Scan(&others); err != nil {
		return err
	}
	if others == 0 {
		return httpx.Conflict("This is the last active system administrator")
	}
	return nil
}

func replaceGrants(ctx context.Context, tx pgx.Tx, userID, actor string, gs []grantIn) error {
	if _, err := tx.Exec(ctx, `DELETE FROM access_grant WHERE user_id=$1::uuid`, userID); err != nil {
		return err
	}
	for _, g := range gs {
		var site any
		if g.SiteID != "" {
			site = g.SiteID
		}
		if _, err := tx.Exec(ctx, `INSERT INTO access_grant (user_id,module,role,site_id,created_by) VALUES ($1::uuid,$2,$3,$4::uuid,$5::uuid)
			ON CONFLICT DO NOTHING`, userID, g.Module, g.Role, site, actor); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `UPDATE app_users SET token_version = token_version + 1 WHERE id=$1::uuid`, userID)
	return err
}

type userRow struct {
	ID        string           `json:"id"`
	Name      string           `json:"fullName"`
	Email     string           `json:"email"`
	Active    bool             `json:"active"`
	LastLogin *time.Time       `json:"lastLogin"`
	CreatedAt time.Time        `json:"createdAt"`
	Roles     []string         `json:"roles"`
	Grants    []security.Grant `json:"grants"`
}

func (s *Server) users(ctx context.Context, where string, args ...any) ([]userRow, error) {
	rows, err := s.pool.Query(ctx, `SELECT id::text, full_name, email, active, last_login, created_at FROM app_users `+where, args...)
	if err != nil {
		return nil, err
	}
	var out []userRow
	for rows.Next() {
		var u userRow
		if err := rows.Scan(&u.ID, &u.Name, &u.Email, &u.Active, &u.LastLogin, &u.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	rows.Close()
	for i := range out {
		if out[i].Grants, out[i].Roles, err = s.loadGrants(ctx, s.pool, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) error {
	page, size := httpx.PageParams(r)
	q := "%" + strings.ToLower(r.URL.Query().Get("q")) + "%"
	var total int
	if err := s.pool.QueryRow(r.Context(), `SELECT count(*) FROM app_users WHERE lower(full_name||' '||email) LIKE $1`, q).Scan(&total); err != nil {
		return err
	}
	us, err := s.users(r.Context(), `WHERE lower(full_name||' '||email) LIKE $1 ORDER BY full_name LIMIT $2 OFFSET $3`, q, size, page*size)
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, httpx.NewPage(us, total, page, size))
	return nil
}

func (s *Server) getUser(w http.ResponseWriter, r *http.Request) error {
	us, err := s.users(r.Context(), `WHERE id=$1::uuid`, r.PathValue("id"))
	if err != nil || len(us) == 0 {
		return httpx.NotFound("User not found")
	}
	httpx.JSON(w, 200, us[0])
	return nil
}

func (s *Server) createUser(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		FullName string    `json:"fullName"`
		Email    string    `json:"email"`
		Grants   []grantIn `json:"grants"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	c := securityClaims(r)
	email := normEmail(req.Email)
	if !strings.Contains(email, "@") || strings.TrimSpace(req.FullName) == "" {
		return httpx.BadRequest("fullName and a valid email are required")
	}
	if err := s.guardGrants(c, req.Grants); err != nil {
		return err
	}
	id := ids.NewUUID()
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		// password_hash is NOT NULL in the legacy schema; '!' can never match a bcrypt hash.
		if _, err := tx.Exec(r.Context(), `INSERT INTO app_users (id,created_at,full_name,email,password_hash,active,force_password_change,
			failed_login_attempts,locked,welcome_email_sent,created_by_id) VALUES ($1::uuid,now(),$2,$3,'!',true,false,0,false,true,$4::uuid)`,
			id, strings.TrimSpace(req.FullName), email, c.Sub); err != nil {
			return err
		}
		if err := replaceGrants(r.Context(), tx, id, c.Sub, req.Grants); err != nil {
			return err
		}
		if err := audit.Record(r.Context(), tx, "USER", id, "CREATED", c.Email, "", "", "Invited "+email); err != nil {
			return err
		}
		return outbox.Enqueue(r.Context(), tx, email, "You have been invited to Stores",
			fmt.Sprintf("Hello %s,\n\nYou have been invited to the Stores platform. Open %s and enter this email address; we will send you a sign-in code.", req.FullName, s.cfg.FrontendURL), 5, "invite:"+id)
	})
	if db.IsUnique(err) {
		return httpx.Conflict("A user with this email already exists")
	}
	if err != nil {
		return err
	}
	return s.respondUser(w, r, id, http.StatusCreated)
}

func (s *Server) respondUser(w http.ResponseWriter, r *http.Request, id string, status int) error {
	us, err := s.users(r.Context(), `WHERE id=$1::uuid`, id)
	if err != nil || len(us) == 0 {
		return httpx.NotFound("User not found")
	}
	httpx.JSON(w, status, us[0])
	return nil
}

func (s *Server) setGrants(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Grants []grantIn `json:"grants"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	c, id := securityClaims(r), r.PathValue("id")
	if err := s.guardGrants(c, req.Grants); err != nil {
		return err
	}
	keepsAdmin := false
	for _, g := range req.Grants {
		keepsAdmin = keepsAdmin || g.Role == security.RoleAdmin
	}
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(r.Context(), `SELECT true FROM app_users WHERE id=$1::uuid`, id).Scan(&exists); err != nil {
			return httpx.NotFound("User not found")
		}
		if !keepsAdmin {
			var wasAdmin bool
			_ = tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM access_grant WHERE user_id=$1::uuid AND role='SYSTEM_ADMINISTRATOR')`, id).Scan(&wasAdmin)
			if wasAdmin {
				if !c.HasRole(security.RoleAdmin) {
					return httpx.Forbidden("Only a system administrator can change an administrator")
				}
				if err := lastAdminGuard(r.Context(), tx, id); err != nil {
					return err
				}
			}
		}
		if err := replaceGrants(r.Context(), tx, id, c.Sub, req.Grants); err != nil {
			return err
		}
		return audit.Record(r.Context(), tx, "USER", id, "GRANTS_CHANGED", c.Email, "", fmt.Sprint(req.Grants), "")
	})
	if err != nil {
		return err
	}
	s.userState.Forget(id)
	return s.respondUser(w, r, id, 200)
}

// assignStore is the Java-compatible shortcut: make the user a site manager of one store/site.
func (s *Server) assignStore(w http.ResponseWriter, r *http.Request) error {
	c, id, site := securityClaims(r), r.PathValue("id"), r.PathValue("storeId")
	if !c.Can(security.PermUsersAdmin, site) {
		return httpx.Forbidden("You cannot manage access for that site")
	}
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(r.Context(), `INSERT INTO access_grant (user_id,module,role,site_id,created_by)
			SELECT $1::uuid,'stores','SITE_STORE_MANAGER',$2::uuid,$3::uuid WHERE EXISTS (SELECT 1 FROM site WHERE id=$2::uuid) ON CONFLICT DO NOTHING`, id, site, c.Sub); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `UPDATE app_users SET assigned_store_id=$2::uuid, token_version=token_version+1 WHERE id=$1::uuid`, id, site); err != nil {
			return err
		}
		return audit.Record(r.Context(), tx, "USER", id, "STORE_ASSIGNED", c.Email, "", site, "")
	})
	if err != nil {
		return err
	}
	s.userState.Forget(id)
	return s.respondUser(w, r, id, 200)
}

func (s *Server) setActive(active bool) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		c, id := securityClaims(r), r.PathValue("id")
		err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
			if !active {
				var isAdmin bool
				_ = tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM access_grant WHERE user_id=$1::uuid AND role='SYSTEM_ADMINISTRATOR')`, id).Scan(&isAdmin)
				if isAdmin {
					if !c.HasRole(security.RoleAdmin) {
						return httpx.Forbidden("Only a system administrator can deactivate an administrator")
					}
					if err := lastAdminGuard(r.Context(), tx, id); err != nil {
						return err
					}
				}
			}
			tag, err := tx.Exec(r.Context(), `UPDATE app_users SET active=$2, token_version=token_version+1 WHERE id=$1::uuid`, id, active)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return httpx.NotFound("User not found")
			}
			if !active {
				if _, err := tx.Exec(r.Context(), `UPDATE auth_session SET revoked_at=now() WHERE user_id=$1::uuid AND revoked_at IS NULL`, id); err != nil {
					return err
				}
			}
			return audit.Record(r.Context(), tx, "USER", id, map[bool]string{true: "ACTIVATED", false: "DEACTIVATED"}[active], c.Email, "", "", "")
		})
		if err != nil {
			return err
		}
		s.userState.Forget(id)
		return s.respondUser(w, r, id, 200)
	}
}

func (s *Server) revokeSessions(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if _, err := s.pool.Exec(r.Context(), `UPDATE auth_session SET revoked_at=now() WHERE user_id=$1::uuid AND revoked_at IS NULL`, id); err != nil {
		return err
	}
	if _, err := s.pool.Exec(r.Context(), `UPDATE app_users SET token_version=token_version+1 WHERE id=$1::uuid`, id); err != nil {
		return err
	}
	s.userState.Forget(id)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// CreateAdmin is the break-glass bootstrap used by `auth create-admin`.
func CreateAdmin(ctx context.Context, pool interface {
	Begin(context.Context) (pgx.Tx, error)
}, email, name string) error {
	email = normEmail(email)
	if !strings.Contains(email, "@") {
		return errors.New("a valid -email is required")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var id string
	err = tx.QueryRow(ctx, `SELECT id::text FROM app_users WHERE lower(email)=$1`, email).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		id = ids.NewUUID()
		_, err = tx.Exec(ctx, `INSERT INTO app_users (id,created_at,full_name,email,password_hash,active,force_password_change,failed_login_attempts,locked,welcome_email_sent)
			VALUES ($1::uuid,now(),$2,$3,'!',true,false,0,false,true)`, id, name, email)
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE app_users SET active=true, token_version=token_version+1 WHERE id=$1::uuid`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO access_grant (user_id,module,role,site_id) VALUES ($1::uuid,'stores','SYSTEM_ADMINISTRATOR',NULL) ON CONFLICT DO NOTHING`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
