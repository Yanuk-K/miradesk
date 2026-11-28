package opps

import "sort"

// Ranking describes the inbox's tier precedence for tool replies and widgets.
const Ranking = "arithmetic (sum_to_one, ladder, logical, settlement_carry, basis) > carry_unhedged (funding) > relative_value > model_vs_market (crypto_threshold, longshot)"

// Edge classes, in ranking order. They say how the edge is made, not how big
// it looks: arithmetic is a contradiction in the book, carry is a published
// rate paid for holding, relative value is a lead, and model_vs_market is our
// probability against the market's.
const (
	EdgeClassArithmetic   = "arithmetic"
	EdgeClassCarry        = "carry_unhedged"
	EdgeClassRelative     = "relative_value"
	EdgeClassModel        = "model_vs_market"
	EdgeClassUnclassified = "unclassified"
)

// EdgeTier classifies an opportunity kind by the hardness of its edge.
//
// Tier 1 arithmetic: the edge is a contradiction in the book, not a forecast.
// Tier 2 carry_unhedged: a published rate we are paid to hold, but the
// position is directionally exposed.
// Tier 3 relative_value: a lead worth checking, not a price.
// Tier 4 model_vs_market: our probability against theirs, unproven pending
// calibration.
//
// An unknown kind is tier 4 with class unclassified: it must never outrank a
// bounded arbitrage merely because its score is high.
func EdgeTier(kind string) (tier int, class, label string) {
	switch kind {
	case KindSumToOne, KindLadder, KindLogical, KindCarry, KindBasis:
		return 1, EdgeClassArithmetic, "Arithmetic"
	case KindFunding:
		return 2, EdgeClassCarry, "Carry (unhedged)"
	case KindCross, KindFlow, KindNewsLag, KindCatalyst:
		return 3, EdgeClassRelative, "Relative value"
	case KindCrypto, KindLongshot:
		return 4, EdgeClassModel, "Model vs market"
	default:
		return 4, EdgeClassUnclassified, "Unclassified"
	}
}

// Rank orders opportunities by edge tier, preserving the incoming order
// inside each tier (the rows arrive score-descending, so equal scores and
// equal tiers stay put). It returns a copy and never mutates its argument.
//
// The store applies the same tiers in SQL before LIMIT so truncation sees an
// already-tiered set; Rank is for callers that already hold rows.
func Rank(os []Opportunity) []Opportunity {
	out := make([]Opportunity, len(os))
	copy(out, os)
	sort.SliceStable(out, func(i, j int) bool {
		ti, _, _ := EdgeTier(out[i].Kind)
		tj, _, _ := EdgeTier(out[j].Kind)
		return ti < tj
	})
	return out
}
