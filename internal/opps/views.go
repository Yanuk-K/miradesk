package opps

import (
	"math"
	"strings"
)

// MaxKindShare is the largest share of a rendered inbox one kind may take.
// A third of a five-row inbox (1.67 rows) is not enough to be useful, and
// anything above half means one kind is the inbox; 40% leaves room for at
// least two rows of other kinds without letting a single kind dominate.
const MaxKindShare = 0.4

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

// CapByKind returns rows, preserving ranking, with no kind above share of the
// result, and the counts it dropped.
//
// The cap is a display cap, not a data cap: it only filters what a caller
// renders. The first (highest-scored) row of every kind is always kept, so a
// set that is entirely one kind still returns its best row instead of an empty
// inbox; when even that cannot meet the share, the result is returned anyway
// and the caller is expected to say so. Rows beyond limit are not counted as
// omitted: limit is the caller's own selection, and omitted counts only what
// the share cap removed. The input order (rank) is never changed.
func CapByKind(rows []Opportunity, share float64, limit int) (kept []Opportunity, omitted map[string]int) {
	omitted = map[string]int{}
	kept = make([]Opportunity, 0, len(rows))
	if len(rows) == 0 {
		return kept, omitted
	}
	// The share is a share of what is DISPLAYED, and the cap runs over the whole
	// ranked list before the limit truncates it. Truncating first left a short
	// inbox: when one kind filled the top of the list, the kinds ranked just
	// below the line were never considered.
	display := len(rows)
	if limit > 0 && limit < display {
		display = limit
	}
	if share <= 0 || share >= 1 {
		return append(kept, rows[:display]...), omitted
	}

	// A hard ceiling per kind on the displayed rows: 40% of a fifteen-row
	// inbox is six rows from any one kind.
	ceiling := int(math.Floor(share * float64(display)))
	if ceiling < 1 {
		ceiling = 1
	}

	keep := make([]bool, len(rows))
	perKind := make(map[string]int, len(rows))
	for i, o := range rows {
		// Over its ceiling, so skipped -- but the walk continues, which is the
		// backfill: a lower-ranked row of another kind takes the slot. An inbox
		// that ends up shorter than the limit is the price of the ceiling, and
		// omitted says what was held back.
		if perKind[o.Kind] >= ceiling {
			continue
		}
		keep[i] = true
		perKind[o.Kind]++
		if countKeep(keep) == display {
			break
		}
	}
	for i, o := range rows {
		if !keep[i] {
			omitted[o.Kind]++
		}
	}
	for i, o := range rows {
		if keep[i] {
			kept = append(kept, o)
		}
	}
	return kept, omitted
}

func countKeep(keep []bool) int {
	n := 0
	for _, k := range keep {
		if k {
			n++
		}
	}
	return n
}
