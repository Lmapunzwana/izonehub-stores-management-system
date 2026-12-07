package stores

import (
	"net/http"
	"strconv"

	"github.com/izonehub/platform/internal/platform/httpx"
	"github.com/izonehub/platform/internal/platform/security"
)

// ---------- projects ----------

func projectSelect() string {
	return `SELECT jsonb_build_object('id',p.id,'createdAt',p.created_at,'code',p.code,'name',p.name,'budgetCeiling',p.budget_ceiling,'active',p.active,
		'siteStore',` + storeJSON("st") + `,
		'assignedEmployees',(SELECT COALESCE(jsonb_agg(jsonb_build_object('id',u.id,'fullName',u.full_name,'email',u.email)),'[]'::jsonb)
			FROM project_employees pe JOIN app_users u ON u.id=pe.app_user_id WHERE pe.project_id=p.id))::text
		FROM project p JOIN store st ON st.id=p.site_store_id `
}

const projectScope = `WHERE ($1 OR st.site_id::text = ANY($2::text[]) OR EXISTS (SELECT 1 FROM project_employees pe WHERE pe.project_id=p.id AND pe.app_user_id=$3::uuid))`

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) error {
	c := claims(r)
	sc := scopeFor(c, security.PermProjectsRead)
	mine := r.URL.Path == "/api/projects/my-projects"
	if mine {
		sc = scopeSet{Sites: []string{}}
	}
	var b []byte
	if err := s.pool.QueryRow(r.Context(), `SELECT COALESCE(jsonb_agg(j::jsonb ORDER BY j::jsonb->>'code'),'[]')::text FROM (`+projectSelect()+projectScope+`) t(j)`,
		sc.All, sc.Sites, c.Sub).Scan(&b); err != nil {
		return err
	}
	writeRaw(w, 200, b)
	return nil
}

func (s *Server) getProject(w http.ResponseWriter, r *http.Request) error {
	c := claims(r)
	sc := scopeFor(c, security.PermProjectsRead)
	var b []byte
	err := s.pool.QueryRow(r.Context(), projectSelect()+projectScope+` AND p.id=$4::uuid`, sc.All, sc.Sites, c.Sub, r.PathValue("id")).Scan(&b)
	if err != nil {
		return httpx.NotFound("Project not found")
	}
	writeRaw(w, 200, b)
	return nil
}

// ---------- inventory queries ----------

// siteInventory is scoped by the caller's sites. A caller with no sites sees nothing
// (the Java version treated "no stores" as "all stores").
func (s *Server) siteInventory(w http.ResponseWriter, r *http.Request) error {
	c := claims(r)
	sc := scopeFor(c, security.PermInventoryRead)
	storeID := r.URL.Query().Get("storeId")
	if storeID != "" {
		st, err := getStoreInfo(r.Context(), s.pool, storeID)
		if err != nil {
			return err
		}
		if !c.Can(security.PermInventoryRead, st.Site) {
			return httpx.Forbidden("You can only view your own assigned store.")
		}
	}
	var b []byte
	err := s.pool.QueryRow(r.Context(), `SELECT COALESCE(jsonb_agg(jsonb_build_object('id',x.id,'storeId',st.id,'storeName',st.name,'itemId',i.id,'itemCode',i.code,
		'itemName',i.name,'category',i.category,'unitOfMeasure',i.unit_of_measure,'quantityOnHand',x.quantity_on_hand,'quantityReserved',x.quantity_reserved,
		'quantityInTransit',x.quantity_in_transit,'quantityFrozen',x.quantity_frozen,'quantityDamaged',x.quantity_damaged,'quantityConsumed',x.quantity_consumed,
		'available',x.quantity_on_hand - x.quantity_reserved,'lastUpdated',x.last_updated) ORDER BY st.name, i.name),'[]')::text
		FROM store_inventory x JOIN store st ON st.id=x.store_id JOIN item i ON i.id=x.item_id
		WHERE ($1 OR st.site_id::text = ANY($2::text[])) AND ($3 = '' OR st.id::text = $3)`, sc.All, sc.Sites, storeID).Scan(&b)
	if err != nil {
		return err
	}
	writeRaw(w, 200, b)
	return nil
}

func (s *Server) itemStock(w http.ResponseWriter, r *http.Request) error {
	c := claims(r)
	sc := scopeFor(c, security.PermInventoryRead)
	storeID := r.URL.Query().Get("storeId")
	if storeID == "" { // Java used the user's assigned store; with grants that is their only site
		if len(sc.Sites) != 1 {
			return httpx.BadRequest("storeId is required")
		}
		storeID = sc.Sites[0]
	}
	st, err := getStoreInfo(r.Context(), s.pool, storeID)
	if err != nil {
		return err
	}
	if !c.Can(security.PermInventoryRead, st.Site) {
		return httpx.Forbidden("You can only view your own assigned store.")
	}
	var b []byte
	err = s.pool.QueryRow(r.Context(), `WITH inc AS (
		SELECT e.id AS receipt_id, l.id AS line_id, e.supplier_name, l.expected_quantity, e.status, e.expected_date
		FROM expected_receipt e JOIN expected_receipt_line l ON l.expected_receipt_id=e.id
		WHERE e.store_id=$1::uuid AND l.item_id=$2::uuid AND e.status IN ('AWAITING_GRN','DELAYED','IN_TRANSIT','SUPPLIER_CONFIRMED'))
		SELECT jsonb_build_object('itemId',$2::uuid,
		 'currentStock',COALESCE((SELECT quantity_on_hand FROM store_inventory WHERE store_id=$1::uuid AND item_id=$2::uuid),0),
		 'reservedStock',COALESCE((SELECT quantity_reserved FROM store_inventory WHERE store_id=$1::uuid AND item_id=$2::uuid),0),
		 'availableStock',COALESCE((SELECT quantity_on_hand-quantity_reserved FROM store_inventory WHERE store_id=$1::uuid AND item_id=$2::uuid),0),
		 'totalIncoming',COALESCE((SELECT sum(expected_quantity) FROM inc),0),
		 'incomingDeliveries',COALESCE((SELECT jsonb_agg(jsonb_build_object('receiptId',receipt_id,'lineId',line_id,'supplier',supplier_name,
		   'quantity',expected_quantity,'status',status,'eta',expected_date)) FROM inc),'[]'::jsonb))::text`, storeID, r.PathValue("itemId")).Scan(&b)
	if err != nil {
		return err
	}
	writeRaw(w, 200, b)
	return nil
}

// ---------- notifications ----------

func (s *Server) listNotifications(w http.ResponseWriter, r *http.Request) error {
	page, size := httpx.PageParams(r)
	c := claims(r)
	var total int
	if err := s.pool.QueryRow(r.Context(), `SELECT count(*) FROM notification WHERE user_id=$1::uuid`, c.Sub).Scan(&total); err != nil {
		return err
	}
	var b []byte
	if err := s.pool.QueryRow(r.Context(), `SELECT COALESCE(jsonb_agg(j ORDER BY ts DESC),'[]')::text FROM (
		SELECT jsonb_build_object('id',id,'createdAt',created_at,'type',type,'message',message,'read',read) j, created_at ts
		FROM notification WHERE user_id=$1::uuid ORDER BY created_at DESC LIMIT $2 OFFSET $3) t`, c.Sub, size, page*size).Scan(&b); err != nil {
		return err
	}
	writeRaw(w, 200, pageJSON(b, total, page, size))
	return nil
}

func (s *Server) readNotification(w http.ResponseWriter, r *http.Request) error {
	tag, err := s.pool.Exec(r.Context(), `UPDATE notification SET read=true WHERE id=$1::uuid AND user_id=$2::uuid`, r.PathValue("id"), claims(r).Sub)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.NotFound("Notification not found")
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) readAllNotifications(w http.ResponseWriter, r *http.Request) error {
	if _, err := s.pool.Exec(r.Context(), `UPDATE notification SET read=true WHERE user_id=$1::uuid AND NOT read`, claims(r).Sub); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

var _ = strconv.Itoa
