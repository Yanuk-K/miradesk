package runs

import (
	"context"
	"strings"

	"github.com/Yanuk-K/miradesk/internal/miramarket"
)

// ResolvedLeg is one Polymarket leg whose market has settled, as the desk's
// calibration reads it: the entry, the side, and what it paid. A run leg
// records the entry price but no model probability, so it can grow the
// resolved count without claiming skill.
type ResolvedLeg struct {
	RunID      string
	StrategyID string
	StartedAt  string
	MarketID   string
	TokenID    string
	Outcome    string
	Question   string
	EventID    string
	EndDate    string
	// EntryPrice is what the leg paid per share when it was opened.
	EntryPrice float64
	// Resolved is the payout: 1 for the side that won, 0 for the one that lost.
	Resolved float64
	// HoldToResolution marks a leg whose exit was the settlement itself, not
	// a sale: a basket that simply expired is one decision, not several.
	HoldToResolution bool
}

// ResolvedPolymarketLegs lists the settled Polymarket legs in the cached run
// history. It reads what the book already holds — no venue call is made — so a
// calibration pass costs nothing to run on every post.
func (b *Book) ResolvedPolymarketLegs(ctx context.Context) ([]ResolvedLeg, error) {
	if b == nil || b.Store == nil {
		return nil, nil
	}
	// The strategy list comes from the CLI; without one there is no history to
	// read, and that is a smaller answer than a panic.
	if b.CLI == nil {
		return nil, nil
	}
	items, err := b.strategies(ctx, false)
	if err != nil {
		return nil, err
	}
	var out []ResolvedLeg
	for _, it := range items {
		if !miramarket.Terminal(it.RunStatus) {
			continue
		}
		c, ok := b.load(ctx, it)
		if !ok {
			continue
		}
		d, err := miramarket.ParseDetail(c.Detail)
		if err != nil {
			continue
		}
		a := Analyze(d, c.Labels)
		for _, leg := range a.Legs {
			if leg.Venue != "polymarket" || leg.Resolved == nil {
				continue
			}
			// The leg carries the token; the market and the side come from the
			// labeler, which is the only place that knows them.
			meta := c.Labels[leg.Token]
			out = append(out, ResolvedLeg{
				RunID:      a.RunID,
				StrategyID: a.StrategyID,
				StartedAt:  a.StartedAt,
				MarketID:   meta.MarketID,
				TokenID:    leg.Token,
				Outcome:    meta.Outcome,
				Question:   leg.Label,
				EntryPrice: leg.EntryPrice,
				Resolved:   *leg.Resolved,
				// A leg that was sold before the market closed is a choice made
				// with a price; one that settled is the market's answer.
				HoldToResolution: strings.EqualFold(leg.Exit, "redeem") || strings.EqualFold(leg.Exit, "settled"),
			})
		}
	}
	return out, nil
}
