package reports

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/go-pdf/fpdf"
)

const (
	pageW, pageH = 210.0, 297.0
	margin       = 15.0
	contentW     = pageW - 2*margin
	maxPDFRows   = 300
)

var (
	ink     = [3]int{33, 37, 41}
	muted   = [3]int{108, 117, 125}
	accent  = [3]int{11, 95, 255}
	cardBG  = [3]int{244, 246, 250}
	zebra   = [3]int{248, 249, 251}
	statusC = map[string][3]int{StatusOK: {25, 135, 84}, StatusWarn: {204, 120, 0}, StatusCrit: {200, 35, 51}, StatusInfo: {108, 117, 125}}
)

type doc struct {
	p  *fpdf.Fpdf
	tr func(string) string
	r  *Report
}

func (d *doc) color(c [3]int) { d.p.SetTextColor(c[0], c[1], c[2]) }
func (d *doc) need(h float64) {
	if d.p.GetY()+h > pageH-20 {
		d.p.AddPage()
	}
}

func (d *doc) heading(layer, title string) {
	d.need(18)
	d.p.Ln(3)
	d.p.SetFont("Helvetica", "B", 8)
	d.color(accent)
	d.p.CellFormat(0, 4, d.tr(strings.ToUpper("Layer "+layer)), "", 1, "L", false, 0, "")
	d.p.SetFont("Helvetica", "B", 14)
	d.color(ink)
	d.p.CellFormat(0, 7, d.tr(title), "", 1, "L", false, 0, "")
	d.p.SetDrawColor(accent[0], accent[1], accent[2])
	d.p.SetLineWidth(0.4)
	d.p.Line(margin, d.p.GetY(), margin+contentW, d.p.GetY())
	d.p.Ln(3)
	d.color(ink)
}

// Num formats a value for display.
func Num(v float64, unit string) string {
	switch unit {
	case "%":
		return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64) + "%"
	case "days":
		return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64) + " d"
	}
	s := strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	whole, frac, _ := strings.Cut(s, ".")
	var b strings.Builder
	for i, ch := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(' ')
		}
		b.WriteRune(ch)
	}
	out := b.String()
	if frac != "" {
		out += "." + frac
	}
	if neg {
		out = "-" + out
	}
	return out
}

func change(k KPI) (string, [3]int) {
	if k.Previous == nil {
		return "", muted
	}
	if *k.Previous == 0 {
		if k.Value == 0 {
			return "no change", muted
		}
		return "up from 0", muted
	}
	pct := (k.Value - *k.Previous) / math.Abs(*k.Previous) * 100
	arrow := "up"
	if pct < 0 {
		arrow = "down"
	}
	return fmt.Sprintf("%s %.0f%% vs previous", arrow, math.Abs(pct)), muted
}

func (d *doc) summary() {
	d.heading("1", "Summary")
	const cols, gap = 3, 4.0
	w := (contentW - gap*(cols-1)) / cols
	h := 24.0
	for i := 0; i < len(d.r.Summary.KPIs); i += cols {
		d.need(h + 2)
		y := d.p.GetY()
		for j := 0; j < cols && i+j < len(d.r.Summary.KPIs); j++ {
			k := d.r.Summary.KPIs[i+j]
			x := margin + float64(j)*(w+gap)
			d.p.SetFillColor(cardBG[0], cardBG[1], cardBG[2])
			d.p.RoundedRect(x, y, w, h, 2, "1234", "F")
			sc := statusC[k.Status]
			d.p.SetFillColor(sc[0], sc[1], sc[2])
			d.p.Rect(x, y+2, 1.2, h-4, "F")
			d.p.SetXY(x+4, y+2.5)
			d.p.SetFont("Helvetica", "", 8)
			d.color(muted)
			d.p.CellFormat(w-6, 4, d.tr(k.Label), "", 2, "L", false, 0, "")
			d.p.SetFont("Helvetica", "B", 16)
			d.color(ink)
			d.p.CellFormat(w-6, 9, d.tr(Num(k.Value, k.Unit)), "", 2, "L", false, 0, "")
			txt, c := change(k)
			d.p.SetFont("Helvetica", "", 7.5)
			d.color(c)
			d.p.CellFormat(w-6, 4, d.tr(txt), "", 0, "L", false, 0, "")
		}
		d.p.SetY(y + h + 3)
	}
	d.p.Ln(1)
	d.p.SetFont("Helvetica", "B", 10)
	d.color(ink)
	if len(d.r.Summary.Findings) == 0 {
		d.p.SetFont("Helvetica", "I", 9)
		d.color(muted)
		d.p.CellFormat(0, 5, d.tr("No findings: nothing needs attention in this scope and period."), "", 1, "L", false, 0, "")
		return
	}
	d.p.CellFormat(0, 6, "Findings", "", 1, "L", false, 0, "")
	for _, f := range d.r.Summary.Findings {
		d.need(7)
		c := statusC[f.Severity]
		if f.Severity == "" {
			c = statusC[StatusInfo]
		}
		d.p.SetFont("Helvetica", "B", 8)
		d.color(c)
		d.p.CellFormat(16, 5, d.tr(strings.ToUpper(f.Severity)), "", 0, "L", false, 0, "")
		d.p.SetFont("Helvetica", "", 9)
		d.color(ink)
		d.p.MultiCell(contentW-16, 5, d.tr(f.Text), "", "L", false)
	}
}

func (d *doc) bar(s Section) {
	if len(s.Series) == 0 || len(s.Series[0].Points) == 0 {
		d.empty()
		return
	}
	pts := s.Series[0].Points
	maxv := 0.0
	for _, p := range pts {
		maxv = math.Max(maxv, p.Value)
	}
	labelW, valW := 58.0, 22.0
	barW := contentW - labelW - valW
	for _, p := range pts {
		d.need(6)
		y := d.p.GetY()
		d.p.SetFont("Helvetica", "", 8.5)
		d.color(ink)
		d.p.CellFormat(labelW, 5, d.tr(fit(d.p, p.Label, labelW-2)), "", 0, "L", false, 0, "")
		bw := 0.0
		if maxv > 0 {
			bw = barW * p.Value / maxv
		}
		d.p.SetFillColor(accent[0], accent[1], accent[2])
		if bw > 0 {
			d.p.Rect(margin+labelW, y+0.8, bw, 3.4, "F")
		}
		d.p.SetX(margin + labelW + barW)
		d.p.CellFormat(valW, 5, d.tr(Num(p.Value, "")), "", 1, "R", false, 0, "")
	}
}

func (d *doc) line(s Section) {
	if len(s.Series) == 0 || len(s.Series[0].Points) < 2 {
		d.empty()
		return
	}
	h := 42.0
	d.need(h + 14)
	x0, y0, w := margin+12, d.p.GetY()+2, contentW-14
	maxv := 0.0
	for _, se := range s.Series {
		for _, p := range se.Points {
			maxv = math.Max(maxv, p.Value)
		}
	}
	step := niceStep(maxv)
	maxv = step * 4
	d.p.SetDrawColor(210, 214, 220)
	d.p.SetLineWidth(0.2)
	for g := 0; g <= 4; g++ {
		y := y0 + h - h*float64(g)/4
		d.p.Line(x0, y, x0+w, y)
		d.p.SetFont("Helvetica", "", 7)
		d.color(muted)
		d.p.SetXY(margin, y-1.8)
		d.p.CellFormat(11, 3.6, d.tr(Num(step*float64(g), "")), "", 0, "R", false, 0, "")
	}
	colors := [][3]int{accent, {204, 120, 0}, {25, 135, 84}}
	for si, se := range s.Series {
		c := colors[si%len(colors)]
		d.p.SetDrawColor(c[0], c[1], c[2])
		d.p.SetLineWidth(0.7)
		n := len(se.Points)
		for i := 1; i < n; i++ {
			xa := x0 + w*float64(i-1)/float64(n-1)
			xb := x0 + w*float64(i)/float64(n-1)
			d.p.Line(xa, y0+h-h*se.Points[i-1].Value/maxv, xb, y0+h-h*se.Points[i].Value/maxv)
		}
	}
	pts := s.Series[0].Points
	d.p.SetFont("Helvetica", "", 7)
	d.color(muted)
	for i, p := range pts {
		if i%int(math.Max(1, math.Ceil(float64(len(pts))/8))) != 0 && i != len(pts)-1 {
			continue
		}
		x := x0 + w*float64(i)/float64(len(pts)-1)
		d.p.SetXY(x-8, y0+h+1)
		d.p.CellFormat(16, 3.5, d.tr(p.Label), "", 0, "C", false, 0, "")
	}
	d.p.SetY(y0 + h + 6)
	lx := x0
	for si, se := range s.Series {
		c := colors[si%len(colors)]
		d.p.SetFillColor(c[0], c[1], c[2])
		d.p.Rect(lx, d.p.GetY()+1, 4, 2, "F")
		d.p.SetXY(lx+5, d.p.GetY())
		d.p.SetFont("Helvetica", "", 8)
		d.color(ink)
		d.p.CellFormat(35, 4, d.tr(se.Name), "", 0, "L", false, 0, "")
		lx += 42
	}
	d.p.Ln(5)
}

func (d *doc) empty() {
	d.p.SetFont("Helvetica", "I", 9)
	d.color(muted)
	d.p.CellFormat(0, 5, "Nothing to show for this scope and period.", "", 1, "L", false, 0, "")
}

func fit(p *fpdf.Fpdf, s string, w float64) string {
	if p.GetStringWidth(s) <= w {
		return s
	}
	r := []rune(s)
	for len(r) > 1 && p.GetStringWidth(string(r)+"...") > w {
		r = r[:len(r)-1]
	}
	return string(r) + "..."
}

// numeric columns need room for their headers; text columns default to a narrow share
func defaultWeight(c Column) int {
	if c.Right {
		return 2
	}
	return 1
}

// niceStep returns a step of 1, 2 or 5 x 10^k such that four steps cover max.
func niceStep(max float64) float64 {
	if max <= 0 {
		return 1
	}
	raw := max / 4
	exp := math.Pow(10, math.Floor(math.Log10(raw)))
	for _, m := range []float64{1, 2, 5, 10} {
		if m*exp*4 >= max {
			return m * exp
		}
	}
	return 10 * exp
}

func widths(cols []Column) []float64 {
	total := 0
	for _, c := range cols {
		w := c.Width
		if w <= 0 {
			w = defaultWeight(c)
		}
		total += w
	}
	out := make([]float64, len(cols))
	for i, c := range cols {
		w := c.Width
		if w <= 0 {
			w = defaultWeight(c)
		}
		out[i] = contentW * float64(w) / float64(total)
	}
	return out
}

func (d *doc) table(cols []Column, rows []Row) {
	if len(rows) == 0 {
		d.empty()
		return
	}
	ws := widths(cols)
	header := func() {
		d.p.SetFont("Helvetica", "B", 8)
		d.p.SetFillColor(accent[0], accent[1], accent[2])
		d.p.SetTextColor(255, 255, 255)
		for i, c := range cols {
			al := "L"
			if c.Right {
				al = "R"
			}
			d.p.CellFormat(ws[i], 6, d.tr(fit(d.p, c.Label, ws[i]-2)), "", 0, al, true, 0, "")
		}
		d.p.Ln(-1)
	}
	d.need(14)
	header()
	for ri, r := range rows {
		if d.p.GetY()+5.5 > pageH-20 {
			d.p.AddPage()
			header()
		}
		d.p.SetFont("Helvetica", "", 8)
		d.color(ink)
		fill := ri%2 == 1
		d.p.SetFillColor(zebra[0], zebra[1], zebra[2])
		for i := range cols {
			cell := ""
			if i < len(r.Cells) {
				cell = r.Cells[i]
			}
			al := "L"
			if cols[i].Right {
				al = "R"
			}
			d.p.CellFormat(ws[i], 5.5, d.tr(fit(d.p, cell, ws[i]-2)), "", 0, al, fill, 0, "")
		}
		d.p.Ln(-1)
	}
}

// WritePDF renders all four layers with a standard header and footer.
func WritePDF(w io.Writer, r *Report) error {
	p := fpdf.New("P", "mm", "A4", "")
	p.SetMargins(margin, 16, margin)
	p.SetAutoPageBreak(true, 18)
	p.SetTitle(r.Title, true)
	p.SetAuthor(r.GeneratedBy, true)
	d := &doc{p: p, tr: p.UnicodeTranslatorFromDescriptor(""), r: r}
	p.AliasNbPages("{nb}")
	p.SetFooterFunc(func() {
		p.SetY(-12)
		p.SetFont("Helvetica", "", 7.5)
		d.color(muted)
		p.CellFormat(0, 4, d.tr(fmt.Sprintf("%s  |  generated %s by %s  |  page %d of {nb}", r.Title,
			r.GeneratedAt.Format("2006-01-02 15:04 MST"), r.GeneratedBy, p.PageNo())), "", 0, "C", false, 0, "")
	})
	p.AddPage()
	p.SetFont("Helvetica", "B", 20)
	d.color(ink)
	p.CellFormat(0, 10, d.tr(r.Title), "", 1, "L", false, 0, "")
	p.SetFont("Helvetica", "", 9)
	d.color(muted)
	period := ""
	if r.Scope.From != "" {
		period = fmt.Sprintf("Period %s to %s   |   ", r.Scope.From, r.Scope.To)
	}
	p.CellFormat(0, 5, d.tr(period+"Scope: "+r.Scope.Sites), "", 1, "L", false, 0, "")
	if len(r.Scope.Filters) > 0 {
		var fs []string
		for k, v := range r.Scope.Filters {
			fs = append(fs, k+"="+v)
		}
		p.CellFormat(0, 5, d.tr("Filters: "+strings.Join(sortStrings(fs), ", ")), "", 1, "L", false, 0, "")
	}
	p.CellFormat(0, 5, d.tr("Generated "+r.GeneratedAt.Format("2 Jan 2006 15:04 MST")+" by "+r.GeneratedBy), "", 1, "L", false, 0, "")

	d.summary()

	d.heading("2", "Analysis")
	if len(r.Analysis) == 0 {
		d.empty()
	}
	for _, s := range r.Analysis {
		d.need(20)
		p.SetFont("Helvetica", "B", 10.5)
		d.color(ink)
		p.CellFormat(0, 6, d.tr(s.Title), "", 1, "L", false, 0, "")
		if s.Explanation != "" {
			p.SetFont("Helvetica", "I", 8.5)
			d.color(muted)
			p.MultiCell(0, 4.2, d.tr(s.Explanation), "", "L", false)
			p.Ln(1)
		}
		switch s.Kind {
		case KindBar:
			d.bar(s)
		case KindLine:
			d.line(s)
		default:
			d.table(s.Columns, s.Rows)
		}
		p.Ln(3)
	}

	d.heading("3", "Underlying records")
	p.SetFont("Helvetica", "", 8.5)
	d.color(muted)
	rows := r.Records.Rows
	note := fmt.Sprintf("%s: %d record(s) in scope.", r.Records.Title, r.Records.Total)
	if len(rows) > maxPDFRows {
		rows = rows[:maxPDFRows]
		note += fmt.Sprintf(" Showing the first %d; export CSV for the full list.", maxPDFRows)
	} else if r.Records.Truncated || r.Records.Total > len(rows) {
		note += fmt.Sprintf(" Showing %d; export CSV for the full list.", len(rows))
	}
	p.MultiCell(0, 4.5, d.tr(note), "", "L", false)
	p.Ln(1)
	d.table(r.Records.Columns, rows)

	d.heading("4", "Actions")
	if len(r.Actions) == 0 {
		d.empty()
	}
	for _, a := range r.Actions {
		d.need(8)
		p.SetFont("Helvetica", "B", 9)
		d.color(ink)
		p.CellFormat(70, 5, d.tr(a.Label), "", 0, "L", false, 0, "")
		p.SetFont("Helvetica", "", 8)
		d.color(muted)
		p.CellFormat(0, 5, d.tr(a.Method+" "+a.Href), "", 1, "L", false, 0, "")
	}
	return p.Output(w)
}

func sortStrings(s []string) []string {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
	return s
}

var _ = time.Now
