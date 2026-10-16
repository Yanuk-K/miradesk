package opps

import (
	"strings"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

func TestCarry(t *testing.T) {
	now := time.Date(2026, 10, 15, 22, 0, 0, 0, time.UTC)
	m := polymarket.Market{ID: "1", Question: "Will X win?", Outcomes: []string{"Yes", "No"}, TokenIDs: []string{"y", "n"}, Prices: []float64{0.96, 0.04},
		Liquidity: 5000, FeeRate: 0.05, FeeExponent: 1}
	v := &polymarket.Review{State: "proposed", Proposed: "Yes", ProposedIndex: 0, SettlesBy: "2026-10-15T23:30:00Z", HoursLeft: 1.5, BondUSD: 500}
	book := &polymarket.Book{Asks: []polymarket.Level{{Price: 0.96, Size: 100}, {Price: 0.98, Size: 50}, {Price: 0.995, Size: 1000}}}
	o := Carry(m, v, book, now)
	if o == nil {
		t.Fatal("no carry")
	}
	// cost at 0.96 = 0.96 × (1 + 0.05×0.04 + 0.001) = 0.96288 → +3.86%.
	if o.Kind != KindCarry || o.Legs[0].Outcome != "Yes" || o.Legs[0].TokenID != "y" || o.ReturnPct != 3.86 {
		t.Fatalf("carry %+v", o)
	}
	if got := o.Details["shares_below_0.99"]; got != 150.0 {
		t.Fatalf("shares below 0.99 = %v", got)
	}
	if o.Spec == nil || o.Spec.Legs[0].Outcome != "Yes" || !strings.Contains(o.Title, "1.5h") {
		t.Fatalf("spec/title %+v %q", o.Spec, o.Title)
	}

	// Nothing under 0.99 → nothing to collect.
	if Carry(m, v, &polymarket.Book{Asks: []polymarket.Level{{Price: 0.995, Size: 10}}}, now) != nil {
		t.Fatal("carry at 0.995")
	}
	// An early "No" proposal is the classic bad one.
	early := *v
	early.Proposed, early.ProposedIndex, early.Early = "No", 1, true
	if Carry(m, &early, book, now) != nil {
		t.Fatal("early No proposal treated as carry")
	}
	// Disputes halve the score.
	d := *v
	d.Disputes = 1
	if o2 := Carry(m, &d, book, now); o2 == nil || o2.Score >= o.Score {
		t.Fatalf("disputed score %v vs %v", o2.Score, o.Score)
	}
}

func TestCarryCandidates(t *testing.T) {
	two := func(p0 float64, liq float64) polymarket.Market {
		return polymarket.Market{Outcomes: []string{"Yes", "No"}, TokenIDs: []string{"a", "b"}, Prices: []float64{p0, 1 - p0}, Liquidity: liq}
	}
	ms := []polymarket.Market{two(0.9995, 9000), two(0.95, 9000), two(0.04, 9000), two(0.5, 100), two(0.7, 300)}
	got := carryCandidates(ms, 10)
	if len(got) != 3 { // 0.95, 0.04 (its No leads at 0.96), 0.7
		t.Fatalf("candidates %d", len(got))
	}
}
