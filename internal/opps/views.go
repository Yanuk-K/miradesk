package opps

import "strings"

// Rows is the table view of opportunities.
func Rows(os []Opportunity) []map[string]any {
	rows := make([]map[string]any, 0, len(os))
	for _, o := range os {
		rows = append(rows, map[string]any{"id": o.ID, "kind": KindLabels[o.Kind], "score": o.Score, "title": o.Title,
			"edge": o.Edge, "return_pct": o.ReturnPct, "days_left": o.DaysLeft, "status": o.Status, "note": strings.TrimSpace(o.Note),
			"thesis": o.ThesisID, "updated": o.UpdatedAt})
	}
	return rows
}
