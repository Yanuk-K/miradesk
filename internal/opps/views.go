package opps

import (
	"math"
	"strings"
)

// MaxSharePerGroup is the largest share of a rendered inbox one group may
// take. It governs both caps -- no kind and no subject may fill the inbox.
// A third of a five-row inbox (1.67 rows) is not enough to be useful, and
// anything above half means one group is the inbox; 40% leaves room for at
// least two rows of another group without letting one dominate.
const MaxSharePerGroup = 0.4

// Rows is the table view of opportunities.
func Rows(os []Opportunity) []map[string]any {
	rows := make([]map[string]any, 0, len(os))
	for _, o := range os {
		tier, class, _ := EdgeTier(o.Kind)
		rows = append(rows, map[string]any{"id": o.ID, "kind": KindLabels[o.Kind], "edge_class": class, "rank_tier": tier,
			"subject": o.SubjectOrOther(), "underlying": o.Underlying,
			"underlying_note": o.UnderlyingNote, "score": o.Score, "title": o.Title,
			"edge": o.Edge, "edge_cents": round(o.Edge*100, 2), "edge_roi": o.ReturnPct, "return_pct": o.ReturnPct, "days_left": o.DaysLeft, "status": o.Status, "note": strings.TrimSpace(o.Note),
			"thesis": o.ThesisID, "updated": o.UpdatedAt})
	}
	return rows
}

// CapByKind returns rows, preserving ranking, with no kind above share of the
// result, and the counts it dropped. See capBy for the semantics.
func CapByKind(rows []Opportunity, share float64, limit int) (kept []Opportunity, omitted map[string]int) {
	return capBy(rows, share, limit, func(o Opportunity) string { return o.Kind })
}

// CapBySubject is CapByKind keyed on the subject instead of the kind: the
// same subject arriving through several kinds (a BTC longshot, a BTC whale, a
// BTC catalyst) is one group here, which is the dimension the live inbox is
// dominated on.
func CapBySubject(rows []Opportunity, share float64, limit int) (kept []Opportunity, omitted map[string]int) {
	return capBy(rows, share, limit, func(o Opportunity) string { return o.SubjectOrOther() })
}

// capBy is the shared display cap behind CapByKind and CapBySubject.
//
// The cap is a display cap, not a data cap: it only filters what a caller
// renders. The first (highest-scored) row of every group is always kept, so a
// set that is entirely one group still returns its best row instead of an
// empty inbox; when even that cannot meet the share, the result is returned
// anyway and the caller is expected to say so. Rows beyond limit are not
// counted as omitted: limit is the caller's own selection, and omitted counts
// only what the share cap removed. The input order (rank) is never changed.
func capBy(rows []Opportunity, share float64, limit int, group func(Opportunity) string) (kept []Opportunity, omitted map[string]int) {
	omitted = map[string]int{}
	kept = make([]Opportunity, 0, len(rows))
	if len(rows) == 0 {
		return kept, omitted
	}
	// The share is a share of what is DISPLAYED, and the cap runs over the whole
	// ranked list before the limit truncates it. Truncating first left a short
	// inbox: when one group filled the top of the list, the groups ranked just
	// below the line were never considered.
	display := len(rows)
	if limit > 0 && limit < display {
		display = limit
	}
	if share <= 0 || share >= 1 {
		return append(kept, rows[:display]...), omitted
	}

	// A hard ceiling per group on the displayed rows: 40% of a fifteen-row
	// inbox is six rows from any one group.
	ceiling := int(math.Floor(share * float64(display)))
	if ceiling < 1 {
		ceiling = 1
	}

	keep := make([]bool, len(rows))
	perGroup := make(map[string]int, len(rows))
	n := 0
	for i, o := range rows {
		// Over its ceiling, so skipped -- but the walk continues, which is the
		// backfill: a lower-ranked row of another group takes the slot. An inbox
		// that ends up shorter than the limit is the price of the ceiling, and
		// omitted says what was held back.
		g := group(o)
		if perGroup[g] >= ceiling {
			continue
		}
		keep[i] = true
		perGroup[g]++
		n++
		if n == display {
			break
		}
	}
	for i, o := range rows {
		if !keep[i] {
			omitted[group(o)]++
		}
	}
	for i, o := range rows {
		if keep[i] {
			kept = append(kept, o)
		}
	}
	return kept, omitted
}
