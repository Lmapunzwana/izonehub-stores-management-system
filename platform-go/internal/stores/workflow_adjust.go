package stores

import (
	"context"
	"errors"
	"net/http"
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

var adjSelect = `SELECT jsonb_build_object('id',a.id,'createdAt',a.created_at,'referenceNumber',a.reference_number,'store',` + storeJSON("st") + `,'item',` + itemJSON("i") + `,
	'adjustedBy',` + uref("a.adjusted_by_id") + `,'reasonCode',a.reason_code,'quantityBefore',a.quantity_before,'quantityAfter',a.quantity_after,'notes',a.notes,
	'requiresCountersignature',a.requires_countersignature,'countersigned',(a.countersigned_by_id IS NOT NULL),'countersignedBy',` + uref("a.countersigned_by_id") + `,
	'status',a.status,'appliedAt',a.applied_at)::text
	FROM stock_adjustment a JOIN store st ON st.id=a.store_id JOIN item i ON i.id=a.item_id `

const settingThreshold = "adjustment.countersign_threshold"

func threshold(ctx context.Context, q db.Querier) decimal.Decimal {
	var v string
	if err := q.QueryRow(ctx, `SELECT value FROM app_setting WHERE key=$1`, settingThreshold).Scan(&v); err != nil {
		return decimal.Zero // strictest: every adjustment needs a countersignature
	}
	d, err := decimal.NewFromString(v)
	if err != nil || d.IsNegative() {
		return decimal.Zero
	}
	return d
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) error {
	httpx.JSON(w, 200, map[string]any{"adjustmentCountersignThreshold": threshold(r.Context(), s.pool)})
	return nil
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		AdjustmentCountersignThreshold decimal.Decimal `json:"adjustmentCountersignThreshold"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.AdjustmentCountersignThreshold.IsNegative() {
		return httpx.BadRequest("The threshold cannot be negative")
	}
	c := claims(r)
	if _, err := s.pool.Exec(r.Context(), `INSERT INTO app_setting (key,value,updated_by) VALUES ($1,$2,$3::uuid)
		ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now(), updated_by=EXCLUDED.updated_by`, settingThreshold, req.AdjustmentCountersignThreshold.String(), c.Sub); err != nil {
		return err
	}
	_ = audit.Record(r.Context(), s.pool, "SETTING", ids.NewUUID(), "UPDATED", c.Email, "", req.AdjustmentCountersignThreshold.String(), settingThreshold)
	return s.getSettings(w, r)
}

// ---------------------------------------------------------------- adjustments

func (s *Server) listAdjustments(w http.ResponseWriter, r *http.Request) error {
	page, size := httpx.PageParams(r)
	sc := scopeFor(claims(r), security.PermAdjustRead)
	pend := r.URL.Query().Get("pendingCountersignature")
	b, total, err := s.pageOf(r.Context(), adjSelect, "stock_adjustment", "a",
		`($1::boolean OR a.store_id IN (SELECT id FROM my)) AND ($3::text = '' OR (($3::text = 'true') = (a.status = 'PENDING_COUNTERSIGNATURE')))`,
		"created_at", []any{sc.All, sc.Sites, pend}, page, size)
	if err != nil {
		return err
	}
	writeRaw(w, 200, pageJSON(b, total, page, size))
	return nil
}

func (s *Server) getAdjustment(w http.ResponseWriter, r *http.Request) error {
	sc := scopeFor(claims(r), security.PermAdjustRead)
	var b []byte
	err := s.pool.QueryRow(r.Context(), adjSelect+`WHERE a.id=$3::uuid AND ($1::boolean OR a.store_id IN (SELECT id FROM store WHERE site_id::text = ANY($2::text[])))`, sc.All, sc.Sites, r.PathValue("id")).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return httpx.NotFound("Stock adjustment not found")
	}
	if err != nil {
		return err
	}
	writeRaw(w, 200, b)
	return nil
}

var adjReasons = map[string]bool{"COUNT_VARIANCE": true, "DAMAGE_WRITEOFF": true, "FOUND_ITEM": true}

// raiseAdjustment records an adjustment. Stock changes at once only if the change is within the server-side threshold;
// otherwise the document waits for a countersignature and stock is untouched.
func (s *Server) raiseAdjustment(ctx context.Context, tx pgx.Tx, c *security.Claims, storeID, itemID, reason string, before, after *decimal.Decimal, notes, countLine string) (id string, applied bool, err error) {
	if !adjReasons[reason] {
		return "", false, httpx.BadRequest("reasonCode must be COUNT_VARIANCE, DAMAGE_WRITEOFF or FOUND_ITEM")
	}
	o := inv{tx}
	if err := o.ensure(ctx, storeID, itemID); err != nil {
		return "", false, err
	}
	var cur string
	if err := tx.QueryRow(ctx, `SELECT quantity_on_hand::text FROM store_inventory WHERE store_id=$1::uuid AND item_id=$2::uuid FOR UPDATE`, storeID, itemID).Scan(&cur); err != nil {
		return "", false, err
	}
	now, _ := decimal.NewFromString(cur)
	b := now
	if before != nil {
		b = *before
	}
	if after == nil || after.IsNegative() {
		return "", false, httpx.BadRequest("quantityAfter is required and cannot be negative")
	}
	delta := after.Sub(b)
	if delta.IsZero() {
		return "", false, httpx.BadRequest("The adjustment changes nothing")
	}
	requires := delta.Abs().GreaterThan(threshold(ctx, tx))
	id = ids.NewUUID()
	status := "APPLIED"
	if requires {
		status = "PENDING_COUNTERSIGNATURE"
	}
	var line any
	if countLine != "" {
		line = countLine
	}
	if _, err := tx.Exec(ctx, `INSERT INTO stock_adjustment (id,created_at,reference_number,store_id,item_id,adjusted_by_id,reason_code,quantity_before,quantity_after,notes,requires_countersignature,status,source_count_line_id)
		VALUES ($1::uuid,now(),$2,$3::uuid,$4::uuid,$5::uuid,$6,$7::numeric,$8::numeric,NULLIF($9,''),$10,$11,$12::uuid)`,
		id, refNo("ADJ"), storeID, itemID, c.Sub, reason, b.String(), after.String(), notes, requires, status, line); err != nil {
		return "", false, err
	}
	if !requires {
		if err := db.Attribute(ctx, tx, "STOCK_ADJUSTMENT", id, c.Sub, "adjustment"); err != nil {
			return "", false, err
		}
		if err := o.AdjustDelta(ctx, storeID, itemID, delta); err != nil {
			return "", false, err
		}
		if _, err := tx.Exec(ctx, `UPDATE stock_adjustment SET applied_at=now() WHERE id=$1::uuid`, id); err != nil {
			return "", false, err
		}
	} else if err := notifyUsers(ctx, tx, centralManagers(ctx, tx, c.Sub), "STOCK_ADJUSTMENT", "Stores System — Stock adjustment awaiting countersignature", "A stock adjustment needs your countersignature before stock is changed."); err != nil {
		return "", false, err
	}
	if err := events.Publish(ctx, tx, "stock_adjustment.raised", "STOCK_ADJUSTMENT", id, map[string]any{"status": status, "delta": delta.String()}); err != nil {
		return "", false, err
	}
	return id, !requires, audit.Record(ctx, tx, "STOCK_ADJUSTMENT", id, "RAISED", c.Email, "", status, "Adjustment of "+delta.String()+" ("+reason+")")
}

// resolveCountDiscrepancy closes the open discrepancy that a count variance raised, once the stock is corrected.
func resolveCountDiscrepancy(ctx context.Context, tx pgx.Tx, actor, countID, itemID, note string) error {
	_, err := tx.Exec(ctx, `UPDATE discrepancy SET status='RESOLVED', resolved_by_id=$1::uuid, resolved_at=now(), resolution_notes=$4, version=version+1
		WHERE stock_count_id=$2::uuid AND item_id=$3::uuid AND status <> 'RESOLVED'`, actor, countID, itemID, note)
	return err
}

func (s *Server) createAdjustment(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		StoreID       string          `json:"storeId"`
		ItemID        string          `json:"itemId"`
		ReasonCode    string          `json:"reasonCode"`
		QuantityAfter decimal.Decimal `json:"quantityAfter"`
		Notes         string          `json:"notes"`
	}
	if err := httpx.Decode(w, r, &req); err != nil { // a client-supplied countersignatureThreshold is ignored on purpose
		return err
	}
	c := claims(r)
	var id string
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) (err error) {
		st, err := getStoreInfo(r.Context(), tx, req.StoreID)
		if err != nil {
			return err
		}
		if !actsFor(c, st, security.PermAdjustWrite) {
			return httpx.Forbidden("You can only act on your own assigned store.")
		}
		if !st.Active {
			return httpx.BadRequest("Cannot adjust stock in a closed store")
		}
		id, _, err = s.raiseAdjustment(r.Context(), tx, c, req.StoreID, req.ItemID, strings.ToUpper(req.ReasonCode), nil, &req.QuantityAfter, req.Notes, "")
		return err
	})
	if err != nil {
		return err
	}
	return s.respondAdjustment(w, r, id, http.StatusCreated)
}

func (s *Server) respondAdjustment(w http.ResponseWriter, r *http.Request, id string, status int) error {
	var b []byte
	if err := s.pool.QueryRow(r.Context(), adjSelect+`WHERE a.id=$1::uuid`, id).Scan(&b); err != nil {
		return err
	}
	writeRaw(w, status, b)
	return nil
}

func (s *Server) countersignAdjustment(w http.ResponseWriter, r *http.Request) error {
	c, id := claims(r), r.PathValue("id")
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		var status, storeID, itemID, by string
		var before, after string
		var line *string
		if err := tx.QueryRow(r.Context(), `SELECT status, store_id::text, item_id::text, adjusted_by_id::text, quantity_before::text, quantity_after::text, source_count_line_id::text
			FROM stock_adjustment WHERE id=$1::uuid FOR UPDATE`, id).Scan(&status, &storeID, &itemID, &by, &before, &after, &line); err != nil {
			return httpx.NotFound("Stock adjustment not found")
		}
		if status != "PENDING_COUNTERSIGNATURE" {
			return httpx.Conflict("This adjustment does not need (or has already had) a countersignature")
		}
		if by == c.Sub && !c.HasRole(security.RoleAdmin) { // four eyes
			return httpx.Forbidden("A different person must countersign an adjustment")
		}
		b, _ := decimal.NewFromString(before)
		a, _ := decimal.NewFromString(after)
		if err := db.Attribute(r.Context(), tx, "STOCK_ADJUSTMENT", id, c.Sub, "countersign"); err != nil {
			return err
		}
		if err := (inv{tx}).AdjustDelta(r.Context(), storeID, itemID, a.Sub(b)); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `UPDATE stock_adjustment SET status='APPLIED', applied_at=now(), countersigned_by_id=$2::uuid, version=version+1 WHERE id=$1::uuid`, id, c.Sub); err != nil {
			return err
		}
		if line != nil {
			var countID string
			if err := tx.QueryRow(r.Context(), `SELECT stock_count_id::text FROM stock_count_line WHERE id=$1::uuid`, *line).Scan(&countID); err == nil {
				if err := resolveCountDiscrepancy(r.Context(), tx, c.Sub, countID, itemID, "Resolved automatically — corrected by countersigned stock adjustment"); err != nil {
					return err
				}
			}
		}
		return audit.Record(r.Context(), tx, "STOCK_ADJUSTMENT", id, "COUNTERSIGNED", c.Email, status, "APPLIED", "Countersigned by "+c.Email+"; stock changed")
	})
	if err != nil {
		return err
	}
	return s.respondAdjustment(w, r, id, http.StatusOK)
}

// ---------------------------------------------------------------- stock counts

var countSelect = `SELECT jsonb_build_object('id',k.id,'createdAt',k.created_at,'status',k.status,'store',` + storeJSON("st") + `,'initiatedBy',` + uref("k.initiated_by_id") + `,
	'lines',(SELECT COALESCE(jsonb_agg(jsonb_build_object('id',l.id,'item',` + itemJSON("i") + `,'systemQuantitySnapshot',l.system_quantity_snapshot,'physicalQuantity',l.physical_quantity,
		'varianceQuantity',l.variance_quantity,'status',l.status) ORDER BY i.name, l.id),'[]'::jsonb) FROM stock_count_line l JOIN item i ON i.id=l.item_id WHERE l.stock_count_id=k.id))::text
	FROM stock_count k JOIN store st ON st.id=k.store_id `

func (s *Server) listCounts(w http.ResponseWriter, r *http.Request) error {
	page, size := httpx.PageParams(r)
	sc := scopeFor(claims(r), security.PermCountsRun)
	b, total, err := s.pageOf(r.Context(), countSelect, "stock_count", "k", `($1::boolean OR k.store_id IN (SELECT id FROM my))`, "created_at", []any{sc.All, sc.Sites}, page, size)
	if err != nil {
		return err
	}
	writeRaw(w, 200, pageJSON(b, total, page, size))
	return nil
}

func (s *Server) countJSON(r *http.Request, id string, scoped bool) ([]byte, error) {
	sc := scopeFor(claims(r), security.PermCountsRun)
	var b []byte
	var err error
	if scoped {
		err = s.pool.QueryRow(r.Context(), countSelect+`WHERE k.id=$3::uuid AND ($1::boolean OR k.store_id IN (SELECT id FROM store WHERE site_id::text = ANY($2::text[])))`, sc.All, sc.Sites, id).Scan(&b)
	} else {
		err = s.pool.QueryRow(r.Context(), countSelect+`WHERE k.id=$1::uuid`, id).Scan(&b)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, httpx.NotFound("Stock count not found")
	}
	return b, err
}

func (s *Server) getCount(w http.ResponseWriter, r *http.Request) error {
	b, err := s.countJSON(r, r.PathValue("id"), true)
	if err != nil {
		return err
	}
	writeRaw(w, 200, b)
	return nil
}

func (s *Server) createCount(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		StoreID string `json:"storeId"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	c, id := claims(r), ids.NewUUID()
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(r.Context(), `SELECT 1 FROM store WHERE id=$1::uuid FOR UPDATE`, req.StoreID); err != nil { // serialise counts per store
			return err
		}
		st, err := getStoreInfo(r.Context(), tx, req.StoreID)
		if err != nil {
			return err
		}
		if !actsFor(c, st, security.PermCountsRun) {
			return httpx.Forbidden("You do not manage this store")
		}
		if !st.Active {
			return httpx.BadRequest("Cannot count a closed store")
		}
		var open bool
		if err := tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM stock_count WHERE store_id=$1::uuid AND status='OPEN')`, req.StoreID).Scan(&open); err != nil {
			return err
		}
		if open {
			return httpx.Conflict("A stock count is already open for this store; finish it first")
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO stock_count (id,created_at,store_id,initiated_by_id,status,version) VALUES ($1::uuid,now(),$2::uuid,$3::uuid,'OPEN',0)`, id, req.StoreID, c.Sub); err != nil {
			return err
		}
		tag, err := tx.Exec(r.Context(), `INSERT INTO stock_count_line (id,created_at,stock_count_id,item_id,system_quantity_snapshot,status)
			SELECT gen_random_uuid(), clock_timestamp(), $1::uuid, x.item_id, x.quantity_on_hand, 'PENDING_COUNT' FROM store_inventory x WHERE x.store_id=$2::uuid AND x.quantity_on_hand > 0`, id, req.StoreID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return httpx.Conflict("There is no stock on hand to count in this store")
		}
		return audit.Record(r.Context(), tx, "STOCK_COUNT", id, "INITIATED", c.Email, "", "OPEN", "Initiated by "+c.Email+" for store "+req.StoreID)
	})
	if err != nil {
		return err
	}
	b, err := s.countJSON(r, id, false)
	if err != nil {
		return err
	}
	writeRaw(w, http.StatusCreated, b)
	return nil
}

type countLine struct {
	ID, Item, Status, CountStatus, StoreID string
	Snapshot                               decimal.Decimal
}

func lockCountLine(ctx context.Context, tx pgx.Tx, countID, lineID string) (*countLine, error) {
	l := &countLine{ID: lineID}
	var snap string
	err := tx.QueryRow(ctx, `SELECT l.item_id::text, l.status, k.status, k.store_id::text, l.system_quantity_snapshot::text FROM stock_count k JOIN stock_count_line l ON l.stock_count_id=k.id
		WHERE k.id=$1::uuid AND l.id=$2::uuid FOR UPDATE OF k, l`, countID, lineID).Scan(&l.Item, &l.Status, &l.CountStatus, &l.StoreID, &snap)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, httpx.NotFound("Line not found on this count")
	}
	l.Snapshot, _ = decimal.NewFromString(snap)
	return l, err
}

func completeIfResolved(ctx context.Context, tx pgx.Tx, countID string) error {
	_, err := tx.Exec(ctx, `UPDATE stock_count k SET status='COMPLETED', version=version+1 WHERE k.id=$1::uuid AND k.status='OPEN'
		AND NOT EXISTS (SELECT 1 FROM stock_count_line l WHERE l.stock_count_id=k.id AND l.status IN ('PENDING_COUNT','VARIANCE_REQUIRES_ACTION','RECOUNT_REQUIRED'))`, countID)
	return err
}

func (s *Server) countAction(w http.ResponseWriter, r *http.Request, fn func(ctx context.Context, tx pgx.Tx, c *security.Claims, st storeInfo, l *countLine) error) error {
	c, countID, lineID := claims(r), r.PathValue("countId"), r.PathValue("lineId")
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		l, err := lockCountLine(r.Context(), tx, countID, lineID)
		if err != nil {
			return err
		}
		st, err := getStoreInfo(r.Context(), tx, l.StoreID)
		if err != nil {
			return err
		}
		if !actsFor(c, st, security.PermCountsRun) {
			return httpx.Forbidden("You do not manage this store")
		}
		if err := fn(r.Context(), tx, c, st, l); err != nil {
			return err
		}
		return completeIfResolved(r.Context(), tx, countID)
	})
	if err != nil {
		return err
	}
	b, err := s.countJSON(r, countID, false)
	if err != nil {
		return err
	}
	writeRaw(w, http.StatusOK, b)
	return nil
}

func (s *Server) enterCount(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		PhysicalQuantity decimal.Decimal `json:"physicalQuantity"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if req.PhysicalQuantity.IsNegative() {
		return httpx.BadRequest("Physical quantity cannot be negative")
	}
	return s.countAction(w, r, func(ctx context.Context, tx pgx.Tx, c *security.Claims, st storeInfo, l *countLine) error {
		if l.Status == "ADJUSTMENT_RAISED" {
			return httpx.Conflict("An adjustment has already been raised for this line")
		}
		variance := req.PhysicalQuantity.Sub(l.Snapshot)
		status := "VARIANCE_REQUIRES_ACTION"
		if variance.IsZero() {
			status = "ZERO_VARIANCE_CONFIRMED"
		}
		if _, err := tx.Exec(ctx, `UPDATE stock_count_line SET physical_quantity=$2::numeric, variance_quantity=$3::numeric, status=$4 WHERE id=$1::uuid`, l.ID, req.PhysicalQuantity.String(), variance.String(), status); err != nil {
			return err
		}
		countID := r.PathValue("countId")
		if variance.IsZero() {
			if err := resolveCountDiscrepancy(ctx, tx, c.Sub, countID, l.Item, "Variance cleared by a recount"); err != nil {
				return err
			}
		} else {
			tag, err := tx.Exec(ctx, `UPDATE discrepancy SET received_quantity=$3::numeric WHERE stock_count_id=$1::uuid AND item_id=$2::uuid AND status <> 'RESOLVED'`, countID, l.Item, req.PhysicalQuantity.String())
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				if _, err := tx.Exec(ctx, `INSERT INTO discrepancy (id,created_at,item_id,dispatched_quantity,received_quantity,frozen_quantity,status,stock_count_id)
					VALUES (gen_random_uuid(),now(),$1::uuid,$2::numeric,$3::numeric,0,'OPEN',$4::uuid)`, l.Item, l.Snapshot.String(), req.PhysicalQuantity.String(), countID); err != nil {
					return err
				}
			}
		}
		return audit.Record(ctx, tx, "STOCK_COUNT", countID, "COUNT_ENTERED", c.Email, l.Status, status, "Entered physical count of "+req.PhysicalQuantity.String()+" for item "+l.Item)
	})
}

func (s *Server) flagRecount(w http.ResponseWriter, r *http.Request) error {
	return s.countAction(w, r, func(ctx context.Context, tx pgx.Tx, c *security.Claims, st storeInfo, l *countLine) error {
		if l.Status != "VARIANCE_REQUIRES_ACTION" && l.Status != "ZERO_VARIANCE_CONFIRMED" {
			return httpx.Conflict("Only a counted line can be sent for recount (status is %s)", l.Status)
		}
		if _, err := tx.Exec(ctx, `UPDATE stock_count_line SET status='RECOUNT_REQUIRED' WHERE id=$1::uuid`, l.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE stock_count SET status='OPEN', version=version+1 WHERE id=$1::uuid`, r.PathValue("countId")); err != nil {
			return err
		}
		return audit.Record(ctx, tx, "STOCK_COUNT", r.PathValue("countId"), "RECOUNT_FLAGGED", c.Email, l.Status, "RECOUNT_REQUIRED", "Flagged item "+l.Item+" for recount")
	})
}

func (s *Server) raiseCountAdjustment(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Notes string `json:"notes"`
	}
	if r.ContentLength != 0 {
		if err := httpx.Decode(w, r, &req); err != nil {
			return err
		}
	}
	return s.countAction(w, r, func(ctx context.Context, tx pgx.Tx, c *security.Claims, st storeInfo, l *countLine) error {
		if !c.Can(security.PermAdjustWrite, st.Site) {
			return httpx.Forbidden("You cannot raise adjustments for this store")
		}
		if l.Status == "PENDING_COUNT" || l.Status == "RECOUNT_REQUIRED" {
			return httpx.Unprocessable("Line has not been physically counted yet")
		}
		if l.Status != "VARIANCE_REQUIRES_ACTION" {
			return httpx.Conflict("This line has no variance to adjust (status is %s)", l.Status)
		}
		var phys string
		if err := tx.QueryRow(ctx, `SELECT physical_quantity::text FROM stock_count_line WHERE id=$1::uuid`, l.ID).Scan(&phys); err != nil {
			return err
		}
		after, _ := decimal.NewFromString(phys)
		notes := req.Notes
		if notes == "" {
			notes = "Raised from stock count " + r.PathValue("countId")
		}
		_, applied, err := s.raiseAdjustment(ctx, tx, c, l.StoreID, l.Item, "COUNT_VARIANCE", &l.Snapshot, &after, notes, l.ID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE stock_count_line SET status='ADJUSTMENT_RAISED' WHERE id=$1::uuid`, l.ID); err != nil {
			return err
		}
		if applied { // otherwise the discrepancy is closed when the adjustment is countersigned
			if err := resolveCountDiscrepancy(ctx, tx, c.Sub, r.PathValue("countId"), l.Item, "Resolved automatically — corrected via stock adjustment"); err != nil {
				return err
			}
		}
		return audit.Record(ctx, tx, "STOCK_COUNT", r.PathValue("countId"), "ADJUSTMENT_RAISED", c.Email, l.Status, "ADJUSTMENT_RAISED", "Raised adjustment for item "+l.Item+" due to variance")
	})
}

// ---------------------------------------------------------------- discrepancy resolution

func (s *Server) resolveDiscrepancy(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		ResolutionNotes string `json:"resolutionNotes"`
		Recovered       bool   `json:"recovered"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	if strings.TrimSpace(req.ResolutionNotes) == "" {
		return httpx.BadRequest("Resolution notes are required")
	}
	c, id := claims(r), r.PathValue("id")
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		var status, item, frozen string
		var countID, storeID *string
		if err := tx.QueryRow(r.Context(), `SELECT d.status, d.item_id::text, d.frozen_quantity::text, d.stock_count_id::text, COALESCE(g.store_id, mr.source_store_id, sr.store_id)::text
			FROM discrepancy d LEFT JOIN goods_received_note g ON g.id=d.grn_id LEFT JOIN receipt rc ON rc.id=d.receipt_id LEFT JOIN material_request mr ON mr.id=rc.material_request_id
			LEFT JOIN stock_return sr ON sr.id=d.stock_return_id WHERE d.id=$1::uuid FOR UPDATE OF d`, id).Scan(&status, &item, &frozen, &countID, &storeID); err != nil {
			return httpx.NotFound("Discrepancy not found")
		}
		if status == "RESOLVED" {
			return httpx.Conflict("This discrepancy is already resolved")
		}
		if err := db.Attribute(r.Context(), tx, "DISCREPANCY", id, c.Sub, "discrepancy_resolve"); err != nil {
			return err
		}
		how := "Written off"
		switch {
		case countID != nil:
			var raised bool
			if err := tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM stock_count_line WHERE stock_count_id=$1::uuid AND item_id=$2::uuid AND status='ADJUSTMENT_RAISED')`, *countID, item).Scan(&raised); err != nil {
				return err
			}
			if !raised {
				return httpx.Unprocessable("This discrepancy came from a stock count — raise a stock adjustment for the item on that count first, then it resolves automatically")
			}
			how = "Corrected via stock adjustment"
		default:
			fq, _ := decimal.NewFromString(frozen)
			if fq.IsPositive() {
				if storeID == nil {
					return httpx.Unprocessable("The store holding the frozen stock could not be determined")
				}
				if err := (inv{tx}).ReleaseFrozen(r.Context(), *storeID, item, fq, req.Recovered); err != nil {
					return err
				}
				if req.Recovered {
					how = "Recovered"
				}
			}
		}
		if _, err := tx.Exec(r.Context(), `UPDATE discrepancy SET status='RESOLVED', resolved_by_id=$2::uuid, resolved_at=now(), resolution_notes=$3, version=version+1 WHERE id=$1::uuid`, id, c.Sub, req.ResolutionNotes); err != nil {
			return err
		}
		if err := events.Publish(r.Context(), tx, "discrepancy.resolved", "DISCREPANCY", id, map[string]any{"how": how}); err != nil {
			return err
		}
		return audit.Record(r.Context(), tx, "DISCREPANCY", id, "RESOLVED", c.Email, status, "RESOLVED", "Resolved by "+c.Email+" ("+how+")")
	})
	if err != nil {
		return err
	}
	return s.getDiscrepancyAny(w, r, id)
}

func (s *Server) getDiscrepancyAny(w http.ResponseWriter, r *http.Request, id string) error {
	var b []byte
	if err := s.pool.QueryRow(r.Context(), `SELECT `+discJSON+`::text FROM `+discFrom+` WHERE d.id=$1::uuid`, id).Scan(&b); err != nil {
		return err
	}
	writeRaw(w, 200, b)
	return nil
}
