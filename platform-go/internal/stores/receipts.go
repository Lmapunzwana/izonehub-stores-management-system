package stores

import (
	"errors"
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

const receiptScope = `WHERE ($1 OR st.site_id::text = ANY($2::text[]))`

func (s *Server) listReceipts(w http.ResponseWriter, r *http.Request) error {
	page, size := httpx.PageParams(r)
	sc := scopeFor(claims(r), security.PermReceiptsRead)
	q := r.URL.Query()
	status := strings.ToUpper(q.Get("status"))
	const my = `my AS (SELECT id FROM store WHERE site_id::text = ANY($2::text[]))`
	const filter = `($1 OR e.store_id IN (SELECT id FROM my)) AND ($3 = '' OR e.status = $3)
		AND ($4 = '' OR EXISTS (SELECT 1 FROM expected_receipt_line x WHERE x.expected_receipt_id=e.id AND x.item_id::text=$4))`
	var total int
	if err := s.pool.QueryRow(r.Context(), `WITH `+my+` SELECT count(*) FROM expected_receipt e WHERE `+filter, sc.All, sc.Sites, status, q.Get("itemId")).Scan(&total); err != nil {
		return err
	}
	sel := strings.Replace(receiptSelect, "::text\n\tFROM", "::text, e.created_at, e.id\n\tFROM", 1)
	var b []byte
	if err := s.pool.QueryRow(r.Context(), `WITH `+my+`, pg AS (SELECT e.id FROM expected_receipt e WHERE `+filter+` ORDER BY e.created_at DESC, e.id DESC LIMIT $5 OFFSET $6)
		SELECT COALESCE(jsonb_agg(j::jsonb ORDER BY ts DESC, id DESC),'[]')::text FROM (`+sel+` JOIN pg ON pg.id = e.id) t(j, ts, id)`,
		sc.All, sc.Sites, status, q.Get("itemId"), size, page*size).Scan(&b); err != nil {
		return err
	}
	writeRaw(w, 200, pageJSON(b, total, page, size))
	return nil
}

func (s *Server) receiptJSON(r *http.Request, id string) ([]byte, error) {
	sc := scopeFor(claims(r), security.PermReceiptsRead)
	var b []byte
	err := s.pool.QueryRow(r.Context(), receiptSelect+receiptScope+` AND e.id=$3::uuid`, sc.All, sc.Sites, id).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, httpx.NotFound("Expected receipt not found")
	}
	return b, err
}

func (s *Server) getReceipt(w http.ResponseWriter, r *http.Request) error {
	b, err := s.receiptJSON(r, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeRaw(w, 200, b)
	return nil
}

func (s *Server) createReceipt(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		StoreID      string `json:"storeId"`
		SupplierName string `json:"supplierName"`
		ExpectedDate string `json:"expectedDate"`
		Lines        []struct {
			ItemID           string          `json:"itemId"`
			ExpectedQuantity decimal.Decimal `json:"expectedQuantity"`
		} `json:"lines"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	req.SupplierName = strings.TrimSpace(req.SupplierName)
	if req.SupplierName == "" || req.ExpectedDate == "" || len(req.Lines) == 0 {
		return httpx.BadRequest("storeId, supplierName, expectedDate and at least one line are required")
	}
	c, id := claims(r), ids.NewUUID()
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		st, err := getStoreInfo(r.Context(), tx, req.StoreID)
		if err != nil {
			return err
		}
		if !c.Can(security.PermReceiptsWrite, st.Site) {
			return httpx.Forbidden("You cannot create receipts for that store")
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO expected_receipt (id,created_at,store_id,supplier_name,expected_date,status,created_by_id)
			VALUES ($1::uuid,now(),$2::uuid,$3,$4::date,'AWAITING_GRN',$5::uuid)`, id, req.StoreID, req.SupplierName, req.ExpectedDate, c.Sub); err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, l := range req.Lines {
			if seen[l.ItemID] {
				return httpx.BadRequest("Duplicate item in lines")
			}
			seen[l.ItemID] = true
			if !l.ExpectedQuantity.IsPositive() {
				return httpx.BadRequest("Expected quantity must be positive")
			}
			if _, err := tx.Exec(r.Context(), `INSERT INTO expected_receipt_line (id,created_at,expected_receipt_id,item_id,expected_quantity,received_quantity,condition)
				VALUES (gen_random_uuid(),clock_timestamp(),$1::uuid,$2::uuid,$3::numeric,0,'GOOD')`, id, l.ItemID, l.ExpectedQuantity.String()); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return httpx.BadRequest("Item not found")
				}
				return err
			}
		}
		return audit.Record(r.Context(), tx, "EXPECTED_RECEIPT", id, "CREATED", c.Email, "", "AWAITING_GRN",
			c.Email+" created expected receipt from supplier '"+req.SupplierName+"'")
	})
	if err != nil {
		return err
	}
	b, err := s.receiptJSON(r, id)
	if err != nil {
		return err
	}
	writeRaw(w, 201, b)
	return nil
}

type receiptRow struct {
	Status string
	Store  storeInfo
}

func lockReceipt(r *http.Request, tx pgx.Tx, id string) (receiptRow, error) {
	var rr receiptRow
	err := tx.QueryRow(r.Context(), `SELECT e.status, st.id::text, st.site_id::text, st.type, st.active, st.closing FROM expected_receipt e
		JOIN store st ON st.id=e.store_id WHERE e.id=$1::uuid FOR UPDATE OF e`, id).Scan(&rr.Status, &rr.Store.ID, &rr.Store.Site, &rr.Store.Type, &rr.Store.Active, &rr.Store.Closing)
	if errors.Is(err, pgx.ErrNoRows) {
		return rr, httpx.NotFound("Expected receipt not found")
	}
	return rr, err
}

func (s *Server) patchReceiptStatus(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Status string `json:"status"`
	}
	if err := httpx.Decode(w, r, &req); err != nil {
		return err
	}
	ns, c, id := strings.ToUpper(strings.TrimSpace(req.Status)), claims(r), r.PathValue("id")
	switch ns {
	case "DRAFT", "SUBMITTED", "SUPPLIER_CONFIRMED", "IN_TRANSIT", "DELAYED", "CANCELLED", "AWAITING_GRN":
	case "COMPLETED", "PARTIALLY_RECEIVED":
		return httpx.Forbidden("Only warehouse staff can mark goods as received")
	default:
		return httpx.BadRequest("Invalid status value")
	}
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		rr, err := lockReceipt(r, tx, id)
		if err != nil {
			return err
		}
		if !c.Can(security.PermReceiptsWrite, rr.Store.Site) {
			return httpx.Forbidden("You cannot change receipts for that store")
		}
		if rr.Status == "COMPLETED" || rr.Status == "PARTIALLY_RECEIVED" {
			return httpx.Conflict("Cannot change status of a receipt that has already been partially or fully received")
		}
		if _, err := tx.Exec(r.Context(), `UPDATE expected_receipt SET status=$2, version=version+1 WHERE id=$1::uuid`, id, ns); err != nil {
			return err
		}
		return audit.Record(r.Context(), tx, "EXPECTED_RECEIPT", id, "STATUS_UPDATED", c.Email, rr.Status, ns, "Status updated to "+ns+" by "+c.Email)
	})
	if err != nil {
		return err
	}
	b, err := s.receiptJSON(r, id)
	if err != nil {
		return err
	}
	writeRaw(w, 200, b)
	return nil
}

type confirmLine struct {
	LineID           string          `json:"lineId"`
	ReceivedQuantity decimal.Decimal `json:"receivedQuantity"`
	Condition        string          `json:"condition"`
}

// confirmReceipt books goods in. The receipt row is locked and its status checked first, so confirming twice
// (double click, retry, replay) returns 409 instead of adding stock again.
func (s *Server) confirmReceipt(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Lines []confirmLine `json:"lines"`
	}
	if r.ContentLength != 0 {
		if err := httpx.Decode(w, r, &req); err != nil {
			return err
		}
	}
	c, id, grnID := claims(r), r.PathValue("id"), ids.NewUUID()
	var out []byte
	err := db.Tx(r.Context(), s.pool, func(tx pgx.Tx) error {
		rr, err := lockReceipt(r, tx, id)
		if err != nil {
			return err
		}
		if !c.Can(security.PermReceiptsConfirm, rr.Store.Site) {
			return httpx.Forbidden("You cannot confirm receipts for that store")
		}
		switch rr.Status {
		case "COMPLETED", "PARTIALLY_RECEIVED":
			return httpx.Conflict("This receipt has already been confirmed")
		case "CANCELLED", "DRAFT":
			return httpx.Conflict("A %s receipt cannot be confirmed", strings.ToLower(rr.Status))
		}
		type line struct {
			id, item      string
			expected, got decimal.Decimal
			condition     string
		}
		rows, err := tx.Query(r.Context(), `SELECT id::text, item_id::text, expected_quantity::text FROM expected_receipt_line
			WHERE expected_receipt_id=$1::uuid ORDER BY item_id`, id)
		if err != nil {
			return err
		}
		var lines []line
		for rows.Next() {
			var l line
			var e string
			if err := rows.Scan(&l.id, &l.item, &e); err != nil {
				return err
			}
			l.expected, _ = decimal.NewFromString(e)
			l.got, l.condition = l.expected, "GOOD"
			lines = append(lines, l)
		}
		rows.Close()
		if len(lines) == 0 {
			return httpx.Conflict("Receipt has no lines")
		}
		over := map[string]confirmLine{}
		for _, o := range req.Lines {
			over[o.LineID] = o
		}
		for _, o := range req.Lines {
			found := false
			for _, l := range lines {
				found = found || l.id == o.LineID
			}
			if !found {
				return httpx.BadRequest("Unknown line %s", o.LineID)
			}
		}
		hasVariance := false
		for i := range lines {
			if o, ok := over[lines[i].id]; ok {
				cond := strings.ToUpper(strings.TrimSpace(o.Condition))
				if cond != "GOOD" && cond != "DAMAGED" && cond != "SHORT" {
					return httpx.BadRequest("Condition must be GOOD, DAMAGED or SHORT")
				}
				if o.ReceivedQuantity.IsNegative() {
					return httpx.BadRequest("Received quantity cannot be negative")
				}
				lines[i].got, lines[i].condition = o.ReceivedQuantity, cond
			}
			l := lines[i]
			hasVariance = hasVariance || l.condition != "GOOD" || !l.got.Equal(l.expected)
			if _, err := tx.Exec(r.Context(), `UPDATE expected_receipt_line SET received_quantity=$2::numeric, condition=$3 WHERE id=$1::uuid`, l.id, l.got.String(), l.condition); err != nil {
				return err
			}
		}
		if err := db.Attribute(r.Context(), tx, "GRN", grnID, c.Sub, "grn_confirm"); err != nil {
			return err
		}
		o := inv{tx}
		for _, l := range lines { // already ordered by item id: consistent lock order across concurrent receipts
			if !l.got.IsPositive() {
				continue
			}
			if l.condition != "DAMAGED" { // GOOD, and the received part of a SHORT delivery, is usable stock
				// Only the quantity that was ordered becomes usable. Anything above it is quarantined below
				// (frozen) until someone decides whether it is kept or returned.
				usable := decimal.Min(l.got, l.expected)
				if !usable.IsPositive() {
					continue
				}
				err = o.Receive(r.Context(), rr.Store.ID, l.item, usable)
			} else {
				err = o.ReceiveDamaged(r.Context(), rr.Store.ID, l.item, l.got)
			}
			if err != nil {
				return err
			}
		}
		newStatus, grnStatus := "COMPLETED", "CLEAN"
		if hasVariance {
			newStatus, grnStatus = "PARTIALLY_RECEIVED", "VARIANCE"
		}
		if _, err := tx.Exec(r.Context(), `UPDATE expected_receipt SET status=$2, version=version+1 WHERE id=$1::uuid`, id, newStatus); err != nil {
			return err
		}
		ref := "GRN-" + strings.ToUpper(id[:8])
		if _, err := tx.Exec(r.Context(), `INSERT INTO goods_received_note (id,created_at,reference_number,expected_receipt_id,store_id,received_by_id,received_at,status)
			VALUES ($1::uuid,now(),$2,$3::uuid,$4::uuid,$5::uuid,now(),$6)`, grnID, ref, id, rr.Store.ID, c.Sub, grnStatus); err != nil {
			return err
		}
		for _, l := range lines {
			// Shortage: the missing units are held as a pending claim (Java behaviour, kept).
			// Over-delivery: the surplus physically arrived but was NOT made usable above, so it lands in frozen here.
			v := l.expected.Sub(l.got).Abs()
			if !v.IsPositive() { // a fully damaged delivery of the expected size has no quantity variance to freeze
				continue
			}
			if err := o.FreezeGrnVariance(r.Context(), rr.Store.ID, l.item, v); err != nil {
				return err
			}
			if _, err := tx.Exec(r.Context(), `INSERT INTO discrepancy (id,created_at,item_id,dispatched_quantity,received_quantity,frozen_quantity,status,grn_id)
				VALUES (gen_random_uuid(),now(),$1::uuid,$2::numeric,$3::numeric,$4::numeric,'OPEN',$5::uuid)`, l.item, l.expected.String(), l.got.String(), v.String(), grnID); err != nil {
				return err
			}
		}
		if hasVariance {
			if err := notifyUsers(r.Context(), tx, centralManagers(r.Context(), tx, ""), "GRN_VARIANCE", "Stores System — GRN variance", "GRN variance on "+ref); err != nil {
				return err
			}
		}
		if err := events.Publish(r.Context(), tx, "grn.confirmed", "GRN", grnID, map[string]any{"receiptId": id, "reference": ref, "status": grnStatus}); err != nil {
			return err
		}
		if err := audit.Record(r.Context(), tx, "GRN", grnID, "CONFIRMED", c.Email, rr.Status, newStatus, c.Email+" confirmed GRN "+ref); err != nil {
			return err
		}
		return tx.QueryRow(r.Context(), `SELECT jsonb_build_object('id',g.id,'createdAt',g.created_at,'referenceNumber',g.reference_number,'status',g.status,
			'receivedAt',g.received_at,'expectedReceiptId',g.expected_receipt_id,'store',jsonb_build_object('id',st.id,'name',st.name))::text
			FROM goods_received_note g JOIN store st ON st.id=g.store_id WHERE g.id=$1::uuid`, grnID).Scan(&out)
	})
	if err != nil {
		return err
	}
	writeRaw(w, 200, out)
	return nil
}

var _ = sort.Strings
