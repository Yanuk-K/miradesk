package runs

import (
	"context"
	"math"
	"testing"
	"time"
)

func TestExcursionsLongAndShort(t *testing.T) {
	ls := &LegStats{Entry: 100, Side: "long"}
	excursions(ls, 90, 120)
	if *ls.MAEPct != -10 || *ls.MFEPct != 20 {
		t.Fatalf("long: mae %v mfe %v", *ls.MAEPct, *ls.MFEPct)
	}
	ss := &LegStats{Entry: 100, Side: "short"}
	excursions(ss, 90, 120)
	if *ss.MAEPct != -20 || *ss.MFEPct != 10 {
		t.Fatalf("short: mae %v mfe %v", *ss.MAEPct, *ss.MFEPct)
	}
}

func TestObserveSignsSlippageBySide(t *testing.T) {
	an := &Analysis{Legs: []Leg{{Label: "Q · Yes", Token: "tok", Venue: "polymarket"}},
		Trades: []Trade{
			{AtMs: 1_000_000, LatencyS: 2, Leg: "Q · Yes", Venue: "polymarket", Side: "buy", Status: "completed", Price: 0.51, USD: 5},
			{AtMs: 2_000_000, Leg: "Q · Yes", Venue: "polymarket", Side: "sell", Status: "completed", Price: 0.49, USD: 5},
			{AtMs: 3_000_000, Leg: "Q · Yes", Venue: "polymarket", Side: "buy", Status: "failed", Price: 0.5},
		}}
	var asked []int64
	prices := func(_ context.Context, venue, token string, at time.Time) (float64, bool) {
		asked = append(asked, at.UnixMilli())
		return 0.50, true
	}
	obs := Observe(context.Background(), an, prices)
	if len(obs) != 2 {
		t.Fatalf("obs = %+v", obs)
	}
	if asked[0] != 998_000 {
		t.Fatalf("buy priced at %d, want its intent time 998000", asked[0])
	}
	if math.Abs(obs[0].Bps-200) > 0.1 || math.Abs(obs[1].Bps-200) > 0.1 {
		t.Fatalf("paying 0.51 and receiving 0.49 vs 0.50 are both +200 bps, got %v / %v", obs[0].Bps, obs[1].Bps)
	}
}

func TestQuantile(t *testing.T) {
	if q := quantile([]float64{4, 1, 3, 2}, 0.5); q != 2.5 {
		t.Fatalf("median = %v", q)
	}
	if q := quantile(nil, 0.5); q != 0 {
		t.Fatalf("empty = %v", q)
	}
}
