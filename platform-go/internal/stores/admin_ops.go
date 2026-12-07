package stores

import (
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/izonehub/platform/internal/platform/audit"
	"github.com/izonehub/platform/internal/platform/db"
	"github.com/izonehub/platform/internal/platform/httpx"
	"github.com/izonehub/platform/internal/platform/ids"
	"github.com/izonehub/platform/internal/platform/security"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"
)

// SetAllowReset enables the destructive system reset (off by default).
func (s *Server) SetAllowReset(v bool) { s.allowReset = v }

// refreshSiteAccess recomputes a user's site grant from the three ownership sources the Java app used
// (store manager, assigned store, project employee). Global roles already see every site.
func refreshSiteAccess(ctx context.Context, tx pgx.Tx, userID, siteID string) error {
	var global, direct, viaProject, siteRole bool
	if err := tx.QueryRow(ctx, `SELECT
		EXISTS(SELECT 1 FROM access_grant WHERE user_id=$1::uuid AND module='stores' AND site_id IS NULL AND role IN ('SYSTEM_ADMINISTRATOR','CENTRAL_STORE_MANAGER')),
		EXISTS(SELECT 1 FROM store WHERE site_id=$2::uuid AND manager_id=$1::uuid) OR EXISTS(SELECT 1 FROM app_users u JOIN store s ON s.id=u.assigned_store_id WHERE u.id=$1::uuid AND s.site_id=$2::uuid),
		EXISTS(SELECT 1 FROM project_employees pe JOIN project p ON p.id=pe.project_id JOIN store s ON s.id=p.site_store_id WHERE pe.app_user_id=$1::uuid AND s.site_id=$2::uuid),
		EXISTS(SELECT 1 FROM access_grant WHERE user_id=$1::uuid AND module='stores' AND role='SITE_STORE_MANAGER')`, userID, siteID).Scan(&global, &direct, &viaProject, &siteRole); err != nil {
		return err
	}
	if global {
		return nil
	}
	var err error
	if direct || (viaProject && siteRole) {
		_, err = tx.Exec(ctx, `INSERT INTO access_grant (user_id,module,role,site_id) VALUES ($1::uuid,'stores','SITE_STORE_MANAGER',$2::uuid) ON CONFLICT DO NOTHING`, userID, siteID)
	} else {
		_, err = tx.Exec(ctx, `DELETE FROM access_grant WHERE user_id=$1::uuid AND module='stores' AND role='SITE_STORE_MANAGER' AND site_id=$2::uuid`, userID, siteID)
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE app_users SET token_version = token_version + 1 WHERE id=$1::uuid`, userID)
	return err
}

// ---------------------------------------------------------------- store lifecycle

func (s *Server) storeBlockers(ctx context.Context, tx pgx.Tx, storeID string) ([]string, error) {
	var openReq, stock, pendingRet, openCount int
	var reserved, transit, frozen string
	if err := tx.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM material_request WHERE status IN ('PENDING_APPROVAL','PENDING_CENTRAL_APPROVAL','APPROVED','IN_TRANSIT') AND (source_store_id=$1::uuid OR requesting_store_id=$1::uuid)),
		(SELECT count(*) FROM stock_return WHERE store_id=$1::uuid AND status='PENDING_CONFIRMATION'),
		(SELECT count(*) FROM stock_count WHERE store_id=$1::uuid AND status='OPEN'),
		COALESCE((SELECT sum(quantity_reserved) FROM store_inventory WHERE store_id=$1::uuid),0)::text,
		COALESCE((SELECT sum(quantity_in_transit) FROM store_inventory WHERE store_id=$1::uuid),0)::text,
		COALESCE((SELECT sum(quantity_frozen) FROM store_inventory WHERE store_id=$1::uuid),0)::text`, storeID).Scan(&openReq, &pendingRet, &openCount, &reserved, &transit, &frozen); err != nil {
		return nil, err
	}
	_ = stock
	var out []string
	add := func(n bool, msg string) {
		if n {
			out = append(out, msg)
		}
	}
	rs, _ := decimal.NewFromString(reserved)
	tr, _ := decimal.NewFromString(transit)
	fz, _ := decimal.NewFromString(frozen)
	add(openReq > 0, fmt.Sprintf("%d open material request(s)", openReq))
	add(rs.IsPositive(), "stock reserved for requests")
	add(tr.IsPositive(), "stock in transit or issued out")
	add(fz.IsPositive(), "frozen stock awaiting a discrepancy resolution")
	add(pendingRet > 0, fmt.Sprintf("%d pending return(s)", pendingRet))
	add(openCount > 0, "an open stock count")
	return out, nil
}

// beginStoreClosure closes a store at once when it holds no stock; otherwise it starts a return of all stock to
// Central and the closure completes when that return is confirmed.
func (s *Server) beginStoreClosure(ctx context.Context, tx pgx.Tx, c *security.Claims, storeID string) error {
	st, err := getStoreInfo(ctx, tx, storeID)
	if err != nil {
		return err
	}
	if st.Type == "CENTRAL" {
		return httpx.BadRequest("The central store cannot be closed")
	}
	if !st.Active {
		return httpx.Conflict("This store is already closed")
	}
	if st.Closing {
		return httpx.Conflict("This store is already closing")
	}
	blockers, err := s.storeBlockers(ctx, tx, storeID)
	if err != nil {
		return err
	}
	if len(blockers) > 0 {
		return httpx.Conflict("The store cannot be closed yet: %s", strings.Join(blockers, ", "))
	}
	rows, err := tx.Query(ctx, `SELECT item_id::text, quantity_on_hand::text FROM store_inventory WHERE store_id=$1::uuid AND quantity_on_hand > 0 ORDER BY item_id`, storeID)
	if err != nil {
		return err
	}
	var lines []qline
	for rows.Next() {
		var l qline
		var q string
		if err := rows.Scan(&l.ItemID, &q); err != nil {
			return err
		}
		l.Quantity, _ = decimal.NewFromString(q)
		l.Condition = "SERVICEABLE"
		lines = append(lines, l)
	}
	rows.Close()
	if len(lines) == 0 {
		_, err = tx.Exec(ctx, `UPDATE store SET active=false, closing=false WHERE id=$1::uuid`, storeID)
		return err
	}
	if _, err := s.centralStore(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE store SET closing=true WHERE id=$1::uuid`, storeID); err != nil {
		return err
	}
	_, err = s.newReturn(ctx, tx, c, "", storeID, lines, true)
	return err
}

func (s *Server) respondStore(w http.ResponseWriter, r *http.Request, id string, status int) error {
	var b []byte
	if err := s.pool.QueryRow(r.Context(), `SELECT `+storeJSON("s")+`::text FROM store s WHERE s.id=$1::uuid`, id).Scan(&b); err != nil {
		return httpx.NotFound("Store not found")
	}
	writeRaw(w, status, b)
	return nil
}

func (s *Server) closeStore(w http.ResponseWriter, r *http.Request) error {
	c, id := claims(r), r.PathValue("id")
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(r.Context(), `SELECT 1 FROM store WHERE id=$1::uuid FOR UPDATE`, id); err != nil {
			return err
		}
		if err := s.beginStoreClosure(r.Context(), tx, c, id); err != nil {
			return err
		}
		return audit.Record(r.Context(), tx, "STORE", id, "CLOSE_REQUESTED", c.Email, "", "", "Store closure started by "+c.Email)
	})
	if err != nil {
		return err
	}
	return s.respondStore(w, r, id, http.StatusOK)
}

func (s *Server) reopenStoreTx(ctx context.Context, tx pgx.Tx, storeID string) error {
	st, err := getStoreInfo(ctx, tx, storeID)
	if err != nil {
		return err
	}
	if st.Active && !st.Closing {
		return nil
	}
	if st.Closing {
		return httpx.Conflict("This store is still closing; its return must be confirmed first")
	}
	var slots, active int
	if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT allowed_store_slots FROM company_subscription LIMIT 1),3), (SELECT count(*) FROM store WHERE active AND NOT closing)`).Scan(&slots, &active); err != nil {
		return err
	}
	if active >= slots {
		return httpx.BadRequest("Company subscription limit reached (%d active stores).", slots)
	}
	_, err = tx.Exec(ctx, `UPDATE store SET active=true, closing=false WHERE id=$1::uuid`, storeID)
	return err
}

func (s *Server) reopenStore(w http.ResponseWriter, r *http.Request) error {
	c, id := claims(r), r.PathValue("id")
	if err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		if err := s.reopenStoreTx(r.Context(), tx, id); err != nil {
			return err
		}
		return audit.Record(r.Context(), tx, "STORE", id, "REOPENED", c.Email, "", "", "Store reopened by "+c.Email)
	}); err != nil {
		return err
	}
	return s.respondStore(w, r, id, http.StatusOK)
}

func (s *Server) changeManager(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		ManagerID string `json:"managerId"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	c, id := claims(r), r.PathValue("id")
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		var site string
		var old *string
		if err := tx.QueryRow(r.Context(), `SELECT site_id::text, manager_id::text FROM store WHERE id=$1::uuid FOR UPDATE`, id).Scan(&site, &old); err != nil {
			return httpx.NotFound("Store not found")
		}
		var active bool
		if err := tx.QueryRow(r.Context(), `SELECT active FROM app_users WHERE id=$1::uuid`, req.ManagerID).Scan(&active); err != nil || !active {
			return httpx.BadRequest("Manager not found")
		}
		var managed int
		if err := tx.QueryRow(r.Context(), `SELECT count(*) FROM store WHERE active AND manager_id=$1::uuid AND id <> $2::uuid`, req.ManagerID, id).Scan(&managed); err != nil {
			return err
		}
		if managed >= 5 {
			return httpx.BadRequest("Manager already has the maximum of 5 active stores.")
		}
		if _, err := tx.Exec(r.Context(), `UPDATE store SET manager_id=$2::uuid WHERE id=$1::uuid`, id, req.ManagerID); err != nil {
			return err
		}
		for _, u := range []*string{old, &req.ManagerID} {
			if u != nil {
				if err := refreshSiteAccess(r.Context(), tx, *u, site); err != nil {
					return err
				}
			}
		}
		return audit.Record(r.Context(), tx, "STORE", id, "MANAGER_CHANGED", c.Email, "", req.ManagerID, "Store manager changed")
	})
	if err != nil {
		return err
	}
	return s.respondStore(w, r, id, http.StatusOK)
}

func (s *Server) deleteStore(w http.ResponseWriter, r *http.Request) error {
	c, id := claims(r), r.PathValue("id")
	if !c.HasRole(security.RoleAdmin) {
		return httpx.Forbidden("Only a system administrator can delete a store")
	}
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		var site string
		var active bool
		if err := tx.QueryRow(r.Context(), `SELECT site_id::text, active FROM store WHERE id=$1::uuid FOR UPDATE`, id).Scan(&site, &active); err != nil {
			return httpx.NotFound("Store not found")
		}
		if active {
			return httpx.Conflict("Close the store before deleting it")
		}
		if _, err := tx.Exec(r.Context(), `UPDATE app_users SET assigned_store_id=NULL WHERE assigned_store_id=$1::uuid`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `DELETE FROM store_inventory WHERE store_id=$1::uuid AND quantity_on_hand=0 AND quantity_reserved=0 AND quantity_in_transit=0 AND quantity_frozen=0 AND quantity_damaged=0`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `DELETE FROM store WHERE id=$1::uuid`, id); err != nil {
			return err
		}
		_, _ = tx.Exec(r.Context(), `DELETE FROM access_grant WHERE site_id=$1::uuid`, site)
		if _, err := tx.Exec(r.Context(), `DELETE FROM site WHERE id=$1::uuid AND NOT EXISTS (SELECT 1 FROM store WHERE site_id=$1::uuid)`, site); err != nil {
			return err
		}
		return audit.Record(r.Context(), tx, "STORE", id, "DELETED", c.Email, "", "", "Store deleted")
	})
	if db.IsFK(err) {
		return httpx.Conflict("This store has stock or history and cannot be deleted")
	}
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---------------------------------------------------------------- projects

func (s *Server) respondProject(w http.ResponseWriter, r *http.Request, id string, status int) error {
	var b []byte
	if err := s.pool.QueryRow(r.Context(), projectSelect()+`WHERE p.id=$1::uuid`, id).Scan(&b); err != nil {
		return httpx.NotFound("Project not found")
	}
	writeRaw(w, status, b)
	return nil
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Code          string          `json:"code"`
		Name          string          `json:"name"`
		SiteStoreID   string          `json:"siteStoreId"`
		BudgetCeiling decimal.Decimal `json:"budgetCeiling"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	req.Code, req.Name = strings.TrimSpace(req.Code), strings.TrimSpace(req.Name)
	if req.Code == "" || req.Name == "" || req.BudgetCeiling.IsNegative() {
		return httpx.BadRequest("code and name are required and the budget cannot be negative")
	}
	c, id := claims(r), ids.NewUUID()
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		st, err := getStoreInfo(r.Context(), tx, req.SiteStoreID)
		if err != nil {
			return httpx.BadRequest("Site store not found")
		}
		if st.Type != "SITE" {
			return httpx.BadRequest("A project's store must be a site store")
		}
		if !st.Active || st.Closing {
			return httpx.Conflict("Cannot create a project on a closed or closing store")
		}
		var dup bool
		if err := tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM project WHERE lower(code)=lower($1))`, req.Code).Scan(&dup); err != nil {
			return err
		}
		if dup {
			return httpx.Conflict("A project with this code already exists")
		}
		var budget any
		if !req.BudgetCeiling.IsZero() {
			budget = req.BudgetCeiling.String()
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO project (id,created_at,code,name,site_store_id,budget_ceiling,active) VALUES ($1::uuid,now(),$2,$3,$4::uuid,$5::numeric,true)`,
			id, req.Code, req.Name, req.SiteStoreID, budget); err != nil {
			return err
		}
		return audit.Record(r.Context(), tx, "PROJECT", id, "CREATED", c.Email, "", "ACTIVE", "Project "+req.Code+" created")
	})
	if err != nil {
		return err
	}
	return s.respondProject(w, r, id, http.StatusCreated)
}

func (s *Server) closeProject(w http.ResponseWriter, r *http.Request) error {
	c, id := claims(r), r.PathValue("id")
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		var storeID string
		var active bool
		if err := tx.QueryRow(r.Context(), `SELECT site_store_id::text, active FROM project WHERE id=$1::uuid FOR UPDATE`, id).Scan(&storeID, &active); err != nil {
			return httpx.NotFound("Project not found")
		}
		if !active {
			return httpx.Conflict("This project is already closed")
		}
		var open bool
		if err := tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM material_issue_voucher WHERE project_id=$1::uuid AND status IN ('ACTIVE','PARTIALLY_RETURNED'))`, id).Scan(&open); err != nil {
			return err
		}
		if open {
			return httpx.Conflict("The project still has open material issue vouchers: return or close them first")
		}
		if _, err := tx.Exec(r.Context(), `UPDATE project SET active=false WHERE id=$1::uuid`, id); err != nil {
			return err
		}
		var others bool
		if err := tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM project WHERE site_store_id=$1::uuid AND active AND id <> $2::uuid)`, storeID, id).Scan(&others); err != nil {
			return err
		}
		if !others { // last active project at the site: its store closes too, with the stock returned first
			if err := s.beginStoreClosure(r.Context(), tx, c, storeID); err != nil {
				var he *httpx.Error
				if errors.As(err, &he) && he.Status == 409 && strings.Contains(he.Message, "already") {
					// store was already closed or closing: nothing more to do
				} else {
					return err
				}
			}
		}
		return audit.Record(r.Context(), tx, "PROJECT", id, "CLOSED", c.Email, "ACTIVE", "CLOSED", "Project closed")
	})
	if err != nil {
		return err
	}
	return s.respondProject(w, r, id, http.StatusOK)
}

func (s *Server) reopenProject(w http.ResponseWriter, r *http.Request) error {
	c, id := claims(r), r.PathValue("id")
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		var storeID string
		var active bool
		if err := tx.QueryRow(r.Context(), `SELECT site_store_id::text, active FROM project WHERE id=$1::uuid FOR UPDATE`, id).Scan(&storeID, &active); err != nil {
			return httpx.NotFound("Project not found")
		}
		if active {
			return httpx.Conflict("This project is already active")
		}
		if err := s.reopenStoreTx(r.Context(), tx, storeID); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `UPDATE project SET active=true WHERE id=$1::uuid`, id); err != nil {
			return err
		}
		return audit.Record(r.Context(), tx, "PROJECT", id, "REOPENED", c.Email, "CLOSED", "ACTIVE", "Project reopened")
	})
	if err != nil {
		return err
	}
	return s.respondProject(w, r, id, http.StatusOK)
}

func (s *Server) deleteProject(w http.ResponseWriter, r *http.Request) error {
	c, id := claims(r), r.PathValue("id")
	if !c.HasRole(security.RoleAdmin) {
		return httpx.Forbidden("Only a system administrator can delete a project")
	}
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(r.Context(), `DELETE FROM project WHERE id=$1::uuid`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return httpx.NotFound("Project not found")
		}
		return audit.Record(r.Context(), tx, "PROJECT", id, "DELETED", c.Email, "", "", "Project deleted")
	})
	if db.IsFK(err) {
		return httpx.Conflict("This project has requests or vouchers and cannot be deleted; close it instead")
	}
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) projectEmployee(add bool) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		c, id, emp := claims(r), r.PathValue("id"), r.PathValue("employeeId")
		err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
			var site string
			if err := tx.QueryRow(r.Context(), `SELECT s.site_id::text FROM project p JOIN store s ON s.id=p.site_store_id WHERE p.id=$1::uuid`, id).Scan(&site); err != nil {
				return httpx.NotFound("Project not found")
			}
			if add {
				var active bool
				if err := tx.QueryRow(r.Context(), `SELECT active FROM app_users WHERE id=$1::uuid`, emp).Scan(&active); err != nil || !active {
					return httpx.BadRequest("Employee not found")
				}
				if _, err := tx.Exec(r.Context(), `INSERT INTO project_employees (project_id, app_user_id) VALUES ($1::uuid,$2::uuid) ON CONFLICT DO NOTHING`, id, emp); err != nil {
					return err
				}
			} else if _, err := tx.Exec(r.Context(), `DELETE FROM project_employees WHERE project_id=$1::uuid AND app_user_id=$2::uuid`, id, emp); err != nil {
				return err
			}
			if err := refreshSiteAccess(r.Context(), tx, emp, site); err != nil {
				return err
			}
			act := map[bool]string{true: "EMPLOYEE_ASSIGNED", false: "EMPLOYEE_REMOVED"}[add]
			return audit.Record(r.Context(), tx, "PROJECT", id, act, c.Email, "", emp, "")
		})
		if err != nil {
			return err
		}
		return s.respondProject(w, r, id, http.StatusOK)
	}
}

func (s *Server) projectsOfManager(w http.ResponseWriter, r *http.Request) error {
	c, uid := claims(r), r.PathValue("userId")
	if uid != c.Sub && !c.HasRole(security.RoleAdmin) && !c.HasRole(security.RoleCentral) {
		return httpx.Forbidden("You can only list your own projects")
	}
	var b []byte
	if err := s.pool.QueryRow(r.Context(), `SELECT COALESCE(jsonb_agg(j::jsonb ORDER BY j::jsonb->>'code'),'[]')::text FROM (`+projectSelect()+
		`WHERE st.manager_id=$1::uuid OR EXISTS (SELECT 1 FROM app_users u WHERE u.id=$1::uuid AND u.assigned_store_id=st.id)
		 OR EXISTS (SELECT 1 FROM project_employees pe WHERE pe.project_id=p.id AND pe.app_user_id=$1::uuid)) t(j)`, uid).Scan(&b); err != nil {
		return err
	}
	writeRaw(w, 200, b)
	return nil
}

// ---------------------------------------------------------------- suppliers

const supplierJSON = `jsonb_build_object('id',id,'name',name,'category',category,'email',email,'phone',phone,'address',address,'leadTime',lead_time,'accuracy',accuracy,'rating',rating,'status',status)`

type supplierReq struct {
	Name, Category, Email, Phone, Address, Status string
	LeadTime, Accuracy, Rating                    *decimal.Decimal
}

func (q *supplierReq) clean() error {
	q.Name, q.Category = strings.TrimSpace(q.Name), strings.TrimSpace(q.Category)
	if q.Name == "" || q.Category == "" {
		return httpx.BadRequest("name and category are required")
	}
	if q.Status == "" {
		q.Status = "ACTIVE"
	}
	q.Status = strings.ToUpper(q.Status)
	for _, d := range []*decimal.Decimal{q.LeadTime, q.Accuracy, q.Rating} {
		if d != nil && d.IsNegative() {
			return httpx.BadRequest("lead time, accuracy and rating cannot be negative")
		}
	}
	return nil
}

func ds(d *decimal.Decimal) any {
	if d == nil {
		return nil
	}
	return d.String()
}

func (s *Server) listSuppliers(w http.ResponseWriter, r *http.Request) error {
	var b []byte
	if err := s.pool.QueryRow(r.Context(), `SELECT COALESCE(jsonb_agg(`+supplierJSON+` ORDER BY name),'[]')::text FROM suppliers`).Scan(&b); err != nil {
		return err
	}
	writeRaw(w, 200, b)
	return nil
}

func (s *Server) saveSupplier(w http.ResponseWriter, r *http.Request) error {
	var req supplierReq
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if err := req.clean(); err != nil {
		return err
	}
	c, id := claims(r), r.PathValue("id")
	status := 200
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		if id == "" {
			id, status = ids.NewUUID(), 201
			if _, err := tx.Exec(r.Context(), `INSERT INTO suppliers (id,name,category,email,phone,address,lead_time,accuracy,rating,status) VALUES ($1::uuid,$2,$3,NULLIF($4,''),NULLIF($5,''),NULLIF($6,''),$7::numeric,$8::numeric,$9::numeric,$10)`,
				id, req.Name, req.Category, req.Email, req.Phone, req.Address, ds(req.LeadTime), ds(req.Accuracy), ds(req.Rating), req.Status); err != nil {
				return err
			}
		} else {
			tag, err := tx.Exec(r.Context(), `UPDATE suppliers SET name=$2,category=$3,email=NULLIF($4,''),phone=NULLIF($5,''),address=NULLIF($6,''),lead_time=$7::numeric,accuracy=$8::numeric,rating=$9::numeric,status=$10 WHERE id=$1::uuid`,
				id, req.Name, req.Category, req.Email, req.Phone, req.Address, ds(req.LeadTime), ds(req.Accuracy), ds(req.Rating), req.Status)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return httpx.NotFound("Supplier not found")
			}
		}
		return audit.Record(r.Context(), tx, "SUPPLIER", id, "SAVED", c.Email, "", req.Name, "")
	})
	if db.IsUnique(err) {
		return httpx.Conflict("A supplier with this name already exists")
	}
	if err != nil {
		return err
	}
	var b []byte
	if err := s.pool.QueryRow(r.Context(), `SELECT `+supplierJSON+`::text FROM suppliers WHERE id=$1::uuid`, id).Scan(&b); err != nil {
		return err
	}
	writeRaw(w, status, b)
	return nil
}

func (s *Server) deleteSupplier(w http.ResponseWriter, r *http.Request) error {
	if !claims(r).HasRole(security.RoleAdmin) {
		return httpx.Forbidden("Only a system administrator can delete a supplier")
	}
	tag, err := s.pool.Exec(r.Context(), `DELETE FROM suppliers WHERE id=$1::uuid`, r.PathValue("id"))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.NotFound("Supplier not found")
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---------------------------------------------------------------- subscription

func (s *Server) getSubscription(w http.ResponseWriter, r *http.Request) error {
	var slots, op int
	if err := s.pool.QueryRow(r.Context(), `SELECT COALESCE((SELECT allowed_store_slots FROM company_subscription LIMIT 1),3), (SELECT count(*) FROM store WHERE active AND NOT closing)`).Scan(&slots, &op); err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]int{"allowedStoreSlots": slots, "operationalCount": op})
	return nil
}

func (s *Server) putSubscription(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		AllowedStoreSlots int `json:"allowedStoreSlots"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.AllowedStoreSlots < 1 {
		return httpx.BadRequest("allowedStoreSlots must be at least 1")
	}
	c := claims(r)
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(r.Context(), `UPDATE company_subscription SET allowed_store_slots=$1`, req.AllowedStoreSlots)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			if _, err := tx.Exec(r.Context(), `INSERT INTO company_subscription (id,created_at,allowed_store_slots) VALUES (gen_random_uuid(),now(),$1)`, req.AllowedStoreSlots); err != nil {
				return err
			}
		}
		return audit.Record(r.Context(), tx, "SUBSCRIPTION", ids.NewUUID(), "UPDATED", c.Email, "", fmt.Sprint(req.AllowedStoreSlots), "")
	})
	if err != nil {
		return err
	}
	return s.getSubscription(w, r)
}

// ---------------------------------------------------------------- audit log

func (s *Server) listAuditLog(w http.ResponseWriter, r *http.Request) error {
	page, size := httpx.PageParams(r)
	if r.URL.Query().Get("size") == "" {
		size = 50
	}
	q := r.URL.Query()
	where := `($1::text = '' OR lower(entity_type) = lower($1::text)) AND ($2::text = '' OR lower(action) = lower($2::text)) AND ($3::text = '' OR lower(performed_by) = lower($3::text))`
	args := []any{q.Get("entityType"), q.Get("action"), q.Get("performedBy")}
	var total int
	if err := s.pool.QueryRow(r.Context(), `SELECT count(*) FROM audit_log WHERE `+where, args...).Scan(&total); err != nil {
		return err
	}
	var b []byte
	if err := s.pool.QueryRow(r.Context(), `SELECT COALESCE(jsonb_agg(j ORDER BY ts DESC),'[]')::text FROM (SELECT jsonb_build_object('id',id,'entityType',entity_type,'entityId',entity_id,'action',action,
		'oldState',old_state,'newState',new_state,'performedBy',performed_by,'performedAt',performed_at,'description',description) j, performed_at ts FROM audit_log WHERE `+where+
		` ORDER BY performed_at DESC, id LIMIT $4 OFFSET $5) t`, append(args, size, page*size)...).Scan(&b); err != nil {
		return err
	}
	writeRaw(w, 200, pageJSON(b, total, page, size))
	return nil
}

// ---------------------------------------------------------------- items: CSV import and purge

var itemCategories = map[string]bool{"CONSTRUCTION": true, "ELECTRICAL": true, "SOLAR": true, "CONSUMABLE": true, "TOOL": true, "SPARE_PART": true, "SAFETY": true}

func (s *Server) importItems(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	if err := r.ParseMultipartForm(4 << 20); err != nil {
		return httpx.BadRequest("Upload a CSV file in the 'file' field")
	}
	f, _, err := r.FormFile("file")
	if err != nil {
		return httpx.BadRequest("Upload a CSV file in the 'file' field")
	}
	defer f.Close()
	cr := csv.NewReader(f)
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true
	c := claims(r)
	var errs []string
	saved, row := 0, 1
	err = db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		existing := map[string]bool{}
		rows, err := tx.Query(r.Context(), `SELECT lower(code) FROM item`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var code string
			_ = rows.Scan(&code)
			existing[code] = true
		}
		rows.Close()
		if _, err := cr.Read(); err != nil { // header
			if errors.Is(err, io.EOF) {
				return httpx.BadRequest("File is empty")
			}
			return httpx.BadRequest("Unreadable CSV: %v", err)
		}
		for {
			rec, err := cr.Read()
			if errors.Is(err, io.EOF) {
				break
			}
			row++
			if err != nil {
				errs = append(errs, fmt.Sprintf("Row %d: unreadable", row))
				continue
			}
			if row > 5001 {
				errs = append(errs, "Stopped at 5000 rows")
				break
			}
			if len(rec) < 5 {
				errs = append(errs, fmt.Sprintf("Row %d: need 5 columns", row))
				continue
			}
			code, name, unit, cat, th := strings.TrimSpace(rec[0]), strings.TrimSpace(rec[1]), strings.TrimSpace(rec[2]), strings.ToUpper(strings.TrimSpace(rec[3])), strings.TrimSpace(rec[4])
			if code == "" || name == "" || unit == "" {
				errs = append(errs, fmt.Sprintf("Row %d: code, name and unit are required", row))
				continue
			}
			if !itemCategories[cat] {
				errs = append(errs, fmt.Sprintf("Row %d: unknown category '%s'", row, cat))
				continue
			}
			thr, err := decimal.NewFromString(th)
			if err != nil || thr.IsNegative() {
				errs = append(errs, fmt.Sprintf("Row %d: bad threshold", row))
				continue
			}
			if existing[strings.ToLower(code)] {
				errs = append(errs, fmt.Sprintf("Row %d: code '%s' already exists — skipped", row, code))
				continue
			}
			existing[strings.ToLower(code)] = true
			if _, err := tx.Exec(r.Context(), `INSERT INTO item (id,created_at,code,name,unit_of_measure,category,reorder_threshold,active) VALUES (gen_random_uuid(),now(),$1,$2,$3,$4,$5::numeric,true)`, code, name, unit, cat, thr.String()); err != nil {
				return err
			}
			saved++
		}
		return audit.Record(r.Context(), tx, "ITEM", ids.NewUUID(), "IMPORTED", c.Email, "", fmt.Sprint(saved), fmt.Sprintf("%d imported, %d skipped", saved, len(errs)))
	})
	if err != nil {
		return err
	}
	if errs == nil {
		errs = []string{}
	}
	httpx.JSON(w, 200, map[string]any{"imported": saved, "skipped": len(errs), "errors": errs})
	return nil
}

func (s *Server) purgeItem(w http.ResponseWriter, r *http.Request) error {
	c, id := claims(r), r.PathValue("id")
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(r.Context(), `DELETE FROM store_inventory WHERE item_id=$1::uuid AND quantity_on_hand=0 AND quantity_reserved=0 AND quantity_in_transit=0 AND quantity_frozen=0 AND quantity_damaged=0 AND quantity_consumed=0`, id); err != nil {
			return err
		}
		tag, err := tx.Exec(r.Context(), `DELETE FROM item WHERE id=$1::uuid`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return httpx.NotFound("Item not found")
		}
		return audit.Record(r.Context(), tx, "ITEM", id, "PURGED", c.Email, "", "", "Item permanently deleted")
	})
	if db.IsFK(err) {
		return httpx.Conflict("This item has stock or history and cannot be deleted; deactivate it instead")
	}
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---------------------------------------------------------------- cancelling a draft request

func (s *Server) deleteDraftRequest(w http.ResponseWriter, r *http.Request) error {
	c, id := claims(r), r.PathValue("id")
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		m, err := lockRequest(r.Context(), tx, id)
		if err != nil {
			return err
		}
		if m.Status != "DRAFT" { // Java let an administrator delete a request in any state, stranding its reservations
			return httpx.Conflict("Only a draft request can be cancelled (status is %s)", m.Status)
		}
		if m.RaisedBy != c.Sub && !actsFor(c, m.Req, security.PermRequestsCreate) {
			return httpx.Forbidden("You cannot cancel this request")
		}
		if _, err := tx.Exec(r.Context(), `DELETE FROM material_request_line WHERE material_request_id=$1::uuid`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `DELETE FROM material_request WHERE id=$1::uuid`, id); err != nil {
			return err
		}
		return audit.Record(r.Context(), tx, "MATERIAL_REQUEST", id, "DRAFT_CANCELLED", c.Email, "DRAFT", "", "Draft cancelled")
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---------------------------------------------------------------- system reset

func (s *Server) resetCode(w http.ResponseWriter, r *http.Request) error {
	if !s.allowReset {
		return httpx.Forbidden("The system reset is disabled on this deployment")
	}
	c := claims(r)
	code, salt, id := ids.Digits(6), ids.Token(8), ids.NewUUID()
	sum := sha256.Sum256([]byte(salt + ":" + code))
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(r.Context(), `INSERT INTO admin_stepup (id,user_id,purpose,salt,code_hash,expires_at) VALUES ($1::uuid,$2::uuid,'system_reset',$3,$4,now()+interval '10 minutes')`,
			id, c.Sub, salt, hex.EncodeToString(sum[:])); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO email_outbox (to_address,subject,body_text,priority) VALUES ($1,'Confirm system reset',$2,1)`, c.Email,
			"Your system-reset confirmation code is "+code+". It expires in 10 minutes. If you did not ask for this, tell your administrator."); err != nil {
			return err
		}
		return audit.Record(r.Context(), tx, "SYSTEM", "ALL", "RESET_CODE_REQUESTED", c.Email, "", "", "")
	})
	if err != nil {
		return err
	}
	httpx.JSON(w, http.StatusAccepted, map[string]string{"status": "code_sent"})
	return nil
}

func (s *Server) systemReset(w http.ResponseWriter, r *http.Request) error {
	if !s.allowReset {
		return httpx.Forbidden("The system reset is disabled on this deployment")
	}
	var req struct {
		Code               string `json:"code"`
		ConfirmationPhrase string `json:"confirmationPhrase"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.ConfirmationPhrase != "RESET" {
		return httpx.BadRequest("Type RESET to confirm.")
	}
	c := claims(r)
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(727275)`); err != nil { // serialises with the scheduled jobs and other resets
			return err
		}
		var id, salt, hash string
		var attempts int
		err := tx.QueryRow(r.Context(), `SELECT id::text, salt, code_hash, attempts FROM admin_stepup WHERE user_id=$1::uuid AND purpose='system_reset' AND consumed_at IS NULL AND expires_at > now()
			ORDER BY created_at DESC LIMIT 1 FOR UPDATE`, c.Sub).Scan(&id, &salt, &hash, &attempts)
		if errors.Is(err, pgx.ErrNoRows) || attempts >= 5 {
			return httpx.Unauthorized("Request a confirmation code first")
		}
		if err != nil {
			return err
		}
		sum := sha256.Sum256([]byte(salt + ":" + strings.TrimSpace(req.Code)))
		if hex.EncodeToString(sum[:]) != hash {
			if _, err := tx.Exec(r.Context(), `UPDATE admin_stepup SET attempts=attempts+1 WHERE id=$1::uuid`, id); err != nil {
				return err
			}
			return httpx.Unauthorized("Incorrect confirmation code")
		}
		if _, err := tx.Exec(r.Context(), `UPDATE admin_stepup SET consumed_at=now() WHERE id=$1::uuid`, id); err != nil {
			return err
		}
		for _, sql := range []string{
			`DELETE FROM notification`, `DELETE FROM discrepancy`, `DELETE FROM goods_received_note`, `DELETE FROM dispatch`, `DELETE FROM receipt`, `DELETE FROM stock_adjustment`,
			`DELETE FROM stock_return_line`, `DELETE FROM stock_return`, `DELETE FROM miv_line`, `DELETE FROM material_issue_voucher`, `DELETE FROM material_request_line`, `DELETE FROM material_request`,
			`DELETE FROM expected_receipt_line`, `DELETE FROM expected_receipt`, `DELETE FROM serial_numbers`, `DELETE FROM batches`, `DELETE FROM stock_count_line`, `DELETE FROM stock_count`,
			`DELETE FROM reservation`, `DELETE FROM store_inventory`, `DELETE FROM low_stock_threshold`, `DELETE FROM project_employees`, `DELETE FROM project`,
			`UPDATE app_users SET assigned_store_id=NULL, created_by_id=NULL`, `DELETE FROM access_grant WHERE site_id IS NOT NULL`, `DELETE FROM store`, `DELETE FROM site`,
			`DELETE FROM item`, `DELETE FROM suppliers`, `DELETE FROM idempotency_key`, `DELETE FROM domain_event`, `TRUNCATE stock_movement`,
		} {
			if _, err := tx.Exec(r.Context(), sql); err != nil {
				return fmt.Errorf("reset step %q: %w", sql, err)
			}
		}
		// every non-administrator account goes; the administrator performing the reset is always kept
		if _, err := tx.Exec(r.Context(), `DELETE FROM app_users u WHERE u.id <> $1::uuid AND NOT EXISTS (SELECT 1 FROM access_grant g WHERE g.user_id=u.id AND g.role='SYSTEM_ADMINISTRATOR')`, c.Sub); err != nil {
			return fmt.Errorf("reset step delete users: %w", err)
		}
		return audit.Record(r.Context(), tx, "SYSTEM", "ALL", "SYSTEM_RESET", c.Email, "", "",
			"Platform reset to a clean slate: stores, items, projects, requests and downstream records were deleted. Administrator accounts and the audit log were preserved.")
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

var _ = time.Now
