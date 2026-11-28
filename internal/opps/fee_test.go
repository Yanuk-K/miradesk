package opps

import (
	"testing"

	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// feeMarket is a two-sided binary market whose fee schedule Gamma reported.
// A fee-free market is FeeKnown true with rate 0, not the same thing as an
// unread schedule (FeeKnown false, rate 0).
func feeMarket(id string, bid, ask, rate, exp float64) polymarket.Market {
	m := mkt(id, "Will "+id+" win?", id, bid, ask, end)
	m.FeeKnown = true
	m.FeeRate, m.FeeExponent = rate, exp
	return m
}

// TestArbFromLegsFeeFreeBasket: three fee-free outcomes at 0.30 each cost the
// sum of YES plus the builder fee only; the old constant charged 7% × (1−p)
// on top and hid almost half the edge.
func TestArbFromLegsFeeFreeBasket(t *testing.T) {
	e := polymarket.Event{ID: "free", Title: "Who wins?", NegRisk: true, Liquidity: 1e6, Markets: []polymarket.Market{
		feeMarket("a", 0.29, 0.30, 0, 0), feeMarket("b", 0.29, 0.30, 0, 0), feeMarket("c", 0.29, 0.30, 0, 0)}}

	os := SumToOne([]polymarket.Event{e}, 0, now)
	if len(os) != 1 {
		t.Fatalf("want the fee-free YES basket, got %d: %+v", len(os), os)
	}
	o := os[0]
	const wantCost = 0.9009 // 0.90 × (1 + 0.1% builder); no taker fee
	if !near(o.Edge, 1-wantCost) {
		t.Fatalf("edge = %v, want %v (cost %v)", o.Edge, 1-wantCost, o.Details["cost_per_set_after_fees"])
	}
	if got := o.Details["cost_per_set_after_fees"]; got != wantCost {
		t.Fatalf("cost = %v, want %v", got, wantCost)
	}
	if got := o.Details["fee_source"]; got != "market" {
		t.Fatalf("fee_source = %v, want market", got)
	}
	if got := o.Details["fee_per_side_effective"]; got != "0.10%–0.10%" {
		t.Fatalf("fee per side = %v, want builder only", got)
	}

	// A flat caller estimate is only the fallback for an unread schedule; it
	// must not re-charge a market we know is fee-free.
	if os := SumToOne([]polymarket.Event{e}, 0.02, now); len(os) != 1 || !near(os[0].Edge, 1-wantCost) {
		t.Fatalf("flat 2%% estimate overrode the fee-free schedule: %+v", os)
	}
}

// TestArbFromLegsBorrowsScheduleFromEvent: legs built before the schedule was
// known (or restored from an old saved row) still get the event market's fee.
func TestArbFromLegsBorrowsScheduleFromEvent(t *testing.T) {
	e := polymarket.Event{ID: "borrow", Title: "Who wins?", NegRisk: true, Liquidity: 1e6, Markets: []polymarket.Market{
		feeMarket("a", 0.29, 0.30, 0, 0), feeMarket("b", 0.29, 0.30, 0, 0), feeMarket("c", 0.29, 0.30, 0, 0)}}
	legs := []Leg{
		{MarketID: "a", Question: "Will a win?", Outcome: "Yes", Price: 0.30},
		{MarketID: "b", Question: "Will b win?", Outcome: "Yes", Price: 0.30},
		{MarketID: "c", Question: "Will c win?", Outcome: "Yes", Price: 0.30},
	}
	o := ArbFromLegs(KindSumToOne, &e, legs, 1, 0.02, now, "", "")
	if o == nil {
		t.Fatal("bare legs lost the event's fee-free schedule")
	}
	if got := o.Details["fee_source"]; got != "market" {
		t.Fatalf("fee_source = %v, want market", got)
	}
	if !near(o.Edge, 1-0.9009) {
		t.Fatalf("edge = %v, want 0.0991", o.Edge)
	}
}

// TestArbFromLegsChargingMarketUsesSchedule: a market that does charge is
// priced rate × p(1−p) per share (0.02 × 0.21 = $0.0042 at p=0.30, i.e.
// 1.4% of the spend), not 7% of (1−p).
func TestArbFromLegsChargingMarketUsesSchedule(t *testing.T) {
	e := polymarket.Event{ID: "charged", Title: "Who wins?", NegRisk: true, Liquidity: 1e6, Markets: []polymarket.Market{
		feeMarket("a", 0.29, 0.30, 0.02, 1), feeMarket("b", 0.29, 0.30, 0.02, 1), feeMarket("c", 0.29, 0.30, 0.02, 1)}}

	os := SumToOne([]polymarket.Event{e}, 0, now)
	if len(os) != 1 {
		t.Fatalf("want the charged YES basket, got %d: %+v", len(os), os)
	}
	o := os[0]
	// per leg: taker 0.02×0.30×0.70/0.30 = 0.014; + 0.001 builder = 0.015.
	const wantCost = 0.9135 // 3 × 0.30 × 1.015
	if !near(o.Edge, 1-wantCost) {
		t.Fatalf("edge = %v, want %v (cost %v)", o.Edge, 1-wantCost, o.Details["cost_per_set_after_fees"])
	}
	if got := o.Details["fee_source"]; got != "market" {
		t.Fatalf("fee_source = %v, want market", got)
	}
	if got := o.Details["fee_per_side_effective"]; got != "1.50%–1.50%" {
		t.Fatalf("fee per side = %v, want 1.4%% schedule + 0.1%% builder", got)
	}

	// One unread schedule in the basket makes the whole cost part assumed.
	mixed := e
	mixed.ID = "mixed"
	mixed.Markets = append([]polymarket.Market(nil), e.Markets...)
	mixed.Markets[2] = mkt("c", "Will c win?", "c", 0.29, 0.30, end) // FeeKnown false
	os = SumToOne([]polymarket.Event{mixed}, 0, now)
	if len(os) != 1 {
		t.Fatalf("want the mixed-schedule basket, got %d", len(os))
	}
	if got := os[0].Details["fee_source"]; got != "mixed" {
		t.Fatalf("fee_source = %v, want mixed", got)
	}
}

// TestArbFromLegsFeeScheduleFlipsVerdict is the bug in one case: two
// exhaustive outcomes at 0.485 sum to 0.97, a 3% gross arb. The assumed 7%
// schedule charges 3.705% per leg and kills it; the market's own 2% schedule
// (1.13% at this price) leaves it alive.
func TestArbFromLegsFeeScheduleFlipsVerdict(t *testing.T) {
	build := func(known bool) polymarket.Event {
		mk := func(id string) polymarket.Market {
			if known {
				return feeMarket(id, 0.47, 0.485, 0.02, 1)
			}
			m := mkt(id, "Will "+id+" win?", id, 0.47, 0.485, end) // FeeKnown false
			return m
		}
		return polymarket.Event{ID: "flip", Title: "Who wins?", NegRisk: true, Liquidity: 1e6, Markets: []polymarket.Market{mk("a"), mk("b")}}
	}

	// Old pricing path: no readable schedule, so the 7% fallback applies.
	// cost = 2 × 0.485 × (1 + 0.07×0.515 + 0.001) = 1.00594 > $1 → dead.
	if os := SumToOne([]polymarket.Event{build(false)}, 0, now); len(os) != 0 {
		t.Fatalf("assumed 7%% schedule should kill the 0.97 basket, got %+v", os)
	}

	// The market's own 2% schedule: cost = 2 × 0.485 × (1 + 0.0103 + 0.001)
	// = 0.980961, edge 0.019039 (1.94%) → alive.
	os := SumToOne([]polymarket.Event{build(true)}, 0, now)
	if len(os) != 1 {
		t.Fatalf("the 2%% schedule should keep the basket alive, got %d", len(os))
	}
	if !near(os[0].Edge, 0.0190) {
		t.Fatalf("edge = %v, want 0.0190 (cost %v)", os[0].Edge, os[0].Details["cost_per_set_after_fees"])
	}

	// verifyArbs re-prices saved legs against a synthetic event with no
	// Markets: the schedule has to survive on the legs or this falls back to
	// the 7% constant and drops the row.
	synthetic := &polymarket.Event{ID: "flip", Title: "Who wins?"}
	re := ArbFromLegs(KindSumToOne, synthetic, os[0].Legs, 1, 0, now, "", "")
	if re == nil {
		t.Fatal("re-pricing lost the fee schedule and killed the arb")
	}
	if got := re.Details["fee_source"]; got != "market" {
		t.Fatalf("re-priced fee_source = %v, want market", got)
	}
	if !near(re.Edge, 0.0190) {
		t.Fatalf("re-priced edge = %v, want 0.0190", re.Edge)
	}
}

// TestArbFromLegsUnknownScheduleIsLabelled: an unread schedule keeps the 7%
// fallback but must say so, like preflight's fee_source=assumed.
func TestArbFromLegsUnknownScheduleIsLabelled(t *testing.T) {
	e := polymarket.Event{ID: "unknown", Title: "Who wins?", NegRisk: true, Liquidity: 1e6, Markets: []polymarket.Market{
		mkt("a", "Will a win?", "a", 0.29, 0.30, end), mkt("b", "Will b win?", "b", 0.29, 0.30, end), mkt("c", "Will c win?", "c", 0.29, 0.30, end)}}
	os := SumToOne([]polymarket.Event{e}, 0, now)
	if len(os) != 1 {
		t.Fatalf("want the fallback-priced basket, got %d", len(os))
	}
	if got := os[0].Details["fee_source"]; got != "assumed" {
		t.Fatalf("fee_source = %v, want assumed", got)
	}
}
