package stores

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/izonehub/platform/internal/platform/security"
	"github.com/izonehub/platform/internal/reports"
)

type world struct {
	e                                         *env
	central, siteA, siteB                     string
	item1, item2                              string
	tokAdmin, tokCentral, tokA, tokB, tokView string
}

// scenario: central stock, an over-delivered receipt, an overdue receipt from a differently spelled supplier,
// a transfer to Site A that arrives short, and a pending request from Site B.
func newWorld(t *testing.T) *world {
	e := newEnv(t)
	w := &world{e: e}
	w.central, w.siteA, w.siteB = e.store("Central", "CENTRAL"), e.store("Site A", "SITE"), e.store("Site B", "SITE")
	w.item1, w.item2 = e.item("FUSE"), e.item("RELAY")
	e.exec(`UPDATE item SET reorder_threshold = 10`)
	e.stock(w.central, w.item1, 100)
	e.stock(w.central, w.item2, 3) // below its reorder level
	e.stock(w.siteA, w.item1, 5)
	_, w.tokAdmin = e.user("admin@x.com", grant(security.RoleAdmin, "*"))
	_, w.tokCentral = e.user("central@x.com", grant(security.RoleCentral, "*"))
	mgrA, tokA := e.user("a@x.com", grant(security.RoleSite, w.siteA))
	mgrB, tokB := e.user("b@x.com", grant(security.RoleSite, w.siteB))
	w.tokA, w.tokB = tokA, tokB
	_, w.tokView = e.user("viewer@x.com", grant(security.RoleViewer, "*"))

	today := time.Now().In(harare).Format("2006-01-02")
	yesterday := time.Now().In(harare).AddDate(0, 0, -1).Format("2006-01-02")
	r1 := e.mustOK(e.do(w.tokAdmin, "POST", "/api/expected-receipts", map[string]any{"storeId": w.central, "supplierName": "ACME", "expectedDate": today,
		"lines": []map[string]any{{"itemId": w.item1, "expectedQuantity": 10}}}), 201)
	line := r1["lines"].([]any)[0].(map[string]any)["id"].(string)
	e.mustOK(e.do(w.tokAdmin, "POST", "/api/expected-receipts/"+r1["id"].(string)+"/confirm", map[string]any{"lines": []map[string]any{{"lineId": line, "receivedQuantity": 12, "condition": "GOOD"}}}), 200)
	e.mustOK(e.do(w.tokAdmin, "POST", "/api/expected-receipts", map[string]any{"storeId": w.central, "supplierName": "  acme ", "expectedDate": yesterday,
		"lines": []map[string]any{{"itemId": w.item2, "expectedQuantity": 5}}}), 201)

	proj := e.project(w.siteA)
	id := e.draft(w.siteA, w.central, proj, mgrA, w.item1, 20)
	e.mustOK(e.do(tokA, "POST", "/api/material-requests/"+id+"/submit", nil), 200)
	e.mustOK(e.do(w.tokCentral, "POST", "/api/material-requests/"+id+"/approve", map[string]any{"quantities": []int{20}}), 200)
	e.mustOK(e.do(w.tokCentral, "POST", "/api/material-requests/"+id+"/dispatch", map[string]any{"collectorName": "T", "collectorEmployeeId": "E1"}), 200)
	e.mustOK(e.do(tokA, "POST", "/api/material-requests/"+id+"/receive", map[string]any{"quantities": []int{17}}), 200)
	pb := e.project(w.siteB)
	idB := e.draft(w.siteB, w.central, pb, mgrB, w.item1, 4)
	e.mustOK(e.do(tokB, "POST", "/api/material-requests/"+idB+"/submit", nil), 200)
	return w
}

func (w *world) get(tok, path string) (*reports.Report, *httptest.ResponseRecorder) {
	rec := w.e.do(tok, "GET", path, nil)
	var r reports.Report
	if rec.Code == 200 && strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
			w.e.t.Fatalf("%s: %v", path, err)
		}
	}
	return &r, rec
}

var reportPaths = []string{"/api/reports/dashboard", "/api/reports/current-stock", "/api/reports/grns", "/api/reports/supplier-performance", "/api/reports/discrepancies", "/api/reports/project-consumption"}

func TestEveryReportHasFourLayersAndTheLayersAgree(t *testing.T) {
	w := newWorld(t)
	for _, path := range reportPaths {
		for who, tok := range map[string]string{"admin": w.tokAdmin, "siteA": w.tokA, "siteB": w.tokB, "viewer": w.tokView} {
			r, rec := w.get(tok, path)
			if rec.Code != 200 {
				t.Fatalf("%s as %s: %d %s", path, who, rec.Code, rec.Body.String())
			}
			// the four layers, in the standard shape
			if len(r.Summary.KPIs) == 0 || r.Summary.Findings == nil || r.Analysis == nil || len(r.Records.Columns) == 0 || r.Actions == nil {
				t.Errorf("%s as %s: a layer is missing: %+v", path, who, r)
			}
			// Layer 1 and Layer 3 reconcile
			var pop *reports.KPI
			for i := range r.Summary.KPIs {
				if r.Summary.KPIs[i].Key == r.Records.ReconcilesWith {
					pop = &r.Summary.KPIs[i]
				}
			}
			if pop == nil || int(pop.Value) != r.Records.Total {
				t.Errorf("%s as %s: KPI %q does not match the %d underlying records", path, who, r.Records.ReconcilesWith, r.Records.Total)
			}
			for _, row := range r.Records.Rows {
				if len(row.Cells) != len(r.Records.Columns) || !strings.HasPrefix(row.Link, "/api/") {
					t.Errorf("%s as %s: malformed row %+v", path, who, row)
				}
			}
			for _, s := range r.Analysis {
				if s.Explanation == "" || s.Title == "" {
					t.Errorf("%s: analysis section %q must explain itself", path, s.Key)
				}
			}
			if r.GeneratedBy == "" || r.Scope.Sites == "" {
				t.Errorf("%s: header incomplete", path)
			}
		}
	}
}

func TestReportsOnlyContainWhatTheUserMayHaveSeen(t *testing.T) {
	w := newWorld(t)
	stock, _ := w.get(w.tokA, "/api/reports/current-stock")
	if stock.Records.Total != 1 || stock.Records.Rows[0].Cells[0] != "Site A" || stock.Scope.Sites != "Site A" {
		t.Fatalf("site A sees only its own stock line: %+v / %s", stock.Records, stock.Scope.Sites)
	}
	if len(stock.Summary.KPIs) > 1 && stock.Summary.KPIs[1].Value != 22 { // 5 on hand + 17 received
		t.Errorf("site A usable units = %v, want 22 (no other store's stock may leak into a total)", stock.Summary.KPIs[1].Value)
	}
	if b, _ := w.get(w.tokB, "/api/reports/current-stock"); b.Records.Total != 0 || b.Scope.Sites != "Site B" {
		t.Fatalf("site B has no stock and must not see anyone else's: %+v", b.Records)
	}
	admin, _ := w.get(w.tokAdmin, "/api/reports/current-stock")
	if admin.Scope.Sites != "All sites" || admin.Records.Total < 3 {
		t.Fatalf("admin: %+v", admin.Records)
	}
	// transfers are visible at both ends, never to an unrelated site
	if a, _ := w.get(w.tokA, "/api/reports/project-consumption"); a.Records.Total != 1 {
		t.Fatalf("site A raised one request: %d", a.Records.Total)
	}
	if b, _ := w.get(w.tokB, "/api/reports/project-consumption"); b.Records.Total != 1 {
		t.Fatalf("site B raised one request and must not see site A's: %d", b.Records.Total)
	}
	if d, _ := w.get(w.tokA, "/api/reports/discrepancies"); d.Records.Total != 1 {
		t.Fatalf("site A received short, so it sees that discrepancy: %d", d.Records.Total)
	}
	if d, _ := w.get(w.tokB, "/api/reports/discrepancies"); d.Records.Total != 0 {
		t.Fatalf("site B is not party to any discrepancy: %d", d.Records.Total)
	}
	// the dashboard's low-stock list is limited the same way
	if d, _ := w.get(w.tokB, "/api/reports/dashboard"); d.Records.Total != 0 {
		t.Fatalf("site B's dashboard must not list central's low stock: %d", d.Records.Total)
	}
	if d, _ := w.get(w.tokAdmin, "/api/reports/dashboard"); d.Records.Total != 1 {
		t.Fatalf("central's relay (3 units, reorder at 10) is the one low line: %d", d.Records.Total)
	}
	// the stock report can be filtered to the low lines the dashboard links to
	if lo, _ := w.get(w.tokAdmin, "/api/reports/current-stock?status=LOW"); lo.Records.Total != 1 {
		t.Fatalf("status=LOW: %d", lo.Records.Total)
	}
}

func TestReceiptsAndSuppliersReport(t *testing.T) {
	w := newWorld(t)
	r, _ := w.get(w.tokAdmin, "/api/reports/supplier-performance")
	if r.Title != "Supplier performance" || r.Analysis[0].Key != "suppliers" {
		t.Fatalf("the supplier view leads with the scorecard: %s / %s", r.Title, r.Analysis[0].Key)
	}
	rows := r.Analysis[0].Rows
	if len(rows) != 1 || rows[0].Cells[0] != "Acme" || rows[0].Cells[1] != "2" {
		t.Fatalf("'ACME' and '  acme ' are one supplier with two receipts: %+v", rows)
	}
	g, _ := w.get(w.tokAdmin, "/api/reports/grns?from="+time.Now().In(harare).AddDate(0, 0, -3).Format("2006-01-02"))
	kpi := map[string]float64{}
	for _, k := range g.Summary.KPIs {
		kpi[k.Key] = k.Value
	}
	if kpi["due"] != 2 || kpi["received"] != 1 || kpi["overdue"] != 1 || kpi["variance"] != 1 {
		t.Fatalf("kpis %v", kpi)
	}
	if kpi["fill_rate"] != 100 { // 12 received against 10 expected counts as 10 of 10, never 120%
		t.Fatalf("fill rate must be capped at the expected quantity, got %v", kpi["fill_rate"])
	}
	if f, _ := w.get(w.tokAdmin, "/api/reports/grns?supplier=ACME"); f.Records.Total != 2 {
		t.Fatalf("supplier filter ignores case and spacing: %d", f.Records.Total)
	}
}

func TestExportsAreAuthorisedScopedAndAudited(t *testing.T) {
	w := newWorld(t)
	rec := w.e.do(w.tokA, "GET", "/api/reports/current-stock?format=csv", nil)
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") || !strings.Contains(rec.Header().Get("Content-Disposition"), "current-stock-") {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
	rows, err := csv.NewReader(bytes.NewReader(rec.Body.Bytes())).ReadAll()
	if err != nil || len(rows) != 2 || rows[1][0] != "Site A" {
		t.Fatalf("site A's export holds only site A's stock line: %v %v", err, rows)
	}
	pdf := w.e.do(w.tokAdmin, "GET", "/api/reports/dashboard?format=pdf", nil)
	if pdf.Code != 200 || !bytes.HasPrefix(pdf.Body.Bytes(), []byte("%PDF-")) || pdf.Header().Get("Content-Type") != "application/pdf" {
		t.Fatalf("pdf: %d %v", pdf.Code, pdf.Header())
	}
	for _, p := range reportPaths { // every report must render as a document
		if c := w.e.do(w.tokAdmin, "GET", p+"?format=pdf", nil); c.Code != 200 || !bytes.HasPrefix(c.Body.Bytes(), []byte("%PDF-")) {
			t.Errorf("%s as pdf: %d", p, c.Code)
		}
	}
	if n := w.e.scalar(`SELECT count(*)::text FROM audit_log WHERE entity_type='REPORT' AND action='EXPORTED' AND performed_by='a@x.com'`); n != "1" {
		t.Fatalf("each export must be audited with who exported: %s", n)
	}
	if d := w.e.scalar(`SELECT description FROM audit_log WHERE entity_type='REPORT' AND performed_by='a@x.com'`); !strings.Contains(d, "current-stock") || !strings.Contains(d, "rows=1") {
		t.Fatalf("audit detail: %s", d)
	}
	// a read-only role can view but not export, and is not offered export or workflow actions
	if c := w.e.do(w.tokView, "GET", "/api/reports/current-stock?format=csv", nil).Code; c != 403 {
		t.Fatalf("viewer export: %d", c)
	}
	v, _ := w.get(w.tokView, "/api/reports/dashboard")
	for _, a := range v.Actions {
		if a.Kind == reports.ActionExport || a.Kind == reports.ActionCommand {
			t.Errorf("a viewer must not be offered %q", a.Key)
		}
	}
	adm, _ := w.get(w.tokAdmin, "/api/reports/dashboard")
	keys := map[string]bool{}
	for _, a := range adm.Actions {
		keys[a.Key] = true
	}
	if !keys["export_csv"] || !keys["export_pdf"] || !keys["raise_request"] || !keys["review_approvals"] {
		t.Fatalf("admin should be offered these actions: %v", keys)
	}
	if c := w.e.do(w.tokAdmin, "GET", "/api/reports/dashboard?format=xml", nil).Code; c != 400 {
		t.Fatalf("unknown format: %d", c)
	}
}

func TestReportPeriodsAreValidatedAndComparedWithThePreviousPeriod(t *testing.T) {
	w := newWorld(t)
	for _, q := range []string{"?from=2026-12-31&to=2026-01-01", "?from=nope", "?to=31-12-2026", "?from=2020-01-01&to=2026-01-01"} {
		if c := w.e.do(w.tokAdmin, "GET", "/api/reports/dashboard"+q, nil).Code; c != 400 {
			t.Errorf("%s: %d", q, c)
		}
	}
	r, _ := w.get(w.tokAdmin, "/api/reports/dashboard")
	today := time.Now().In(harare)
	if r.Scope.To != today.Format("2006-01-02") || r.Scope.From != today.AddDate(0, 0, -29).Format("2006-01-02") {
		t.Fatalf("default is the last 30 days: %s..%s", r.Scope.From, r.Scope.To)
	}
	for _, k := range r.Summary.KPIs {
		if (k.Key == "requests" || k.Key == "receipts") && k.Previous == nil {
			t.Errorf("%s must carry the previous period for comparison", k.Key)
		}
	}
	if req := func() float64 {
		for _, k := range r.Summary.KPIs {
			if k.Key == "requests" {
				return k.Value
			}
		}
		return -1
	}(); req != 2 {
		t.Fatalf("two requests were raised in the period: %v", req)
	}
}

func TestStockReportPreviousPeriodComesFromTheLedger(t *testing.T) {
	w := newWorld(t)
	prev := func() float64 {
		r, _ := w.get(w.tokAdmin, "/api/reports/current-stock")
		for _, k := range r.Summary.KPIs {
			if k.Key == "usable" {
				if k.Previous == nil {
					t.Fatal("usable must carry a previous-period value")
				}
				return *k.Previous
			}
		}
		t.Fatal("no usable KPI")
		return 0
	}
	// everything in the scenario happened today, so nothing was on the books at the end of the previous period
	if p := prev(); p != 0 {
		t.Fatalf("previous usable should be 0, got %v", p)
	}
	// a movement booked 40 days ago (before the previous period ended 30 days ago) must now count
	w.e.exec(`INSERT INTO stock_movement (store_id, item_id, bucket, delta, ref_type, occurred_at) VALUES ($1::uuid,$2::uuid,'USABLE',50,'TEST', now() - interval '40 days')`, w.central, w.item1)
	if p := prev(); p != 50 {
		t.Fatalf("previous usable should now be 50 (rebuilt from the ledger as of the end of the previous period), got %v", p)
	}
}
