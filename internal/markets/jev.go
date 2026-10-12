package markets

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/typesafe"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// Ranked is a Polymarket candidate with Jev's judgments.
type Ranked struct {
	polymarket.Market
	Match   float64 `json:"jev_match"`   // P(market fits the reference)
	Bracket float64 `json:"jev_bracket"` // P(market is one bracket of a price partition)
	Score   float64 `json:"jev_score"`
}

// MatchFloor mirrors Miramarket's MATCH_FLOOR for event ranking.
const MatchFloor = 0.25

func describeMarket(m polymarket.Market, now time.Time) map[string]any {
	closes := "unknown"
	if t, err := time.Parse(time.RFC3339, m.EndDate); err == nil {
		switch d := t.Sub(now); {
		case d < 0:
			closes = "already closed"
		case d < 48*time.Hour:
			closes = fmt.Sprintf("in %d hours", int(d.Hours()))
		default:
			closes = fmt.Sprintf("in %d days", int(d.Hours()/24))
		}
	}
	d := map[string]any{"question": m.Question, "outcomes": strings.Join(m.Outcomes, " / "), "closes": closes}
	if m.EventTitle != "" && m.EventTitle != m.Question {
		d["event"] = m.EventTitle
	}
	return d
}

// RankWithJev judges which candidates a trader would use for `reference`
// (read with the full request). Returns candidates sorted by score; nil
// error with Score=-1 entries when Jev is unavailable.
func (h *Hub) RankWithJev(ctx context.Context, request, reference string, cands []polymarket.Market, sustained bool) ([]Ranked, error) {
	if !h.Jev.Enabled() {
		return nil, typesafe.ErrDisabled
	}
	now := time.Now()
	state := map[string]any{"user_request": request, "candidates": map[string]any{}}
	qs := map[string]typesafe.Question{}
	for j, m := range cands {
		key := fmt.Sprintf("c_%d", j)
		state["candidates"].(map[string]any)[key] = describeMarket(m, now)
		qs[fmt.Sprintf("m_%d", j)] = typesafe.Noul(map[string]string{
			"reference": reference,
			"question":  fmt.Sprintf("Is the prediction market at `candidates.%s` a market a trader would use to trade what they mean by `reference` (read with `user_request` for context)?", key),
			"note":      "A reference can be as broad as an asset or a person; then any market whose outcome tracks that subject in the way the request implies counts. When the reference names a period or a level, the market must be able to express it.",
		}, "The market is about the reference's subject and its outcome is the kind the request implies (a price level for an asset, a result for a contest, a decision for an institution), in a compatible period.",
			"The market is about a different subject, contest or decision, or only shares a keyword with the reference.")
		qs[fmt.Sprintf("b_%d", j)] = typesafe.Noul(fmt.Sprintf("Is the market at `candidates.%s` one narrow, mutually-exclusive price range out of a set that carves up one price for a single date (a bracket such as \"$62,000-$64,000\"), rather than a cumulative \"will it reach X\" threshold or an independent yes/no outcome?", key),
			"It is one narrow range of a price on one specific day; exactly one bracket in its set can win.",
			"It is a cumulative threshold, a named outcome, or otherwise not a bracket of a price partition.")
	}
	c, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	resp, err := h.Jev.Ask(c, "rank-markets", state, qs)
	if err != nil {
		return nil, err
	}
	out := make([]Ranked, 0, len(cands))
	for j, m := range cands {
		r := Ranked{Market: m, Match: resp.NoulOr(fmt.Sprintf("m_%d", j), 0), Bracket: resp.NoulOr(fmt.Sprintf("b_%d", j), 0)}
		r.Score = r.Match - 0.15*r.Bracket
		closesSoon := false
		if t, err := time.Parse(time.RFC3339, m.EndDate); err == nil {
			closesSoon = t.Sub(now) < 48*time.Hour
			if t.Sub(now) > 7*24*time.Hour {
				r.Score += 0.05
			}
		}
		// Strategies that need runway avoid brackets and markets closing within 48h.
		if sustained && (r.Bracket >= 0.5 || closesSoon) {
			r.Score -= 0.5
		}
		out = append(out, r)
	}
	sortRanked(out)
	return out, nil
}

func sortRanked(rs []Ranked) {
	for i := 1; i < len(rs); i++ {
		for j := i; j > 0 && rs[j].Score > rs[j-1].Score; j-- {
			rs[j], rs[j-1] = rs[j-1], rs[j]
		}
	}
}

// looksLikeID reports whether ref is an id/slug/URL rather than free text.
func looksLikeID(ref string) bool {
	ref = strings.TrimSpace(ref)
	return !strings.Contains(ref, " ") && (strings.Contains(ref, "-") || strings.Contains(ref, "polymarket.com") || strings.HasPrefix(ref, "0x") || isDigits(ref))
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
