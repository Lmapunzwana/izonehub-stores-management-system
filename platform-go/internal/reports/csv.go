package reports

import (
	"encoding/csv"
	"io"
	"strings"
)

// safeCell neutralises spreadsheet formula injection: a cell that starts with = + - @ (or a tab/CR) is prefixed
// with an apostrophe so Excel/Sheets show it as text instead of executing it. Plain negative numbers are left alone.
func safeCell(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '@', '\t', '\r':
		return "'" + s
	case '-':
		if !looksNumeric(s) {
			return "'" + s
		}
	}
	return s
}

func looksNumeric(s string) bool {
	digits := 0
	for i, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case r == '.' || r == ',' || (i == 0 && r == '-') || r == '%':
		default:
			return false
		}
	}
	return digits > 0
}

// WriteCSV writes Layer 3 (the authorised underlying records) only.
func WriteCSV(w io.Writer, r *Report) error {
	cw := csv.NewWriter(w)
	head := make([]string, len(r.Records.Columns))
	for i, c := range r.Records.Columns {
		head[i] = safeCell(c.Label)
	}
	if err := cw.Write(head); err != nil {
		return err
	}
	for _, row := range r.Records.Rows {
		out := make([]string, len(row.Cells))
		for i, c := range row.Cells {
			out[i] = safeCell(strings.TrimSpace(c))
		}
		if err := cw.Write(out); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}
