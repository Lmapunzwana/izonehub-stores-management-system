package stores

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/izonehub/platform/internal/platform/audit"
	"github.com/izonehub/platform/internal/platform/db"
	"github.com/izonehub/platform/internal/platform/events"
	"github.com/izonehub/platform/internal/platform/httpx"
	"github.com/izonehub/platform/internal/platform/ids"
	"github.com/izonehub/platform/internal/platform/security"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"
)

func refNo(prefix string) string {
	return prefix + "-" + time.Now().In(harare).Format("20060102") + "-" + ids.Digits(6)
}

var mivSelect = `SELECT jsonb_build_object('id',v.id,'createdAt',v.created_at,'referenceNumber',v.reference_number,'status',v.status,'issuedAt',v.issued_at,
	'store',` + storeJSON("st") + `,'project',jsonb_build_object('id',p.id,'code',p.code,'name',p.name),'issuedBy',` + uref("v.issued_by_id") + `,
	'lines',(SELECT COALESCE(jsonb_agg(jsonb_build_object('id',l.id,'item',` + itemJSON("i") + `,'issuedQuantity',l.issued_quantity,'returnedQuantity',l.returned_quantity)
		ORDER BY l.created_at, l.id),'[]'::jsonb) FROM miv_line l JOIN item i ON i.id=l.item_id WHERE l.miv_id=v.id))::text
	FROM material_issue_voucher v JOIN store st ON st.id=v.store_id JOIN project p ON p.id=v.project_id `

var returnSelect = `SELECT jsonb_build_object('id',r.id,'createdAt',r.created_at,'status',r.status,'returnedAt',r.returned_at,'store',` + storeJSON("st") + `,
	'miv',(SELECT jsonb_build_object('id',v.id,'referenceNumber',v.reference_number) FROM material_issue_voucher v WHERE v.id=r.miv_id),
	'returnedBy',` + uref("r.returned_by_id") + `,
	'lines',(SELECT COALESCE(jsonb_agg(jsonb_build_object('id',l.id,'item',` + itemJSON("i") + `,'quantity',l.quantity,'condition',l.condition) ORDER BY l.created_at, l.id),'[]'::jsonb)
		FROM stock_return_line l JOIN item i ON i.id=l.item_id WHERE l.stock_return_id=r.id))::text
	FROM stock_return r JOIN store st ON st.id=r.store_id `

type qline struct {
	ItemID    string          `json:"itemId"`
	Quantity  decimal.Decimal `json:"quantity"`
	Condition string          `json:"condition"`
}

func sortLines(ls []qline) {
	sort.Slice(ls, func(i, j int) bool { return ls[i].ItemID < ls[j].ItemID })
}

func checkLines(ls []qline, needCondition bool) error {
	if len(ls) == 0 {
		return httpx.BadRequest("At least one line is required")
	}
	seen := map[string]bool{}
	for i := range ls {
		if seen[ls[i].ItemID] {
			return httpx.BadRequest("Duplicate item in lines")
		}
		seen[ls[i].ItemID] = true
		if !ls[i].Quantity.IsPositive() {
			return httpx.BadRequest("Quantity must be positive")
		}
		if needCondition {
			ls[i].Condition = strings.ToUpper(strings.TrimSpace(ls[i].Condition))
			if ls[i].Condition != "SERVICEABLE" && ls[i].Condition != "UNSERVICEABLE" {
				return httpx.BadRequest("condition must be SERVICEABLE or UNSERVICEABLE")
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------- issue vouchers

func (s *Server) listMIVs(w http.ResponseWriter, r *http.Request) error {
	page, size := httpx.PageParams(r)
	sc := scopeFor(claims(r), security.PermIssueRead)
	b, total, err := s.pageOf(r.Context(), mivSelect, "material_issue_voucher", "v", `($1::boolean OR v.store_id IN (SELECT id FROM my)) AND ($3::text = '' OR v.project_id::text = $3::text)`,
		"created_at", []any{sc.All, sc.Sites, r.URL.Query().Get("projectId")}, page, size)
	if err != nil {
		return err
	}
	writeRaw(w, 200, pageJSON(b, total, page, size))
	return nil
}

func (s *Server) getMIV(w http.ResponseWriter, r *http.Request) error {
	sc := scopeFor(claims(r), security.PermIssueRead)
	var b []byte
	err := s.pool.QueryRow(r.Context(), mivSelect+`WHERE v.id=$3::uuid AND ($1::boolean OR v.store_id IN (SELECT id FROM store WHERE site_id::text = ANY($2::text[])))`, sc.All, sc.Sites, r.PathValue("id")).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return httpx.NotFound("Material issue voucher not found")
	}
	if err != nil {
		return err
	}
	writeRaw(w, 200, b)
	return nil
}

func (s *Server) createMIV(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		StoreID   string `json:"storeId"`
		ProjectID string `json:"projectId"`
		Lines     []struct {
			ItemID         string          `json:"itemId"`
			IssuedQuantity decimal.Decimal `json:"issuedQuantity"`
		} `json:"lines"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	lines := make([]qline, len(req.Lines))
	for i, l := range req.Lines {
		lines[i] = qline{ItemID: l.ItemID, Quantity: l.IssuedQuantity}
	}
	if err := checkLines(lines, false); err != nil {
		return err
	}
	sortLines(lines)
	c, id := claims(r), ids.NewUUID()
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		st, err := getStoreInfo(r.Context(), tx, req.StoreID)
		if err != nil {
			return err
		}
		if !actsFor(c, st, security.PermIssueWrite) {
			return httpx.Forbidden("You can only act on your own assigned store.")
		}
		if !st.Active || st.Closing {
			return httpx.BadRequest("Cannot issue items from a closed or closing store")
		}
		var active bool
		if err := tx.QueryRow(r.Context(), `SELECT active FROM project WHERE id=$1::uuid`, req.ProjectID).Scan(&active); err != nil {
			return httpx.BadRequest("Project not found")
		}
		if !active {
			return httpx.Conflict("Cannot issue material against a closed project")
		}
		ref := refNo("MIV")
		if _, err := tx.Exec(r.Context(), `INSERT INTO material_issue_voucher (id,created_at,reference_number,store_id,issued_by_id,issued_at,status,project_id,version)
			VALUES ($1::uuid,now(),$2,$3::uuid,$4::uuid,now(),'ACTIVE',$5::uuid,0)`, id, ref, req.StoreID, c.Sub, req.ProjectID); err != nil {
			return err
		}
		if err := db.Attribute(r.Context(), tx, "MIV", id, c.Sub, "issue"); err != nil {
			return err
		}
		for _, l := range lines {
			if _, err := tx.Exec(r.Context(), `INSERT INTO miv_line (id,created_at,miv_id,item_id,issued_quantity,returned_quantity) VALUES (gen_random_uuid(),clock_timestamp(),$1::uuid,$2::uuid,$3::numeric,0)`,
				id, l.ItemID, l.Quantity.String()); err != nil {
				return httpx.BadRequest("Item not found: %s", l.ItemID)
			}
			if err := (inv{tx}).Issue(r.Context(), req.StoreID, l.ItemID, l.Quantity); err != nil {
				return err
			}
		}
		if err := events.Publish(r.Context(), tx, "miv.issued", "MIV", id, map[string]string{"reference": ref, "store": req.StoreID}); err != nil {
			return err
		}
		return audit.Record(r.Context(), tx, "MATERIAL_ISSUE_VOUCHER", id, "CREATED", c.Email, "", "ACTIVE", "Issued by "+c.Email+" from store "+st.ID+" ("+ref+")")
	})
	if err != nil {
		return err
	}
	return s.respondMIV(w, r, id, http.StatusCreated)
}

func (s *Server) respondMIV(w http.ResponseWriter, r *http.Request, id string, status int) error {
	var b []byte
	if err := s.pool.QueryRow(r.Context(), mivSelect+`WHERE v.id=$1::uuid`, id).Scan(&b); err != nil {
		return err
	}
	writeRaw(w, status, b)
	return nil
}

// closeMIV settles what was issued and not returned as consumed stock (it was used on the project).
func (s *Server) closeMIV(w http.ResponseWriter, r *http.Request) error {
	c, id := claims(r), r.PathValue("id")
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		var storeID, status string
		if err := tx.QueryRow(r.Context(), `SELECT store_id::text, status FROM material_issue_voucher WHERE id=$1::uuid FOR UPDATE`, id).Scan(&storeID, &status); err != nil {
			return httpx.NotFound("Material issue voucher not found")
		}
		st, err := getStoreInfo(r.Context(), tx, storeID)
		if err != nil {
			return err
		}
		if !actsFor(c, st, security.PermIssueWrite) {
			return httpx.Forbidden("You can only act on your own assigned store.")
		}
		if status == "CLOSED" {
			return httpx.Conflict("This voucher is already closed")
		}
		var pending int
		if err := tx.QueryRow(r.Context(), `SELECT count(*) FROM stock_return WHERE miv_id=$1::uuid AND status='PENDING_CONFIRMATION'`, id).Scan(&pending); err != nil {
			return err
		}
		if pending > 0 {
			return httpx.Conflict("Confirm or cancel the pending return(s) before closing this voucher")
		}
		if err := db.Attribute(r.Context(), tx, "MIV", id, c.Sub, "close"); err != nil {
			return err
		}
		rows, err := tx.Query(r.Context(), `SELECT item_id::text, (issued_quantity - returned_quantity)::text FROM miv_line WHERE miv_id=$1::uuid AND issued_quantity > returned_quantity ORDER BY item_id`, id)
		if err != nil {
			return err
		}
		type out struct {
			item string
			q    decimal.Decimal
		}
		var outs []out
		for rows.Next() {
			var o out
			var q string
			if err := rows.Scan(&o.item, &q); err != nil {
				return err
			}
			o.q, _ = decimal.NewFromString(q)
			outs = append(outs, o)
		}
		rows.Close()
		for _, o := range outs {
			if err := (inv{tx}).WriteOffTransit(r.Context(), storeID, o.item, o.q); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(r.Context(), `UPDATE material_issue_voucher SET status='CLOSED', version=version+1 WHERE id=$1::uuid`, id); err != nil {
			return err
		}
		return audit.Record(r.Context(), tx, "MATERIAL_ISSUE_VOUCHER", id, "CLOSED", c.Email, status, "CLOSED", "Outstanding issued stock recorded as consumed")
	})
	if err != nil {
		return err
	}
	return s.respondMIV(w, r, id, http.StatusOK)
}

// ---------------------------------------------------------------- returns

func (s *Server) returnJSON(r *http.Request, id string) ([]byte, error) {
	var b []byte
	err := s.pool.QueryRow(r.Context(), returnSelect+`WHERE r.id=$1::uuid`, id).Scan(&b)
	return b, err
}

func (s *Server) listReturns(w http.ResponseWriter, r *http.Request) error {
	page, size := httpx.PageParams(r)
	c := claims(r)
	sc := scopeFor(c, security.PermReturnsWrite)
	b, total, err := s.pageOf(r.Context(), returnSelect, "stock_return", "r", `($1::boolean OR r.store_id IN (SELECT id FROM my) OR r.returned_by_id = $3::uuid)`,
		"created_at", []any{sc.All, sc.Sites, c.Sub}, page, size)
	if err != nil {
		return err
	}
	writeRaw(w, 200, pageJSON(b, total, page, size))
	return nil
}

func (s *Server) centralStore(ctx context.Context, q db.Querier) (storeInfo, error) {
	var st storeInfo
	err := q.QueryRow(ctx, `SELECT id::text, site_id::text, type, active, closing FROM store WHERE type='CENTRAL' ORDER BY created_at LIMIT 1`).Scan(&st.ID, &st.Site, &st.Type, &st.Active, &st.Closing)
	if errors.Is(err, pgx.ErrNoRows) {
		return st, httpx.Conflict("No central store is configured: cannot process a return")
	}
	return st, err
}

// newReturn records a pending return. Against a voucher nothing moves yet (the stock is already outstanding at the
// issuing store); a standalone return takes the stock out of the returning site's usable stock into transit.
func (s *Server) newReturn(ctx context.Context, tx pgx.Tx, c *security.Claims, mivID, storeID string, lines []qline, trusted bool) (string, error) {
	if err := checkLines(lines, true); err != nil {
		return "", err
	}
	sortLines(lines)
	id := ids.NewUUID()
	if mivID != "" {
		var mivStore, status string
		if err := tx.QueryRow(ctx, `SELECT store_id::text, status FROM material_issue_voucher WHERE id=$1::uuid FOR UPDATE`, mivID).Scan(&mivStore, &status); err != nil {
			return "", httpx.BadRequest("MIV not found")
		}
		st, err := getStoreInfo(ctx, tx, mivStore)
		if err != nil {
			return "", err
		}
		if !actsFor(c, st, security.PermReturnsWrite) {
			return "", httpx.Forbidden("You do not manage this store")
		}
		if status == "CLOSED" {
			return "", httpx.Conflict("This voucher is closed")
		}
		for _, l := range lines {
			var left string
			err := tx.QueryRow(ctx, `SELECT (l.issued_quantity - l.returned_quantity - COALESCE((SELECT sum(rl.quantity) FROM stock_return_line rl JOIN stock_return rr ON rr.id=rl.stock_return_id
				WHERE rr.miv_id=l.miv_id AND rr.status='PENDING_CONFIRMATION' AND rl.item_id=l.item_id),0))::text FROM miv_line l WHERE l.miv_id=$1::uuid AND l.item_id=$2::uuid`, mivID, l.ItemID).Scan(&left)
			if errors.Is(err, pgx.ErrNoRows) {
				return "", httpx.BadRequest("Item %s was not issued in this voucher", l.ItemID)
			}
			if err != nil {
				return "", err
			}
			if lq, _ := decimal.NewFromString(left); l.Quantity.GreaterThan(lq) {
				return "", httpx.Unprocessable("Cannot return more than the outstanding issued quantity (%s outstanding for item %s)", lq, l.ItemID)
			}
		}
		storeID = mivStore
	} else {
		st, err := getStoreInfo(ctx, tx, storeID)
		if err != nil {
			return "", err
		}
		if st.Type != "SITE" {
			return "", httpx.BadRequest("Only a site store can return stock to Central")
		}
		if !trusted && !actsFor(c, st, security.PermReturnsWrite) {
			return "", httpx.Forbidden("You do not manage this store")
		}
		if !st.Active && !st.Closing {
			return "", httpx.BadRequest("Cannot return stock from a closed store")
		}
		if err := db.Attribute(ctx, tx, "RETURN", id, c.Sub, "return_dispatch"); err != nil {
			return "", err
		}
		for _, l := range lines {
			if err := (inv{tx}).Issue(ctx, storeID, l.ItemID, l.Quantity); err != nil {
				return "", err
			}
		}
	}
	var miv any
	if mivID != "" {
		miv = mivID
	}
	if _, err := tx.Exec(ctx, `INSERT INTO stock_return (id,created_at,miv_id,store_id,returned_by_id,returned_at,status,version) VALUES ($1::uuid,now(),$2::uuid,$3::uuid,$4::uuid,now(),'PENDING_CONFIRMATION',0)`,
		id, miv, storeID, c.Sub); err != nil {
		return "", err
	}
	for _, l := range lines {
		if _, err := tx.Exec(ctx, `INSERT INTO stock_return_line (id,created_at,stock_return_id,item_id,quantity,condition) VALUES (gen_random_uuid(),clock_timestamp(),$1::uuid,$2::uuid,$3::numeric,$4)`,
			id, l.ItemID, l.Quantity.String(), l.Condition); err != nil {
			return "", httpx.BadRequest("Item not found: %s", l.ItemID)
		}
	}
	msg := "Initiated return from site inventory"
	if mivID != "" {
		msg = "Initiated return against a material issue voucher"
	}
	return id, audit.Record(ctx, tx, "RETURN", id, "INITIATED", c.Email, "", "PENDING_CONFIRMATION", msg)
}

func (s *Server) createReturn(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		MivID   string  `json:"mivId"`
		StoreID string  `json:"storeId"`
		Lines   []qline `json:"lines"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	c := claims(r)
	if req.MivID == "" && req.StoreID == "" { // a site manager with exactly one site may omit it, as the Java app allowed
		if sc := scopeFor(c, security.PermReturnsWrite); !sc.All && len(sc.Sites) == 1 {
			req.StoreID = sc.Sites[0]
		} else {
			return httpx.BadRequest("Either mivId or storeId must be provided")
		}
	}
	var id string
	if err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) (err error) {
		id, err = s.newReturn(r.Context(), tx, c, req.MivID, req.StoreID, req.Lines, false)
		return
	}); err != nil {
		return err
	}
	b, err := s.returnJSON(r, id)
	if err != nil {
		return err
	}
	writeRaw(w, http.StatusCreated, b)
	return nil
}

func (s *Server) createMIVReturn(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Lines []qline `json:"lines"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	var id string
	if err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) (err error) {
		id, err = s.newReturn(r.Context(), tx, claims(r), r.PathValue("id"), "", req.Lines, false)
		return
	}); err != nil {
		return err
	}
	b, err := s.returnJSON(r, id)
	if err != nil {
		return err
	}
	writeRaw(w, http.StatusCreated, b)
	return nil
}

func (s *Server) confirmReturn(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Lines []struct {
			ItemID           string          `json:"itemId"`
			ReceivedQuantity decimal.Decimal `json:"receivedQuantity"`
		} `json:"lines"`
	}
	if r.ContentLength != 0 {
		if err := httpx.Decode(w, r, &req); err != nil {
			return err
		}
	}
	got := map[string]decimal.Decimal{}
	for _, l := range req.Lines {
		if l.ReceivedQuantity.IsNegative() {
			return httpx.BadRequest("Received quantity cannot be negative")
		}
		got[l.ItemID] = l.ReceivedQuantity
	}
	c, id := claims(r), r.PathValue("id")
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		var status, storeID string
		var mivID *string
		if err := tx.QueryRow(r.Context(), `SELECT status, store_id::text, miv_id::text FROM stock_return WHERE id=$1::uuid FOR UPDATE`, id).Scan(&status, &storeID, &mivID); err != nil {
			return httpx.NotFound("Return not found")
		}
		if status == "CONFIRMED" {
			return httpx.Conflict("This return has already been confirmed")
		}
		rows, err := tx.Query(r.Context(), `SELECT item_id::text, quantity::text, condition FROM stock_return_line WHERE stock_return_id=$1::uuid ORDER BY item_id`, id)
		if err != nil {
			return err
		}
		type line struct {
			item, cond string
			q, rec     decimal.Decimal
		}
		var lines []line
		for rows.Next() {
			var l line
			var q string
			if err := rows.Scan(&l.item, &q, &l.cond); err != nil {
				return err
			}
			l.q, _ = decimal.NewFromString(q)
			l.rec = l.q
			if v, ok := got[l.item]; ok {
				l.rec = v
			}
			if l.rec.GreaterThan(l.q) {
				rows.Close()
				return httpx.BadRequest("Received quantity cannot exceed the quantity returned")
			}
			lines = append(lines, l)
		}
		rows.Close()
		o := inv{tx}
		if err := db.Attribute(r.Context(), tx, "RETURN", id, c.Sub, "return_confirm"); err != nil {
			return err
		}
		var central storeInfo
		if mivID == nil {
			if central, err = s.centralStore(r.Context(), tx); err != nil {
				return err
			}
		}
		for _, l := range lines {
			serviceable := l.cond == "SERVICEABLE"
			if mivID != nil { // stock comes back to the store that issued it
				if l.rec.IsPositive() {
					if err := o.ReturnFromTransit(r.Context(), storeID, l.item, l.rec, serviceable); err != nil {
						return err
					}
				}
				tag, err := tx.Exec(r.Context(), `UPDATE miv_line SET returned_quantity = returned_quantity + $3::numeric WHERE miv_id=$1::uuid AND item_id=$2::uuid AND returned_quantity + $3::numeric <= issued_quantity`, *mivID, l.item, l.q.String())
				if err != nil {
					return err
				}
				if tag.RowsAffected() != 1 {
					return httpx.Unprocessable("Returned quantity cannot exceed issued quantity")
				}
			} else { // standalone: site -> central
				if l.rec.IsPositive() {
					if err := o.CompleteTransit(r.Context(), storeID, l.item, l.rec); err != nil {
						return err
					}
					if serviceable {
						err = o.Receive(r.Context(), central.ID, l.item, l.rec)
					} else {
						err = o.ReceiveDamaged(r.Context(), central.ID, l.item, l.rec)
					}
					if err != nil {
						return err
					}
				}
			}
			if v := l.q.Sub(l.rec); v.IsPositive() {
				if err := o.FreezeTransitVariance(r.Context(), storeID, l.item, v); err != nil {
					return err
				}
				if _, err := tx.Exec(r.Context(), `INSERT INTO discrepancy (id,created_at,item_id,dispatched_quantity,received_quantity,frozen_quantity,status,stock_return_id)
					VALUES (gen_random_uuid(),now(),$1::uuid,$2::numeric,$3::numeric,$4::numeric,'OPEN',$5::uuid)`, l.item, l.q.String(), l.rec.String(), v.String(), id); err != nil {
					return err
				}
			}
		}
		if mivID != nil {
			if _, err := tx.Exec(r.Context(), `UPDATE material_issue_voucher SET version=version+1, status = CASE WHEN EXISTS (SELECT 1 FROM miv_line WHERE miv_id=$1::uuid AND returned_quantity < issued_quantity)
				THEN 'PARTIALLY_RETURNED' ELSE 'CLOSED' END WHERE id=$1::uuid`, *mivID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(r.Context(), `UPDATE stock_return SET status='CONFIRMED', version=version+1 WHERE id=$1::uuid`, id); err != nil {
			return err
		}
		if err := finishClosure(r.Context(), tx, storeID); err != nil {
			return err
		}
		return audit.Record(r.Context(), tx, "RETURN", id, "CONFIRMED", c.Email, status, "CONFIRMED", "Return confirmed by "+c.Email)
	})
	if err != nil {
		return err
	}
	b, err := s.returnJSON(r, id)
	if err != nil {
		return err
	}
	writeRaw(w, http.StatusOK, b)
	return nil
}

// finishClosure completes a store closure once its stock has been returned and nothing is pending.
func finishClosure(ctx context.Context, tx pgx.Tx, storeID string) error {
	_, err := tx.Exec(ctx, `UPDATE store s SET active=false, closing=false WHERE s.id=$1::uuid AND s.closing
		AND NOT EXISTS (SELECT 1 FROM store_inventory x WHERE x.store_id=s.id AND x.quantity_on_hand > 0)
		AND NOT EXISTS (SELECT 1 FROM stock_return r WHERE r.store_id=s.id AND r.status='PENDING_CONFIRMATION')`, storeID)
	return err
}

// ---------------------------------------------------------------- returns that travel as a request

// returnRequest creates an approved-and-dispatched request from a site back to Central; Central then receives it
// through the normal receive step, with the usual variance handling.
func (s *Server) returnRequest(ctx context.Context, tx pgx.Tx, c *security.Claims, giving, central storeInfo, projectID string, lines []qline, reason string) (string, error) {
	if err := checkLines(lines, false); err != nil {
		return "", err
	}
	sortLines(lines)
	id := ids.NewUUID()
	if _, err := tx.Exec(ctx, `INSERT INTO material_request (id,created_at,requesting_store_id,source_store_id,status,raised_by_id,approved_by_id,transfer_reason,project_id,version)
		VALUES ($1::uuid,now(),$2::uuid,$3::uuid,'IN_TRANSIT',$4::uuid,$4::uuid,$5,$6::uuid,0)`, id, central.ID, giving.ID, c.Sub, reason, projectID); err != nil {
		return "", err
	}
	if err := db.Attribute(ctx, tx, "MATERIAL_REQUEST", id, c.Sub, "return_dispatch"); err != nil {
		return "", err
	}
	for _, l := range lines {
		if _, err := tx.Exec(ctx, `INSERT INTO material_request_line (id,created_at,material_request_id,item_id,requested_quantity,approved_quantity,dispatched_quantity,received_quantity)
			VALUES (gen_random_uuid(),clock_timestamp(),$1::uuid,$2::uuid,$3::numeric,$3::numeric,$3::numeric,0)`, id, l.ItemID, l.Quantity.String()); err != nil {
			return "", httpx.BadRequest("Item not found: %s", l.ItemID)
		}
		if err := (inv{tx}).Issue(ctx, giving.ID, l.ItemID, l.Quantity); err != nil {
			return "", err
		}
	}
	var name string
	_ = tx.QueryRow(ctx, `SELECT full_name FROM app_users WHERE id=$1::uuid`, c.Sub).Scan(&name)
	if _, err := tx.Exec(ctx, `INSERT INTO dispatch (id,created_at,material_request_id,dispatched_by_id,collector_name,collector_employee_id,dispatched_at)
		VALUES (gen_random_uuid(),now(),$1::uuid,$2::uuid,$3,'RETURN',now())`, id, c.Sub, name); err != nil {
		return "", err
	}
	if err := notifyUsers(ctx, tx, append(storeManager(ctx, tx, central.ID), centralManagers(ctx, tx, c.Sub)...), "MATERIAL_REQUEST", "Stores System — Return on its way to Central", reason); err != nil {
		return "", err
	}
	if err := events.Publish(ctx, tx, "material_request.return_dispatched", "MATERIAL_REQUEST", id, map[string]string{"from": giving.ID, "to": central.ID}); err != nil {
		return "", err
	}
	return id, audit.Record(ctx, tx, "MATERIAL_REQUEST", id, "RETURN_DISPATCHED", c.Email, "", "IN_TRANSIT",
		fmt.Sprintf("Return dispatched from %s to %s by %s — %s", giving.ID, central.ID, c.Email, reason))
}

func (s *Server) standaloneReturn(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		RequestingStoreID string `json:"requestingStoreId"` // the receiving (central) store, as in the Java contract
		SourceStoreID     string `json:"sourceStoreId"`     // the store giving the stock back
		ProjectID         string `json:"projectId"`
		Lines             []struct {
			ItemID            string          `json:"itemId"`
			RequestedQuantity decimal.Decimal `json:"requestedQuantity"`
		} `json:"lines"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	lines := make([]qline, len(req.Lines))
	for i, l := range req.Lines {
		lines[i] = qline{ItemID: l.ItemID, Quantity: l.RequestedQuantity}
	}
	c := claims(r)
	var id string
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		giving, err := getStoreInfo(r.Context(), tx, req.SourceStoreID)
		if err != nil {
			return httpx.BadRequest("Source store not found")
		}
		recv, err := getStoreInfo(r.Context(), tx, req.RequestingStoreID)
		if err != nil {
			return httpx.BadRequest("Requesting store not found")
		}
		if recv.Type != "CENTRAL" || giving.Type == "CENTRAL" {
			return httpx.BadRequest("A standalone return goes from a site store to the central store")
		}
		if !actsFor(c, giving, security.PermReturnsWrite) {
			return httpx.Forbidden("You can only return stock from your own site store")
		}
		var ok bool
		if err := tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM project WHERE id=$1::uuid)`, req.ProjectID).Scan(&ok); err != nil || !ok {
			return httpx.BadRequest("Project not found")
		}
		id, err = s.returnRequest(r.Context(), tx, c, giving, recv, req.ProjectID, lines, "Standalone Return to Central")
		return err
	})
	if err != nil {
		return err
	}
	return s.respondRequest(w, r, id, http.StatusCreated)
}

func (s *Server) returnAgainstRequest(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Lines []qline `json:"lines"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if len(req.Lines) == 0 {
		return httpx.BadRequest("At least one return line is required")
	}
	for i := range req.Lines { // the Java request-return path accepted a condition but ignored it
		req.Lines[i].Condition = ""
	}
	c, reqID := claims(r), r.PathValue("id")
	var id string
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		m, err := lockRequest(r.Context(), tx, reqID)
		if err != nil {
			return err
		}
		central, err := s.centralStore(r.Context(), tx)
		if err != nil {
			return err
		}
		if m.Req.ID == central.ID {
			return httpx.BadRequest("This request already originated from Central: there is nothing to return via this path")
		}
		if !actsFor(c, m.Req, security.PermReturnsWrite) {
			return httpx.Forbidden("You can only return stock received by your own store")
		}
		if m.Status != "COMPLETED" && m.Status != "DISCREPANCY" {
			return httpx.Conflict("Only a received request can be returned against (status is %s)", m.Status)
		}
		reason := "Return to Central against request " + reqID
		for _, l := range req.Lines {
			var left string
			err := tx.QueryRow(r.Context(), `SELECT (l.received_quantity - COALESCE((SELECT sum(rl.requested_quantity) FROM material_request rr JOIN material_request_line rl ON rl.material_request_id=rr.id
				WHERE rr.transfer_reason = $3 AND rr.status <> 'REJECTED' AND rl.item_id=l.item_id),0))::text
				FROM material_request_line l WHERE l.material_request_id=$1::uuid AND l.item_id=$2::uuid`, reqID, l.ItemID, reason).Scan(&left)
			if errors.Is(err, pgx.ErrNoRows) {
				return httpx.BadRequest("Item %s is not on this request", l.ItemID)
			}
			if err != nil {
				return err
			}
			if lq, _ := decimal.NewFromString(left); l.Quantity.GreaterThan(lq) {
				return httpx.Unprocessable("Cannot return more than was received and not yet returned (%s left for item %s)", lq, l.ItemID)
			}
		}
		var project string
		if err := tx.QueryRow(r.Context(), `SELECT project_id::text FROM material_request WHERE id=$1::uuid`, reqID).Scan(&project); err != nil {
			return err
		}
		id, err = s.returnRequest(r.Context(), tx, c, m.Req, central, project, req.Lines, reason)
		return err
	})
	if err != nil {
		return err
	}
	return s.respondRequest(w, r, id, http.StatusCreated)
}
