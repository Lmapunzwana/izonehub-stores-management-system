package stores

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/izonehub/platform/internal/platform/security"
	"github.com/izonehub/platform/internal/reports"
)

const lowFrom = `store_inventory x JOIN store st ON st.id=x.store_id AND st.active JOIN item i ON i.id=x.item_id AND i.active
	LEFT JOIN low_stock_threshold t ON t.store_id=x.store_id AND t.item_id=x.item_id`
const lowCond = `COALESCE(t.threshold, i.reorder_threshold) > 0 AND x.quantity_on_hand - x.quantity_reserved <= COALESCE(t.threshold, i.reorder_threshold)`

const discFrom = `discrepancy d LEFT JOIN goods_received_note g ON g.id=d.grn_id LEFT JOIN receipt rc ON rc.id=d.receipt_id
	LEFT JOIN material_request mr ON mr.id=rc.material_request_id LEFT JOIN stock_count sc ON sc.id=d.stock_count_id JOIN item i ON i.id=d.item_id`
const discStore = `COALESCE(g.store_id, mr.source_store_id, sc.store_id)`
const discSource = `CASE WHEN d.grn_id IS NOT NULL THEN 'GRN' WHEN d.receipt_id IS NOT NULL THEN 'Transfer' WHEN d.stock_count_id IS NOT NULL THEN 'Stock count'
	WHEN d.stock_return_id IS NOT NULL THEN 'Return' ELSE 'Other' END`

var openReceipt = `('SUBMITTED','SUPPLIER_CONFIRMED','IN_TRANSIT','DELAYED','AWAITING_GRN')`

func (rp *rparams) limit(b *qb) string {
	return " LIMIT " + b.p(rp.size, "int") + " OFFSET " + b.p(rp.page*rp.size, "int")
}

// discScope limits discrepancies to the user's sites. A transfer discrepancy is visible at both ends (source and
// receiving store); one with no traceable store is visible to all-site users only.
func (rp *rparams) discScope(b *qb) string {
	all, sites := b.p(rp.sc.All, "boolean"), b.p(rp.sc.Sites, "text[]")
	my := "(SELECT id FROM store WHERE site_id::text = ANY(" + sites + "))"
	return "(" + all + " OR g.store_id IN " + my + " OR mr.source_store_id IN " + my + " OR mr.requesting_store_id IN " + my + " OR sc.store_id IN " + my + ")"
}

func (rp *rparams) can(perm string) bool { return rp.c.Can(perm, "") }

// ---------------------------------------------------------------- dashboard

func buildDashboard(rp *rparams) (*reports.Report, error) {
	rep, err := rp.base("dashboard", "Stores dashboard", true)
	if err != nil {
		return nil, err
	}
	var low, usable, frozen, pending, transit, openDisc, overdue, oldest float64

	b := &qb{}
	low = rp.num(b, `SELECT count(*)::float8 FROM `+lowFrom+` WHERE `+rp.in(b, "x.store_id")+` AND `+lowCond)
	b = &qb{}
	rp.row(b, `SELECT COALESCE(sum(x.quantity_on_hand),0)::float8, COALESCE(sum(x.quantity_frozen),0)::float8 FROM store_inventory x WHERE `+rp.in(b, "x.store_id"), &usable, &frozen)
	b = &qb{}
	pending = rp.num(b, `SELECT count(*)::float8 FROM material_request m WHERE (m.status='PENDING_APPROVAL' AND `+rp.in(b, "m.source_store_id")+
		`) OR (m.status='PENDING_CENTRAL_APPROVAL' AND `+b.p(rp.sc.All, "boolean")+`)`)
	b = &qb{}
	transit = rp.num(b, `SELECT count(*)::float8 FROM material_request m WHERE m.status='IN_TRANSIT' AND (`+rp.in(b, "m.source_store_id")+` OR `+rp.in(b, "m.requesting_store_id")+`)`)
	b = &qb{}
	rp.row(b, `SELECT count(*)::float8, COALESCE(max(extract(day FROM now() - d.created_at)),0)::float8 FROM `+discFrom+` WHERE d.status <> 'RESOLVED' AND `+rp.discScope(b), &openDisc, &oldest)
	b = &qb{}
	overdue = rp.num(b, `SELECT count(*)::float8 FROM expected_receipt e WHERE e.status IN `+openReceipt+` AND e.expected_date < (now() AT TIME ZONE 'Africa/Harare')::date AND `+rp.in(b, "e.store_id"))

	reqCount := func(cur bool) float64 {
		b := &qb{}
		return rp.num(b, `SELECT count(*)::float8 FROM material_request m WHERE `+rp.between(b, "m.created_at", cur)+` AND (`+rp.in(b, "m.source_store_id")+` OR `+rp.in(b, "m.requesting_store_id")+`)`)
	}
	grnCount := func(cur bool) float64 {
		b := &qb{}
		return rp.num(b, `SELECT count(*)::float8 FROM goods_received_note g WHERE `+rp.between(b, "g.received_at", cur)+` AND `+rp.in(b, "g.store_id"))
	}
	rep.Summary.KPIs = []reports.KPI{
		kpi("low_stock", "Stock lines at or below reorder level", "count", sev(low, 1, 10), low, nil),
		kpi("usable", "Usable units on hand", "units", reports.StatusInfo, usable, nil),
		kpi("pending_approval", "Requests awaiting approval", "count", sev(pending, 1, 5), pending, nil),
		kpi("in_transit", "Transfers in transit", "count", reports.StatusInfo, transit, nil),
		kpi("open_discrepancies", "Open discrepancies", "count", sev(openDisc, 1, 5), openDisc, nil),
		kpi("overdue_receipts", "Overdue expected receipts", "count", sev(overdue, 1, 3), overdue, nil),
		kpi("requests", "Requests raised in period", "count", reports.StatusInfo, reqCount(true), ptr(reqCount(false))),
		kpi("receipts", "Goods received (GRNs) in period", "count", reports.StatusInfo, grnCount(true), ptr(grnCount(false))),
	}

	if low > 0 {
		rep.Summary.Findings = append(rep.Summary.Findings, reports.Finding{Severity: sev(low, 1, 10), Text: fmt.Sprintf("%d stock line(s) are at or below their reorder level.", int(low)), Link: "/api/reports/current-stock?status=LOW"})
	}
	if pending > 0 {
		rep.Summary.Findings = append(rep.Summary.Findings, reports.Finding{Severity: "warn", Text: fmt.Sprintf("%d material request(s) are waiting for approval.", int(pending)), Link: "/api/material-requests?status=PENDING_APPROVAL"})
	}
	if openDisc > 0 {
		s := "warn"
		if oldest > 7 {
			s = "critical"
		}
		rep.Summary.Findings = append(rep.Summary.Findings, reports.Finding{Severity: s, Text: fmt.Sprintf("%d discrepancy(ies) are open; the oldest has been open for %d day(s).", int(openDisc), int(oldest)), Link: "/api/discrepancies?status=OPEN"})
	}
	if overdue > 0 {
		rep.Summary.Findings = append(rep.Summary.Findings, reports.Finding{Severity: "warn", Text: fmt.Sprintf("%d expected receipt(s) are past their expected date and not yet received.", int(overdue)), Link: "/api/expected-receipts?status=AWAITING_GRN"})
	}
	if frozen > 0 {
		rep.Summary.Findings = append(rep.Summary.Findings, reports.Finding{Severity: "info", Text: fmt.Sprintf("%s unit(s) are frozen pending investigation and cannot be issued.", qty(frozen))})
	}

	b = &qb{}
	byStatus := rp.points(b, `SELECT initcap(replace(lower(m.status),'_',' ')), count(*)::float8 FROM material_request m WHERE `+rp.between(b, "m.created_at", true)+` AND (`+rp.in(b, "m.source_store_id")+` OR `+rp.in(b, "m.requesting_store_id")+`) GROUP BY 1 ORDER BY 2 DESC`)
	b = &qb{}
	reqWeek := rp.points(b, weekly("count(*)", "material_request m", "m.created_at", "m.created_at > now() - interval '60 days' AND ("+rp.in(b, "m.source_store_id")+" OR "+rp.in(b, "m.requesting_store_id")+")"))
	b = &qb{}
	grnWeek := rp.points(b, weekly("count(*)", "goods_received_note g", "g.received_at", "g.received_at > now() - interval '60 days' AND "+rp.in(b, "g.store_id")))
	b = &qb{}
	byStore := rp.points(b, `SELECT st.name, sum(x.quantity_on_hand)::float8 FROM store_inventory x JOIN store st ON st.id=x.store_id WHERE `+rp.in(b, "x.store_id")+` GROUP BY st.name HAVING sum(x.quantity_on_hand) > 0 ORDER BY 2 DESC LIMIT 10`)
	rep.Analysis = []reports.Section{
		{Key: "requests_by_status", Title: "Requests raised in the period, by status", Kind: reports.KindBar,
			Explanation: "Where this period's material requests currently stand. A large 'Pending approval' share means requests are waiting on a person.", Series: []reports.Series{{Name: "requests", Points: byStatus}}},
		{Key: "weekly_activity", Title: "Weekly activity (last 8 weeks)", Kind: reports.KindLine,
			Explanation: "Material requests raised and goods received per week. Diverging lines mean demand is outrunning deliveries or the reverse.",
			Series:      []reports.Series{{Name: "Requests", Points: reqWeek}, {Name: "GRNs", Points: grnWeek}}},
		{Key: "stock_by_store", Title: "Usable stock by store", Kind: reports.KindBar, Explanation: "Usable units on hand in the ten largest stores you can see.", Series: []reports.Series{{Name: "units", Points: byStore}}},
	}

	b = &qb{}
	total := int(rp.num(b, `SELECT count(*)::float8 FROM `+lowFrom+` WHERE `+rp.in(b, "x.store_id")+` AND `+lowCond))
	b = &qb{}
	sql := `SELECT st.name, i.code, i.name, trim_scale(x.quantity_on_hand)::text, trim_scale(x.quantity_reserved)::text,
		trim_scale(x.quantity_on_hand - x.quantity_reserved)::text, trim_scale(COALESCE(t.threshold, i.reorder_threshold))::text,
		'/api/inventory/items/' || i.id || '/stock?storeId=' || st.id FROM ` + lowFrom + ` WHERE ` + rp.in(b, "x.store_id") + ` AND ` + lowCond +
		` ORDER BY (x.quantity_on_hand - x.quantity_reserved) - COALESCE(t.threshold, i.reorder_threshold), st.name, i.name` + rp.limit(b)
	rep.Records = reports.Records{Title: "Stock lines at or below reorder level", ReconcilesWith: "low_stock", Total: total, Rows: rp.table(b, sql, 7, 1),
		Columns: []reports.Column{{Key: "store", Label: "Store", Width: 3}, {Key: "code", Label: "Code", Width: 2}, {Key: "item", Label: "Item", Width: 4},
			{Key: "on_hand", Label: "On hand", Right: true}, {Key: "reserved", Label: "Reserved", Right: true}, {Key: "available", Label: "Available", Right: true}, {Key: "reorder", Label: "Reorder at", Right: true}}}

	if rp.can(security.PermRequestsApprove) && pending > 0 {
		rep.Actions = append(rep.Actions, reports.Action{Key: "review_approvals", Label: "Review requests awaiting approval", Kind: reports.ActionNavigate, Method: "GET", Href: "/api/material-requests?status=PENDING_APPROVAL"})
	}
	if rp.can(security.PermRequestsCreate) && low > 0 {
		rep.Actions = append(rep.Actions, reports.Action{Key: "raise_request", Label: "Raise a material request for low-stock items", Kind: reports.ActionCommand, Method: "POST", Href: "/api/material-requests"})
	}
	if rp.can(security.PermReceiptsConfirm) && overdue > 0 {
		rep.Actions = append(rep.Actions, reports.Action{Key: "review_overdue", Label: "Review overdue expected receipts", Kind: reports.ActionNavigate, Method: "GET", Href: "/api/expected-receipts?status=AWAITING_GRN"})
	}
	if rp.can(security.PermDiscRead) && openDisc > 0 {
		rep.Actions = append(rep.Actions, reports.Action{Key: "review_discrepancies", Label: "Review open discrepancies", Kind: reports.ActionNavigate, Method: "GET", Href: "/api/discrepancies?status=OPEN"})
	}
	rep.Actions = append(rep.Actions, rp.exportActions()...)
	return rep, nil
}

func (rp *rparams) row(b *qb, sql string, dest ...any) {
	if err := rp.s.pool.QueryRow(rp.ctx(), sql, b.args...).Scan(dest...); err != nil {
		panic(reportErr{err})
	}
}

// ---------------------------------------------------------------- stock position

func buildStock(rp *rparams) (*reports.Report, error) {
	rep, err := rp.base("current-stock", "Stock position", true)
	if err != nil {
		return nil, err
	}
	where := func(b *qb) string {
		w := rp.in(b, "x.store_id") + ` AND ` + rp.optStore(b, "x.store_id") + ` AND (` + b.p(rp.itemID, "text") + ` = '' OR x.item_id::text = ` + b.p(rp.itemID, "text") + `)
			AND (` + b.p(rp.category, "text") + ` = '' OR i.category = ` + b.p(rp.category, "text") + `)
			AND (x.quantity_on_hand + x.quantity_reserved + x.quantity_in_transit + x.quantity_frozen + x.quantity_damaged) > 0`
		if rp.status == "LOW" {
			w += ` AND ` + lowCond
		}
		return w
	}
	var lines, onHand, reserved, transit, frozen, damaged, lowLines float64
	b := &qb{}
	rp.row(b, `SELECT count(*)::float8, COALESCE(sum(x.quantity_on_hand),0)::float8, COALESCE(sum(x.quantity_reserved),0)::float8, COALESCE(sum(x.quantity_in_transit),0)::float8,
		COALESCE(sum(x.quantity_frozen),0)::float8, COALESCE(sum(x.quantity_damaged),0)::float8, count(*) FILTER (WHERE `+lowCond+`)::float8
		FROM `+lowFrom+` WHERE `+where(b), &lines, &onHand, &reserved, &transit, &frozen, &damaged, &lowLines)
	asOf := func() float64 { // usable units at the end of the previous period, rebuilt from the ledger
		b := &qb{}
		return rp.num(b, `SELECT COALESCE(sum(m.delta),0)::float8 FROM stock_movement m JOIN item i ON i.id=m.item_id WHERE m.bucket='USABLE'
			AND m.occurred_at < ((`+b.p(rp.pto, "date")+` + 1)::timestamp AT TIME ZONE 'Africa/Harare') AND `+rp.in(b, "m.store_id")+` AND `+rp.optStore(b, "m.store_id")+
			` AND (`+b.p(rp.itemID, "text")+` = '' OR m.item_id::text = `+b.p(rp.itemID, "text")+`) AND (`+b.p(rp.category, "text")+` = '' OR i.category = `+b.p(rp.category, "text")+`)`)
	}
	rep.Summary.KPIs = []reports.KPI{
		kpi("lines", "Stock lines", "count", reports.StatusInfo, lines, nil),
		kpi("usable", "Usable units", "units", reports.StatusInfo, onHand, ptr(asOf())),
		kpi("reserved", "Reserved units", "units", reports.StatusInfo, reserved, nil),
		kpi("available", "Available units", "units", reports.StatusInfo, onHand-reserved, nil),
		kpi("in_transit", "In transit", "units", reports.StatusInfo, transit, nil),
		kpi("frozen", "Frozen (under investigation)", "units", sev(frozen, 1, 1e12), frozen, nil),
		kpi("damaged", "Damaged", "units", sev(damaged, 1, 1e12), damaged, nil),
		kpi("low", "Lines at or below reorder level", "count", sev(lowLines, 1, 10), lowLines, nil),
	}
	if lowLines > 0 {
		rep.Summary.Findings = append(rep.Summary.Findings, reports.Finding{Severity: sev(lowLines, 1, 10), Text: fmt.Sprintf("%d line(s) are at or below their reorder level.", int(lowLines)), Link: "/api/reports/current-stock?status=LOW"})
	}
	if frozen > 0 {
		rep.Summary.Findings = append(rep.Summary.Findings, reports.Finding{Severity: "warn", Text: fmt.Sprintf("%s unit(s) are frozen and cannot be issued until the related discrepancy is resolved.", qty(frozen))})
	}
	if damaged > 0 {
		rep.Summary.Findings = append(rep.Summary.Findings, reports.Finding{Severity: "info", Text: fmt.Sprintf("%s damaged unit(s) are held outside usable stock.", qty(damaged))})
	}

	b = &qb{}
	byStore := rp.points(b, `SELECT st.name, sum(x.quantity_on_hand)::float8 FROM `+lowFrom+` WHERE `+where(b)+` GROUP BY st.name HAVING sum(x.quantity_on_hand) > 0 ORDER BY 2 DESC LIMIT 12`)
	b = &qb{}
	byCat := rp.points(b, `SELECT i.category, sum(x.quantity_on_hand)::float8 FROM `+lowFrom+` WHERE `+where(b)+` GROUP BY i.category HAVING sum(x.quantity_on_hand) > 0 ORDER BY 2 DESC LIMIT 12`)
	mv := func(sign string) []reports.Point {
		b := &qb{}
		cond := `m.bucket='USABLE' AND m.occurred_at > now() - interval '60 days' AND ` + sign + ` AND ` + rp.in(b, "m.store_id") + ` AND ` + rp.optStore(b, "m.store_id") +
			` AND (` + b.p(rp.itemID, "text") + ` = '' OR m.item_id::text = ` + b.p(rp.itemID, "text") + `) AND (` + b.p(rp.category, "text") + ` = '' OR i.category = ` + b.p(rp.category, "text") + `)`
		return rp.points(b, weekly("abs(sum(m.delta))", "stock_movement m JOIN item i ON i.id=m.item_id", "m.occurred_at", cond))
	}
	rep.Analysis = []reports.Section{
		{Key: "by_store", Title: "Usable units by store", Kind: reports.KindBar, Explanation: "Where the stock is held.", Series: []reports.Series{{Name: "units", Points: byStore}}},
		{Key: "by_category", Title: "Usable units by category", Kind: reports.KindBar, Explanation: "What kind of stock makes up the total.", Series: []reports.Series{{Name: "units", Points: byCat}}},
		{Key: "movement", Title: "Weekly stock movement (last 8 weeks)", Kind: reports.KindLine,
			Explanation: "Units added to and removed from usable stock each week, from the stock ledger (receipts, transfers, consumption).",
			Series:      []reports.Series{{Name: "Added", Points: mv("m.delta > 0")}, {Name: "Removed", Points: mv("m.delta < 0")}}},
	}

	b = &qb{}
	sql := `SELECT st.name, i.code, i.name, i.category, i.unit_of_measure, trim_scale(x.quantity_on_hand)::text, trim_scale(x.quantity_reserved)::text,
		trim_scale(x.quantity_on_hand - x.quantity_reserved)::text, trim_scale(x.quantity_in_transit)::text, trim_scale(x.quantity_frozen)::text, trim_scale(x.quantity_damaged)::text,
		'/api/inventory/items/' || i.id || '/stock?storeId=' || st.id FROM ` + lowFrom + ` WHERE ` + where(b) + ` ORDER BY st.name, i.name` + rp.limit(b)
	rep.Records = reports.Records{Title: "Stock lines", ReconcilesWith: "lines", Total: int(lines), Rows: rp.table(b, sql, 11, 1),
		Columns: []reports.Column{{Key: "store", Label: "Store", Width: 3}, {Key: "code", Label: "Code", Width: 2}, {Key: "item", Label: "Item", Width: 4}, {Key: "category", Label: "Category", Width: 2},
			{Key: "uom", Label: "UoM"}, {Key: "on_hand", Label: "On hand", Right: true}, {Key: "reserved", Label: "Reserved", Right: true}, {Key: "available", Label: "Available", Right: true},
			{Key: "in_transit", Label: "Transit", Right: true}, {Key: "frozen", Label: "Frozen", Right: true}, {Key: "damaged", Label: "Damaged", Right: true}}}
	if rp.can(security.PermRequestsCreate) && lowLines > 0 {
		rep.Actions = append(rep.Actions, reports.Action{Key: "raise_request", Label: "Raise a material request", Kind: reports.ActionCommand, Method: "POST", Href: "/api/material-requests"})
	}
	rep.Actions = append(rep.Actions, rp.exportActions()...)
	return rep, nil
}

// ---------------------------------------------------------------- receipts / suppliers

type receiptStats struct{ due, received, variance, onTimeNum, onTimeDen, expQ, recQ float64 }

func (rp *rparams) receiptWhere(b *qb, cur bool) string {
	return rp.in(b, "e.store_id") + ` AND ` + rp.optStore(b, "e.store_id") + ` AND ` + `e.expected_date BETWEEN ` + b.p(map[bool]string{true: rp.from, false: rp.pfrom}[cur], "date") +
		` AND ` + b.p(map[bool]string{true: rp.to, false: rp.pto}[cur], "date") +
		` AND (` + b.p(rp.supplier, "text") + ` = '' OR lower(trim(e.supplier_name)) = lower(trim(` + b.p(rp.supplier, "text") + `)))` +
		` AND (` + b.p(rp.itemID, "text") + ` = '' OR EXISTS (SELECT 1 FROM expected_receipt_line f WHERE f.expected_receipt_id=e.id AND f.item_id::text = ` + b.p(rp.itemID, "text") + `))` +
		` AND (` + b.p(rp.status, "text") + ` = '' OR e.status = ` + b.p(rp.status, "text") + `)`
}

const receiptFrom = `expected_receipt e JOIN store st ON st.id=e.store_id LEFT JOIN goods_received_note g ON g.expected_receipt_id=e.id
	LEFT JOIN LATERAL (SELECT COALESCE(sum(l.expected_quantity),0) eq, COALESCE(sum(l.received_quantity),0) rq, COALESCE(sum(LEAST(l.received_quantity,l.expected_quantity)),0) okq, count(*) n FROM expected_receipt_line l WHERE l.expected_receipt_id=e.id) ls ON true`

func (rp *rparams) receiptStats(cur bool) receiptStats {
	var s receiptStats
	b := &qb{}
	rp.row(b, `SELECT count(*)::float8, count(*) FILTER (WHERE e.status IN ('COMPLETED','PARTIALLY_RECEIVED'))::float8, count(*) FILTER (WHERE e.status='PARTIALLY_RECEIVED')::float8,
		count(*) FILTER (WHERE g.id IS NOT NULL AND `+day("g.received_at")+` <= e.expected_date)::float8, count(*) FILTER (WHERE g.id IS NOT NULL)::float8,
		COALESCE(sum(ls.eq) FILTER (WHERE e.status IN ('COMPLETED','PARTIALLY_RECEIVED')),0)::float8, COALESCE(sum(ls.okq) FILTER (WHERE e.status IN ('COMPLETED','PARTIALLY_RECEIVED')),0)::float8
		FROM `+receiptFrom+` WHERE `+rp.receiptWhere(b, cur), &s.due, &s.received, &s.variance, &s.onTimeNum, &s.onTimeDen, &s.expQ, &s.recQ)
	return s
}

func pct(n, d float64) float64 {
	if d == 0 {
		return 0
	}
	return n / d * 100
}

func buildReceipts(supplierFocus bool) builder {
	return func(rp *rparams) (*reports.Report, error) {
		title, kind := "Goods received (GRN) report", "grns"
		if supplierFocus {
			title, kind = "Supplier performance", "supplier-performance"
		}
		rep, err := rp.base(kind, title, true)
		if err != nil {
			return nil, err
		}
		cur, prev := rp.receiptStats(true), rp.receiptStats(false)
		var overdue float64
		b := &qb{}
		overdue = rp.num(b, `SELECT count(*)::float8 FROM expected_receipt e WHERE e.status IN `+openReceipt+` AND e.expected_date < (now() AT TIME ZONE 'Africa/Harare')::date AND `+rp.in(b, "e.store_id"))
		onTime, onTimePrev := pct(cur.onTimeNum, cur.onTimeDen), pct(prev.onTimeNum, prev.onTimeDen)
		fill, fillPrev := pct(cur.recQ, cur.expQ), pct(prev.recQ, prev.expQ)
		okIf := func(v, good float64) string {
			if v >= good {
				return reports.StatusOK
			}
			return reports.StatusWarn
		}
		rep.Summary.KPIs = []reports.KPI{
			kpi("due", "Receipts due in period", "count", reports.StatusInfo, cur.due, ptr(prev.due)),
			kpi("received", "Received", "count", reports.StatusInfo, cur.received, ptr(prev.received)),
			kpi("on_time", "On-time delivery", "%", okIf(onTime, 90), onTime, ptr(onTimePrev)),
			kpi("fill_rate", "Fill rate (units received up to the expected quantity)", "%", okIf(fill, 95), fill, ptr(fillPrev)),
			kpi("variance", "Received with variance", "count", sev(cur.variance, 1, 5), cur.variance, ptr(prev.variance)),
			kpi("overdue", "Overdue and still open", "count", sev(overdue, 1, 3), overdue, nil),
		}
		if overdue > 0 {
			rep.Summary.Findings = append(rep.Summary.Findings, reports.Finding{Severity: "warn", Text: fmt.Sprintf("%d expected receipt(s) are past their date and not received.", int(overdue)), Link: "/api/expected-receipts?status=AWAITING_GRN"})
		}
		if cur.onTimeDen > 0 && onTime < 90 {
			rep.Summary.Findings = append(rep.Summary.Findings, reports.Finding{Severity: "warn", Text: fmt.Sprintf("Only %.0f%% of receipts in this period arrived on or before the expected date.", onTime)})
		}
		if cur.expQ > 0 && fill < 95 {
			rep.Summary.Findings = append(rep.Summary.Findings, reports.Finding{Severity: "warn", Text: fmt.Sprintf("Suppliers delivered %.0f%% of the units expected.", fill)})
		}

		b = &qb{}
		byStatus := rp.points(b, `SELECT initcap(replace(lower(e.status),'_',' ')), count(*)::float8 FROM `+receiptFrom+` WHERE `+rp.receiptWhere(b, true)+` GROUP BY 1 ORDER BY 2 DESC`)
		b = &qb{}
		bySupplier := rp.table(b, `SELECT initcap(lower(trim(e.supplier_name))), count(*)::text, count(*) FILTER (WHERE e.status IN ('COMPLETED','PARTIALLY_RECEIVED'))::text,
			COALESCE(round(100.0 * count(*) FILTER (WHERE g.id IS NOT NULL AND `+day("g.received_at")+` <= e.expected_date) / NULLIF(count(*) FILTER (WHERE g.id IS NOT NULL),0), 1)::text, '-'),
			COALESCE(round(100.0 * sum(ls.okq) FILTER (WHERE e.status IN ('COMPLETED','PARTIALLY_RECEIVED')) / NULLIF(sum(ls.eq) FILTER (WHERE e.status IN ('COMPLETED','PARTIALLY_RECEIVED')),0), 1)::text, '-'),
			count(*) FILTER (WHERE e.status='PARTIALLY_RECEIVED')::text FROM `+receiptFrom+` WHERE `+rp.receiptWhere(b, true)+` GROUP BY 1 ORDER BY count(*) DESC, 1 LIMIT 15`, 6, 0)
		b = &qb{}
		grnWeek := rp.points(b, weekly("count(*)", "goods_received_note g", "g.received_at", "g.received_at > now() - interval '60 days' AND "+rp.in(b, "g.store_id")))
		supplierSec := reports.Section{Key: "suppliers", Title: "Supplier scorecard", Kind: reports.KindTable,
			Explanation: "On-time % compares the GRN date with the expected date; fill % is units received (up to the expected quantity) ÷ units expected on received receipts. Supplier names are matched ignoring case and spacing.",
			Columns: []reports.Column{{Key: "supplier", Label: "Supplier", Width: 4}, {Key: "receipts", Label: "Receipts", Right: true}, {Key: "received", Label: "Received", Right: true},
				{Key: "on_time", Label: "On-time %", Right: true}, {Key: "fill", Label: "Fill %", Right: true}, {Key: "variance", Label: "Variance", Right: true}}, Rows: bySupplier}
		statusSec := reports.Section{Key: "by_status", Title: "Receipts by status", Kind: reports.KindBar, Explanation: "Where this period's expected receipts stand.", Series: []reports.Series{{Name: "receipts", Points: byStatus}}}
		weekSec := reports.Section{Key: "weekly_grns", Title: "GRNs confirmed per week (last 8 weeks)", Kind: reports.KindLine, Explanation: "How steady goods-in is.", Series: []reports.Series{{Name: "GRNs", Points: grnWeek}}}
		if supplierFocus {
			rep.Analysis = []reports.Section{supplierSec, statusSec, weekSec}
		} else {
			rep.Analysis = []reports.Section{statusSec, supplierSec, weekSec}
		}

		b = &qb{}
		sql := `SELECT to_char(e.expected_date,'YYYY-MM-DD'), e.supplier_name, st.name, initcap(replace(lower(e.status),'_',' ')), ls.n::text, trim_scale(ls.eq)::text, trim_scale(ls.rq)::text, COALESCE(g.reference_number,''),
			'/api/expected-receipts/' || e.id FROM ` + receiptFrom + ` WHERE ` + rp.receiptWhere(b, true) + ` ORDER BY e.expected_date DESC, e.id` + rp.limit(b)
		rep.Records = reports.Records{Title: "Expected receipts", ReconcilesWith: "due", Total: int(cur.due), Rows: rp.table(b, sql, 8, 1),
			Columns: []reports.Column{{Key: "date", Label: "Expected", Width: 3}, {Key: "supplier", Label: "Supplier", Width: 4}, {Key: "store", Label: "Store", Width: 3}, {Key: "status", Label: "Status", Width: 3},
				{Key: "lines", Label: "Lines", Right: true}, {Key: "expected", Label: "Exp. qty", Right: true}, {Key: "received", Label: "Rec. qty", Right: true}, {Key: "grn", Label: "GRN", Width: 3}}}
		if rp.can(security.PermReceiptsConfirm) && overdue > 0 {
			rep.Actions = append(rep.Actions, reports.Action{Key: "review_overdue", Label: "Review overdue expected receipts", Kind: reports.ActionNavigate, Method: "GET", Href: "/api/expected-receipts?status=AWAITING_GRN"})
		}
		if rp.can(security.PermReceiptsWrite) {
			rep.Actions = append(rep.Actions, reports.Action{Key: "new_receipt", Label: "Record a new expected receipt", Kind: reports.ActionCommand, Method: "POST", Href: "/api/expected-receipts"})
		}
		rep.Actions = append(rep.Actions, rp.exportActions()...)
		return rep, nil
	}
}

// ---------------------------------------------------------------- discrepancies

func (rp *rparams) discWhere(b *qb, cur bool) string {
	return rp.discScope(b) + ` AND ` + rp.between(b, "d.created_at", cur) + ` AND (` + b.p(rp.itemID, "text") + ` = '' OR d.item_id::text = ` + b.p(rp.itemID, "text") + `)` +
		` AND (` + b.p(rp.status, "text") + ` = '' OR d.status = ` + b.p(rp.status, "text") + `)`
}

func buildDiscrepancies(rp *rparams) (*reports.Report, error) {
	rep, err := rp.base("discrepancies", "Discrepancy report", true)
	if err != nil {
		return nil, err
	}
	raised := func(cur bool) float64 {
		b := &qb{}
		return rp.num(b, `SELECT count(*)::float8 FROM `+discFrom+` WHERE `+rp.discWhere(b, cur))
	}
	var openNow, frozenOut, avgAge, oldest, resolved float64
	b := &qb{}
	rp.row(b, `SELECT count(*)::float8, COALESCE(sum(d.frozen_quantity),0)::float8, COALESCE(avg(extract(day FROM now() - d.created_at)),0)::float8, COALESCE(max(extract(day FROM now() - d.created_at)),0)::float8
		FROM `+discFrom+` WHERE d.status <> 'RESOLVED' AND `+rp.discScope(b), &openNow, &frozenOut, &avgAge, &oldest)
	b = &qb{}
	resolved = rp.num(b, `SELECT count(*)::float8 FROM `+discFrom+` WHERE d.status = 'RESOLVED' AND `+rp.discScope(b)+` AND `+rp.between(b, "d.resolved_at", true))
	cur := raised(true)
	rep.Summary.KPIs = []reports.KPI{
		kpi("raised", "Discrepancies raised in period", "count", sev(cur, 1, 10), cur, ptr(raised(false))),
		kpi("open", "Open now", "count", sev(openNow, 1, 5), openNow, nil),
		kpi("resolved", "Resolved in period", "count", reports.StatusInfo, resolved, nil),
		kpi("frozen", "Units frozen by open discrepancies", "units", sev(frozenOut, 1, 1e12), frozenOut, nil),
		kpi("avg_age", "Average age of open ones", "days", sev(avgAge, 3, 7), avgAge, nil),
		kpi("oldest", "Oldest open", "days", sev(oldest, 7, 14), oldest, nil),
	}
	if openNow > 0 && oldest > 7 {
		rep.Summary.Findings = append(rep.Summary.Findings, reports.Finding{Severity: "critical", Text: fmt.Sprintf("The oldest open discrepancy is %d days old; frozen stock stays unusable until it is resolved.", int(oldest)), Link: "/api/discrepancies?status=OPEN"})
	} else if openNow > 0 {
		rep.Summary.Findings = append(rep.Summary.Findings, reports.Finding{Severity: "warn", Text: fmt.Sprintf("%d discrepancy(ies) are open.", int(openNow)), Link: "/api/discrepancies?status=OPEN"})
	}
	b = &qb{}
	byStatus := rp.points(b, `SELECT initcap(replace(lower(d.status),'_',' ')), count(*)::float8 FROM `+discFrom+` WHERE `+rp.discWhere(b, true)+` GROUP BY 1 ORDER BY 2 DESC`)
	b = &qb{}
	bySource := rp.points(b, `SELECT `+discSource+`, count(*)::float8 FROM `+discFrom+` WHERE `+rp.discWhere(b, true)+` GROUP BY 1 ORDER BY 2 DESC`)
	b = &qb{}
	byItem := rp.points(b, `SELECT i.code || ' ' || i.name, sum(abs(d.dispatched_quantity - d.received_quantity))::float8 FROM `+discFrom+` WHERE `+rp.discWhere(b, true)+` GROUP BY 1 ORDER BY 2 DESC LIMIT 8`)
	b = &qb{}
	week := rp.points(b, weekly("count(*)", discFrom, "d.created_at", "d.created_at > now() - interval '60 days' AND "+rp.discScope(b)))
	rep.Analysis = []reports.Section{
		{Key: "by_status", Title: "By status", Kind: reports.KindBar, Explanation: "How many raised in the period are still open.", Series: []reports.Series{{Name: "discrepancies", Points: byStatus}}},
		{Key: "by_source", Title: "By source", Kind: reports.KindBar, Explanation: "Whether problems come from supplier deliveries (GRN), store-to-store transfers, stock counts or returns.", Series: []reports.Series{{Name: "discrepancies", Points: bySource}}},
		{Key: "by_item", Title: "Items with the largest quantity differences", Kind: reports.KindBar, Explanation: "Units of difference between expected and received, top 8 items.", Series: []reports.Series{{Name: "units", Points: byItem}}},
		{Key: "weekly", Title: "Raised per week (last 8 weeks)", Kind: reports.KindLine, Explanation: "A rising line points to a process or supplier problem.", Series: []reports.Series{{Name: "raised", Points: week}}},
	}
	b = &qb{}
	sql := `SELECT to_char(` + day("d.created_at") + `,'YYYY-MM-DD'), ` + discSource + `, COALESCE(g.reference_number, left(mr.id::text, 8), ''), i.code || ' ' || i.name,
		trim_scale(d.dispatched_quantity)::text, trim_scale(d.received_quantity)::text, trim_scale(d.frozen_quantity)::text, initcap(replace(lower(d.status),'_',' ')),
		CASE WHEN d.status='RESOLVED' THEN '' ELSE extract(day FROM now() - d.created_at)::int::text END, '/api/discrepancies/' || d.id
		FROM ` + discFrom + ` WHERE ` + rp.discWhere(b, true) + ` ORDER BY d.created_at DESC, d.id` + rp.limit(b)
	rep.Records = reports.Records{Title: "Discrepancies raised in the period", ReconcilesWith: "raised", Total: int(cur), Rows: rp.table(b, sql, 9, 1),
		Columns: []reports.Column{{Key: "date", Label: "Raised", Width: 3}, {Key: "source", Label: "Source", Width: 2}, {Key: "ref", Label: "Reference", Width: 3}, {Key: "item", Label: "Item", Width: 5},
			{Key: "expected", Label: "Expected", Right: true}, {Key: "received", Label: "Received", Right: true}, {Key: "frozen", Label: "Frozen", Right: true}, {Key: "status", Label: "Status", Width: 3}, {Key: "age", Label: "Age (d)", Right: true}}}
	if rp.can(security.PermDiscRead) && openNow > 0 {
		rep.Actions = append(rep.Actions, reports.Action{Key: "review_open", Label: "Review open discrepancies", Kind: reports.ActionNavigate, Method: "GET", Href: "/api/discrepancies?status=OPEN"})
	}
	rep.Actions = append(rep.Actions, rp.exportActions()...)
	return rep, nil
}

// ---------------------------------------------------------------- material flow by project

func (rp *rparams) reqWhere(b *qb, cur bool) string {
	return `(` + rp.in(b, "m.source_store_id") + ` OR ` + rp.in(b, "m.requesting_store_id") + `) AND ` + rp.between(b, "m.created_at", cur) +
		` AND (` + b.p(rp.storeID, "text") + ` = '' OR m.source_store_id::text = ` + b.p(rp.storeID, "text") + ` OR m.requesting_store_id::text = ` + b.p(rp.storeID, "text") + `)` +
		` AND (` + b.p(rp.projectID, "text") + ` = '' OR m.project_id::text = ` + b.p(rp.projectID, "text") + `)` +
		` AND (` + b.p(rp.itemID, "text") + ` = '' OR EXISTS (SELECT 1 FROM material_request_line f WHERE f.material_request_id=m.id AND f.item_id::text = ` + b.p(rp.itemID, "text") + `))` +
		` AND (` + b.p(rp.status, "text") + ` = '' OR m.status = ` + b.p(rp.status, "text") + `)`
}

const reqFrom = `material_request m JOIN store rs ON rs.id=m.requesting_store_id JOIN store ss ON ss.id=m.source_store_id JOIN project p ON p.id=m.project_id
	LEFT JOIN receipt rc ON rc.material_request_id=m.id
	LEFT JOIN LATERAL (SELECT COALESCE(sum(l.requested_quantity),0) rq, COALESCE(sum(l.received_quantity),0) rv, count(*) n FROM material_request_line l WHERE l.material_request_id=m.id) ls ON true`

func buildRequests(rp *rparams) (*reports.Report, error) {
	rep, err := rp.base("project-consumption", "Material flow by project", true)
	if err != nil {
		return nil, err
	}
	type st struct{ n, done, rejected, open, req, rec, cycle float64 }
	stats := func(cur bool) st {
		var s st
		b := &qb{}
		rp.row(b, `SELECT count(*)::float8, count(*) FILTER (WHERE m.status IN ('COMPLETED','DISCREPANCY'))::float8, count(*) FILTER (WHERE m.status='REJECTED')::float8,
			count(*) FILTER (WHERE m.status NOT IN ('COMPLETED','DISCREPANCY','REJECTED'))::float8,
			COALESCE(sum(ls.rq) FILTER (WHERE m.status IN ('COMPLETED','DISCREPANCY')),0)::float8, COALESCE(sum(ls.rv) FILTER (WHERE m.status IN ('COMPLETED','DISCREPANCY')),0)::float8,
			COALESCE(avg(extract(epoch FROM rc.received_at - m.created_at)/86400) FILTER (WHERE m.status IN ('COMPLETED','DISCREPANCY')),0)::float8
			FROM `+reqFrom+` WHERE `+rp.reqWhere(b, cur), &s.n, &s.done, &s.rejected, &s.open, &s.req, &s.rec, &s.cycle)
		return s
	}
	c, p := stats(true), stats(false)
	fill, fillPrev := pct(c.rec, c.req), pct(p.rec, p.req)
	rep.Summary.KPIs = []reports.KPI{
		kpi("requests", "Requests raised", "count", reports.StatusInfo, c.n, ptr(p.n)),
		kpi("delivered", "Delivered (received)", "count", reports.StatusInfo, c.done, ptr(p.done)),
		kpi("rejected", "Rejected", "count", sev(c.rejected, 1, 1e12), c.rejected, ptr(p.rejected)),
		kpi("in_progress", "Still in progress", "count", reports.StatusInfo, c.open, ptr(p.open)),
		kpi("fill_rate", "Fill rate on delivered requests", "%", map[bool]string{true: reports.StatusOK, false: reports.StatusWarn}[fill >= 95 || c.req == 0], fill, ptr(fillPrev)),
		kpi("cycle", "Average days from request to receipt", "days", sev(c.cycle, 5, 10), c.cycle, ptr(p.cycle)),
	}
	if c.req > 0 && fill < 95 {
		rep.Summary.Findings = append(rep.Summary.Findings, reports.Finding{Severity: "warn", Text: fmt.Sprintf("Delivered requests received %.0f%% of the units requested.", fill)})
	}
	if c.rejected > 0 {
		rep.Summary.Findings = append(rep.Summary.Findings, reports.Finding{Severity: "info", Text: fmt.Sprintf("%d request(s) were rejected in this period.", int(c.rejected)), Link: "/api/material-requests?status=REJECTED"})
	}
	b := &qb{}
	byStatus := rp.points(b, `SELECT initcap(replace(lower(m.status),'_',' ')), count(*)::float8 FROM `+reqFrom+` WHERE `+rp.reqWhere(b, true)+` GROUP BY 1 ORDER BY 2 DESC`)
	b = &qb{}
	byProject := rp.table(b, `SELECT p.code || ' ' || p.name, count(DISTINCT m.id)::text, trim_scale(COALESCE(sum(ls.rq),0))::text, trim_scale(COALESCE(sum(ls.rv),0))::text,
		COALESCE(round(100.0 * sum(ls.rv) FILTER (WHERE m.status IN ('COMPLETED','DISCREPANCY')) / NULLIF(sum(ls.rq) FILTER (WHERE m.status IN ('COMPLETED','DISCREPANCY')),0), 1)::text, '-')
		FROM `+reqFrom+` WHERE `+rp.reqWhere(b, true)+` GROUP BY p.id, p.code, p.name ORDER BY sum(ls.rv) DESC NULLS LAST, 1 LIMIT 15`, 5, 0)
	b = &qb{}
	bySource := rp.points(b, `SELECT ss.name, count(*)::float8 FROM `+reqFrom+` WHERE `+rp.reqWhere(b, true)+` GROUP BY 1 ORDER BY 2 DESC LIMIT 10`)
	b = &qb{}
	week := rp.points(b, weekly("count(*)", "material_request m", "m.created_at", "m.created_at > now() - interval '60 days' AND ("+rp.in(b, "m.source_store_id")+" OR "+rp.in(b, "m.requesting_store_id")+")"))
	rep.Analysis = []reports.Section{
		{Key: "by_project", Title: "Materials by project", Kind: reports.KindTable,
			Explanation: "Units requested and units actually received per project in the period. Fill % counts delivered requests only.",
			Columns:     []reports.Column{{Key: "project", Label: "Project", Width: 5}, {Key: "requests", Label: "Requests", Right: true}, {Key: "requested", Label: "Requested", Right: true}, {Key: "received", Label: "Received", Right: true}, {Key: "fill", Label: "Fill %", Right: true}}, Rows: byProject},
		{Key: "by_status", Title: "Requests by status", Kind: reports.KindBar, Explanation: "Where this period's requests stand.", Series: []reports.Series{{Name: "requests", Points: byStatus}}},
		{Key: "by_source", Title: "Requests by source store", Kind: reports.KindBar, Explanation: "Which stores supply the most.", Series: []reports.Series{{Name: "requests", Points: bySource}}},
		{Key: "weekly", Title: "Requests raised per week (last 8 weeks)", Kind: reports.KindLine, Explanation: "Demand pattern.", Series: []reports.Series{{Name: "requests", Points: week}}},
	}
	b = &qb{}
	sql := `SELECT to_char(` + day("m.created_at") + `,'YYYY-MM-DD'), p.code, ss.name, rs.name, initcap(replace(lower(m.status),'_',' ')), ls.n::text, trim_scale(ls.rq)::text, trim_scale(ls.rv)::text, '/api/material-requests/' || m.id
		FROM ` + reqFrom + ` WHERE ` + rp.reqWhere(b, true) + ` ORDER BY m.created_at DESC, m.id` + rp.limit(b)
	rep.Records = reports.Records{Title: "Material requests raised in the period", ReconcilesWith: "requests", Total: int(c.n), Rows: rp.table(b, sql, 8, 1),
		Columns: []reports.Column{{Key: "date", Label: "Raised", Width: 3}, {Key: "project", Label: "Project", Width: 2}, {Key: "from", Label: "From", Width: 3}, {Key: "to", Label: "To", Width: 3},
			{Key: "status", Label: "Status", Width: 4}, {Key: "lines", Label: "Lines", Right: true}, {Key: "requested", Label: "Requested", Right: true}, {Key: "received", Label: "Received", Right: true}}}
	if rp.can(security.PermRequestsCreate) {
		rep.Actions = append(rep.Actions, reports.Action{Key: "raise_request", Label: "Raise a material request", Kind: reports.ActionCommand, Method: "POST", Href: "/api/material-requests"})
	}
	rep.Actions = append(rep.Actions, rp.exportActions()...)
	return rep, nil
}

var _ = strconv.Itoa
var _ = strings.TrimSpace
