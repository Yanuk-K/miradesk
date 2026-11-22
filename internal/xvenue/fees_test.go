package xvenue

import (
	"math"
	"testing"

	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

func TestParseFees(t *testing.T) {
	f, err := ParseFees("live")
	if err != nil || f.Name != "live" || f.FlatRate != 0 {
		t.Fatalf("live = %+v, %v", f, err)
	}
	f, err = ParseFees("flat:0.02")
	if err != nil || f.Name != "flat" || f.FlatRate != 0.02 {
		t.Fatalf("flat = %+v, %v", f, err)
	}
	if _, err := ParseFees("flat:nope"); err == nil {
		t.Fatal("bad rate accepted")
	}
}

func TestFlatFeesChargePayoutPerFill(t *testing.T) {
	f := FlatFees(0.02).PM(nil)
	if got := f.TakerPerShare(0.40); math.Abs(got-0.02) > 1e-12 {
		t.Fatalf("flat taker = %v, want 0.02 per $1 payout", got)
	}
	legs := []basketLeg{
		{Leg: Leg{Venue: "polymarket", Market: "pm", Outcome: "YES", Price: 0.40}, fee: f},
		{Leg: Leg{Venue: "kalshi", Market: "k", Outcome: "NO", Price: 0.52}, fee: FlatFees(0.02).Kalshi()},
	}
	fees, total, cheapest := feesFor(legs, 2)
	if len(fees) != 2 {
		t.Fatalf("fees = %+v", fees)
	}
	if total != 8 {
		t.Fatalf("total = %.2f, want 8c (two legs, two fills, 2c each)", total)
	}
	if cheapest != "tie" {
		t.Fatalf("cheapest = %q, want tie", cheapest)
	}
}

func TestLivePolymarketAndKalshiFees(t *testing.T) {
	m := &polymarket.Market{FeeKnown: true, FeeRate: 0.10, FeeExponent: 1, TakerOnly: true, TakerOnlyKnown: true,
		MakerRebate: 0.25, RebateKnown: true}
	s := LiveFees().PM(m)
	taker, builder := s.EntryCost(0.42)
	// 0.10 * 0.42 * 0.58 = 0.02436, plus 0.001 * 0.42.
	if math.Abs(taker-0.02436) > 1e-9 || math.Abs(builder-0.00042) > 1e-9 {
		t.Fatalf("pm entry = %v + %v", taker, builder)
	}
	if !s.Known || !s.TakerOnly || !s.TakerOnlyKnown || s.MakerRebate != 0.25 || !s.RebateKnown {
		t.Fatalf("pm schedule metadata = %+v", s)
	}
	k := LiveFees().Kalshi()
	// 0.07 * 0.52 * 0.48 = 0.017472.
	if got := k.TakerPerShare(0.52); math.Abs(got-0.017472) > 1e-9 {
		t.Fatalf("kalshi taker = %v", got)
	}
	if !k.Known || !k.TakerOnly {
		t.Fatalf("kalshi metadata = %+v", k)
	}
	if taker, _ := k.EntryCost(0.52); math.Abs(taker-0.02) > 1e-9 {
		t.Fatalf("kalshi entry = %v, want 2c after per-order rounding", taker)
	}
}

func TestUnknownPolymarketScheduleStaysUnknown(t *testing.T) {
	s := LiveFees().PM(&polymarket.Market{FeeKnown: false})
	if s.Known {
		t.Fatalf("unknown schedule marked known: %+v", s)
	}
	if s.Rate <= 0 {
		t.Fatalf("unknown schedule should carry a conservative assumption, got %+v", s)
	}
}
