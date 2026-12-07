package stores

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/izonehub/platform/internal/platform/httpx"
	"github.com/izonehub/platform/internal/platform/security"
	"github.com/izonehub/platform/internal/reports"
	"github.com/jackc/pgx/v5"
)

// Printed documents use the same four-layer structure and renderers as the reports (docs/REPORT_STANDARD.md):
// a Summary of the key figures, a details table as Layer 2, the lines as Layer 3, and the actions available.

func (s *Server) newDoc(c *security.Claims, kind, title, scope string) *reports.Report {
	return &reports.Report{Kind: kind, Title: title, GeneratedAt: time.Now().In(harare), GeneratedBy: c.Email, Scope: reports.Scope{Sites: scope},
		Summary: reports.Summary{KPIs: []reports.KPI{}, Findings: []reports.Finding{}}, Analysis: []reports.Section{}, Actions: []reports.Action{}}
}

func details(title, explanation string, pairs ...string) reports.Section {
	sec := reports.Section{Key: "details", Title: title, Kind: reports.KindTable, Explanation: explanation,
		Columns: []reports.Column{{Key: "field", Label: "Field", Width: 2}, {Key: "value", Label: "Value", Width: 5}}}
	for i := 0; i+1 < len(pairs); i += 2 {
		sec.Rows = append(sec.Rows, reports.Row{Cells: []string{pairs[i], pairs[i+1]}})
	}
	return sec
}

func (s *Server) sendDoc(w http.ResponseWriter, r *http.Request, rep *reports.Report, defaultFormat, filename string) error {
	format := strings.ToLower(r.URL.Query().Get("format"))
	if format == "" {
		format = defaultFormat
	}
	switch format {
	case "json":
		httpx.JSON(w, http.StatusOK, rep)
	case "pdf":
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Disposition", `inline; filename="`+filename+`.pdf"`)
		return reports.WritePDF(w, rep)
	default:
		return httpx.BadRequest("format must be json or pdf")
	}
	return nil
}

func (rp *rparams) printAction(r *http.Request) reports.Action {
	return reports.Action{Key: "print", Label: "Download as PDF", Kind: reports.ActionExport, Method: "GET", Href: r.URL.Path + "?format=pdf"}
}

func num(v float64) string { return qty(v) }

// ---------------------------------------------------------------- goods received note

func (s *Server) grnNote(w http.ResponseWriter, r *http.Request) error {
	c, id := claims(r), r.PathValue("id")
	var supplier, expDate, status, storeName, site string
	var grnID, ref, grnStatus, recAt, recBy *string
	err := s.pool.QueryRow(r.Context(), `SELECT e.supplier_name, to_char(e.expected_date,'YYYY-MM-DD'), e.status, st.name, st.site_id::text, g.id::text, g.reference_number, g.status,
		to_char(g.received_at AT TIME ZONE 'Africa/Harare','YYYY-MM-DD HH24:MI'), u.full_name
		FROM expected_receipt e JOIN store st ON st.id=e.store_id LEFT JOIN goods_received_note g ON g.expected_receipt_id=e.id LEFT JOIN app_users u ON u.id=g.received_by_id
		WHERE e.id=$1::uuid`, id).Scan(&supplier, &expDate, &status, &storeName, &site, &grnID, &ref, &grnStatus, &recAt, &recBy)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !c.Can(security.PermReceiptsRead, site)) {
		return httpx.NotFound("Expected receipt not found")
	}
	if err != nil {
		return err
	}
	if grnID == nil {
		return httpx.Conflict("No goods received note exists yet: the receipt has not been confirmed")
	}
	rows, err := s.pool.Query(r.Context(), `SELECT i.code, i.name, l.expected_quantity::float8, l.received_quantity::float8, l.condition FROM expected_receipt_line l JOIN item i ON i.id=l.item_id
		WHERE l.expected_receipt_id=$1::uuid ORDER BY i.name`, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	rep := s.newDoc(c, "grn-note", "Goods received note "+*ref, storeName)
	var exp, rec, diff float64
	var lines, variances int
	for rows.Next() {
		var code, name, cond string
		var e, g float64
		if err := rows.Scan(&code, &name, &e, &g, &cond); err != nil {
			return err
		}
		lines++
		exp, rec = exp+e, rec+g
		d := g - e
		if d < 0 {
			diff -= d
		} else {
			diff += d
		}
		if d != 0 || cond != "GOOD" {
			variances++
			rep.Summary.Findings = append(rep.Summary.Findings, reports.Finding{Severity: "warn", Text: fmt.Sprintf("%s %s: expected %s, received %s (%s).", code, name, num(e), num(g), strings.ToLower(cond))})
		}
		rep.Records.Rows = append(rep.Records.Rows, reports.Row{Cells: []string{code, name, num(e), num(g), cond, num(d)}, Link: "/api/expected-receipts/" + id})
	}
	ks := reports.StatusOK
	if variances > 0 {
		ks = reports.StatusWarn
	}
	rep.Summary.KPIs = []reports.KPI{kpi("lines", "Lines", "count", reports.StatusInfo, float64(lines), nil), kpi("expected", "Units expected", "units", reports.StatusInfo, exp, nil),
		kpi("received", "Units received", "units", reports.StatusInfo, rec, nil), kpi("difference", "Units of difference", "units", ks, diff, nil)}
	rep.Analysis = []reports.Section{details("Receipt details", "Who delivered what, where, and who booked it in.",
		"GRN reference", *ref, "GRN status", *grnStatus, "Supplier", supplier, "Store", storeName, "Expected date", expDate, "Received at", deref(recAt), "Received by", deref(recBy), "Receipt status", status)}
	rep.Records.Title, rep.Records.ReconcilesWith, rep.Records.Total = "Lines received", "lines", lines
	rep.Records.Columns = []reports.Column{{Key: "code", Label: "Code", Width: 2}, {Key: "item", Label: "Item", Width: 5}, {Key: "expected", Label: "Expected", Right: true}, {Key: "received", Label: "Received", Right: true}, {Key: "condition", Label: "Condition", Width: 2}, {Key: "difference", Label: "Difference", Right: true}}
	rep.Actions = append(rep.Actions, reports.Action{Key: "open", Label: "Open the expected receipt", Kind: reports.ActionNavigate, Method: "GET", Href: "/api/expected-receipts/" + id})
	if variances > 0 && c.Can(security.PermDiscRead, "") {
		rep.Actions = append(rep.Actions, reports.Action{Key: "discrepancies", Label: "Review the related discrepancies", Kind: reports.ActionNavigate, Method: "GET", Href: "/api/discrepancies?status=OPEN"})
	}
	rep.Actions = append(rep.Actions, (&rparams{}).printAction(r))
	return s.sendDoc(w, r, rep, "pdf", *ref)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ---------------------------------------------------------------- dispatch note

func (s *Server) dispatchNote(w http.ResponseWriter, r *http.Request) error {
	c, id := claims(r), r.PathValue("id")
	sc := scopeFor(c, security.PermRequestsRead)
	var status, from, to, project, dBy, collector, empID, dAt string
	err := s.pool.QueryRow(r.Context(), `SELECT m.status, ss.name, rs.name, p.code || ' ' || p.name, COALESCE(u.full_name,''), d.collector_name, d.collector_employee_id,
		to_char(d.dispatched_at AT TIME ZONE 'Africa/Harare','YYYY-MM-DD HH24:MI')
		FROM material_request m JOIN store rs ON rs.id=m.requesting_store_id JOIN store ss ON ss.id=m.source_store_id JOIN project p ON p.id=m.project_id
		JOIN dispatch d ON d.material_request_id=m.id LEFT JOIN app_users u ON u.id=d.dispatched_by_id
		WHERE m.id=$1::uuid AND ($2::boolean OR rs.site_id::text = ANY($3::text[]) OR ss.site_id::text = ANY($3::text[]) OR m.raised_by_id=$4::uuid) ORDER BY d.dispatched_at DESC LIMIT 1`,
		id, sc.All, sc.Sites, c.Sub).Scan(&status, &from, &to, &project, &dBy, &collector, &empID, &dAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return httpx.NotFound("No dispatch found for this request")
	}
	if err != nil {
		return err
	}
	rows, err := s.pool.Query(r.Context(), `SELECT i.code, i.name, l.approved_quantity::float8, l.dispatched_quantity::float8, l.received_quantity::float8 FROM material_request_line l JOIN item i ON i.id=l.item_id
		WHERE l.material_request_id=$1::uuid ORDER BY l.created_at, l.id`, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	ref := "DN-" + strings.ToUpper(id[:8])
	rep := s.newDoc(c, "dispatch-note", "Dispatch note "+ref, from+" → "+to)
	var disp, got float64
	lines := 0
	for rows.Next() {
		var code, name string
		var a, d, g float64
		if err := rows.Scan(&code, &name, &a, &d, &g); err != nil {
			return err
		}
		if d == 0 && a == 0 {
			continue
		}
		lines++
		disp, got = disp+d, got+g
		rep.Records.Rows = append(rep.Records.Rows, reports.Row{Cells: []string{code, name, num(a), num(d), num(g)}, Link: "/api/material-requests/" + id})
	}
	rep.Summary.KPIs = []reports.KPI{kpi("lines", "Lines", "count", reports.StatusInfo, float64(lines), nil), kpi("dispatched", "Units dispatched", "units", reports.StatusInfo, disp, nil), kpi("received", "Units received so far", "units", reports.StatusInfo, got, nil)}
	if status == "IN_TRANSIT" {
		rep.Summary.Findings = append(rep.Summary.Findings, reports.Finding{Severity: "info", Text: "This delivery is still in transit; the receiving store has not booked it in."})
	}
	if status == "DISCREPANCY" {
		rep.Summary.Findings = append(rep.Summary.Findings, reports.Finding{Severity: "warn", Text: "The receiving store booked in less than was dispatched; see the related discrepancy.", Link: "/api/discrepancies?status=OPEN"})
	}
	rep.Analysis = []reports.Section{details("Dispatch details", "Who sent what, to whom, and who collected it.",
		"Reference", ref, "From", from, "To", to, "Project", project, "Dispatched by", dBy, "Dispatched at", dAt, "Collected by", collector, "Collector employee ID", empID, "Request status", status)}
	rep.Records.Title, rep.Records.ReconcilesWith, rep.Records.Total = "Lines dispatched", "lines", lines
	rep.Records.Columns = []reports.Column{{Key: "code", Label: "Code", Width: 2}, {Key: "item", Label: "Item", Width: 5}, {Key: "approved", Label: "Approved", Right: true}, {Key: "dispatched", Label: "Dispatched", Right: true}, {Key: "received", Label: "Received", Right: true}}
	rep.Actions = []reports.Action{{Key: "open", Label: "Open the request", Kind: reports.ActionNavigate, Method: "GET", Href: "/api/material-requests/" + id}, (&rparams{}).printAction(r)}
	return s.sendDoc(w, r, rep, "pdf", ref)
}

// ---------------------------------------------------------------- stock count audit

func (s *Server) countAudit(defaultFormat string) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		c, id := claims(r), r.PathValue("id")
		sc := scopeFor(c, security.PermCountsRun)
		var status, storeName, by, startedAt string
		err := s.pool.QueryRow(r.Context(), `SELECT k.status, st.name, COALESCE(u.full_name,''), to_char(k.created_at AT TIME ZONE 'Africa/Harare','YYYY-MM-DD HH24:MI')
			FROM stock_count k JOIN store st ON st.id=k.store_id LEFT JOIN app_users u ON u.id=k.initiated_by_id
			WHERE k.id=$1::uuid AND ($2::boolean OR st.site_id::text = ANY($3::text[]))`, id, sc.All, sc.Sites).Scan(&status, &storeName, &by, &startedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return httpx.NotFound("Stock count not found")
		}
		if err != nil {
			return err
		}
		rows, err := s.pool.Query(r.Context(), `SELECT i.code, i.name, l.system_quantity_snapshot::float8, l.physical_quantity::float8, l.variance_quantity::float8, l.status,
			(SELECT a.status FROM stock_adjustment a WHERE a.source_count_line_id=l.id ORDER BY a.created_at DESC LIMIT 1)
			FROM stock_count_line l JOIN item i ON i.id=l.item_id WHERE l.stock_count_id=$1::uuid ORDER BY abs(COALESCE(l.variance_quantity,0)) DESC, i.name`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		rep := s.newDoc(c, "stock-count-audit", "Stock count audit — "+storeName, storeName)
		var lines, counted, withVar, adjRaised, pendingSign, uncounted int
		var net, gross float64
		var varianceRows []reports.Row
		for rows.Next() {
			var code, name, lst string
			var snap float64
			var phys, vr *float64
			var adj *string
			if err := rows.Scan(&code, &name, &snap, &phys, &vr, &lst, &adj); err != nil {
				return err
			}
			lines++
			physS, varS := "", ""
			if phys != nil {
				counted++
				physS = num(*phys)
			} else {
				uncounted++
			}
			if vr != nil {
				varS = num(*vr)
				if *vr != 0 {
					withVar++
					net += *vr
					if *vr < 0 {
						gross -= *vr
					} else {
						gross += *vr
					}
					varianceRows = append(varianceRows, reports.Row{Cells: []string{code, name, num(snap), physS, varS, lst}})
				}
			}
			if lst == "ADJUSTMENT_RAISED" {
				adjRaised++
			}
			if adj != nil && *adj == "PENDING_COUNTERSIGNATURE" {
				pendingSign++
			}
			rep.Records.Rows = append(rep.Records.Rows, reports.Row{Cells: []string{code, name, num(snap), physS, varS, humanize(lst)}, Link: "/api/stock-counts/" + id})
		}
		sevVar := reports.StatusOK
		if withVar > 0 {
			sevVar = reports.StatusWarn
		}
		rep.Summary.KPIs = []reports.KPI{kpi("lines", "Lines on the count", "count", reports.StatusInfo, float64(lines), nil), kpi("counted", "Counted", "count", reports.StatusInfo, float64(counted), nil),
			kpi("variances", "Lines with a variance", "count", sevVar, float64(withVar), nil), kpi("net", "Net variance", "units", reports.StatusInfo, net, nil),
			kpi("gross", "Total units of difference", "units", reports.StatusInfo, gross, nil), kpi("adjusted", "Adjustments raised", "count", reports.StatusInfo, float64(adjRaised), nil)}
		if uncounted > 0 {
			rep.Summary.Findings = append(rep.Summary.Findings, reports.Finding{Severity: "warn", Text: fmt.Sprintf("%d line(s) have not been counted yet.", uncounted)})
		}
		if pendingSign > 0 {
			rep.Summary.Findings = append(rep.Summary.Findings, reports.Finding{Severity: "warn", Text: fmt.Sprintf("%d adjustment(s) are waiting for a countersignature; stock has not changed yet.", pendingSign), Link: "/api/stock-adjustments?pendingCountersignature=true"})
		}
		if withVar == 0 && uncounted == 0 && lines > 0 {
			rep.Summary.Findings = append(rep.Summary.Findings, reports.Finding{Severity: "info", Text: "Every line was counted and matches the system quantity."})
		}
		rep.Analysis = []reports.Section{
			details("Count details", "When the count was taken and by whom.", "Store", storeName, "Status", humanize(status), "Started", startedAt, "Started by", by),
			{Key: "variances", Title: "Lines with a variance", Kind: reports.KindTable, Explanation: "Largest differences first. Negative means the shelf holds less than the system says.",
				Columns: []reports.Column{{Key: "code", Label: "Code", Width: 2}, {Key: "item", Label: "Item", Width: 5}, {Key: "system", Label: "System", Right: true}, {Key: "physical", Label: "Physical", Right: true}, {Key: "variance", Label: "Variance", Right: true}, {Key: "status", Label: "Status", Width: 3}}, Rows: varianceRows},
		}
		rep.Records.Title, rep.Records.ReconcilesWith, rep.Records.Total = "Count lines", "lines", lines
		rep.Records.Columns = []reports.Column{{Key: "code", Label: "Code", Width: 2}, {Key: "item", Label: "Item", Width: 5}, {Key: "system", Label: "System", Right: true}, {Key: "physical", Label: "Physical", Right: true}, {Key: "variance", Label: "Variance", Right: true}, {Key: "status", Label: "Status", Width: 3}}
		rep.Actions = []reports.Action{{Key: "open", Label: "Open the stock count", Kind: reports.ActionNavigate, Method: "GET", Href: "/api/stock-counts/" + id}}
		if pendingSign > 0 && c.Can(security.PermAdjustSign, "") {
			rep.Actions = append(rep.Actions, reports.Action{Key: "countersign", Label: "Review adjustments awaiting countersignature", Kind: reports.ActionNavigate, Method: "GET", Href: "/api/stock-adjustments?pendingCountersignature=true"})
		}
		rep.Actions = append(rep.Actions, (&rparams{}).printAction(r))
		return s.sendDoc(w, r, rep, defaultFormat, "stock-count-"+id[:8])
	}
}

func humanize(s string) string {
	s = strings.ReplaceAll(strings.ToLower(s), "_", " ")
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
