package xvenue

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/links"
)

func flatOpts() Options {
	return Options{Tolerance: DefaultTolerance, MinConfidence: 0.8, Fees: FlatFees(0.02)}
}

func pmQuote(bid, ask float64) Market {
	mid := (bid + ask) / 2
	if bid <= 0 {
		mid = ask
	}
	if ask <= 0 {
		mid = bid
	}
	return Market{Venue: "polymarket", Ref: "pm:1", Title: "Polymarket question", YesBid: bid, YesAsk: ask, Mid: mid}
}

func kQuote(ref string, bid, ask float64) Market {
	return Market{Venue: "kalshi", Ref: ref, Title: ref, YesBid: bid, YesAsk: ask, Mid: (bid + ask) / 2}
}

func pair(rel string, k Market) Pair {
	return Pair{B: k, Relation: rel, Confidence: 0.95, Reason: "test label"}
}

func oneInput(pm Market, pairs ...Pair) []Input {
	return []Input{{PM: pm, Pairs: pairs}}
}

func TestExclusiveSumAboveOneTrips(t *testing.T) {
	pm := pmQuote(0.495, 0.505)
	k1 := kQuote("K1", 0.295, 0.305)
	k1.Event, k1.Exclusive = "EV", true
	k2 := kQuote("K2", 0.275, 0.285)
	k2.Event, k2.Exclusive = "EV", true
	rows, counts := Evaluate(oneInput(pm, pair(links.Exclusive, k1), pair(links.Exclusive, k2)), flatOpts())
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1: %+v", len(rows), rows)
	}
	r := rows[0]
	if r.Kind != "bound_violation" || r.Relation != links.Exclusive {
		t.Fatalf("kind/relation = %q/%q", r.Kind, r.Relation)
	}
	if math.Abs(r.ViolationCents-8) > 0.01 {
		t.Fatalf("violation = %.2f, want 8c", r.ViolationCents)
	}
	if len(r.Kalshi) != 2 || len(r.Basket) != 3 {
		t.Fatalf("kalshi/basket = %d/%d, want 2/3", len(r.Kalshi), len(r.Basket))
	}
	if r.Status != "not_tradeable" || r.NetEdgeCents > 0 {
		t.Fatalf("status/net = %q/%+.2f, want not_tradeable and non-positive", r.Status, r.NetEdgeCents)
	}
	if counts.Violations != 1 || counts.Pairs != 2 || counts.Constraints != 1 {
		t.Fatalf("counts = %+v", counts)
	}
	if !strings.Contains(r.Rule, "sum(P)") {
		t.Fatalf("rule %q does not name the assumed bound", r.Rule)
	}
}

func TestImpliesOutOfOrderTrips(t *testing.T) {
	pm := pmQuote(0.595, 0.605) // P(A) = .60
	k := kQuote("K", 0.515, 0.525)
	rows, _ := Evaluate(oneInput(pm, pair(links.AImpliesB, k)), flatOpts())
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	r := rows[0]
	if math.Abs(r.ViolationCents-8) > 0.01 {
		t.Fatalf("violation = %.2f, want 8c", r.ViolationCents)
	}
	if !strings.Contains(r.Rule, "P(polymarket) <= P(kalshi)") {
		t.Fatalf("rule = %q", r.Rule)
	}
	if r.Basket[0].Outcome != "NO" || r.Basket[0].Venue != "polymarket" || r.Basket[1].Outcome != "YES" {
		t.Fatalf("basket = %+v", r.Basket)
	}
}

func TestSameNineCentGapTrips(t *testing.T) {
	pm := pmQuote(0.495, 0.505)
	k := kQuote("K", 0.585, 0.595)
	rows, _ := Evaluate(oneInput(pm, pair(links.Same, k)), flatOpts())
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if got := rows[0].ViolationCents; math.Abs(got-9) > 0.01 {
		t.Fatalf("violation = %.2f, want 9c", got)
	}
}

func TestConsistentSetsDoNotTrip(t *testing.T) {
	t.Run("exclusive sum 0.97", func(t *testing.T) {
		pm := pmQuote(0.495, 0.505)
		k1 := kQuote("K1", 0.245, 0.255)
		k1.Event, k1.Exclusive = "EV", true
		k2 := kQuote("K2", 0.215, 0.225)
		k2.Event, k2.Exclusive = "EV", true
		rows, counts := Evaluate(oneInput(pm, pair(links.Exclusive, k1), pair(links.Exclusive, k2)), flatOpts())
		if len(rows) != 0 || counts.Consistent == 0 {
			t.Fatalf("rows/counts = %d/%+v, want no violation", len(rows), counts)
		}
	})
	t.Run("implies correctly ordered", func(t *testing.T) {
		rows, _ := Evaluate(oneInput(pmQuote(0.515, 0.525), pair(links.AImpliesB, kQuote("K", 0.595, 0.605))), flatOpts())
		if len(rows) != 0 {
			t.Fatalf("rows = %+v, want none", rows)
		}
	})
	t.Run("same one cent apart", func(t *testing.T) {
		rows, _ := Evaluate(oneInput(pmQuote(0.495, 0.505), pair(links.Same, kQuote("K", 0.505, 0.515))), flatOpts())
		if len(rows) != 0 {
			t.Fatalf("rows = %+v, want none", rows)
		}
	})
}

func TestSixCentSameViolationDoesNotClearFees(t *testing.T) {
	pm := pmQuote(0.395, 0.405)
	k := kQuote("K", 0.455, 0.465)
	rows, _ := Evaluate(oneInput(pm, pair(links.Same, k)), flatOpts())
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	r := rows[0]
	if math.Abs(r.ViolationCents-6) > 0.01 {
		t.Fatalf("violation = %.2f, want 6c", r.ViolationCents)
	}
	if r.FeeTotalCents != 8 {
		t.Fatalf("fee total = %.2f, want 8c (2 legs x 2 fills x 2%%)", r.FeeTotalCents)
	}
	if r.NetEdgeCents >= r.ViolationCents {
		t.Fatalf("net %.2f did not fall below the %.2f gap", r.NetEdgeCents, r.ViolationCents)
	}
	if r.Status != "not_tradeable" || r.ShortfallCents <= 0 {
		t.Fatalf("status/shortfall = %q/%.2f, want not_tradeable with a shortfall", r.Status, r.ShortfallCents)
	}
}

func TestUnrelatedContributesNoConstraint(t *testing.T) {
	rows, counts := Evaluate(oneInput(pmQuote(0.495, 0.505), pair(links.Unrelated, kQuote("K", 0.585, 0.595))), flatOpts())
	if len(rows) != 0 {
		t.Fatalf("rows = %+v, want none", rows)
	}
	if counts.Unrelated != 1 || counts.Pairs != 1 {
		t.Fatalf("counts = %+v, want one unrelated pair", counts)
	}
}

func TestWithoutLabelNoConstraint(t *testing.T) {
	rows, counts := Evaluate(oneInput(pmQuote(0.495, 0.505), Pair{B: kQuote("K", 0.585, 0.595), Confidence: 0.99}), flatOpts())
	if len(rows) != 0 || counts.Unlabelled != 1 {
		t.Fatalf("rows/counts = %d/%+v, want an unlabelled pair and no row", len(rows), counts)
	}
}

func TestUnknownPolymarketFeeIsNotTradeable(t *testing.T) {
	pm := pmQuote(0.495, 0.505)
	pm.Fee = FeeSchedule{Kind: FeeProduct, Rate: 0.04, Exponent: 1, Known: false, Basis: "assumed"}
	k := kQuote("K", 0.585, 0.595)
	rows, _ := Evaluate(oneInput(pm, pair(links.Same, k)), Options{Tolerance: DefaultTolerance, MinConfidence: 0.8, Fees: LiveFees()})
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if rows[0].Status != "not_tradeable" {
		t.Fatalf("status = %q, want not_tradeable", rows[0].Status)
	}
	found := false
	for _, reason := range rows[0].NotTradeable {
		if reason == "polymarket_fee_unknown" {
			found = true
		}
	}
	if !found {
		t.Fatalf("reasons = %v, want polymarket_fee_unknown", rows[0].NotTradeable)
	}
}

func TestExactToleranceBoundaryDoesNotTrip(t *testing.T) {
	// 2.0000000000000018 cents of floating-point noise is still the bound.
	rows, _ := Evaluate(oneInput(pmQuote(0.495, 0.505), pair(links.Same, kQuote("K", 0.515, 0.525))), flatOpts())
	if len(rows) != 0 {
		t.Fatalf("same at exactly tolerance tripped: %+v", rows)
	}
	pm := pmQuote(0.495, 0.505)
	k1 := kQuote("K1", 0.295, 0.305)
	k1.Event, k1.Exclusive = "EV", true
	k2 := kQuote("K2", 0.215, 0.225)
	k2.Event, k2.Exclusive = "EV", true
	rows, _ = Evaluate(oneInput(pm, pair(links.Exclusive, k1), pair(links.Exclusive, k2)), flatOpts())
	if len(rows) != 0 {
		t.Fatalf("exclusive at exactly 1.02 tripped: %+v", rows)
	}
}

func TestExclusiveWithoutMutuallyExclusiveEventStaysPairwise(t *testing.T) {
	pm := pmQuote(0.495, 0.505)
	k1 := kQuote("K1", 0.295, 0.305)
	k1.Event = "E1" // not flagged mutually exclusive
	k2 := kQuote("K2", 0.295, 0.305)
	k2.Event = "E2"
	rows, _ := Evaluate(oneInput(pm, pair(links.Exclusive, k1), pair(links.Exclusive, k2)), flatOpts())
	if len(rows) != 0 {
		t.Fatalf("pairwise exclusive legs were summed across events: %+v", rows)
	}
}

func TestOppositeAndBImpliesAViolations(t *testing.T) {
	t.Run("opposite", func(t *testing.T) {
		rows, _ := Evaluate(oneInput(pmQuote(0.395, 0.405), pair(links.Opposite, kQuote("K", 0.445, 0.455))), flatOpts())
		if len(rows) != 1 {
			t.Fatalf("rows = %d, want 1", len(rows))
		}
		r := rows[0]
		if math.Abs(r.ViolationCents-15) > 0.01 || r.Status != "tradeable" || r.NetEdgeCents <= 0 {
			t.Fatalf("opposite row = %+v", r)
		}
	})
	t.Run("b_implies_a", func(t *testing.T) {
		rows, _ := Evaluate(oneInput(pmQuote(0.195, 0.205), pair(links.BImpliesA, kQuote("K", 0.345, 0.355))), flatOpts())
		if len(rows) != 1 {
			t.Fatalf("rows = %d, want 1", len(rows))
		}
		r := rows[0]
		if math.Abs(r.ViolationCents-15) > 0.01 || r.Status != "tradeable" || r.NetEdgeCents <= 0 {
			t.Fatalf("b_implies_a row = %+v", r)
		}
	})
}

func TestHoldToSettlementAndMinNet(t *testing.T) {
	pm := pmQuote(0.395, 0.405)
	k := kQuote("K", 0.455, 0.465)
	hold := flatOpts()
	hold.HoldToSettlement = true
	rows, _ := Evaluate(oneInput(pm, pair(links.Same, k)), hold)
	if len(rows) != 1 || rows[0].FeeTotalCents != 4 || rows[0].Status != "tradeable" {
		t.Fatalf("hold row = %+v, want 4c of fees and tradeable", rows)
	}

	min := flatOpts()
	min.MinNetCents = 5
	rows, _ = Evaluate(oneInput(pm, pair(links.Same, k)), min)
	if len(rows) != 1 || rows[0].Status != "not_tradeable" || rows[0].ShortfallCents <= 0 {
		t.Fatalf("min-net row = %+v, want not_tradeable with a shortfall", rows)
	}
}

func TestOneSidedBookIsReportedButNotTradeable(t *testing.T) {
	// The PM leg needs a NO price (its YES bid); there is none.
	pm := pmQuote(0, 0.63)
	k := kQuote("K", 0.515, 0.525)
	rows, _ := Evaluate(oneInput(pm, pair(links.Same, k)), flatOpts())
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want the violation kept visible", len(rows))
	}
	r := rows[0]
	if r.BookComplete || r.Status != "not_tradeable" {
		t.Fatalf("one-sided row = %+v", r)
	}
	found := false
	for _, reason := range r.NotTradeable {
		if reason == "one_sided_book" {
			found = true
		}
	}
	if !found {
		t.Fatalf("reasons = %v, want one_sided_book", r.NotTradeable)
	}
}

func TestCheapestFeeIsNotZeroOnATie(t *testing.T) {
	pm := pmQuote(0.395, 0.405)
	k := kQuote("K", 0.455, 0.465)
	rows, _ := Evaluate(oneInput(pm, pair(links.Same, k)), flatOpts())
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if rows[0].CheapestVenue != "tie" || rows[0].CheapestFeeCents != 4 {
		t.Fatalf("cheapest = %q/%.2f, want tie/4c", rows[0].CheapestVenue, rows[0].CheapestFeeCents)
	}
}

func TestLabelSourceUsesScanTime(t *testing.T) {
	now := time.Now()
	pm := pmQuote(0.495, 0.505)
	k := kQuote("K", 0.585, 0.595)
	p := pair(links.Same, k)
	p.LabelAt = now.Add(-time.Hour)
	o := flatOpts()
	o.Now = now
	rows, _ := Evaluate(oneInput(pm, p), o)
	if len(rows) != 1 || rows[0].LabelSource != "cached" {
		t.Fatalf("cached row = %+v", rows)
	}
	p.LabelAt = now.Add(time.Hour)
	rows, _ = Evaluate(oneInput(pm, p), o)
	if len(rows) != 1 || rows[0].LabelSource != "fresh" {
		t.Fatalf("fresh row = %+v", rows)
	}
}

func TestExclusiveGroupWithOneSidedLegIsNotTradeable(t *testing.T) {
	pm := pmQuote(0.495, 0.505)
	k1 := kQuote("K1", 0.295, 0.305)
	k1.Event, k1.Exclusive = "EV", true
	k2 := kQuote("K2", 0.275, 0.285)
	k2.Event, k2.Exclusive = "EV", true
	k2.YesBid = 0 // no bid to buy its NO
	rows, _ := Evaluate(oneInput(pm, pair(links.Exclusive, k1), pair(links.Exclusive, k2)), flatOpts())
	if len(rows) != 1 || rows[0].BookComplete || rows[0].Status != "not_tradeable" {
		t.Fatalf("one-sided exclusive row = %+v", rows)
	}
}

func TestNetAtMinimumHasOneCentShortfall(t *testing.T) {
	pm := pmQuote(0.395, 0.405)
	k := kQuote("K", 0.455, 0.465)
	o := flatOpts()
	o.HoldToSettlement = true // 4c of fees, gross 5c, net 1c
	o.MinNetCents = 1
	rows, _ := Evaluate(oneInput(pm, pair(links.Same, k)), o)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if rows[0].Status != "not_tradeable" || rows[0].ShortfallCents != 0.01 {
		t.Fatalf("row = %+v, want not_tradeable with a 1c shortfall", rows[0])
	}
}
