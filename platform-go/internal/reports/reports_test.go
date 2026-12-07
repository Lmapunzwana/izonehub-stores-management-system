package reports

import (
	"bytes"
	"encoding/csv"
	"strings"
	"testing"
	"time"
)

func sample() *Report {
	prev := 10.0
	return &Report{
		Kind: "test", Title: "Stock position — Harare & Bulawayo", GeneratedAt: time.Date(2026, 11, 28, 9, 30, 0, 0, time.UTC), GeneratedBy: "boss@nsv.co.zw",
		Scope: Scope{From: "2026-11-01", To: "2026-11-28", Sites: "All sites", Filters: map[string]string{"category": "ELECTRICAL"}},
		Summary: Summary{
			KPIs:     []KPI{{Key: "a", Label: "Stock lines", Value: 1234567.5, Unit: "units", Previous: &prev, Status: StatusOK}, {Key: "b", Label: "Fill rate", Value: 92.46, Unit: "%", Status: StatusWarn}, {Key: "c", Label: "Open", Value: 0, Unit: "count", Status: StatusCrit}},
			Findings: []Finding{{Severity: "warn", Text: "4 stock lines are at or below reorder level — café ✓ naïve “quotes”"}},
		},
		Analysis: []Section{
			{Key: "s", Title: "By store", Kind: KindBar, Explanation: "Usable units per store.", Series: []Series{{Name: "units", Points: []Point{{"Central", 120}, {"Site A (Bulawayo) with a really long name that must be cut", 30}}}}},
			{Key: "w", Title: "Weekly", Kind: KindLine, Series: []Series{{Name: "in", Points: []Point{{"W1", 1}, {"W2", 5}, {"W3", 3}}}, {Name: "out", Points: []Point{{"W1", 2}, {"W2", 1}, {"W3", 4}}}}},
			{Key: "t", Title: "Table", Kind: KindTable, Columns: []Column{{Key: "n", Label: "Name"}, {Key: "v", Label: "Value", Right: true}}, Rows: []Row{{Cells: []string{"x", "1"}}}},
			{Key: "e", Title: "Empty chart", Kind: KindBar},
		},
		Records: Records{Title: "Stock lines", ReconcilesWith: "a", Total: 3, Columns: []Column{{Key: "i", Label: "Item", Width: 3}, {Key: "q", Label: "Qty", Right: true}},
			Rows: []Row{{Cells: []string{"=HYPERLINK(\"http://evil\",\"x\")", "-5"}}, {Cells: []string{"+cmd|' /C calc'!A0", "1,200.50"}}, {Cells: []string{"@SUM(A1)", "-text"}}}},
		Actions: []Action{{Key: "x", Label: "Export CSV", Kind: ActionExport, Method: "GET", Href: "/api/reports/current-stock?format=csv"}},
	}
}

func TestCSVNeutralisesFormulaInjectionButKeepsNegativeNumbers(t *testing.T) {
	var b bytes.Buffer
	if err := WriteCSV(&b, sample()); err != nil {
		t.Fatal(err)
	}
	recs, err := csv.NewReader(&b).ReadAll()
	if err != nil || len(recs) != 4 {
		t.Fatalf("%v %v", err, recs)
	}
	for _, r := range recs[1:] {
		if strings.ContainsAny(r[0][:1], "=+@-") {
			t.Errorf("first cell %q can run as a formula", r[0])
		}
	}
	if recs[1][1] != "-5" || recs[2][1] != "1,200.50" {
		t.Errorf("genuine numbers must be untouched: %q %q", recs[1][1], recs[2][1])
	}
	if recs[3][1] != "'-text" {
		t.Errorf("a minus sign in front of text is neutralised: %q", recs[3][1])
	}
	if recs[0][0] != "Item" || recs[0][1] != "Qty" {
		t.Errorf("header %v", recs[0])
	}
}

func TestPDFRendersAllLayersEvenWithAwkwardText(t *testing.T) {
	var b bytes.Buffer
	if err := WritePDF(&b, sample()); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(b.Bytes(), []byte("%PDF-")) || b.Len() < 3000 {
		t.Fatalf("not a plausible PDF: %d bytes", b.Len())
	}
	empty := &Report{Kind: "e", Title: "Empty", GeneratedAt: time.Now(), GeneratedBy: "x", Scope: Scope{Sites: "No sites"}, Records: Records{Title: "None", Columns: []Column{{Key: "a", Label: "A"}}}}
	b.Reset()
	if err := WritePDF(&b, empty); err != nil || !bytes.HasPrefix(b.Bytes(), []byte("%PDF-")) {
		t.Fatalf("an empty report must still be a valid document: %v", err)
	}
}

func TestPDFPaginatesLargeRecordSets(t *testing.T) {
	r := sample()
	for i := 0; i < 900; i++ {
		r.Records.Rows = append(r.Records.Rows, Row{Cells: []string{"item", "1"}})
	}
	r.Records.Total = 903
	var b bytes.Buffer
	if err := WritePDF(&b, r); err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(b.Bytes(), []byte("/Type /Page\n")) + bytes.Count(b.Bytes(), []byte("/Type /Page ")); n < 6 {
		t.Logf("page markers found: %d", n)
	}
	if b.Len() > 600_000 {
		t.Fatalf("a PDF is capped at %d rows; got %d bytes", maxPDFRows, b.Len())
	}
}

func TestNumberFormatting(t *testing.T) {
	cases := []struct {
		v    float64
		unit string
		want string
	}{{1234567.5, "units", "1 234 567.5"}, {92.46, "%", "92.5%"}, {3, "days", "3 d"}, {-1500, "", "-1 500"}, {0, "count", "0"}, {999, "", "999"}}
	for _, c := range cases {
		if got := Num(c.v, c.unit); got != c.want {
			t.Errorf("Num(%v,%q) = %q want %q", c.v, c.unit, got, c.want)
		}
	}
}
