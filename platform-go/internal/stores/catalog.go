package stores

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/izonehub/platform/internal/platform/audit"
	"github.com/izonehub/platform/internal/platform/db"
	"github.com/izonehub/platform/internal/platform/httpx"
	"github.com/izonehub/platform/internal/platform/security"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"
)

type scopeSet struct {
	All   bool
	Sites []string
}

func scopeFor(c *security.Claims, perm string) scopeSet {
	all, sites := c.SitesFor(perm)
	if sites == nil {
		sites = []string{}
	}
	return scopeSet{all, sites}
}

// ---------- items ----------

func (s *Server) listItems(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	size, _ := strconv.Atoi(q.Get("size"))
	if size <= 0 {
		size = 1000 // the Java default; the frontend loads the whole catalogue
	}
	if size > 2000 {
		size = 2000
	}
	if page < 0 {
		page = 0
	}
	active := q.Get("active") != "false"
	sc := scopeFor(claims(r), security.PermItemsRead)
	limited := !sc.All && q.Get("allCatalog") != "true" // site users normally see items stocked at their stores
	where := `WHERE i.active = $1 AND ($2 = '' OR i.code ILIKE '%'||$2||'%' OR i.name ILIKE '%'||$2||'%') AND ($3 = '' OR i.category = $3)
		AND (NOT $4 OR EXISTS (SELECT 1 FROM store_inventory x JOIN store st ON st.id=x.store_id WHERE x.item_id=i.id AND st.site_id::text = ANY($5::text[])))`
	args := []any{active, q.Get("search"), strings.ToUpper(q.Get("category")), limited, sc.Sites}
	var total int
	if err := s.pool.QueryRow(r.Context(), `SELECT count(*) FROM item i `+where, args...).Scan(&total); err != nil {
		return err
	}
	var rows []byte
	if err := s.pool.QueryRow(r.Context(), `SELECT COALESCE(jsonb_agg(j ORDER BY n),'[]')::text FROM (
		SELECT `+itemJSON("i")+` AS j, i.name AS n FROM item i `+where+` ORDER BY i.name LIMIT $6 OFFSET $7) t`, append(args, size, page*size)...).Scan(&rows); err != nil {
		return err
	}
	writeRaw(w, 200, pageJSON(rows, total, page, size))
	return nil
}

func (s *Server) itemCategories(w http.ResponseWriter, r *http.Request) error {
	var b []byte
	if err := s.pool.QueryRow(r.Context(), `SELECT COALESCE(jsonb_agg(c ORDER BY c),'[]')::text FROM (SELECT DISTINCT category AS c FROM item) t`).Scan(&b); err != nil {
		return err
	}
	writeRaw(w, 200, b)
	return nil
}

func (s *Server) getItem(w http.ResponseWriter, r *http.Request) error {
	var b []byte
	err := s.pool.QueryRow(r.Context(), `SELECT `+itemJSON("i")+`::text FROM item i WHERE i.id = $1::uuid`, r.PathValue("id")).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return httpx.NotFound("Item not found")
	}
	if err != nil {
		return err
	}
	writeRaw(w, 200, b)
	return nil
}

type itemReq struct {
	Code             string          `json:"code"`
	Name             string          `json:"name"`
	Description      string          `json:"description"`
	UnitOfMeasure    string          `json:"unitOfMeasure"`
	Category         string          `json:"category"`
	ReorderThreshold decimal.Decimal `json:"reorderThreshold"`
	InitialQuantity  decimal.Decimal `json:"initialQuantity"`
	StoreID          string          `json:"storeId"`
}

func (q *itemReq) validate() error {
	q.Code, q.Name, q.UnitOfMeasure, q.Category = strings.TrimSpace(q.Code), strings.TrimSpace(q.Name), strings.TrimSpace(q.UnitOfMeasure), strings.ToUpper(strings.TrimSpace(q.Category))
	if q.Code == "" || q.Name == "" || q.UnitOfMeasure == "" || q.Category == "" {
		return httpx.BadRequest("code, name, unitOfMeasure and category are required")
	}
	if q.ReorderThreshold.IsNegative() {
		return httpx.BadRequest("reorderThreshold cannot be negative")
	}
	return nil
}

func (s *Server) createItem(w http.ResponseWriter, r *http.Request) error {
	var req itemReq
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if err := req.validate(); err != nil {
		return err
	}
	c, id := claims(r), ""
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM item WHERE lower(code)=lower($1))`, req.Code).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return httpx.Conflict("Item code already exists")
		}
		if err := tx.QueryRow(r.Context(), `INSERT INTO item (id,created_at,code,name,description,unit_of_measure,category,reorder_threshold,active)
			VALUES (gen_random_uuid(),now(),$1,$2,NULLIF($3,''),$4,$5,$6::numeric,true) RETURNING id::text`,
			req.Code, req.Name, req.Description, req.UnitOfMeasure, req.Category, req.ReorderThreshold.String()).Scan(&id); err != nil {
			return err
		}
		if req.InitialQuantity.IsPositive() && req.StoreID != "" {
			var site string
			if err := tx.QueryRow(r.Context(), `SELECT site_id::text FROM store WHERE id=$1::uuid`, req.StoreID).Scan(&site); err != nil {
				return httpx.BadRequest("Store not found")
			}
			if !c.Can(security.PermItemsWrite, site) {
				return httpx.Forbidden("You cannot stock that store")
			}
			if err := db.Attribute(r.Context(), tx, "ITEM_CREATE", id, c.Sub, "initial_quantity"); err != nil {
				return err
			}
			if err := (inv{tx}).Receive(r.Context(), req.StoreID, id, req.InitialQuantity); err != nil {
				return err
			}
		}
		return audit.Record(r.Context(), tx, "ITEM", id, "CREATED", c.Email, "", req.Code, "Item "+req.Code+" created")
	})
	if err != nil {
		return err
	}
	var b []byte
	if err := s.pool.QueryRow(r.Context(), `SELECT `+itemJSON("i")+`::text FROM item i WHERE id=$1::uuid`, id).Scan(&b); err != nil {
		return err
	}
	writeRaw(w, 201, b)
	return nil
}

func (s *Server) updateItem(w http.ResponseWriter, r *http.Request) error {
	var req itemReq
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if err := req.validate(); err != nil {
		return err
	}
	tag, err := s.pool.Exec(r.Context(), `UPDATE item SET name=$2, description=NULLIF($3,''), unit_of_measure=$4, category=$5, reorder_threshold=$6::numeric WHERE id=$1::uuid`,
		r.PathValue("id"), req.Name, req.Description, req.UnitOfMeasure, req.Category, req.ReorderThreshold.String())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.NotFound("Item not found")
	}
	return s.getItem(w, r)
}

func (s *Server) deactivateItem(w http.ResponseWriter, r *http.Request) error {
	tag, err := s.pool.Exec(r.Context(), `UPDATE item SET active=false WHERE id=$1::uuid`, r.PathValue("id"))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.NotFound("Item not found")
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---------- stores ----------

func (s *Server) listStores(w http.ResponseWriter, r *http.Request) error {
	var b []byte
	// Store names/types are reference data every signed-in user needs (choosing a source store for a request).
	if err := s.pool.QueryRow(r.Context(), `SELECT COALESCE(jsonb_agg(`+storeJSON("s")+` ORDER BY s.name),'[]')::text FROM store s`).Scan(&b); err != nil {
		return err
	}
	writeRaw(w, 200, b)
	return nil
}

func (s *Server) getStore(w http.ResponseWriter, r *http.Request) error {
	var b []byte
	err := s.pool.QueryRow(r.Context(), `SELECT `+storeJSON("s")+`::text FROM store s WHERE s.id=$1::uuid`, r.PathValue("id")).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return httpx.NotFound("Store not found")
	}
	if err != nil {
		return err
	}
	writeRaw(w, 200, b)
	return nil
}

type storeReq struct {
	Name          string   `json:"name"`
	Type          string   `json:"type"`
	Location      string   `json:"location"`
	ManagerID     string   `json:"managerId"`
	AssignedUsers []string `json:"assignedUsers"`
}

func (s *Server) saveStore(w http.ResponseWriter, r *http.Request, id string) error {
	var req storeReq
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	req.Name, req.Type, req.Location = strings.TrimSpace(req.Name), strings.ToUpper(strings.TrimSpace(req.Type)), strings.TrimSpace(req.Location)
	if req.Name == "" || req.Location == "" || req.ManagerID == "" || (req.Type != "CENTRAL" && req.Type != "SITE") {
		return httpx.BadRequest("name, location, managerId and type (CENTRAL or SITE) are required")
	}
	c := claims(r)
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		var mgrActive bool
		if err := tx.QueryRow(r.Context(), `SELECT active FROM app_users WHERE id=$1::uuid`, req.ManagerID).Scan(&mgrActive); err != nil || !mgrActive {
			return httpx.BadRequest("Manager not found")
		}
		var managed int
		if err := tx.QueryRow(r.Context(), `SELECT count(*) FROM store WHERE active AND manager_id=$1::uuid AND id <> COALESCE(NULLIF($2,'')::uuid, '00000000-0000-0000-0000-000000000000')`, req.ManagerID, id).Scan(&managed); err != nil {
			return err
		}
		if managed >= 5 {
			return httpx.BadRequest("Manager already has the maximum of 5 active stores.")
		}
		if req.Type == "CENTRAL" {
			var other bool
			if err := tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM store WHERE type='CENTRAL' AND id <> COALESCE(NULLIF($1,'')::uuid, '00000000-0000-0000-0000-000000000000'))`, id).Scan(&other); err != nil {
				return err
			}
			if other {
				return httpx.BadRequest("There can be only ONE central store.")
			}
		}
		if id == "" {
			var slots, active int
			if err := tx.QueryRow(r.Context(), `SELECT COALESCE((SELECT allowed_store_slots FROM company_subscription LIMIT 1),3), (SELECT count(*) FROM store WHERE active AND NOT closing)`).Scan(&slots, &active); err != nil {
				return err
			}
			if active >= slots {
				return httpx.BadRequest("Company subscription limit reached (%d active stores).", slots)
			}
			if err := tx.QueryRow(r.Context(), `INSERT INTO store (id,created_at,name,type,location,manager_id,active,closing)
				VALUES (gen_random_uuid(),now(),$1,$2,$3,$4::uuid,true,false) RETURNING id::text`, req.Name, req.Type, req.Location, req.ManagerID).Scan(&id); err != nil {
				return err
			}
		} else {
			tag, err := tx.Exec(r.Context(), `UPDATE store SET name=$2, type=$3, location=$4, manager_id=$5::uuid WHERE id=$1::uuid`, id, req.Name, req.Type, req.Location, req.ManagerID)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return httpx.NotFound("Store not found")
			}
		}
		// Ownership is expressed as grants now: the manager and any assigned users become site managers of this site.
		for _, uid := range append([]string{req.ManagerID}, req.AssignedUsers...) {
			if _, err := tx.Exec(r.Context(), `INSERT INTO access_grant (user_id,module,role,site_id,created_by)
				SELECT $1::uuid,'stores','SITE_STORE_MANAGER',site_id,$3::uuid FROM store WHERE id=$2::uuid
				AND NOT EXISTS (SELECT 1 FROM access_grant g WHERE g.user_id=$1::uuid AND g.module='stores' AND g.site_id IS NULL AND g.role IN ('SYSTEM_ADMINISTRATOR','CENTRAL_STORE_MANAGER'))
				ON CONFLICT DO NOTHING`, uid, id, c.Sub); err != nil {
				return err
			}
			if _, err := tx.Exec(r.Context(), `UPDATE app_users SET token_version=token_version+1 WHERE id=$1::uuid`, uid); err != nil {
				return err
			}
		}
		return audit.Record(r.Context(), tx, "STORE", id, "SAVED", c.Email, "", req.Name, "Store "+req.Name+" saved")
	})
	if db.IsUnique(err) {
		return httpx.Conflict("A store with this name already exists")
	}
	if err != nil {
		return err
	}
	var b []byte
	if err := s.pool.QueryRow(r.Context(), `SELECT `+storeJSON("s")+`::text FROM store s WHERE s.id=$1::uuid`, id).Scan(&b); err != nil {
		return err
	}
	status := 200
	if r.Method == http.MethodPost {
		status = 201
	}
	writeRaw(w, status, b)
	return nil
}

func (s *Server) createStore(w http.ResponseWriter, r *http.Request) error {
	return s.saveStore(w, r, "")
}
func (s *Server) updateStore(w http.ResponseWriter, r *http.Request) error {
	return s.saveStore(w, r, r.PathValue("id"))
}

func (s *Server) consume(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Lines []struct {
			ItemID   string          `json:"itemId"`
			Quantity decimal.Decimal `json:"quantity"`
			Notes    string          `json:"notes"`
		} `json:"lines"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if len(req.Lines) == 0 {
		return httpx.BadRequest("At least one line is required")
	}
	c, storeID := claims(r), r.PathValue("id")
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		st, err := getStoreInfo(r.Context(), tx, storeID)
		if err != nil {
			return err
		}
		if !c.Can(security.PermInventoryUse, st.Site) {
			return httpx.Forbidden("You can only consume materials from your assigned site store.")
		}
		if !st.Active || st.Closing {
			return httpx.BadRequest("Cannot consume items in a closed or closing store")
		}
		if err := db.Attribute(r.Context(), tx, "CONSUMPTION", storeID, c.Sub, "consume"); err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, l := range req.Lines { // sorted insertion not needed: one store, but reject duplicates for clarity
			if seen[l.ItemID] {
				return httpx.BadRequest("Duplicate item in lines")
			}
			seen[l.ItemID] = true
			if err := (inv{tx}).Consume(r.Context(), storeID, l.ItemID, l.Quantity); err != nil {
				return err
			}
			if err := audit.Record(r.Context(), tx, "STORE", storeID, "CONSUMED", c.Email, "", l.Quantity.String(), "Consumed item "+l.ItemID+" "+l.Notes); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type storeInfo struct {
	ID, Site, Type  string
	Active, Closing bool
}

func getStoreInfo(ctx context.Context, q db.Querier, id string) (storeInfo, error) {
	var st storeInfo
	err := q.QueryRow(ctx, `SELECT id::text, site_id::text, type, active, closing FROM store WHERE id=$1::uuid`, id).
		Scan(&st.ID, &st.Site, &st.Type, &st.Active, &st.Closing)
	if errors.Is(err, pgx.ErrNoRows) {
		return st, httpx.BadRequest("Store not found")
	}
	return st, err
}

func pageJSON(rows []byte, total, page, size int) []byte {
	var arr []json.RawMessage
	_ = json.Unmarshal(rows, &arr)
	b, _ := json.Marshal(httpx.NewPage(arr, total, page, size))
	return b
}
