// Package reports defines the four-layer report document and renders it as JSON, CSV and PDF.
// See docs/REPORT_STANDARD.md.
package reports

import "time"

type Report struct {
	Kind        string    `json:"kind"`
	Title       string    `json:"title"`
	GeneratedAt time.Time `json:"generatedAt"`
	GeneratedBy string    `json:"generatedBy"`
	Scope       Scope     `json:"scope"`
	Summary     Summary   `json:"summary"`  // Layer 1
	Analysis    []Section `json:"analysis"` // Layer 2
	Records     Records   `json:"records"`  // Layer 3
	Actions     []Action  `json:"actions"`  // Layer 4
}

type Scope struct {
	From    string            `json:"from,omitempty"`
	To      string            `json:"to,omitempty"`
	Sites   string            `json:"sites"` // "All sites" or the names of the sites the user may see
	Filters map[string]string `json:"filters,omitempty"`
}

type Summary struct {
	KPIs     []KPI     `json:"kpis"`
	Findings []Finding `json:"findings"`
}

// KPI statuses.
const (
	StatusInfo = "info"
	StatusOK   = "ok"
	StatusWarn = "warn"
	StatusCrit = "critical"
)

type KPI struct {
	Key      string   `json:"key"`
	Label    string   `json:"label"`
	Value    float64  `json:"value"`
	Unit     string   `json:"unit"` // "count", "units", "%", "days"
	Previous *float64 `json:"previous,omitempty"`
	Status   string   `json:"status"`
}

type Finding struct {
	Severity string `json:"severity"` // info | warn | critical
	Text     string `json:"text"`
	Link     string `json:"link,omitempty"`
}

type Point struct {
	Label string  `json:"label"`
	Value float64 `json:"value"`
}

type Series struct {
	Name   string  `json:"name"`
	Points []Point `json:"points"`
}

type Column struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Right bool   `json:"right,omitempty"` // numeric columns are right aligned
	Width int    `json:"width,omitempty"` // relative weight for PDF (default 1)
}

type Row struct {
	Cells []string `json:"cells"`
	Link  string   `json:"link,omitempty"`
}

// Section kinds.
const (
	KindBar   = "bar"
	KindLine  = "line"
	KindTable = "table"
)

type Section struct {
	Key         string   `json:"key"`
	Title       string   `json:"title"`
	Kind        string   `json:"kind"`
	Explanation string   `json:"explanation"`
	Series      []Series `json:"series,omitempty"`
	Columns     []Column `json:"columns,omitempty"`
	Rows        []Row    `json:"rows,omitempty"`
}

type Records struct {
	Title          string   `json:"title"`
	ReconcilesWith string   `json:"reconcilesWith"` // key of the KPI whose value equals Total
	Columns        []Column `json:"columns"`
	Rows           []Row    `json:"rows"`
	Total          int      `json:"total"`
	Page           int      `json:"page"`
	Size           int      `json:"size"`
	Truncated      bool     `json:"truncated,omitempty"`
}

const (
	ActionNavigate = "navigate" // open something in the app
	ActionExport   = "export"
	ActionCommand  = "command" // start a workflow
)

type Action struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Kind   string `json:"kind"`
	Method string `json:"method"`
	Href   string `json:"href"`
}
