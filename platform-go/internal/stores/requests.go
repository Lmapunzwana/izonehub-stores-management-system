package stores

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/izonehub/platform/internal/platform/audit"
	"github.com/izonehub/platform/internal/platform/db"
	"github.com/izonehub/platform/internal/platform/events"
	"github.com/izonehub/platform/internal/platform/httpx"
	"github.com/izonehub/platform/internal/platform/ids"
	"github.com/izonehub/platform/internal/platform/security"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"
)

type mrLine struct {
	ID, Item                                  string
	Requested, Approved, Dispatched, Received decimal.Decimal
}

type mrRow struct {
	ID, Status, RaisedBy, ApprovedBy string
	Req, Src                         storeInfo
	Lines                            []mrLine
}

// lockRequest loads a request with FOR UPDATE: concurrent transitions on the same request queue up here, and each
// then sees the committed status, so a transition can only be applied once.
func lockRequest(ctx context.Context, tx pgx.Tx, id string) (*mrRow, error) {
	m := &mrRow{ID: id}
	err := tx.QueryRow(ctx, `SELECT m.status, m.raised_by_id::text, COALESCE(m.approved_by_id::text,''),
		rs.id::text, rs.site_id::text, rs.type, rs.active, rs.closing, ss.id::text, ss.site_id::text, ss.type, ss.active, ss.closing
		FROM material_request m JOIN store rs ON rs.id=m.requesting_store_id JOIN store ss ON ss.id=m.source_store_id
		WHERE m.id=$1::uuid FOR UPDATE OF m`, id).Scan(&m.Status, &m.RaisedBy, &m.ApprovedBy,
		&m.Req.ID, &m.Req.Site, &m.Req.Type, &m.Req.Active, &m.Req.Closing, &m.Src.ID, &m.Src.Site, &m.Src.Type, &m.Src.Active, &m.Src.Closing)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, httpx.NotFound("Material request not found")
	}
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT id::text, item_id::text, requested_quantity::text, approved_quantity::text, dispatched_quantity::text, received_quantity::text
		FROM material_request_line WHERE material_request_id=$1::uuid ORDER BY created_at, id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var l mrLine
		var a, b, c, d string
		if err := rows.Scan(&l.ID, &l.Item, &a, &b, &c, &d); err != nil {
			return nil, err
		}
		l.Requested, _ = decimal.NewFromString(a)
		l.Approved, _ = decimal.NewFromString(b)
		l.Dispatched, _ = decimal.NewFromString(c)
		l.Received, _ = decimal.NewFromString(d)
		m.Lines = append(m.Lines, l)
	}
	return m, rows.Err()
}

// byItem returns line indexes ordered by item id: stock rows are always locked in the same order.
func (m *mrRow) byItem() []int {
	idx := make([]int, len(m.Lines))
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(a, b int) bool { return m.Lines[idx[a]].Item < m.Lines[idx[b]].Item })
	return idx
}

// actsFor is the single ownership rule for a store: administrators act anywhere; on the central store, holders of
// the permission (central manager, stores officer); on a site store only that site's manager or officer.
func actsFor(c *security.Claims, st storeInfo, perm string) bool {
	if c.HasRole(security.RoleAdmin) {
		return true
	}
	if !c.Can(perm, st.Site) {
		return false
	}
	if st.Type == "CENTRAL" {
		return true
	}
	return c.HasRoleOn(security.RoleSite, st.Site) || c.HasRoleOn(security.RoleStoresOff, st.Site)
}

type qtyBody struct {
	Quantities []decimal.Decimal `json:"quantities"`
	Lines      []struct {
		LineID   string          `json:"lineId"`
		Quantity decimal.Decimal `json:"quantity"`
	} `json:"lines"`
}

// resolve maps the request body to one quantity per line (positional `quantities`, or explicit `lines`).
func (b qtyBody) resolve(m *mrRow, def func(mrLine) decimal.Decimal) ([]decimal.Decimal, error) {
	out := make([]decimal.Decimal, len(m.Lines))
	switch {
	case b.Lines != nil:
		for i, l := range m.Lines {
			out[i] = def(l)
		}
		for _, x := range b.Lines {
			ok := false
			for i, l := range m.Lines {
				if l.ID == x.LineID {
					out[i], ok = x.Quantity, true
				}
			}
			if !ok {
				return nil, httpx.BadRequest("Unknown line %s", x.LineID)
			}
		}
	case b.Quantities != nil:
		if len(b.Quantities) != len(m.Lines) {
			return nil, httpx.BadRequest("Quantity count must match request lines")
		}
		copy(out, b.Quantities)
	default:
		for i, l := range m.Lines {
			out[i] = def(l)
		}
	}
	for _, q := range out {
		if q.IsNegative() {
			return nil, httpx.BadRequest("Quantity cannot be negative")
		}
	}
	return out, nil
}

func (s *Server) requestJSON(r *http.Request, id string) ([]byte, error) {
	c := claims(r)
	sc := scopeFor(c, security.PermRequestsRead)
	var b []byte
	err := s.pool.QueryRow(r.Context(), mrSelect+`WHERE m.id=$1::uuid AND ($2 OR rs.site_id::text = ANY($3::text[]) OR ss.site_id::text = ANY($3::text[]) OR m.raised_by_id=$4::uuid)`,
		id, sc.All, sc.Sites, c.Sub).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, httpx.NotFound("Material request not found")
	}
	return b, err
}

func (s *Server) getRequest(w http.ResponseWriter, r *http.Request) error {
	b, err := s.requestJSON(r, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeRaw(w, 200, b)
	return nil
}

func (s *Server) respondRequest(w http.ResponseWriter, r *http.Request, id string, status int) error {
	b, err := s.requestJSON(r, id)
	if err != nil {
		// the actor may legitimately lose visibility after acting (e.g. central approving a site transfer): fall back to a bare ack
		httpx.JSON(w, status, map[string]string{"id": id})
		return nil
	}
	writeRaw(w, status, b)
	return nil
}

// The page of ids is chosen first (index scan on created_at), and only those rows are expanded into JSON.
const myStores = `my AS (SELECT id FROM store WHERE site_id::text = ANY($2::text[]))`
const requestScope = `($1 OR m.requesting_store_id IN (SELECT id FROM my) OR m.source_store_id IN (SELECT id FROM my) OR m.raised_by_id = $3::uuid) AND ($4 = '' OR m.status = $4)`

func (s *Server) listRequests(w http.ResponseWriter, r *http.Request) error {
	page, size := httpx.PageParams(r)
	c := claims(r)
	sc := scopeFor(c, security.PermRequestsRead)
	status := strings.ToUpper(r.URL.Query().Get("status"))
	var total int
	if err := s.pool.QueryRow(r.Context(), `WITH `+myStores+` SELECT count(*) FROM material_request m WHERE `+requestScope,
		sc.All, sc.Sites, c.Sub, status).Scan(&total); err != nil {
		return err
	}
	sel := strings.Replace(mrSelect, "::text\n\tFROM", "::text, m.created_at, m.id\n\tFROM", 1)
	var b []byte
	if err := s.pool.QueryRow(r.Context(), `WITH `+myStores+`, pg AS (SELECT m.id FROM material_request m WHERE `+requestScope+
		` ORDER BY m.created_at DESC, m.id DESC LIMIT $5 OFFSET $6)
		SELECT COALESCE(jsonb_agg(j::jsonb ORDER BY ts DESC, id DESC),'[]')::text FROM (`+sel+` JOIN pg ON pg.id = m.id) t(j, ts, id)`,
		sc.All, sc.Sites, c.Sub, status, size, page*size).Scan(&b); err != nil {
		return err
	}
	writeRaw(w, 200, pageJSON(b, total, page, size))
	return nil
}

func (s *Server) createRequest(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		RequestingStoreID string `json:"requestingStoreId"`
		SourceStoreID     string `json:"sourceStoreId"`
		ProjectID         string `json:"projectId"`
		TransferReason    string `json:"transferReason"`
		Lines             []struct {
			ItemID            string          `json:"itemId"`
			RequestedQuantity decimal.Decimal `json:"requestedQuantity"`
		} `json:"lines"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if len(req.Lines) == 0 {
		return httpx.BadRequest("At least one line is required")
	}
	if req.RequestingStoreID == req.SourceStoreID {
		return httpx.BadRequest("Requesting and source store must differ")
	}
	c, id := claims(r), ids.NewUUID()
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		rs, err := getStoreInfo(r.Context(), tx, req.RequestingStoreID)
		if err != nil {
			return httpx.BadRequest("Requesting store not found")
		}
		if !actsFor(c, rs, security.PermRequestsCreate) {
			return httpx.Forbidden("You can only request materials for your assigned site store.")
		}
		if !rs.Active || rs.Closing {
			return httpx.BadRequest("Cannot request items for a closed or closing store")
		}
		ss, err := getStoreInfo(r.Context(), tx, req.SourceStoreID)
		if err != nil {
			return httpx.BadRequest("Source store not found")
		}
		if !ss.Active || ss.Closing {
			return httpx.BadRequest("Cannot request items from a closed or closing store")
		}
		var ok bool
		if err := tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM project WHERE id=$1::uuid)`, req.ProjectID).Scan(&ok); err != nil || !ok {
			return httpx.BadRequest("Project not found")
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO material_request (id,created_at,requesting_store_id,source_store_id,status,raised_by_id,transfer_reason,project_id,version)
			VALUES ($1::uuid,now(),$2::uuid,$3::uuid,'DRAFT',$4::uuid,NULLIF($5,''),$6::uuid,0)`, id, req.RequestingStoreID, req.SourceStoreID, c.Sub, req.TransferReason, req.ProjectID); err != nil {
			return err
		}
		seen := map[string]bool{}
		var short []string
		for _, l := range req.Lines {
			if seen[l.ItemID] {
				return httpx.BadRequest("Duplicate item in lines")
			}
			seen[l.ItemID] = true
			if !l.RequestedQuantity.IsPositive() {
				return httpx.BadRequest("Requested quantity must be positive")
			}
			var name string
			var avail decimal.Decimal
			var a string
			err := tx.QueryRow(r.Context(), `SELECT i.name, COALESCE((SELECT (quantity_on_hand-quantity_reserved)::text FROM store_inventory WHERE store_id=$1::uuid AND item_id=i.id),'0')
				FROM item i WHERE i.id=$2::uuid AND i.active`, req.SourceStoreID, l.ItemID).Scan(&name, &a)
			if errors.Is(err, pgx.ErrNoRows) {
				return httpx.BadRequest("Item not found: %s", l.ItemID)
			}
			if err != nil {
				return err
			}
			avail, _ = decimal.NewFromString(a)
			if avail.LessThan(l.RequestedQuantity) {
				short = append(short, fmt.Sprintf("%s: requested %s but only %s available", name, l.RequestedQuantity, avail))
			}
			if _, err := tx.Exec(r.Context(), `INSERT INTO material_request_line (id,created_at,material_request_id,item_id,requested_quantity,approved_quantity,dispatched_quantity,received_quantity)
				VALUES (gen_random_uuid(),clock_timestamp(),$1::uuid,$2::uuid,$3::numeric,0,0,0)`, id, l.ItemID, l.RequestedQuantity.String()); err != nil {
				return err
			}
		}
		if len(short) > 0 {
			return httpx.Unprocessable("Insufficient stock at source store: %s", strings.Join(short, "; "))
		}
		return audit.Record(r.Context(), tx, "MATERIAL_REQUEST", id, "CREATED", c.Email, "", "DRAFT", "Draft created by "+c.Email)
	})
	if err != nil {
		return err
	}
	return s.respondRequest(w, r, id, http.StatusCreated)
}

func (s *Server) transition(w http.ResponseWriter, r *http.Request, fn func(ctx context.Context, tx pgx.Tx, c *security.Claims, m *mrRow) (action, newStatus string, err error)) error {
	c, id := claims(r), r.PathValue("id")
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		m, err := lockRequest(r.Context(), tx, id)
		if err != nil {
			return err
		}
		old := m.Status
		action, ns, err := fn(r.Context(), tx, c, m)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `UPDATE material_request SET status=$2, version=version+1 WHERE id=$1::uuid`, id, ns); err != nil {
			return err
		}
		if err := audit.Record(r.Context(), tx, "MATERIAL_REQUEST", id, action, c.Email, old, ns, action+" by "+c.Email); err != nil {
			return err
		}
		return events.Publish(r.Context(), tx, "material_request."+strings.ToLower(action), "MATERIAL_REQUEST", id, map[string]string{"from": old, "to": ns, "by": c.Sub})
	})
	if err != nil {
		return err
	}
	return s.respondRequest(w, r, id, http.StatusOK)
}

func need(m *mrRow, status string) error {
	if m.Status != status {
		return httpx.Conflict("Expected status %s but was %s", status, m.Status)
	}
	return nil
}

func (s *Server) submitRequest(w http.ResponseWriter, r *http.Request) error {
	return s.transition(w, r, func(ctx context.Context, tx pgx.Tx, c *security.Claims, m *mrRow) (string, string, error) {
		if m.RaisedBy != c.Sub && !actsFor(c, m.Req, security.PermRequestsSubmit) {
			return "", "", httpx.Forbidden("You cannot submit this request")
		}
		if err := need(m, "DRAFT"); err != nil {
			return "", "", err
		}
		if len(m.Lines) == 0 {
			return "", "", httpx.Conflict("Material request must have at least one line before submission")
		}
		if err := db.Attribute(ctx, tx, "MATERIAL_REQUEST", m.ID, c.Sub, "reserve"); err != nil {
			return "", "", err
		}
		for _, i := range m.byItem() {
			l := m.Lines[i]
			if err := (inv{tx}).Reserve(ctx, m.Src.ID, l.Item, l.Requested); err != nil {
				return "", "", err
			}
			if err := reserveRow(ctx, tx, m.ID, m.Src.ID, l.Item, l.Requested); err != nil {
				return "", "", err
			}
		}
		msg := "A material request has been submitted from your store. Please log in to review and approve or reject it."
		if err := notifyUsers(ctx, tx, storeManager(ctx, tx, m.Src.ID), "MATERIAL_REQUEST", "Stores System — New Material Request Awaiting Approval", msg); err != nil {
			return "", "", err
		}
		return "SUBMITTED", "PENDING_APPROVAL", nil
	})
}

// sourceSide: who may approve/reject at the source: administrators, the central manager for central stock,
// or the manager of the source site store.
func sourceSide(c *security.Claims, m *mrRow, perm string) bool {
	if c.HasRole(security.RoleAdmin) {
		return true
	}
	if m.Src.Type == "CENTRAL" {
		return c.HasRoleOn(security.RoleCentral, m.Src.Site) && c.Can(perm, m.Src.Site)
	}
	return c.HasRoleOn(security.RoleSite, m.Src.Site) && c.Can(perm, m.Src.Site)
}

func (s *Server) approveRequest(w http.ResponseWriter, r *http.Request) error {
	var body qtyBody
	if r.ContentLength != 0 {
		if err := httpx.Decode(w, r, &body); err != nil {
			return err
		}
	}
	return s.transition(w, r, func(ctx context.Context, tx pgx.Tx, c *security.Claims, m *mrRow) (string, string, error) {
		if !sourceSide(c, m, security.PermRequestsApprove) {
			return "", "", httpx.Forbidden("Only the manager of the source store may approve this request")
		}
		if err := need(m, "PENDING_APPROVAL"); err != nil {
			return "", "", err
		}
		qs, err := body.resolve(m, func(l mrLine) decimal.Decimal { return l.Requested })
		if err != nil {
			return "", "", err
		}
		total := decimal.Zero
		for i, l := range m.Lines {
			if qs[i].GreaterThan(l.Requested) {
				return "", "", httpx.BadRequest("Approved quantity cannot exceed requested quantity")
			}
			total = total.Add(qs[i])
		}
		if !total.IsPositive() {
			return "", "", httpx.Unprocessable("Nothing approved: reject the request instead")
		}
		// Stock was reserved when the request was submitted, so approval needs no availability re-check
		// (the Java check counted the request's own reservation against itself).
		if err := db.Attribute(ctx, tx, "MATERIAL_REQUEST", m.ID, c.Sub, "approve"); err != nil {
			return "", "", err
		}
		for _, i := range m.byItem() {
			l := m.Lines[i]
			if _, err := tx.Exec(ctx, `UPDATE material_request_line SET approved_quantity=$2::numeric WHERE id=$1::uuid`, l.ID, qs[i].String()); err != nil {
				return "", "", err
			}
			if rel := l.Requested.Sub(qs[i]); rel.IsPositive() {
				if err := (inv{tx}).Unreserve(ctx, m.Src.ID, l.Item, rel); err != nil {
					return "", "", err
				}
				if err := releaseRow(ctx, tx, m.ID, m.Src.ID, l.Item, rel, false); err != nil {
					return "", "", err
				}
			}
		}
		ns, action := "APPROVED", "APPROVED"
		if m.Src.Type != "CENTRAL" && m.Req.Type != "CENTRAL" { // site-to-site needs a central gate
			ns, action = "PENDING_CENTRAL_APPROVAL", "APPROVED_PENDING_CENTRAL"
			if err := notifyUsers(ctx, tx, centralManagers(ctx, tx, c.Sub), "MATERIAL_REQUEST", "Stores System — Site-to-Site Transfer Awaiting Your Approval",
				"A site-to-site transfer was approved by the source store. Dispatch is on hold until Central confirms it."); err != nil {
				return "", "", err
			}
		} else if err := notifyUsers(ctx, tx, storeManager(ctx, tx, m.Req.ID), "MATERIAL_REQUEST", "Stores System — Material Request Approved",
			"Your material request has been approved and is ready to be dispatched."); err != nil {
			return "", "", err
		}
		if _, err := tx.Exec(ctx, `UPDATE material_request SET approved_by_id=$2::uuid WHERE id=$1::uuid`, m.ID, c.Sub); err != nil {
			return "", "", err
		}
		return action, ns, nil
	})
}

func (s *Server) centralApproveRequest(w http.ResponseWriter, r *http.Request) error {
	return s.transition(w, r, func(ctx context.Context, tx pgx.Tx, c *security.Claims, m *mrRow) (string, string, error) {
		if !c.HasRole(security.RoleAdmin) && !c.HasRole(security.RoleCentral) {
			return "", "", httpx.Forbidden("Only Central Store may give this approval")
		}
		if err := need(m, "PENDING_CENTRAL_APPROVAL"); err != nil {
			return "", "", err
		}
		if m.ApprovedBy == c.Sub && !c.HasRole(security.RoleAdmin) { // four-eyes: the source approver cannot also be the central gate
			return "", "", httpx.Forbidden("A different person must give the central approval")
		}
		if _, err := tx.Exec(ctx, `UPDATE material_request SET central_approved_by_id=$2::uuid WHERE id=$1::uuid`, m.ID, c.Sub); err != nil {
			return "", "", err
		}
		return "CENTRAL_APPROVED", "APPROVED", notifyUsers(ctx, tx, append(storeManager(ctx, tx, m.Req.ID), storeManager(ctx, tx, m.Src.ID)...),
			"MATERIAL_REQUEST", "Stores System — Central Has Approved This Transfer", "Central Store has confirmed the transfer. It is now ready to dispatch.")
	})
}

func (s *Server) rejectRequest(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Reason string `json:"reason"`
	}
	if err := httpx.Decode(w, r, &body); err != nil {
		return err
	}
	return s.transition(w, r, func(ctx context.Context, tx pgx.Tx, c *security.Claims, m *mrRow) (string, string, error) {
		if strings.TrimSpace(body.Reason) == "" {
			return "", "", httpx.BadRequest("Rejection reason is required")
		}
		switch m.Status {
		case "PENDING_APPROVAL":
			if !sourceSide(c, m, security.PermRequestsReject) {
				return "", "", httpx.Forbidden("Only the manager of the source store may reject this request")
			}
		case "PENDING_CENTRAL_APPROVAL":
			if !c.HasRole(security.RoleAdmin) && !c.HasRole(security.RoleCentral) && !sourceSide(c, m, security.PermRequestsReject) {
				return "", "", httpx.Forbidden("You cannot reject this request")
			}
		default:
			return "", "", httpx.Conflict("Expected status PENDING_APPROVAL or PENDING_CENTRAL_APPROVAL but was %s", m.Status)
		}
		if err := db.Attribute(ctx, tx, "MATERIAL_REQUEST", m.ID, c.Sub, "reject"); err != nil {
			return "", "", err
		}
		for _, i := range m.byItem() {
			l := m.Lines[i]
			held := l.Requested // still reserved at the source for this line
			if m.Status == "PENDING_CENTRAL_APPROVAL" {
				held = l.Approved // approval already released the unapproved part; the Java code released `requested` again here
			}
			if held.IsPositive() {
				if err := (inv{tx}).Unreserve(ctx, m.Src.ID, l.Item, held); err != nil {
					return "", "", err
				}
				if err := releaseRow(ctx, tx, m.ID, m.Src.ID, l.Item, held, false); err != nil {
					return "", "", err
				}
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE material_request SET approved_by_id=$2::uuid, rejection_reason=$3 WHERE id=$1::uuid`, m.ID, c.Sub, body.Reason); err != nil {
			return "", "", err
		}
		return "REJECTED", "REJECTED", notifyUsers(ctx, tx, storeManager(ctx, tx, m.Req.ID), "MATERIAL_REQUEST", "Stores System — Material Request Rejected",
			"Your material request has been rejected. Reason: "+body.Reason)
	})
}

func (s *Server) dispatchRequest(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		qtyBody
		CollectorName        string            `json:"collectorName"`
		CollectorEmployeeID  string            `json:"collectorEmployeeId"`
		DispatchedQuantities []decimal.Decimal `json:"dispatchedQuantities"`
	}
	if err := httpx.Decode(w, r, &body); err != nil {
		return err
	}
	if strings.TrimSpace(body.CollectorName) == "" || strings.TrimSpace(body.CollectorEmployeeID) == "" {
		return httpx.BadRequest("collectorName and collectorEmployeeId are required")
	}
	if body.DispatchedQuantities != nil {
		body.Quantities = body.DispatchedQuantities
	}
	return s.transition(w, r, func(ctx context.Context, tx pgx.Tx, c *security.Claims, m *mrRow) (string, string, error) {
		if !actsFor(c, m.Src, security.PermRequestsDisp) {
			return "", "", httpx.Forbidden("Only the source store may dispatch this request")
		}
		if m.Status == "PENDING_CENTRAL_APPROVAL" {
			return "", "", httpx.Conflict("Central Store still needs to approve this site-to-site transfer before it can be dispatched.")
		}
		if m.Status != "APPROVED" {
			return "", "", httpx.Conflict("This request is not fully approved yet (current status: %s).", m.Status)
		}
		qs, err := body.qtyBody.resolve(m, func(l mrLine) decimal.Decimal { return l.Approved })
		if err != nil {
			return "", "", err
		}
		total := decimal.Zero
		for i, l := range m.Lines {
			if qs[i].GreaterThan(l.Approved) {
				return "", "", httpx.BadRequest("Cannot dispatch more than approved quantity")
			}
			total = total.Add(qs[i])
		}
		if !total.IsPositive() {
			return "", "", httpx.BadRequest("Nothing to dispatch")
		}
		if err := db.Attribute(ctx, tx, "MATERIAL_REQUEST", m.ID, c.Sub, "dispatch"); err != nil {
			return "", "", err
		}
		for _, i := range m.byItem() {
			l := m.Lines[i]
			if _, err := tx.Exec(ctx, `UPDATE material_request_line SET dispatched_quantity=$2::numeric WHERE id=$1::uuid`, l.ID, qs[i].String()); err != nil {
				return "", "", err
			}
			if qs[i].IsPositive() {
				if err := (inv{tx}).DispatchReserved(ctx, m.Src.ID, l.Item, qs[i]); err != nil {
					return "", "", err
				}
				if err := releaseRow(ctx, tx, m.ID, m.Src.ID, l.Item, qs[i], true); err != nil {
					return "", "", err
				}
			}
			if rest := l.Approved.Sub(qs[i]); rest.IsPositive() {
				if err := (inv{tx}).Unreserve(ctx, m.Src.ID, l.Item, rest); err != nil {
					return "", "", err
				}
				if err := releaseRow(ctx, tx, m.ID, m.Src.ID, l.Item, rest, false); err != nil {
					return "", "", err
				}
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO dispatch (id,created_at,material_request_id,dispatched_by_id,collector_name,collector_employee_id,dispatched_at)
			VALUES (gen_random_uuid(),now(),$1::uuid,$2::uuid,$3,$4,now())`, m.ID, c.Sub, body.CollectorName, body.CollectorEmployeeID); err != nil {
			return "", "", err
		}
		return "DISPATCHED", "IN_TRANSIT", notifyUsers(ctx, tx, storeManager(ctx, tx, m.Req.ID), "MATERIAL_REQUEST", "Stores System — Materials Dispatched",
			"Your materials have been dispatched. Collected by: "+body.CollectorName)
	})
}

func (s *Server) receiveRequest(w http.ResponseWriter, r *http.Request) error {
	var body qtyBody
	if r.ContentLength != 0 {
		if err := httpx.Decode(w, r, &body); err != nil {
			return err
		}
	}
	return s.transition(w, r, func(ctx context.Context, tx pgx.Tx, c *security.Claims, m *mrRow) (string, string, error) {
		if !actsFor(c, m.Req, security.PermRequestsRecv) {
			return "", "", httpx.Forbidden("Only the requesting store may receive this delivery")
		}
		if err := need(m, "IN_TRANSIT"); err != nil {
			return "", "", err
		}
		qs, err := body.resolve(m, func(l mrLine) decimal.Decimal { return l.Dispatched })
		if err != nil {
			return "", "", err
		}
		for i, l := range m.Lines {
			if qs[i].GreaterThan(l.Dispatched) {
				return "", "", httpx.BadRequest("Received quantity cannot exceed dispatched quantity")
			}
		}
		receiptID, discrepancy := ids.NewUUID(), false
		for i, l := range m.Lines {
			discrepancy = discrepancy || !l.Dispatched.Equal(qs[i])
		}
		status := "CLEAN"
		if discrepancy {
			status = "DISCREPANCY"
		}
		if _, err := tx.Exec(ctx, `INSERT INTO receipt (id,created_at,material_request_id,received_by_id,received_at,status) VALUES ($1::uuid,now(),$2::uuid,$3::uuid,now(),$4)`,
			receiptID, m.ID, c.Sub, status); err != nil {
			return "", "", err
		}
		if err := db.Attribute(ctx, tx, "MATERIAL_REQUEST", m.ID, c.Sub, "receive"); err != nil {
			return "", "", err
		}
		for _, i := range m.byItem() {
			l := m.Lines[i]
			if _, err := tx.Exec(ctx, `UPDATE material_request_line SET received_quantity=$2::numeric WHERE id=$1::uuid`, l.ID, qs[i].String()); err != nil {
				return "", "", err
			}
			if qs[i].IsPositive() {
				if err := (inv{tx}).CompleteTransit(ctx, m.Src.ID, l.Item, qs[i]); err != nil {
					return "", "", err
				}
				if err := (inv{tx}).Receive(ctx, m.Req.ID, l.Item, qs[i]); err != nil {
					return "", "", err
				}
			}
			if v := l.Dispatched.Sub(qs[i]); v.IsPositive() {
				if err := (inv{tx}).FreezeTransitVariance(ctx, m.Src.ID, l.Item, v); err != nil {
					return "", "", err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO discrepancy (id,created_at,receipt_id,item_id,dispatched_quantity,received_quantity,frozen_quantity,status)
					VALUES (gen_random_uuid(),now(),$1::uuid,$2::uuid,$3::numeric,$4::numeric,$5::numeric,'OPEN')`, receiptID, l.Item, l.Dispatched.String(), qs[i].String(), v.String()); err != nil {
					return "", "", err
				}
			}
		}
		if discrepancy {
			if err := notifyUsers(ctx, tx, storeManager(ctx, tx, m.Req.ID), "MATERIAL_REQUEST", "Stores System — Material received with discrepancy",
				"Material received with discrepancy"); err != nil {
				return "", "", err
			}
			return "RECEIVED", "DISCREPANCY", nil
		}
		return "RECEIVED", "COMPLETED", nil
	})
}
