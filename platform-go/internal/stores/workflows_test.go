package stores

import (
	"encoding/json"
	"testing"

	"github.com/izonehub/platform/internal/platform/security"
)

func (e *env) onHandOf(store, item string) string { return e.bal(store, item)[0] }

type cast struct {
	e                     *env
	central, siteA, siteB string
	item, item2           string
	tokAdmin, tokCentral  string
	tokA, tokB            string
	mgrA, mgrB            string
	project               string
}

func newCast(t *testing.T) *cast {
	e := newEnv(t)
	c := &cast{e: e}
	c.central, c.siteA, c.siteB = e.store("Central", "CENTRAL"), e.store("Site A", "SITE"), e.store("Site B", "SITE")
	c.item, c.item2 = e.item("BOLT"), e.item("NUT")
	_, c.tokAdmin = e.user("admin@x.com", grant(security.RoleAdmin, "*"))
	_, c.tokCentral = e.user("central@x.com", grant(security.RoleCentral, "*"))
	c.mgrA, c.tokA = e.user("a@x.com", grant(security.RoleSite, c.siteA))
	c.mgrB, c.tokB = e.user("b@x.com", grant(security.RoleSite, c.siteB))
	c.project = e.project(c.siteA)
	return c
}

func (c *cast) id(m map[string]any) string { return m["id"].(string) }

// ---------------------------------------------------------------- issue vouchers and returns

func TestIssueVoucherReturnCycleKeepsEveryUnitAccountedFor(t *testing.T) {
	c := newCast(t)
	e := c.e
	e.stock(c.siteA, c.item, 20)
	body := map[string]any{"storeId": c.siteA, "projectId": c.project, "lines": []map[string]any{{"itemId": c.item, "issuedQuantity": 10}}}
	if code := e.do(c.tokB, "POST", "/api/material-issue-vouchers", body).Code; code != 403 {
		t.Fatalf("site B must not issue from site A: %d", code)
	}
	miv := e.mustOK(e.do(c.tokA, "POST", "/api/material-issue-vouchers", body), 201)
	if b := e.bal(c.siteA, c.item); b[0] != "10" || b[2] != "10" {
		t.Fatalf("issued stock leaves usable and is outstanding with the project: %v", b)
	}
	if code := e.do(c.tokA, "POST", "/api/material-issue-vouchers", map[string]any{"storeId": c.siteA, "projectId": c.project, "lines": []map[string]any{{"itemId": c.item, "issuedQuantity": 11}}}).Code; code != 422 {
		t.Fatalf("cannot issue more than is available: %d", code)
	}
	id := c.id(miv)
	line := func(q int, cond string) map[string]any {
		return map[string]any{"lines": []map[string]any{{"itemId": c.item, "quantity": q, "condition": cond}}}
	}
	if code := e.do(c.tokA, "POST", "/api/material-issue-vouchers/"+id+"/returns", line(11, "SERVICEABLE")).Code; code != 422 {
		t.Fatalf("cannot return more than was issued: %d", code)
	}
	ret := e.mustOK(e.do(c.tokA, "POST", "/api/material-issue-vouchers/"+id+"/returns", line(6, "SERVICEABLE")), 201)
	if b := e.bal(c.siteA, c.item); b[0] != "10" || b[2] != "10" {
		t.Fatalf("a pending return moves no stock: %v", b)
	}
	if code := e.do(c.tokA, "POST", "/api/material-issue-vouchers/"+id+"/returns", line(5, "SERVICEABLE")).Code; code != 422 {
		t.Fatalf("pending returns count against what can still be returned (6 pending of 10): %d", code)
	}
	if code := e.do(c.tokA, "POST", "/api/returns/"+c.id(ret)+"/confirm", nil).Code; code != 403 {
		t.Fatalf("only Central confirms a return: %d", code)
	}
	e.mustOK(e.do(c.tokCentral, "POST", "/api/returns/"+c.id(ret)+"/confirm", map[string]any{"lines": []map[string]any{{"itemId": c.item, "receivedQuantity": 5}}}), 200)
	if b := e.bal(c.siteA, c.item); b[0] != "15" || b[2] != "4" || b[3] != "1" { // 5 back in stock, 1 missing and frozen, 4 still out
		t.Fatalf("after confirming 5 of 6: on_hand/transit/frozen = %v", b)
	}
	if code := e.do(c.tokCentral, "POST", "/api/returns/"+c.id(ret)+"/confirm", nil).Code; code != 409 {
		t.Fatalf("confirming twice: %d", code)
	}
	if st := e.scalar(`SELECT status FROM material_issue_voucher WHERE id=$1::uuid`, id); st != "PARTIALLY_RETURNED" {
		t.Fatalf("voucher status %s", st)
	}
	if n := e.scalar(`SELECT count(*)::text FROM discrepancy WHERE stock_return_id IS NOT NULL AND frozen_quantity = 1`); n != "1" {
		t.Fatal("the missing unit must raise a discrepancy")
	}
	closed := e.mustOK(e.do(c.tokA, "POST", "/api/material-issue-vouchers/"+id+"/close", nil), 200)
	if closed["status"] != "CLOSED" {
		t.Fatalf("%v", closed["status"])
	}
	if b := e.bal(c.siteA, c.item); b[2] != "0" {
		t.Fatalf("outstanding issued stock is settled as consumed: %v", b)
	}
	if v := e.scalar(`SELECT quantity_consumed::float8::text FROM store_inventory WHERE store_id=$1::uuid`, c.siteA); v != "4" {
		t.Fatalf("consumed %s", v)
	}
	var page struct{ Content []map[string]any }
	_ = json.Unmarshal(e.do(c.tokB, "GET", "/api/material-issue-vouchers", nil).Body.Bytes(), &page)
	if len(page.Content) != 0 {
		t.Fatal("site B must not see site A's vouchers")
	}
	e.assertNoDrift()
}

func TestStandaloneReturnGoesSiteToCentralAndFinishesAStoreClosure(t *testing.T) {
	c := newCast(t)
	e := c.e
	e.stock(c.siteA, c.item, 10)
	ret := e.mustOK(e.do(c.tokA, "POST", "/api/returns", map[string]any{"storeId": c.siteA, "lines": []map[string]any{{"itemId": c.item, "quantity": 10, "condition": "SERVICEABLE"}}}), 201)
	if b := e.bal(c.siteA, c.item); b[0] != "0" || b[2] != "10" {
		t.Fatalf("a standalone return puts the stock in transit at the site: %v", b)
	}
	if code := e.do(c.tokA, "POST", "/api/returns", map[string]any{"storeId": c.siteB, "lines": []map[string]any{{"itemId": c.item, "quantity": 1, "condition": "SERVICEABLE"}}}).Code; code != 403 {
		t.Fatalf("returning from a store you do not manage: %d", code)
	}
	if code := e.do(c.tokCentral, "POST", "/api/returns", map[string]any{"storeId": c.central, "lines": []map[string]any{{"itemId": c.item, "quantity": 1, "condition": "SERVICEABLE"}}}).Code; code != 400 {
		t.Fatalf("Central cannot return to itself: %d", code)
	}
	e.exec(`UPDATE store SET closing=true WHERE id=$1::uuid`, c.siteA) // a closure waiting for this return
	e.mustOK(e.do(c.tokCentral, "POST", "/api/returns/"+c.id(ret)+"/confirm", nil), 200)
	if b := e.bal(c.central, c.item); b[0] != "10" {
		t.Fatalf("central received the stock: %v", b)
	}
	if b := e.bal(c.siteA, c.item); b[2] != "0" {
		t.Fatalf("site transit cleared: %v", b)
	}
	if act := e.scalar(`SELECT active::text||'/'||closing::text FROM store WHERE id=$1::uuid`, c.siteA); act != "false/false" {
		t.Fatalf("with its stock returned and nothing pending, the closing store is now closed: %s", act)
	}
	e.assertNoDrift()
}

func TestReturnAgainstAReceivedRequestIsLimitedToWhatWasReceived(t *testing.T) {
	c := newCast(t)
	e := c.e
	e.stock(c.central, c.item, 100)
	id := e.draft(c.siteA, c.central, c.project, c.mgrA, c.item, 20)
	e.mustOK(e.do(c.tokA, "POST", "/api/material-requests/"+id+"/submit", nil), 200)
	e.mustOK(e.do(c.tokCentral, "POST", "/api/material-requests/"+id+"/approve", map[string]any{"quantities": []int{20}}), 200)
	body := map[string]any{"lines": []map[string]any{{"itemId": c.item, "quantity": 5, "condition": "SERVICEABLE"}}}
	if code := e.do(c.tokA, "POST", "/api/material-requests/"+id+"/returns", body).Code; code != 409 {
		t.Fatalf("an unreceived request cannot be returned against: %d", code)
	}
	e.mustOK(e.do(c.tokCentral, "POST", "/api/material-requests/"+id+"/dispatch", map[string]any{"collectorName": "T", "collectorEmployeeId": "E"}), 200)
	e.mustOK(e.do(c.tokA, "POST", "/api/material-requests/"+id+"/receive", nil), 200)
	if code := e.do(c.tokB, "POST", "/api/material-requests/"+id+"/returns", body).Code; code != 403 {
		t.Fatalf("only the receiving store returns: %d", code)
	}
	ret := e.mustOK(e.do(c.tokA, "POST", "/api/material-requests/"+id+"/returns", map[string]any{"lines": []map[string]any{{"itemId": c.item, "quantity": 12, "condition": "SERVICEABLE"}}}), 201)
	if ret["status"] != "IN_TRANSIT" {
		t.Fatalf("the return travels as a dispatched request: %v", ret["status"])
	}
	if b := e.bal(c.siteA, c.item); b[0] != "8" || b[2] != "12" {
		t.Fatalf("site A after sending 12 of its 20 back: %v", b)
	}
	if code := e.do(c.tokA, "POST", "/api/material-requests/"+id+"/returns", map[string]any{"lines": []map[string]any{{"itemId": c.item, "quantity": 9, "condition": "SERVICEABLE"}}}).Code; code != 422 {
		t.Fatalf("only 8 of the 20 received are left to return, 9 must be refused: %d", code)
	}
	e.mustOK(e.do(c.tokCentral, "POST", "/api/material-requests/"+c.id(ret)+"/receive", nil), 200)
	if b := e.bal(c.central, c.item); b[0] != "92" { // 100 - 20 sent + 12 back
		t.Fatalf("central after the return: %v", b)
	}
	sr := e.mustOK(e.do(c.tokA, "POST", "/api/material-requests/standalone-return", map[string]any{"requestingStoreId": c.central, "sourceStoreId": c.siteA, "projectId": c.project,
		"lines": []map[string]any{{"itemId": c.item, "requestedQuantity": 3}}}), 201)
	if sr["status"] != "IN_TRANSIT" {
		t.Fatalf("%v", sr["status"])
	}
	if code := e.do(c.tokA, "POST", "/api/material-requests/standalone-return", map[string]any{"requestingStoreId": c.siteB, "sourceStoreId": c.siteA, "projectId": c.project,
		"lines": []map[string]any{{"itemId": c.item, "requestedQuantity": 1}}}).Code; code != 400 {
		t.Fatalf("a standalone return must go to the central store: %d", code)
	}
	e.assertNoDrift()
}

// ---------------------------------------------------------------- adjustments

func TestAdjustmentChangesStockOnlyAfterTheRequiredCountersignature(t *testing.T) {
	c := newCast(t)
	e := c.e
	e.stock(c.siteA, c.item, 5)
	req := map[string]any{"storeId": c.siteA, "itemId": c.item, "reasonCode": "FOUND_ITEM", "quantityAfter": 8, "notes": "found on shelf", "countersignatureThreshold": 1000}
	adj := e.mustOK(e.do(c.tokA, "POST", "/api/stock-adjustments", req), 201)
	if adj["status"] != "PENDING_COUNTERSIGNATURE" || adj["requiresCountersignature"] != true {
		t.Fatalf("with the default threshold of 0 the caller's own threshold must be ignored: %v", adj)
	}
	if b := e.bal(c.siteA, c.item); b[0] != "5" {
		t.Fatalf("stock must not change before countersignature: %v", b)
	}
	if code := e.do(c.tokA, "POST", "/api/stock-adjustments/"+c.id(adj)+"/countersign", nil).Code; code != 403 {
		t.Fatalf("a site manager cannot countersign: %d", code)
	}
	if code := e.do(c.tokB, "POST", "/api/stock-adjustments", map[string]any{"storeId": c.siteA, "itemId": c.item, "reasonCode": "FOUND_ITEM", "quantityAfter": 9}).Code; code != 403 {
		t.Fatalf("site B must not adjust site A: %d", code)
	}
	done := e.mustOK(e.do(c.tokCentral, "POST", "/api/stock-adjustments/"+c.id(adj)+"/countersign", nil), 200)
	if done["status"] != "APPLIED" || done["countersigned"] != true {
		t.Fatalf("%v", done)
	}
	if b := e.bal(c.siteA, c.item); b[0] != "8" {
		t.Fatalf("the countersigned adjustment is applied: %v", b)
	}
	if code := e.do(c.tokCentral, "POST", "/api/stock-adjustments/"+c.id(adj)+"/countersign", nil).Code; code != 409 {
		t.Fatalf("countersigning twice: %d", code)
	}
	if code := e.do(c.tokCentral, "PUT", "/api/settings", map[string]any{"adjustmentCountersignThreshold": 10}).Code; code != 403 {
		t.Fatalf("only an administrator changes the threshold: %d", code)
	}
	e.mustOK(e.do(c.tokAdmin, "PUT", "/api/settings", map[string]any{"adjustmentCountersignThreshold": 10}), 200)
	small := e.mustOK(e.do(c.tokA, "POST", "/api/stock-adjustments", map[string]any{"storeId": c.siteA, "itemId": c.item, "reasonCode": "COUNT_VARIANCE", "quantityAfter": 6}), 201)
	if small["status"] != "APPLIED" {
		t.Fatalf("a change within the threshold applies at once: %v", small["status"])
	}
	if b := e.bal(c.siteA, c.item); b[0] != "6" {
		t.Fatalf("%v", b)
	}
	// stock reserved for a request cannot be adjusted away
	e.stock(c.central, c.item2, 10)
	rq := e.draft(c.siteA, c.central, c.project, c.mgrA, c.item2, 6)
	e.mustOK(e.do(c.tokA, "POST", "/api/material-requests/"+rq+"/submit", nil), 200)
	if code := e.do(c.tokCentral, "POST", "/api/stock-adjustments", map[string]any{"storeId": c.central, "itemId": c.item2, "reasonCode": "DAMAGE_WRITEOFF", "quantityAfter": 3}).Code; code != 422 {
		t.Fatalf("cannot reduce usable stock below the reserved 6: %d", code)
	}
	if code := e.do(c.tokA, "POST", "/api/stock-adjustments", map[string]any{"storeId": c.siteA, "itemId": c.item, "reasonCode": "BOGUS", "quantityAfter": 1}).Code; code != 400 {
		t.Fatalf("unknown reason: %d", code)
	}
	if code := e.do(c.tokA, "POST", "/api/stock-adjustments", map[string]any{"storeId": c.siteA, "itemId": c.item, "reasonCode": "FOUND_ITEM", "quantityAfter": 6}).Code; code != 400 {
		t.Fatalf("an adjustment that changes nothing: %d", code)
	}
	var page struct{ Content []map[string]any }
	_ = json.Unmarshal(e.do(c.tokCentral, "GET", "/api/stock-adjustments?pendingCountersignature=true", nil).Body.Bytes(), &page)
	if len(page.Content) != 0 {
		t.Fatalf("nothing is pending now: %d", len(page.Content))
	}
	e.assertNoDrift()
}

// ---------------------------------------------------------------- stock counts

func TestStockCountFromSnapshotToCorrectedStockAndResolvedDiscrepancy(t *testing.T) {
	c := newCast(t)
	e := c.e
	e.stock(c.siteA, c.item, 5)
	e.stock(c.siteA, c.item2, 7)
	if code := e.do(c.tokB, "POST", "/api/stock-counts", map[string]any{"storeId": c.siteA}).Code; code != 403 {
		t.Fatalf("site B counting A's store: %d", code)
	}
	cnt := e.mustOK(e.do(c.tokA, "POST", "/api/stock-counts", map[string]any{"storeId": c.siteA}), 201)
	if n := len(cnt["lines"].([]any)); n != 2 {
		t.Fatalf("a snapshot line per stocked item: %d", n)
	}
	if code := e.do(c.tokA, "POST", "/api/stock-counts", map[string]any{"storeId": c.siteA}).Code; code != 409 {
		t.Fatalf("one open count per store: %d", code)
	}
	lineFor := func(item string) string {
		for _, l := range e.mustOK(e.do(c.tokA, "GET", "/api/stock-counts/"+c.id(cnt), nil), 200)["lines"].([]any) {
			m := l.(map[string]any)
			if m["item"].(map[string]any)["id"] == item {
				return m["id"].(string)
			}
		}
		return ""
	}
	l1, l2 := lineFor(c.item), lineFor(c.item2)
	path := func(l string) string { return "/api/stock-counts/" + c.id(cnt) + "/lines/" + l }
	if code := e.do(c.tokA, "POST", path(l1)+"/adjustment", nil).Code; code != 422 {
		t.Fatalf("an uncounted line cannot be adjusted: %d", code)
	}
	e.mustOK(e.do(c.tokA, "PUT", path(l2), map[string]any{"physicalQuantity": 7}), 200)
	got := e.mustOK(e.do(c.tokA, "PUT", path(l1), map[string]any{"physicalQuantity": 3}), 200)
	if got["status"] != "OPEN" {
		t.Fatalf("still open: %v", got["status"])
	}
	if n := e.scalar(`SELECT count(*)::text FROM discrepancy WHERE stock_count_id=$1::uuid AND status='OPEN'`, c.id(cnt)); n != "1" {
		t.Fatalf("the variance raises exactly one discrepancy: %s", n)
	}
	dID := e.scalar(`SELECT id::text FROM discrepancy WHERE stock_count_id=$1::uuid`, c.id(cnt))
	if code := e.do(c.tokCentral, "POST", "/api/discrepancies/"+dID+"/resolve", map[string]any{"resolutionNotes": "x"}).Code; code != 422 {
		t.Fatalf("a count discrepancy cannot be resolved before the stock is corrected: %d", code)
	}
	adj := e.mustOK(e.do(c.tokA, "POST", path(l1)+"/adjustment", map[string]any{"notes": "short by 2"}), 200)
	if adj["status"] != "COMPLETED" {
		t.Fatalf("every line is now resolved so the count completes: %v", adj["status"])
	}
	if b := e.bal(c.siteA, c.item); b[0] != "5" {
		t.Fatalf("the adjustment waits for countersignature: %v", b)
	}
	if st := e.scalar(`SELECT status FROM discrepancy WHERE id=$1::uuid`, dID); st != "OPEN" {
		t.Fatalf("the discrepancy stays open until the stock is corrected: %s", st)
	}
	adjID := e.scalar(`SELECT id::text FROM stock_adjustment WHERE source_count_line_id=$1::uuid`, l1)
	e.mustOK(e.do(c.tokCentral, "POST", "/api/stock-adjustments/"+adjID+"/countersign", nil), 200)
	if b := e.bal(c.siteA, c.item); b[0] != "3" {
		t.Fatalf("stock corrected to the physical count: %v", b)
	}
	if st := e.scalar(`SELECT status FROM discrepancy WHERE id=$1::uuid`, dID); st != "RESOLVED" {
		t.Fatalf("countersigning resolves the discrepancy: %s", st)
	}
	e.assertNoDrift()
}

func TestRecountClearsAVarianceThatWasAMiscount(t *testing.T) {
	c := newCast(t)
	e := c.e
	e.stock(c.siteA, c.item, 5)
	cnt := e.mustOK(e.do(c.tokA, "POST", "/api/stock-counts", map[string]any{"storeId": c.siteA}), 201)
	line := cnt["lines"].([]any)[0].(map[string]any)["id"].(string)
	p := "/api/stock-counts/" + c.id(cnt) + "/lines/" + line
	e.mustOK(e.do(c.tokA, "PUT", p, map[string]any{"physicalQuantity": 9}), 200)
	rc := e.mustOK(e.do(c.tokA, "POST", p+"/recount", nil), 200)
	if rc["status"] != "OPEN" {
		t.Fatalf("%v", rc["status"])
	}
	done := e.mustOK(e.do(c.tokA, "PUT", p, map[string]any{"physicalQuantity": 5}), 200)
	if done["status"] != "COMPLETED" {
		t.Fatalf("a recount that agrees with the system completes the count: %v", done["status"])
	}
	if st := e.scalar(`SELECT status FROM discrepancy WHERE stock_count_id=$1::uuid`, c.id(cnt)); st != "RESOLVED" {
		t.Fatalf("the miscount's discrepancy is cleared: %s", st)
	}
	if code := e.do(c.tokA, "PUT", "/api/stock-counts/"+c.id(cnt)+"/lines/"+line, map[string]any{"physicalQuantity": -1}).Code; code != 400 {
		t.Fatalf("negative count: %d", code)
	}
}

// ---------------------------------------------------------------- discrepancy resolution

func TestResolvingAnOverDeliveryEitherKeepsOrWritesOffTheFrozenSurplus(t *testing.T) {
	c := newCast(t)
	e := c.e
	receive := func(item string) string {
		r := e.mustOK(e.do(c.tokAdmin, "POST", "/api/expected-receipts", map[string]any{"storeId": c.central, "supplierName": "ACME", "expectedDate": "2026-12-01",
			"lines": []map[string]any{{"itemId": item, "expectedQuantity": 10}}}), 201)
		line := r["lines"].([]any)[0].(map[string]any)["id"].(string)
		e.mustOK(e.do(c.tokAdmin, "POST", "/api/expected-receipts/"+c.id(r)+"/confirm", map[string]any{"lines": []map[string]any{{"lineId": line, "receivedQuantity": 12, "condition": "GOOD"}}}), 200)
		return e.scalar(`SELECT d.id::text FROM discrepancy d WHERE d.item_id=$1::uuid`, item)
	}
	keep, drop := receive(c.item), receive(c.item2)
	if b := e.bal(c.central, c.item); b[0] != "10" || b[3] != "2" {
		t.Fatalf("surplus quarantined: %v", b)
	}
	if code := e.do(c.tokCentral, "POST", "/api/discrepancies/"+keep+"/resolve", map[string]any{"resolutionNotes": "  "}).Code; code != 400 {
		t.Fatalf("notes are required: %d", code)
	}
	if code := e.do(c.tokA, "POST", "/api/discrepancies/"+keep+"/resolve", map[string]any{"resolutionNotes": "x"}).Code; code != 403 {
		t.Fatalf("site managers cannot resolve: %d", code)
	}
	e.mustOK(e.do(c.tokCentral, "POST", "/api/discrepancies/"+keep+"/resolve", map[string]any{"resolutionNotes": "supplier confirmed the bonus units", "recovered": true}), 200)
	if b := e.bal(c.central, c.item); b[0] != "12" || b[3] != "0" {
		t.Fatalf("kept: the surplus becomes usable: %v", b)
	}
	e.mustOK(e.do(c.tokCentral, "POST", "/api/discrepancies/"+drop+"/resolve", map[string]any{"resolutionNotes": "returned to supplier", "recovered": false}), 200)
	if b := e.bal(c.central, c.item2); b[0] != "10" || b[3] != "0" {
		t.Fatalf("written off: the surplus leaves stock: %v", b)
	}
	if code := e.do(c.tokCentral, "POST", "/api/discrepancies/"+keep+"/resolve", map[string]any{"resolutionNotes": "again"}).Code; code != 409 {
		t.Fatalf("resolving twice: %d", code)
	}
	e.assertNoDrift()
}

func TestResolvingATransferShortageReleasesTheStockFrozenAtTheSource(t *testing.T) {
	c := newCast(t)
	e := c.e
	e.stock(c.central, c.item, 50)
	id := e.draft(c.siteA, c.central, c.project, c.mgrA, c.item, 10)
	e.mustOK(e.do(c.tokA, "POST", "/api/material-requests/"+id+"/submit", nil), 200)
	e.mustOK(e.do(c.tokCentral, "POST", "/api/material-requests/"+id+"/approve", nil), 200)
	e.mustOK(e.do(c.tokCentral, "POST", "/api/material-requests/"+id+"/dispatch", map[string]any{"collectorName": "T", "collectorEmployeeId": "E"}), 200)
	e.mustOK(e.do(c.tokA, "POST", "/api/material-requests/"+id+"/receive", map[string]any{"quantities": []int{7}}), 200)
	d := e.scalar(`SELECT id::text FROM discrepancy LIMIT 1`)
	if b := e.bal(c.central, c.item); b[3] != "3" {
		t.Fatalf("3 frozen at the source: %v", b)
	}
	e.mustOK(e.do(c.tokCentral, "POST", "/api/discrepancies/"+d+"/resolve", map[string]any{"resolutionNotes": "found in the dispatch bay", "recovered": true}), 200)
	if b := e.bal(c.central, c.item); b[0] != "43" || b[3] != "0" { // 50-10 dispatched, +3 recovered
		t.Fatalf("recovered units are usable again at Central: %v", b)
	}
	e.assertNoDrift()
}
