package stores

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/izonehub/platform/internal/platform/security"
	"github.com/izonehub/platform/internal/reports"
)

func (c *cast) multipart(tok, path, field, content string) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile(field, "items.csv")
	_, _ = fw.Write([]byte(content))
	_ = mw.Close()
	r := httptest.NewRequest("POST", path, &buf)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	c.e.h.ServeHTTP(w, r)
	return w
}

// ---------------------------------------------------------------- store and project lifecycle

func TestStoreClosureReturnsTheStockToCentralBeforeClosing(t *testing.T) {
	c := newCast(t)
	e := c.e
	e.stock(c.siteA, c.item, 10)
	if code := e.do(c.tokA, "POST", "/api/stores/"+c.siteA+"/close", nil).Code; code != 403 {
		t.Fatalf("a site manager cannot close a store: %d", code)
	}
	if code := e.do(c.tokCentral, "POST", "/api/stores/"+c.central+"/close", nil).Code; code != 400 {
		t.Fatalf("the central store cannot be closed: %d", code)
	}
	// open requests block the closure
	e.stock(c.central, c.item2, 5)
	rq := e.draft(c.siteA, c.central, c.project, c.mgrA, c.item2, 2)
	e.mustOK(e.do(c.tokA, "POST", "/api/material-requests/"+rq+"/submit", nil), 200)
	if w := e.do(c.tokCentral, "POST", "/api/stores/"+c.siteA+"/close", nil); w.Code != 409 || !strings.Contains(w.Body.String(), "open material request") {
		t.Fatalf("an open request blocks closure with the reason: %d %s", w.Code, w.Body.String())
	}
	e.mustOK(e.do(c.tokA, "POST", "/api/material-requests/"+rq+"/submit", nil), 409)
	e.exec(`UPDATE material_request SET status='REJECTED'`)
	e.exec(`UPDATE store_inventory SET quantity_reserved=0`)

	st := e.mustOK(e.do(c.tokCentral, "POST", "/api/stores/"+c.siteA+"/close", nil), 200)
	if st["closing"] != true || st["active"] != true {
		t.Fatalf("a store with stock goes to 'closing': %v", st)
	}
	if b := e.bal(c.siteA, c.item); b[0] != "0" || b[2] != "10" {
		t.Fatalf("its stock is on its way back: %v", b)
	}
	if code := e.do(c.tokCentral, "POST", "/api/stores/"+c.siteA+"/close", nil).Code; code != 409 {
		t.Fatalf("closing twice: %d", code)
	}
	if code := e.do(c.tokCentral, "PUT", "/api/stores/"+c.siteA+"/reopen", nil).Code; code != 409 {
		t.Fatalf("cannot reopen while the return is outstanding: %d", code)
	}
	ret := e.scalar(`SELECT id::text FROM stock_return WHERE status='PENDING_CONFIRMATION'`)
	e.mustOK(e.do(c.tokCentral, "POST", "/api/returns/"+ret+"/confirm", nil), 200)
	if act := e.scalar(`SELECT active::text||'/'||closing::text FROM store WHERE id=$1::uuid`, c.siteA); act != "false/false" {
		t.Fatalf("closed once the stock is back: %s", act)
	}
	if b := e.bal(c.central, c.item); b[0] != "10" {
		t.Fatalf("central holds it: %v", b)
	}
	if s := e.scalar(`SELECT status FROM site WHERE id=$1::uuid`, c.siteA); s != "CLOSED" {
		t.Fatalf("the site status follows the store: %s", s)
	}
	e.mustOK(e.do(c.tokCentral, "PUT", "/api/stores/"+c.siteA+"/reopen", nil), 200)
	if act := e.scalar(`SELECT active::text FROM store WHERE id=$1::uuid`, c.siteA); act != "true" {
		t.Fatal("reopened")
	}
	// an empty store closes at once; the subscription limit blocks a reopen beyond the allowed slots
	e.exec(`INSERT INTO company_subscription (id,created_at,allowed_store_slots) VALUES (gen_random_uuid(), now(), 3)`)
	e.mustOK(e.do(c.tokCentral, "POST", "/api/stores/"+c.siteB+"/close", nil), 200)
	if act := e.scalar(`SELECT active::text FROM store WHERE id=$1::uuid`, c.siteB); act != "false" {
		t.Fatal("an empty store closes immediately")
	}
	e.store("Site C", "SITE")
	if code := e.do(c.tokCentral, "PUT", "/api/stores/"+c.siteB+"/reopen", nil).Code; code != 400 {
		t.Fatalf("subscription limit: %d", code)
	}
	if code := e.do(c.tokCentral, "DELETE", "/api/stores/"+c.siteB, nil).Code; code != 403 {
		t.Fatalf("only an administrator deletes a store: %d", code)
	}
	e.mustOK(e.do(c.tokAdmin, "DELETE", "/api/stores/"+c.siteB, nil), 204)
	e.assertNoDrift()
}

func TestProjectLifecycleAndEmployeeAccess(t *testing.T) {
	c := newCast(t)
	e := c.e
	body := func(code string, store string) map[string]any {
		return map[string]any{"code": code, "name": "Solar farm", "siteStoreId": store, "budgetCeiling": 5000}
	}
	if code := e.do(c.tokA, "POST", "/api/projects", body("P-1", c.siteA)).Code; code != 403 {
		t.Fatalf("site managers cannot create projects: %d", code)
	}
	if code := e.do(c.tokCentral, "POST", "/api/projects", body("P-1", c.central)).Code; code != 400 {
		t.Fatalf("a project belongs to a site store, not Central: %d", code)
	}
	p := e.mustOK(e.do(c.tokCentral, "POST", "/api/projects", body("P-1", c.siteB)), 201)
	if code := e.do(c.tokCentral, "POST", "/api/projects", body("p-1", c.siteB)).Code; code != 409 {
		t.Fatalf("duplicate code (case-insensitive): %d", code)
	}
	pid := p["id"].(string)
	emp, _ := e.user("emp@x.com", grant(security.RoleSite, c.siteA)) // a site manager elsewhere
	e.mustOK(e.do(c.tokCentral, "POST", "/api/projects/"+pid+"/employees/"+emp, nil), 200)
	if n := e.scalar(`SELECT count(*)::text FROM access_grant WHERE user_id=$1::uuid AND site_id=$2::uuid`, emp, c.siteB); n != "1" {
		t.Fatalf("assigning a site manager to a project gives them that site: %s", n)
	}
	if tv := e.scalar(`SELECT token_version::text FROM app_users WHERE id=$1::uuid`, emp); tv != "1" {
		t.Fatalf("their old token must be invalidated so the new access takes effect: %s", tv)
	}
	e.mustOK(e.do(c.tokCentral, "DELETE", "/api/projects/"+pid+"/employees/"+emp, nil), 200)
	if n := e.scalar(`SELECT count(*)::text FROM access_grant WHERE user_id=$1::uuid AND site_id=$2::uuid`, emp, c.siteB); n != "0" {
		t.Fatalf("removing them removes that access: %s", n)
	}
	viewer, _ := e.user("v@x.com", grant(security.RoleViewer, "*"))
	e.mustOK(e.do(c.tokCentral, "POST", "/api/projects/"+pid+"/employees/"+viewer, nil), 200)
	if n := e.scalar(`SELECT count(*)::text FROM access_grant WHERE user_id=$1::uuid AND role='SITE_STORE_MANAGER'`, viewer); n != "0" {
		t.Fatalf("a user without a site-manager role is recorded on the project but gains no site access: %s", n)
	}
	// closing the last project at a site closes the site store; a voucher still open blocks it
	e.stock(c.siteB, c.item, 4)
	miv := e.mustOK(e.do(c.tokB, "POST", "/api/material-issue-vouchers", map[string]any{"storeId": c.siteB, "projectId": pid, "lines": []map[string]any{{"itemId": c.item, "issuedQuantity": 1}}}), 201)
	if code := e.do(c.tokCentral, "PUT", "/api/projects/"+pid+"/close", nil).Code; code != 409 {
		t.Fatalf("an open voucher blocks closing the project: %d", code)
	}
	e.mustOK(e.do(c.tokB, "POST", "/api/material-issue-vouchers/"+miv["id"].(string)+"/close", nil), 200)
	if code := e.do(c.tokCentral, "PUT", "/api/projects/"+pid+"/close", nil).Code; code != 200 {
		t.Fatalf("close: %d", code)
	}
	if act := e.scalar(`SELECT closing::text FROM store WHERE id=$1::uuid`, c.siteB); act != "true" {
		t.Fatalf("the project's store starts closing (it still holds 3 units): %s", act)
	}
	if code := e.do(c.tokCentral, "DELETE", "/api/projects/"+pid, nil).Code; code != 403 {
		t.Fatalf("only an administrator deletes a project: %d", code)
	}
	if code := e.do(c.tokAdmin, "DELETE", "/api/projects/"+pid, nil).Code; code != 409 {
		t.Fatalf("a project with history cannot be deleted: %d", code)
	}
	var list []map[string]any
	_ = json.Unmarshal(e.do(c.tokCentral, "GET", "/api/projects/manager/"+c.mgrB, nil).Body.Bytes(), &list)
	if code := e.do(c.tokB, "GET", "/api/projects/manager/"+c.mgrA, nil).Code; code != 403 {
		t.Fatalf("one manager cannot list another's projects: %d", code)
	}
}

func TestChangingAStoreManagerMovesTheSiteAccess(t *testing.T) {
	c := newCast(t)
	e := c.e
	e.exec(`UPDATE store SET manager_id=$1::uuid WHERE id=$2::uuid`, c.mgrA, c.siteA)
	if code := e.do(c.tokA, "PUT", "/api/stores/"+c.siteA+"/manager", map[string]any{"managerId": c.mgrB}).Code; code != 403 {
		t.Fatalf("%d", code)
	}
	e.mustOK(e.do(c.tokCentral, "PUT", "/api/stores/"+c.siteA+"/manager", map[string]any{"managerId": c.mgrB}), 200)
	if n := e.scalar(`SELECT count(*)::text FROM access_grant WHERE user_id=$1::uuid AND site_id=$2::uuid`, c.mgrB, c.siteA); n != "1" {
		t.Fatal("the new manager gains the site")
	}
	if n := e.scalar(`SELECT count(*)::text FROM access_grant WHERE user_id=$1::uuid AND site_id=$2::uuid`, c.mgrA, c.siteA); n != "0" {
		t.Fatal("the old manager loses it (no other ownership source remains)")
	}
}

// ---------------------------------------------------------------- suppliers, subscription, audit log, items, drafts

func TestSuppliersSubscriptionAndAuditLogAreRoleRestricted(t *testing.T) {
	c := newCast(t)
	e := c.e
	_, tokProc := e.user("proc@x.com", grant(security.RoleProcurement, "*"))
	if code := e.do(c.tokA, "GET", "/api/suppliers", nil).Code; code != 403 {
		t.Fatalf("site managers have no supplier access: %d", code)
	}
	s := e.mustOK(e.do(tokProc, "POST", "/api/suppliers", map[string]any{"name": "ACME", "category": "ELECTRICAL", "email": "a@acme.co", "leadTime": 5, "rating": 4.5}), 201)
	e.mustOK(e.do(tokProc, "PUT", "/api/suppliers/"+s["id"].(string), map[string]any{"name": "ACME Ltd", "category": "ELECTRICAL", "status": "ON_HOLD"}), 200)
	if code := e.do(tokProc, "POST", "/api/suppliers", map[string]any{"name": " ", "category": "X"}).Code; code != 400 {
		t.Fatalf("%d", code)
	}
	var list []map[string]any
	_ = json.Unmarshal(e.do(tokProc, "GET", "/api/suppliers", nil).Body.Bytes(), &list)
	if len(list) != 1 || list[0]["name"] != "ACME Ltd" || list[0]["status"] != "ON_HOLD" {
		t.Fatalf("%v", list)
	}
	if code := e.do(tokProc, "DELETE", "/api/suppliers/"+s["id"].(string), nil).Code; code != 403 {
		t.Fatalf("only an administrator deletes: %d", code)
	}
	e.mustOK(e.do(c.tokAdmin, "DELETE", "/api/suppliers/"+s["id"].(string), nil), 204)

	sub := e.mustOK(e.do(c.tokCentral, "GET", "/api/subscription", nil), 200)
	if sub["allowedStoreSlots"].(float64) != 3 || sub["operationalCount"].(float64) != 3 {
		t.Fatalf("%v", sub)
	}
	if code := e.do(c.tokCentral, "PUT", "/api/subscription", map[string]any{"allowedStoreSlots": 9}).Code; code != 403 {
		t.Fatalf("only an administrator changes the plan: %d", code)
	}
	e.mustOK(e.do(c.tokAdmin, "PUT", "/api/subscription", map[string]any{"allowedStoreSlots": 9}), 200)
	if code := e.do(c.tokAdmin, "PUT", "/api/subscription", map[string]any{"allowedStoreSlots": 0}).Code; code != 400 {
		t.Fatalf("%d", code)
	}

	if code := e.do(c.tokA, "GET", "/api/audit-log", nil).Code; code != 403 {
		t.Fatalf("site managers cannot read the audit log: %d", code)
	}
	var page struct {
		Content       []map[string]any
		TotalElements int
	}
	_ = json.Unmarshal(e.do(c.tokCentral, "GET", "/api/audit-log?entityType=supplier", nil).Body.Bytes(), &page)
	if page.TotalElements < 2 || page.Content[0]["entityType"] != "SUPPLIER" {
		t.Fatalf("supplier changes are audited and filterable: %+v", page)
	}
}

func TestItemImportReportsEveryProblemRowAndPurgeRefusesUsedItems(t *testing.T) {
	c := newCast(t)
	e := c.e
	csvData := "code,name,unit,category,threshold\n" +
		"CBL-1,Cable 2.5mm,M,ELECTRICAL,50\n" +
		"CBL-1,Duplicate in file,M,ELECTRICAL,1\n" +
		"BOLT,Existing code,EA,TOOL,1\n" +
		"X-9,Bad category,EA,NONSENSE,1\n" +
		"X-8,Bad threshold,EA,TOOL,abc\n" +
		"X-7,,EA,TOOL,1\n" +
		"SOL-1,Panel,EA,SOLAR,5\n"
	if w := c.multipart(c.tokA, "/api/items/import", "file", csvData); w.Code != 403 {
		t.Fatalf("site managers cannot import: %d", w.Code)
	}
	w := c.multipart(c.tokCentral, "/api/items/import", "file", csvData)
	res := e.mustOK(w, 200)
	if res["imported"].(float64) != 2 || res["skipped"].(float64) != 5 || len(res["errors"].([]any)) != 5 {
		t.Fatalf("2 imported and 5 reported: %v", res)
	}
	if n := e.scalar(`SELECT count(*)::text FROM item WHERE code IN ('CBL-1','SOL-1')`); n != "2" {
		t.Fatalf("%s", n)
	}
	if code := c.multipart(c.tokCentral, "/api/items/import", "wrong", csvData).Code; code != 400 {
		t.Fatalf("%d", code)
	}
	e.stock(c.central, c.item, 3)
	if code := e.do(c.tokCentral, "DELETE", "/api/items/"+c.item+"/purge", nil).Code; code != 409 {
		t.Fatalf("an item with stock cannot be purged: %d", code)
	}
	unused := e.scalar(`SELECT id::text FROM item WHERE code='SOL-1'`)
	e.mustOK(e.do(c.tokCentral, "DELETE", "/api/items/"+unused+"/purge", nil), 204)
	if code := e.do(c.tokCentral, "DELETE", "/api/items/"+unused+"/purge", nil).Code; code != 404 {
		t.Fatalf("%d", code)
	}
}

func TestOnlyADraftRequestCanBeCancelled(t *testing.T) {
	c := newCast(t)
	e := c.e
	e.stock(c.central, c.item, 10)
	d := e.draft(c.siteA, c.central, c.project, c.mgrA, c.item, 2)
	if code := e.do(c.tokB, "DELETE", "/api/material-requests/"+d, nil).Code; code != 403 {
		t.Fatalf("another site cannot cancel it: %d", code)
	}
	e.mustOK(e.do(c.tokA, "DELETE", "/api/material-requests/"+d, nil), 204)
	if n := e.scalar(`SELECT count(*)::text FROM material_request`); n != "0" {
		t.Fatal("the draft and its lines are gone")
	}
	s := e.draft(c.siteA, c.central, c.project, c.mgrA, c.item, 2)
	e.mustOK(e.do(c.tokA, "POST", "/api/material-requests/"+s+"/submit", nil), 200)
	if code := e.do(c.tokAdmin, "DELETE", "/api/material-requests/"+s, nil).Code; code != 409 {
		t.Fatalf("a submitted request holds a reservation and must not be deleted, even by an administrator: %d", code)
	}
	if b := e.bal(c.central, c.item); b[1] != "2" {
		t.Fatalf("the reservation is intact: %v", b)
	}
}

// ---------------------------------------------------------------- system reset

func TestSystemResetNeedsEnablementCodePhraseAndKeepsAdminsAndAudit(t *testing.T) {
	c := newCast(t)
	e := c.e
	e.stock(c.central, c.item, 5)
	e.draft(c.siteA, c.central, c.project, c.mgrA, c.item, 1)
	body := func(code, phrase string) map[string]any {
		return map[string]any{"code": code, "confirmationPhrase": phrase}
	}
	if code := e.do(c.tokAdmin, "POST", "/api/admin/reset", body("1", "RESET")).Code; code != 403 {
		t.Fatalf("disabled by default: %d", code)
	}
	if code := e.do(c.tokAdmin, "POST", "/api/admin/reset/code", nil).Code; code != 403 {
		t.Fatalf("code requests are disabled too: %d", code)
	}
	e.srv.SetAllowReset(true)
	if code := e.do(c.tokCentral, "POST", "/api/admin/reset/code", nil).Code; code != 403 {
		t.Fatalf("only an administrator: %d", code)
	}
	if code := e.do(c.tokAdmin, "POST", "/api/admin/reset", body("123456", "reset")).Code; code != 400 {
		t.Fatalf("wrong phrase: %d", code)
	}
	if code := e.do(c.tokAdmin, "POST", "/api/admin/reset", body("123456", "RESET")).Code; code != 401 {
		t.Fatalf("no code requested yet: %d", code)
	}
	e.mustOK(e.do(c.tokAdmin, "POST", "/api/admin/reset/code", nil), 202)
	mail := e.scalar(`SELECT body_text FROM email_outbox WHERE to_address='admin@x.com' AND subject='Confirm system reset'`)
	code := regexp.MustCompile(`code is (\d{6})`).FindStringSubmatch(mail)[1]
	wrong := "000000"
	if code == wrong {
		wrong = "111111"
	}
	if c := e.do(c.tokAdmin, "POST", "/api/admin/reset", body(wrong, "RESET")).Code; c != 401 {
		t.Fatalf("wrong code: %d", c)
	}
	if n := e.scalar(`SELECT count(*)::text FROM store`); n != "3" {
		t.Fatal("nothing is deleted by a failed attempt")
	}
	if w := e.do(c.tokAdmin, "POST", "/api/admin/reset", body(code, "RESET")); w.Code != 204 {
		t.Fatalf("reset: %d %s", w.Code, w.Body.String())
	}
	for _, tbl := range []string{"store", "site", "item", "project", "material_request", "store_inventory", "stock_movement"} {
		if n := e.scalar(`SELECT count(*)::text FROM ` + tbl); n != "0" {
			t.Errorf("%s still has %s rows", tbl, n)
		}
	}
	if n := e.scalar(`SELECT count(*)::text FROM app_users`); n != "1" {
		t.Fatalf("only the administrator account remains, got %s users", n)
	}
	if n := e.scalar(`SELECT count(*)::text FROM audit_log WHERE action='SYSTEM_RESET'`); n != "1" {
		t.Fatal("the reset is audited")
	}
	if n := e.scalar(`SELECT count(*)::text FROM audit_log WHERE action='RESET_CODE_REQUESTED'`); n != "1" {
		t.Fatal("history before the reset is preserved")
	}
	e.stock(e.store("After", "SITE"), e.item("NEW"), 1) // the system is usable again
	if c := e.do(c.tokAdmin, "POST", "/api/admin/reset", body(code, "RESET")).Code; c != 401 {
		t.Fatalf("a code works once: %d", c)
	}
}

// ---------------------------------------------------------------- scheduled jobs

func harareTime(y int, m time.Month, d, h int) time.Time {
	return time.Date(y, m, d, h, 0, 0, 0, harare)
}

func TestOverdueJobRunsOnceADayNotOnSundaysOrBeforeSevenAndNotifiesOnce(t *testing.T) {
	c := newCast(t)
	e := c.e
	ctx := context.Background()
	e.exec(`INSERT INTO expected_receipt (id,created_at,store_id,supplier_name,expected_date,status,created_by_id,version) VALUES
		(gen_random_uuid(),now(),$1::uuid,'ACME','2026-11-20','AWAITING_GRN','00000000-0000-0000-0000-00000000aaaa',0),
		(gen_random_uuid(),now(),$1::uuid,'Future Co','2026-12-30','AWAITING_GRN','00000000-0000-0000-0000-00000000aaaa',0)`, c.central)
	wed := harareTime(2026, time.December, 2, 8)
	if n, _ := e.srv.FlagOverdueReceipts(ctx, harareTime(2026, time.December, 2, 6)); n != 0 {
		t.Fatalf("before 07:00 nothing runs: %d", n)
	}
	if n, _ := e.srv.FlagOverdueReceipts(ctx, harareTime(2026, time.November, 29, 9)); n != 0 {
		t.Fatalf("not on a Sunday: %d", n)
	}
	cm, _ := e.user("cm2@x.com", grant(security.RoleCentral, "*"))
	_ = cm
	if n, err := e.srv.FlagOverdueReceipts(ctx, wed); err != nil || n != 1 {
		t.Fatalf("one overdue receipt is flagged: %d %v", n, err)
	}
	if n, _ := e.srv.FlagOverdueReceipts(ctx, wed.Add(2*time.Hour)); n != 0 {
		t.Fatalf("the job runs once per day: %d", n)
	}
	if st := e.scalar(`SELECT status FROM expected_receipt WHERE supplier_name='ACME'`); st != "DELAYED" {
		t.Fatalf("%s", st)
	}
	if st := e.scalar(`SELECT status FROM expected_receipt WHERE supplier_name='Future Co'`); st != "AWAITING_GRN" {
		t.Fatalf("a receipt that is not yet due is untouched: %s", st)
	}
	if n := e.scalar(`SELECT count(*)::text FROM notification WHERE type='EXPECTED_RECEIPT_OVERDUE'`); n != "2" { // one per central manager, a single summary each
		t.Fatalf("each central manager is told once: %s", n)
	}
	if n := e.scalar(`SELECT count(*)::text FROM audit_log WHERE action='MARKED_DELAYED' AND performed_by='SYSTEM'`); n != "1" {
		t.Fatal("the system's change is audited")
	}
	if n, _ := e.srv.FlagOverdueReceipts(ctx, wed.AddDate(0, 0, 1)); n != 0 {
		t.Fatalf("already delayed receipts are not flagged again: %d", n)
	}
}

func TestEscalationNotifiesOncePerDiscrepancyEvenWhenReplicasRaceAndHoursPass(t *testing.T) {
	c := newCast(t)
	e := c.e
	ctx := context.Background()
	e.exec(`INSERT INTO discrepancy (id,created_at,item_id,dispatched_quantity,received_quantity,frozen_quantity,status,version) VALUES
		(gen_random_uuid(), now() - interval '3 days', $1::uuid, 10, 8, 2, 'OPEN', 0),
		(gen_random_uuid(), now() - interval '1 hour',  $1::uuid, 10, 8, 2, 'OPEN', 0)`, c.item)
	now := time.Now()
	var wg sync.WaitGroup
	var mu sync.Mutex
	total := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := e.srv.EscalateDiscrepancies(ctx, now)
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			total += n
			mu.Unlock()
		}()
	}
	wg.Wait()
	if total != 1 {
		t.Fatalf("eight replicas racing must escalate the one old discrepancy exactly once, got %d", total)
	}
	if n := e.scalar(`SELECT count(*)::text FROM notification WHERE type='DISCREPANCY_OPENED'`); n != "1" {
		t.Fatalf("the one central manager is told once: %s", n)
	}
	before := e.scalar(`SELECT count(*)::text FROM notification`)
	for h := 1; h <= 5; h++ { // five more hourly runs: nothing new
		if n, _ := e.srv.EscalateDiscrepancies(ctx, now.Add(time.Duration(h)*time.Hour)); n != 0 {
			t.Fatalf("hour %d re-escalated %d", h, n)
		}
	}
	if after := e.scalar(`SELECT count(*)::text FROM notification`); after != before {
		t.Fatalf("no repeat notices: %s -> %s", before, after)
	}
}

// ---------------------------------------------------------------- documents

func TestDocumentsFollowTheFourLayerStructureAndTheSameScoping(t *testing.T) {
	c := newCast(t)
	e := c.e
	e.stock(c.central, c.item, 50)
	r := e.mustOK(e.do(c.tokAdmin, "POST", "/api/expected-receipts", map[string]any{"storeId": c.central, "supplierName": "ACME", "expectedDate": "2026-12-01",
		"lines": []map[string]any{{"itemId": c.item2, "expectedQuantity": 10}}}), 201)
	rid := r["id"].(string)
	if code := e.do(c.tokAdmin, "GET", "/api/expected-receipts/"+rid+"/grn", nil).Code; code != 409 {
		t.Fatalf("no GRN before confirmation: %d", code)
	}
	line := r["lines"].([]any)[0].(map[string]any)["id"].(string)
	e.mustOK(e.do(c.tokAdmin, "POST", "/api/expected-receipts/"+rid+"/confirm", map[string]any{"lines": []map[string]any{{"lineId": line, "receivedQuantity": 8, "condition": "SHORT"}}}), 200)
	pdf := e.do(c.tokCentral, "GET", "/api/expected-receipts/"+rid+"/grn", nil)
	if pdf.Code != 200 || !bytes.HasPrefix(pdf.Body.Bytes(), []byte("%PDF-")) {
		t.Fatalf("a GRN note is a PDF by default: %d", pdf.Code)
	}
	var rep reports.Report
	_ = json.Unmarshal(e.do(c.tokCentral, "GET", "/api/expected-receipts/"+rid+"/grn?format=json", nil).Body.Bytes(), &rep)
	if !strings.HasPrefix(rep.Title, "Goods received note GRN-") || len(rep.Summary.KPIs) == 0 || len(rep.Analysis) == 0 || rep.Records.Total != 1 || len(rep.Actions) == 0 {
		t.Fatalf("the four layers: %+v", rep)
	}
	if len(rep.Summary.Findings) != 1 {
		t.Fatalf("the short line is called out as a finding: %v", rep.Summary.Findings)
	}
	if code := e.do(c.tokA, "GET", "/api/expected-receipts/"+rid+"/grn", nil).Code; code != 404 {
		t.Fatalf("a site that is not party to the receipt cannot read its note: %d", code)
	}

	id := e.draft(c.siteA, c.central, c.project, c.mgrA, c.item, 20)
	e.mustOK(e.do(c.tokA, "POST", "/api/material-requests/"+id+"/submit", nil), 200)
	e.mustOK(e.do(c.tokCentral, "POST", "/api/material-requests/"+id+"/approve", nil), 200)
	if code := e.do(c.tokA, "GET", "/api/material-requests/"+id+"/dispatch-note", nil).Code; code != 404 {
		t.Fatalf("no dispatch note before dispatch: %d", code)
	}
	e.mustOK(e.do(c.tokCentral, "POST", "/api/material-requests/"+id+"/dispatch", map[string]any{"collectorName": "Tendai Moyo", "collectorEmployeeId": "E-42"}), 200)
	dn := e.do(c.tokA, "GET", "/api/material-requests/"+id+"/dispatch-note?format=json", nil)
	var dr reports.Report
	_ = json.Unmarshal(dn.Body.Bytes(), &dr)
	if dn.Code != 200 || !strings.HasPrefix(dr.Title, "Dispatch note DN-") || dr.Records.Total != 1 || !strings.Contains(dn.Body.String(), "Tendai Moyo") {
		t.Fatalf("%d %s", dn.Code, dn.Body.String())
	}
	if code := e.do(c.tokB, "GET", "/api/material-requests/"+id+"/dispatch-note", nil).Code; code != 404 {
		t.Fatalf("site B cannot read it: %d", code)
	}
	if p := e.do(c.tokA, "GET", "/api/material-requests/"+id+"/dispatch-note", nil); !bytes.HasPrefix(p.Body.Bytes(), []byte("%PDF-")) {
		t.Fatal("a dispatch note is a PDF by default")
	}

	e.stock(c.siteA, c.item, 5)
	cnt := e.mustOK(e.do(c.tokA, "POST", "/api/stock-counts", map[string]any{"storeId": c.siteA}), 201)
	cid := cnt["id"].(string)
	l0 := cnt["lines"].([]any)[0].(map[string]any)["id"].(string)
	e.mustOK(e.do(c.tokA, "PUT", "/api/stock-counts/"+cid+"/lines/"+l0, map[string]any{"physicalQuantity": 3}), 200)
	var ar reports.Report
	aw := e.do(c.tokA, "GET", "/api/stock-counts/"+cid+"/audit-report", nil)
	_ = json.Unmarshal(aw.Body.Bytes(), &ar)
	if aw.Code != 200 || ar.Records.Total != 1 || len(ar.Analysis) != 2 {
		t.Fatalf("the audit report is JSON by default: %d %s", aw.Code, aw.Body.String())
	}
	for _, k := range ar.Summary.KPIs {
		if k.Key == ar.Records.ReconcilesWith && int(k.Value) != ar.Records.Total {
			t.Fatalf("layers must agree: %v vs %d", k.Value, ar.Records.Total)
		}
	}
	if p := e.do(c.tokA, "GET", "/api/stock-counts/"+cid+"/full-audit-pdf", nil); !bytes.HasPrefix(p.Body.Bytes(), []byte("%PDF-")) {
		t.Fatal("the full audit is a PDF")
	}
	if code := e.do(c.tokB, "GET", "/api/stock-counts/"+cid+"/audit-report", nil).Code; code != 404 {
		t.Fatalf("site B cannot read A's count audit: %d", code)
	}
	if code := e.do(c.tokA, "GET", "/api/stock-counts/"+cid+"/audit-report?format=xml", nil).Code; code != 400 {
		t.Fatalf("%d", code)
	}
}
