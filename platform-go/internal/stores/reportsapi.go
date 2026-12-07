package stores

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/izonehub/platform/internal/platform/audit"
	"github.com/izonehub/platform/internal/platform/httpx"
	"github.com/izonehub/platform/internal/platform/ids"
	"github.com/izonehub/platform/internal/platform/security"
	"github.com/izonehub/platform/internal/reports"
)

const maxCSVRows = 50000

var harare = func() *time.Location {
	if l, err := time.LoadLocation("Africa/Harare"); err == nil {
		return l
	}
	return time.FixedZone("CAT", 2*3600)
}()

// qb collects query parameters so every placeholder is used exactly once and in order.
type qb struct{ args []any }

func (b *qb) p(v any, cast string) string {
	b.args = append(b.args, v)
	return "$" + strconv.Itoa(len(b.args)) + "::" + cast
}

type rparams struct {
	s                                   *Server
	r                                   *http.Request
	c                                   *security.Claims
	sc                                  scopeSet
	from, to, pfrom, pto                string
	storeID, itemID, category, supplier string
	projectID, status                   string
	page, size                          int
}

func (rp *rparams) ctx() context.Context { return rp.r.Context() }

// in restricts a store column to what the user may see.
func (rp *rparams) in(b *qb, col string) string {
	return "(" + b.p(rp.sc.All, "boolean") + " OR " + col + " IN (SELECT id FROM store WHERE site_id::text = ANY(" + b.p(rp.sc.Sites, "text[]") + ")))"
}

func (rp *rparams) optStore(b *qb, col string) string {
	return "(" + b.p(rp.storeID, "text") + " = '' OR " + col + "::text = " + b.p(rp.storeID, "text") + ")"
}

func day(col string) string { return "(" + col + " AT TIME ZONE 'Africa/Harare')::date" }

func (rp *rparams) between(b *qb, col string, cur bool) string {
	f, t := rp.from, rp.to
	if !cur {
		f, t = rp.pfrom, rp.pto
	}
	return day(col) + " BETWEEN " + b.p(f, "date") + " AND " + b.p(t, "date")
}

func (s *Server) parseReport(r *http.Request) (*rparams, error) {
	c := claims(r)
	q := r.URL.Query()
	today := time.Now().In(harare)
	to, from := today, today.AddDate(0, 0, -29)
	var err error
	if v := q.Get("to"); v != "" {
		if to, err = time.ParseInLocation("2006-01-02", v, harare); err != nil {
			return nil, httpx.BadRequest("to must be YYYY-MM-DD")
		}
	}
	if v := q.Get("from"); v != "" {
		if from, err = time.ParseInLocation("2006-01-02", v, harare); err != nil {
			return nil, httpx.BadRequest("from must be YYYY-MM-DD")
		}
	} else if q.Get("to") != "" {
		from = to.AddDate(0, 0, -29)
	}
	if from.After(to) {
		return nil, httpx.BadRequest("from must not be after to")
	}
	if to.Sub(from) > 366*24*time.Hour {
		return nil, httpx.BadRequest("a report period cannot exceed 366 days")
	}
	span := int(to.Sub(from).Hours()/24) + 1
	pto := from.AddDate(0, 0, -1)
	pfrom := pto.AddDate(0, 0, -(span - 1))
	page, size := httpx.PageParams(r)
	return &rparams{s: s, r: r, c: c, sc: scopeFor(c, security.PermReportsRead),
		from: from.Format("2006-01-02"), to: to.Format("2006-01-02"), pfrom: pfrom.Format("2006-01-02"), pto: pto.Format("2006-01-02"),
		storeID: q.Get("storeId"), itemID: q.Get("itemId"), category: strings.ToUpper(q.Get("category")), supplier: strings.TrimSpace(q.Get("supplier")),
		projectID: q.Get("projectId"), status: strings.ToUpper(q.Get("status")), page: page, size: size}, nil
}

func (rp *rparams) filters() map[string]string {
	f := map[string]string{}
	for k, v := range map[string]string{"store": rp.storeID, "item": rp.itemID, "category": rp.category, "supplier": rp.supplier, "project": rp.projectID, "status": rp.status} {
		if v != "" {
			f[k] = v
		}
	}
	if len(f) == 0 {
		return nil
	}
	return f
}

func (rp *rparams) base(kind, title string, withPeriod bool) (*reports.Report, error) {
	rep := &reports.Report{Kind: kind, Title: title, GeneratedAt: time.Now().In(harare), GeneratedBy: rp.c.Email, Scope: reports.Scope{Filters: rp.filters()},
		Summary: reports.Summary{KPIs: []reports.KPI{}, Findings: []reports.Finding{}}, Analysis: []reports.Section{}, Actions: []reports.Action{}}
	if withPeriod {
		rep.Scope.From, rep.Scope.To = rp.from, rp.to
	}
	switch {
	case rp.sc.All:
		rep.Scope.Sites = "All sites"
	case len(rp.sc.Sites) == 0:
		rep.Scope.Sites = "No sites assigned"
	default:
		rows, err := rp.s.pool.Query(rp.ctx(), `SELECT name FROM site WHERE id::text = ANY($1::text[]) ORDER BY name`, rp.sc.Sites)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var names []string
		for rows.Next() {
			var n string
			_ = rows.Scan(&n)
			names = append(names, n)
		}
		if len(names) > 5 {
			names = append(names[:5], fmt.Sprintf("+%d more", len(names)-5))
		}
		rep.Scope.Sites = strings.Join(names, ", ")
	}
	return rep, nil
}

// ---- query helpers ----

func (rp *rparams) num(b *qb, sql string) float64 {
	var v float64
	if err := rp.s.pool.QueryRow(rp.ctx(), sql, b.args...).Scan(&v); err != nil {
		panic(reportErr{err})
	}
	return v
}

func (rp *rparams) points(b *qb, sql string) []reports.Point {
	rows, err := rp.s.pool.Query(rp.ctx(), sql, b.args...)
	if err != nil {
		panic(reportErr{err})
	}
	defer rows.Close()
	out := []reports.Point{}
	for rows.Next() {
		var p reports.Point
		if err := rows.Scan(&p.Label, &p.Value); err != nil {
			panic(reportErr{err})
		}
		out = append(out, p)
	}
	return out
}

func (rp *rparams) table(b *qb, sql string, n int, linkCol int) []reports.Row {
	rows, err := rp.s.pool.Query(rp.ctx(), sql, b.args...)
	if err != nil {
		panic(reportErr{err})
	}
	defer rows.Close()
	out := []reports.Row{}
	for rows.Next() {
		cells := make([]string, n)
		ptrs := make([]any, n)
		for i := range cells {
			ptrs[i] = &cells[i]
		}
		var link string
		if linkCol > 0 {
			ptrs = append(ptrs, &link)
		}
		if err := rows.Scan(ptrs...); err != nil {
			panic(reportErr{err})
		}
		out = append(out, reports.Row{Cells: cells, Link: link})
	}
	return out
}

type reportErr struct{ err error }

// weekly builds an 8-week series: agg is e.g. count(*) or sum(delta); cond must already limit to the last 8 weeks.
func weekly(agg, from, tsCol, cond string) string {
	return `SELECT to_char(ws.w,'DD Mon'), COALESCE(x.v,0)::float8 FROM
		(SELECT (date_trunc('week', now() AT TIME ZONE 'Africa/Harare')::date - n*7) AS w FROM generate_series(0,7) n) ws
		LEFT JOIN (SELECT date_trunc('week', ` + tsCol + ` AT TIME ZONE 'Africa/Harare')::date AS w, ` + agg + ` AS v FROM ` + from +
		` WHERE ` + cond + ` GROUP BY 1) x ON x.w = ws.w ORDER BY ws.w`
}

func ptr(v float64) *float64 { return &v }

func kpi(key, label, unit, status string, v float64, prev *float64) reports.KPI {
	return reports.KPI{Key: key, Label: label, Unit: unit, Status: status, Value: v, Previous: prev}
}

func qty(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// exportActions adds the standard export actions when the user may export.
func (rp *rparams) exportActions() []reports.Action {
	if !rp.c.Can(security.PermReportsExport, "") {
		return nil
	}
	mk := func(f, label string) reports.Action {
		q := url.Values{}
		for k, v := range rp.r.URL.Query() {
			if k != "format" && k != "page" && k != "size" {
				q[k] = v
			}
		}
		q.Set("format", f)
		return reports.Action{Key: "export_" + f, Label: label, Kind: reports.ActionExport, Method: "GET", Href: rp.r.URL.Path + "?" + q.Encode()}
	}
	return []reports.Action{mk("csv", "Export authorised records (CSV)"), mk("pdf", "Download as PDF")}
}

type builder func(rp *rparams) (*reports.Report, error)

func (s *Server) reportHandler(kind string, build builder) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		rp, err := s.parseReport(r)
		if err != nil {
			return err
		}
		format := strings.ToLower(r.URL.Query().Get("format"))
		if format == "" {
			format = "json"
		}
		switch format {
		case "json":
		case "csv", "pdf":
			if !rp.c.Can(security.PermReportsExport, "") {
				return httpx.Forbidden("You are not allowed to export reports")
			}
			rp.page, rp.size = 0, maxCSVRows
			if format == "pdf" {
				rp.size = 301
			}
		default:
			return httpx.BadRequest("format must be json, csv or pdf")
		}
		rep, err := runBuilder(rp, build)
		if err != nil {
			return err
		}
		stamp := time.Now().In(harare).Format("2006-01-02")
		switch format {
		case "json":
			httpx.JSON(w, http.StatusOK, rep)
		case "csv":
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-%s.csv"`, kind, stamp))
			if rep.Records.Total > len(rep.Records.Rows) {
				w.Header().Set("X-Report-Truncated", "true")
			}
			if err := reports.WriteCSV(w, rep); err != nil {
				return err
			}
		case "pdf":
			w.Header().Set("Content-Type", "application/pdf")
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-%s.pdf"`, kind, stamp))
			if err := reports.WritePDF(w, rep); err != nil {
				return err
			}
		}
		if format != "json" { // exports leave a trail: who exported what, with which filters, how many rows
			_ = audit.Record(r.Context(), s.pool, "REPORT", ids.NewUUID(), "EXPORTED", rp.c.Email, "", format,
				fmt.Sprintf("%s rows=%d scope=%q query=%q", kind, len(rep.Records.Rows), rep.Scope.Sites, r.URL.RawQuery))
		}
		return nil
	}
}

func runBuilder(rp *rparams, build builder) (rep *reports.Report, err error) {
	defer func() {
		if v := recover(); v != nil {
			if re, ok := v.(reportErr); ok {
				rep, err = nil, re.err
				return
			}
			panic(v)
		}
	}()
	rep, err = build(rp)
	if err == nil && rep != nil {
		rep.Records.Page, rep.Records.Size = rp.page, rp.size
		if len(rep.Records.Rows) < rep.Records.Total && rp.page == 0 && rp.size >= len(rep.Records.Rows) && rp.size > 200 {
			rep.Records.Truncated = true
		}
	}
	return
}

func sev(n float64, warnAt, critAt float64) string {
	switch {
	case n >= critAt:
		return reports.StatusCrit
	case n >= warnAt:
		return reports.StatusWarn
	}
	return reports.StatusOK
}
