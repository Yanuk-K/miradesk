package flow

import (
	"strings"
	"testing"

	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

func TestScore(t *testing.T) {
	// $50k longshot buy that is 25% of the day's volume, by a 3-market wallet
	// that put most of its money in, a day before resolution.
	w := Whale{FlowTrade: polymarket.FlowTrade{Side: "BUY", Price: 0.12, USD: 50000}, Volume24h: 200000, DaysLeft: 1, Traded: 3, Value: 60000}
	Score(&w)
	// size 25*log10(50)=42.5, share 25, fresh 20, longshot 10, near 5, concentrated 5 → 107.5 capped
	if w.Score != 100 {
		t.Fatalf("score %v flags %v", w.Score, w.Flags)
	}
	for _, f := range []string{"large", "25% of 24h volume", "fresh wallet (3 markets)", "longshot buy", "near resolution", "concentrated bet"} {
		if !strings.Contains(strings.Join(w.Flags, "|"), f) {
			t.Errorf("missing flag %q in %v", f, w.Flags)
		}
	}
	// An ordinary $5k sell by a veteran in a deep market barely registers.
	o := Whale{FlowTrade: polymarket.FlowTrade{Side: "SELL", Price: 0.6, USD: 5000}, Volume24h: 5e6, DaysLeft: 30, Traded: 400}
	Score(&o)
	if o.Score > 20 || len(o.Flags) != 0 {
		t.Fatalf("ordinary trade: %v %v", o.Score, o.Flags)
	}
	// Re-scoring doesn't duplicate flags.
	Score(&w)
	if len(w.Flags) != 6 {
		t.Fatalf("flags duplicated: %v", w.Flags)
	}
}

func TestNetFlow(t *testing.T) {
	ws := []Whale{
		{FlowTrade: polymarket.FlowTrade{ConditionID: "a", Outcome: "Yes", Side: "BUY", USD: 10000}, MarketID: "1", Question: "A?"},
		{FlowTrade: polymarket.FlowTrade{ConditionID: "a", Outcome: "Yes", Side: "SELL", USD: 3000}, MarketID: "1", Question: "A?"},
		{FlowTrade: polymarket.FlowTrade{ConditionID: "b", Outcome: "No", Side: "BUY", USD: 2000}, MarketID: "2", Question: "B?"},
	}
	n := NetFlow(ws, 5)
	if len(n) != 2 || n[0].NetUSD != 7000 || n[0].Trades != 2 || n[1].NetUSD != 2000 {
		t.Fatalf("net: %+v", n)
	}
}

func TestIsGame(t *testing.T) {
	for title, want := range map[string]bool{
		"LoL: Team WE vs HANJIN BRION (BO5) - Demacia Cup": true, "Rovereto: Dominika Salkova vs Viktoria Hruncakova": true,
		"Will AFC Ajax win on 2026-10-15?": true, "Bitcoin Up or Down - June 28": true, "Will Bitcoin dip to $50,000 by December 31, 2026?": false,
		"Will the Democrats win the South Carolina Senate race in 2026?": false,
	} {
		if IsGame(title) != want {
			t.Errorf("IsGame(%q) != %v", title, want)
		}
	}
}
