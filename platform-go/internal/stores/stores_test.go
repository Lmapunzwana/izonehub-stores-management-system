package stores

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/izonehub/platform/internal/platform/ids"
	"github.com/izonehub/platform/internal/platform/security"
	"github.com/izonehub/platform/internal/testutil"
	"github.com/jackc/pgx/v5/pgxpool"
)

type env struct {
	t      *testing.T
	pool   *pgxpool.Pool
	h      http.Handler
	signer *security.Signer
	proj   string
	srv    *Server
}

func newEnv(t *testing.T) *env {
	pool := testutil.NewDB(t)
	signer, ver := testutil.Signer(t)
	srv := New(pool, ver, &security.PoolUserState{Pool: pool, TTL: time.Millisecond})
	e := &env{t: t, pool: pool, h: srv.Handler(), signer: signer, srv: srv}
	e.exec(`INSERT INTO app_users (id,created_at,full_name,email,password_hash,active,force_password_change,failed_login_attempts,locked,welcome_email_sent)
		VALUES ('00000000-0000-0000-0000-00000000aaaa',now(),'Seed','seed@x.com','!',true,false,0,false,true)`)
	return e
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(nil2ctx(), sql, args...); err != nil {
		e.t.Fatalf("%v\n%s", err, sql)
	}
}

func (e *env) scalar(sql string, args ...any) string {
	e.t.Helper()
	var s string
	if err := e.pool.QueryRow(nil2ctx(), sql, args...).Scan(&s); err != nil {
		e.t.Fatalf("%v\n%s", err, sql)
	}
	return s
}

func (e *env) user(email string, grants ...security.Grant) (string, string) {
	id := ids.NewUUID()
	e.exec(`INSERT INTO app_users (id,created_at,full_name,email,password_hash,active,force_password_change,failed_login_attempts,locked,welcome_email_sent)
		VALUES ($1::uuid,now(),$2,$2,'!',true,false,0,false,true)`, id, email)
	for _, g := range grants { // the database holds the same grants the token carries, as it does in production
		e.exec(`INSERT INTO access_grant (user_id,module,role,site_id) SELECT $1::uuid, $2, $3, NULLIF($4,'*')::uuid WHERE $4 = '*' OR EXISTS (SELECT 1 FROM site WHERE id = $4::uuid)`, id, g.Module, g.Role, g.Site)
	}
	return id, testutil.Token(e.t, e.signer, id, email, 0, grants...)
}

func (e *env) store(name, typ string) string {
	id := ids.NewUUID()
	e.exec(`INSERT INTO store (id,created_at,name,type,location,active,closing) VALUES ($1::uuid,now(),$2,$3,'Harare',true,false)`, id, name, typ)
	return id
}

func (e *env) item(code string) string {
	id := ids.NewUUID()
	e.exec(`INSERT INTO item (id,created_at,code,name,unit_of_measure,category,reorder_threshold,active) VALUES ($1::uuid,now(),$2,$2,'EA','ELEC',0,true)`, id, code)
	return id
}

func (e *env) stock(store, item string, qty int) {
	e.exec(`INSERT INTO store_inventory (id,created_at,store_id,item_id,quantity_on_hand,quantity_in_transit,quantity_frozen,last_updated,quantity_damaged,quantity_reserved,quantity_consumed)
		VALUES (gen_random_uuid(),now(),$1::uuid,$2::uuid,$3,0,0,now(),0,0,0)`, store, item, qty)
}

func (e *env) project(site string) string {
	id := ids.NewUUID()
	e.exec(`INSERT INTO project (id,created_at,code,name,site_store_id,active) VALUES ($1::uuid,now(),$2,$2,$3::uuid,true)`, id, "P"+ids.Digits(5), site)
	return id
}

// bal returns on_hand, reserved, in_transit, frozen.
func (e *env) bal(store, item string) [4]string {
	var b [4]string
	if err := e.pool.QueryRow(nil2ctx(), `SELECT quantity_on_hand::float8::text, quantity_reserved::float8::text, quantity_in_transit::float8::text, quantity_frozen::float8::text
		FROM store_inventory WHERE store_id=$1::uuid AND item_id=$2::uuid`, store, item).Scan(&b[0], &b[1], &b[2], &b[3]); err != nil {
		e.t.Fatal(err)
	}
	return b
}

func (e *env) assertNoDrift() {
	e.t.Helper()
	if n := e.scalar(`SELECT count(*)::text FROM v_ledger_drift`); n != "0" {
		e.t.Fatalf("stock ledger disagrees with balances in %s rows", n)
	}
}

func (e *env) do(token, method, path string, body any, hdr ...string) *httptest.ResponseRecorder {
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	r := httptest.NewRequest(method, path, rd)
	r.Header.Set("Content-Type", "application/json")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

func (e *env) mustOK(w *httptest.ResponseRecorder, want int) map[string]any {
	e.t.Helper()
	if w.Code != want {
		e.t.Fatalf("status %d (want %d): %s", w.Code, want, w.Body.String())
	}
	var m map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &m)
	return m
}

func (e *env) draft(req, src, proj, by, item string, qty int) string {
	id := ids.NewUUID()
	e.exec(`INSERT INTO material_request (id,created_at,requesting_store_id,source_store_id,status,raised_by_id,project_id,version) VALUES ($1::uuid,now(),$2::uuid,$3::uuid,'DRAFT',$4::uuid,$5::uuid,0)`, id, req, src, by, proj)
	e.exec(`INSERT INTO material_request_line (id,created_at,material_request_id,item_id,requested_quantity,approved_quantity,dispatched_quantity,received_quantity) VALUES (gen_random_uuid(),now(),$1::uuid,$2::uuid,$3,0,0,0)`, id, item, qty)
	return id
}

func grant(role, site string) security.Grant {
	return security.Grant{Module: "stores", Role: role, Site: site}
}

// ---------- defect: confirming a receipt twice added the stock twice (guarded only by an accidental unique key) ----------

func TestConfirmReceiptIsIdempotentUnderConcurrency(t *testing.T) {
	e := newEnv(t)
	central := e.store("Central", "CENTRAL")
	item := e.item("FUSE")
	_, tok := e.user("central@x.com", grant(security.RoleCentral, "*"))
	rc := e.mustOK(e.do(tok, "POST", "/api/expected-receipts", map[string]any{"storeId": central, "supplierName": "ACME", "expectedDate": "2026-12-01",
		"lines": []map[string]any{{"itemId": item, "expectedQuantity": 10}}}), 201)
	id := rc["id"].(string)

	var ok, conflict int32
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			switch e.do(tok, "POST", "/api/expected-receipts/"+id+"/confirm", nil).Code {
			case 200:
				atomic.AddInt32(&ok, 1)
			case 409:
				atomic.AddInt32(&conflict, 1)
			}
		}()
	}
	wg.Wait()
	if ok != 1 || conflict != 11 {
		t.Fatalf("exactly one confirmation must win: ok=%d conflict=%d", ok, conflict)
	}
	if b := e.bal(central, item); b[0] != "10" {
		t.Fatalf("stock must be added once, on hand = %s", b[0])
	}
	if n := e.scalar(`SELECT count(*)::text FROM goods_received_note`); n != "1" {
		t.Fatalf("one GRN expected, got %s", n)
	}
	e.assertNoDrift()
}

func TestGrnVarianceDamagedAndShortLines(t *testing.T) {
	e := newEnv(t)
	central := e.store("Central", "CENTRAL")
	good, dmg, short := e.item("G"), e.item("D"), e.item("S")
	_, tok := e.user("central@x.com", grant(security.RoleCentral, "*"))
	rc := e.mustOK(e.do(tok, "POST", "/api/expected-receipts", map[string]any{"storeId": central, "supplierName": "ACME", "expectedDate": "2026-12-01",
		"lines": []map[string]any{{"itemId": good, "expectedQuantity": 10}, {"itemId": dmg, "expectedQuantity": 5}, {"itemId": short, "expectedQuantity": 8}}}), 201)
	lines := rc["lines"].([]any)
	lineOf := map[string]string{}
	for _, l := range lines {
		m := l.(map[string]any)
		lineOf[m["item"].(map[string]any)["id"].(string)] = m["id"].(string)
	}
	g := e.mustOK(e.do(tok, "POST", "/api/expected-receipts/"+rc["id"].(string)+"/confirm", map[string]any{"lines": []map[string]any{
		{"lineId": lineOf[dmg], "receivedQuantity": 5, "condition": "DAMAGED"}, // all damaged, no quantity variance: Java threw here
		{"lineId": lineOf[short], "receivedQuantity": 6, "condition": "SHORT"}}}), 200)
	if g["status"] != "VARIANCE" {
		t.Fatalf("grn status %v", g["status"])
	}
	if b := e.bal(central, good); b[0] != "10" {
		t.Fatalf("good on hand %v", b)
	}
	if v := e.scalar(`SELECT quantity_damaged::float8::text FROM store_inventory WHERE item_id=$1::uuid`, dmg); v != "5" {
		t.Fatalf("damaged stock %s", v)
	}
	if b := e.bal(central, short); b[0] != "6" || b[3] != "2" { // 6 usable, 2 frozen pending investigation
		t.Fatalf("short line: %v", b)
	}
	if n := e.scalar(`SELECT count(*)::text FROM discrepancy`); n != "1" {
		t.Fatalf("one discrepancy expected (only the short line), got %s", n)
	}
	if st := e.scalar(`SELECT status FROM expected_receipt WHERE id=$1::uuid`, rc["id"].(string)); st != "PARTIALLY_RECEIVED" {
		t.Fatalf("receipt status %s", st)
	}
	e.assertNoDrift()
}

// ---------- defect: read-check-write on stock let concurrent requests over-reserve ----------

func TestConcurrentSubmitsNeverOverReserve(t *testing.T) {
	e := newEnv(t)
	central, site := e.store("Central", "CENTRAL"), e.store("Site A", "SITE")
	item := e.item("CABLE")
	e.stock(central, item, 10)
	proj := e.project(site)
	uid, tok := e.user("sm@x.com", grant(security.RoleSite, site))
	var reqs []string
	for i := 0; i < 25; i++ {
		reqs = append(reqs, e.draft(site, central, proj, uid, item, 1))
	}
	var ok, rejected int32
	var wg sync.WaitGroup
	for _, id := range reqs {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			switch c := e.do(tok, "POST", "/api/material-requests/"+id+"/submit", nil).Code; c {
			case 200:
				atomic.AddInt32(&ok, 1)
			case 422:
				atomic.AddInt32(&rejected, 1)
			default:
				t.Errorf("unexpected status %d", c)
			}
		}(id)
	}
	wg.Wait()
	if ok != 10 || rejected != 15 {
		t.Fatalf("stock of 10 must allow exactly 10 one-unit reservations: ok=%d rejected=%d", ok, rejected)
	}
	if b := e.bal(central, item); b[0] != "10" || b[1] != "10" {
		t.Fatalf("balances %v", b)
	}
	if n := e.scalar(`SELECT count(*)::text FROM reservation WHERE status='ACTIVE'`); n != "10" {
		t.Fatalf("reservation rows %s", n)
	}
	e.assertNoDrift()
}

// ---------- defect: central rejection after a partial approval released the REQUESTED quantity again ----------

func TestRejectAfterPartialApprovalReleasesOnlyWhatIsStillReserved(t *testing.T) {
	e := newEnv(t)
	siteA, siteB := e.store("Site A", "SITE"), e.store("Site B", "SITE")
	e.store("Central", "CENTRAL")
	item := e.item("PANEL")
	e.stock(siteA, item, 20)
	proj := e.project(siteB)
	mgrA, tokA := e.user("a@x.com", grant(security.RoleSite, siteA))
	mgrB, tokB := e.user("b@x.com", grant(security.RoleSite, siteB))
	_, tokC := e.user("c@x.com", grant(security.RoleCentral, "*"))

	other := e.draft(siteB, siteA, proj, mgrB, item, 3) // an unrelated request that also holds stock at site A
	e.mustOK(e.do(tokB, "POST", "/api/material-requests/"+other+"/submit", nil), 200)
	mine := e.draft(siteB, siteA, proj, mgrB, item, 10)
	e.mustOK(e.do(tokB, "POST", "/api/material-requests/"+mine+"/submit", nil), 200)
	if b := e.bal(siteA, item); b[1] != "13" {
		t.Fatalf("reserved before approval %v", b)
	}
	m := e.mustOK(e.do(tokA, "POST", "/api/material-requests/"+mine+"/approve", map[string]any{"quantities": []int{6}}), 200)
	if m["status"] != "PENDING_CENTRAL_APPROVAL" {
		t.Fatalf("site-to-site transfer needs the central gate, got %v", m["status"])
	}
	if b := e.bal(siteA, item); b[1] != "9" {
		t.Fatalf("reserved after partial approval %v", b)
	}
	e.mustOK(e.do(tokC, "POST", "/api/material-requests/"+mine+"/reject", map[string]any{"reason": "not needed"}), 200)
	if b := e.bal(siteA, item); b[1] != "3" { // Java released 10 here: error, or it ate the other request's reservation
		t.Fatalf("only this request's 6 units may be released; reserved = %v want 3", b[1])
	}
	_ = mgrA
	e.assertNoDrift()
}

func TestFullTransferWithShortDelivery(t *testing.T) {
	e := newEnv(t)
	central, site := e.store("Central", "CENTRAL"), e.store("Site A", "SITE")
	item := e.item("BOLT")
	e.stock(central, item, 100)
	proj := e.project(site)
	mgr, tokSite := e.user("sm@x.com", grant(security.RoleSite, site))
	_, tokCentral := e.user("cm@x.com", grant(security.RoleCentral, "*"))

	id := e.draft(site, central, proj, mgr, item, 40)
	e.mustOK(e.do(tokSite, "POST", "/api/material-requests/"+id+"/submit", nil), 200)
	if st := e.mustOK(e.do(tokCentral, "POST", "/api/material-requests/"+id+"/approve", map[string]any{"quantities": []int{30}}), 200); st["status"] != "APPROVED" {
		t.Fatalf("central-sourced request needs no second gate: %v", st["status"])
	}
	if b := e.bal(central, item); b[0] != "100" || b[1] != "30" {
		t.Fatalf("after approval %v", b)
	}
	if w := e.do(tokCentral, "POST", "/api/material-requests/"+id+"/dispatch", map[string]any{"collectorName": "Tendai"}); w.Code != 400 {
		t.Fatalf("collector id is mandatory, got %d", w.Code)
	}
	e.mustOK(e.do(tokCentral, "POST", "/api/material-requests/"+id+"/dispatch", map[string]any{"collectorName": "Tendai", "collectorEmployeeId": "E1", "dispatchedQuantities": []int{25}}), 200)
	if b := e.bal(central, item); b[0] != "75" || b[1] != "0" || b[2] != "25" {
		t.Fatalf("after dispatch (on hand 75, reserved 0, transit 25): %v", b)
	}
	if w := e.do(tokCentral, "POST", "/api/material-requests/"+id+"/dispatch", map[string]any{"collectorName": "T", "collectorEmployeeId": "E1"}); w.Code != 409 {
		t.Fatalf("dispatching twice must conflict, got %d", w.Code)
	}
	m := e.mustOK(e.do(tokSite, "POST", "/api/material-requests/"+id+"/receive", map[string]any{"quantities": []int{22}}), 200)
	if m["status"] != "DISCREPANCY" {
		t.Fatalf("status %v", m["status"])
	}
	if b := e.bal(central, item); b[2] != "0" || b[3] != "3" {
		t.Fatalf("source: transit cleared, 3 frozen: %v", b)
	}
	if b := e.bal(site, item); b[0] != "22" {
		t.Fatalf("destination on hand %v", b)
	}
	if n := e.scalar(`SELECT count(*)::text FROM discrepancy WHERE frozen_quantity = 3`); n != "1" {
		t.Fatal("expected one discrepancy for 3 units")
	}
	if w := e.do(tokSite, "POST", "/api/material-requests/"+id+"/receive", nil); w.Code != 409 {
		t.Fatalf("receiving twice must conflict, got %d", w.Code)
	}
	e.assertNoDrift()
}

// ---------- defect: ownership was only partly checked; "no stores" meant "all stores" ----------

func TestStoreOwnershipIsEnforcedAtEveryStep(t *testing.T) {
	e := newEnv(t)
	central, siteA, siteB := e.store("Central", "CENTRAL"), e.store("Site A", "SITE"), e.store("Site B", "SITE")
	item := e.item("PIPE")
	e.stock(central, item, 50)
	e.stock(siteA, item, 5)
	proj := e.project(siteA)
	mgrA, tokA := e.user("a@x.com", grant(security.RoleSite, siteA))
	_, tokB := e.user("b@x.com", grant(security.RoleSite, siteB))
	_, tokNone := e.user("none@x.com", grant(security.RoleSite, ids.NewUUID())) // a site manager of a store that no longer exists

	id := e.draft(siteA, central, proj, mgrA, item, 5)
	if c := e.do(tokB, "POST", "/api/material-requests/"+id+"/submit", nil).Code; c != 403 {
		t.Fatalf("B must not submit A's request: %d", c)
	}
	e.mustOK(e.do(tokA, "POST", "/api/material-requests/"+id+"/submit", nil), 200)
	if c := e.do(tokA, "POST", "/api/material-requests/"+id+"/approve", nil).Code; c != 403 {
		t.Fatalf("the requester must not approve their own request: %d", c)
	}
	if c := e.do(tokB, "GET", "/api/material-requests/"+id, nil).Code; c != 404 {
		t.Fatalf("B must not even see A's request: %d", c)
	}
	if c := e.do(tokB, "POST", "/api/material-requests", map[string]any{"requestingStoreId": siteA, "sourceStoreId": central, "projectId": proj,
		"lines": []map[string]any{{"itemId": item, "requestedQuantity": 1}}}).Code; c != 403 {
		t.Fatalf("B must not raise requests for A: %d", c)
	}
	if c := e.do(tokB, "GET", "/api/inventory/site-inventory?storeId="+siteA, nil).Code; c != 403 {
		t.Fatalf("B must not read A's inventory: %d", c)
	}
	if c := e.do(tokB, "POST", "/api/stores/"+siteA+"/consume", map[string]any{"lines": []map[string]any{{"itemId": item, "quantity": 1}}}).Code; c != 403 {
		t.Fatalf("B must not consume A's stock: %d", c)
	}
	var rows []map[string]any
	_ = json.Unmarshal(e.do(tokNone, "GET", "/api/inventory/site-inventory", nil).Body.Bytes(), &rows)
	if len(rows) != 0 {
		t.Fatalf("a user with no accessible store must see no inventory, saw %d rows", len(rows))
	}
	_ = json.Unmarshal(e.do(tokB, "GET", "/api/inventory/site-inventory", nil).Body.Bytes(), &rows)
	if len(rows) != 0 {
		t.Fatalf("B has no stock and must not see A's: %d rows", len(rows))
	}
	if c := e.do(tokB, "POST", "/api/items", map[string]any{"code": "X", "name": "X", "unitOfMeasure": "EA", "category": "ELEC", "reorderThreshold": 0}).Code; c != 403 {
		t.Fatalf("site managers cannot create items: %d", c)
	}
}

func TestConsumeCannotUseReservedStock(t *testing.T) {
	e := newEnv(t)
	central, site := e.store("Central", "CENTRAL"), e.store("Site A", "SITE")
	item := e.item("OIL")
	e.stock(site, item, 10)
	proj := e.project(site)
	mgr, tok := e.user("a@x.com", grant(security.RoleSite, site))
	id := e.draft(central, site, proj, mgr, item, 8) // 8 of the site's 10 are reserved for a transfer out
	_, tokC := e.user("c@x.com", grant(security.RoleCentral, "*"))
	e.mustOK(e.do(tokC, "POST", "/api/material-requests/"+id+"/submit", nil), 200)
	body := map[string]any{"lines": []map[string]any{{"itemId": item, "quantity": 5}}}
	if c := e.do(tok, "POST", "/api/stores/"+site+"/consume", body).Code; c != 422 {
		t.Fatalf("only 2 are available: %d", c)
	}
	body["lines"] = []map[string]any{{"itemId": item, "quantity": 2}}
	if c := e.do(tok, "POST", "/api/stores/"+site+"/consume", body).Code; c != 204 {
		t.Fatalf("consuming the available 2 must work: %d", c)
	}
	e.assertNoDrift()
}

func TestIdempotencyKeyReplaysAndRejectsDifferentBody(t *testing.T) {
	e := newEnv(t)
	central, site := e.store("Central", "CENTRAL"), e.store("Site A", "SITE")
	item := e.item("TAPE")
	e.stock(central, item, 10)
	proj := e.project(site)
	_, tok := e.user("a@x.com", grant(security.RoleSite, site))
	body := map[string]any{"requestingStoreId": site, "sourceStoreId": central, "projectId": proj, "lines": []map[string]any{{"itemId": item, "requestedQuantity": 2}}}
	first := e.do(tok, "POST", "/api/material-requests", body, "Idempotency-Key", "k-1")
	if first.Code != 201 {
		t.Fatalf("%d %s", first.Code, first.Body.String())
	}
	again := e.do(tok, "POST", "/api/material-requests", body, "Idempotency-Key", "k-1")
	if again.Code != 201 || again.Header().Get("Idempotent-Replay") != "true" {
		t.Fatalf("replay expected: %d %v", again.Code, again.Header())
	}
	var a, b map[string]any
	_ = json.Unmarshal(first.Body.Bytes(), &a)
	_ = json.Unmarshal(again.Body.Bytes(), &b)
	if a["id"] != b["id"] {
		t.Fatal("replay must return the original response")
	}
	if n := e.scalar(`SELECT count(*)::text FROM material_request`); n != "1" {
		t.Fatalf("one request expected, got %s", n)
	}
	body["lines"] = []map[string]any{{"itemId": item, "requestedQuantity": 9}}
	if c := e.do(tok, "POST", "/api/material-requests", body, "Idempotency-Key", "k-1").Code; c != 422 {
		t.Fatalf("same key with different content must be refused: %d", c)
	}
}

func TestAuthenticationAndPermissionsOnRoutes(t *testing.T) {
	e := newEnv(t)
	if c := e.do("", "GET", "/api/items", nil).Code; c != 401 {
		t.Fatalf("anonymous: %d", c)
	}
	if c := e.do("garbage", "GET", "/api/items", nil).Code; c != 401 {
		t.Fatalf("bad token: %d", c)
	}
	_, nobody := e.user("n@x.com")
	if c := e.do(nobody, "GET", "/api/items", nil).Code; c != 403 {
		t.Fatalf("a user with no grants: %d", c)
	}
	id, tok := e.user("gone@x.com", grant(security.RoleAdmin, "*"))
	if c := e.do(tok, "GET", "/api/items", nil).Code; c != 200 {
		t.Fatalf("admin: %d", c)
	}
	e.exec(`UPDATE app_users SET active=false WHERE id=$1::uuid`, id)
	time.Sleep(5 * time.Millisecond)
	if c := e.do(tok, "GET", "/api/items", nil).Code; c != 401 {
		t.Fatalf("a deactivated user's token must stop working immediately: %d", c)
	}
	if c := e.do(tok, "GET", "/api/items/not-a-uuid", nil).Code; c == 500 {
		t.Fatal("malformed ids must not be server errors")
	}
}

func TestEveryRouteDeclaresAPermission(t *testing.T) {
	e := newEnv(t)
	_ = e
	srv := New(e.pool, security.LocalVerifier{S: e.signer}, nil)
	if len(srv.Router.Routes) < 25 {
		t.Fatalf("only %d routes registered", len(srv.Router.Routes))
	}
	for _, r := range srv.Router.Routes {
		if r.Perm == "" {
			t.Errorf("%s has no permission", r.Pattern)
		}
	}
}

func nil2ctx() context.Context { return context.Background() }

// An over-delivery must not inflate usable stock: only what was bought is usable, the surplus is quarantined.
func TestOverDeliveryIsQuarantinedNotAddedToUsableStock(t *testing.T) {
	e := newEnv(t)
	central := e.store("Central", "CENTRAL")
	item := e.item("RELAY")
	_, tok := e.user("central@x.com", grant(security.RoleCentral, "*"))
	rc := e.mustOK(e.do(tok, "POST", "/api/expected-receipts", map[string]any{"storeId": central, "supplierName": "ACME", "expectedDate": "2026-12-01",
		"lines": []map[string]any{{"itemId": item, "expectedQuantity": 10}}}), 201)
	line := rc["lines"].([]any)[0].(map[string]any)["id"].(string)
	g := e.mustOK(e.do(tok, "POST", "/api/expected-receipts/"+rc["id"].(string)+"/confirm", map[string]any{"lines": []map[string]any{
		{"lineId": line, "receivedQuantity": 12, "condition": "GOOD"}}}), 200)
	if g["status"] != "VARIANCE" {
		t.Fatalf("an over-delivery is a variance: %v", g["status"])
	}
	if b := e.bal(central, item); b[0] != "10" || b[3] != "2" { // usable 10, frozen 2, never 12 + 2
		t.Fatalf("usable must be the 10 ordered and the 2 extra frozen: on_hand=%s frozen=%s", b[0], b[3])
	}
	if v := e.scalar(`SELECT received_quantity::float8::text FROM expected_receipt_line WHERE id=$1::uuid`, line); v != "12" {
		t.Fatalf("the receipt must still record what physically arrived (12), got %s", v)
	}
	if n := e.scalar(`SELECT count(*)::text FROM discrepancy WHERE dispatched_quantity = 10 AND received_quantity = 12 AND frozen_quantity = 2`); n != "1" {
		t.Fatal("one discrepancy for the 2 surplus units expected")
	}
	if st := e.scalar(`SELECT status FROM expected_receipt WHERE id=$1::uuid`, rc["id"].(string)); st != "PARTIALLY_RECEIVED" {
		t.Fatalf("receipt status %s", st)
	}
	e.assertNoDrift()
}
