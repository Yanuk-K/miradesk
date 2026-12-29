//go:build live

package basestocks

import (
	"context"
	"testing"
	"time"
)

// TestLiveQuote checks the real Base RPC + Aerodrome Metaquoter path for the
// three owner-named tokens. Run: go test -tags live ./internal/venues/basestocks -run TestLiveQuote -v
func TestLiveQuote(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	q := NewQuoter(nil, DefaultBaseRPC)
	for _, sym := range []string{"NVDA", "GOOGL", "MU"} {
		tok, ok := Lookup(sym)
		if !ok || tok.Pool == "" {
			t.Fatalf("%s missing from catalog/pool", sym)
		}
		qt, err := q.Quote(ctx, tok, QuoteOptions{NotionalUSD: 500, DepthCapBps: 100, DepthMaxUSD: 1_000_000, DepthSteps: 8})
		if err != nil {
			t.Fatalf("%s quote: %v", sym, err)
		}
		if qt.PoolType != PoolTypeSlipstream || qt.RoundTripBps <= 0 || qt.MidPriceUSD <= 0 || qt.DepthUSD == nil || *qt.DepthUSD <= 0 {
			t.Fatalf("%s quote invalid: %+v", sym, qt)
		}
		t.Logf("%s pool=%s fee=%.2fbps mid=%.4f round_trip=%.3fbps impact=%.3fbps depth=$%.0f capped=%v block=%d",
			sym, qt.Pool, qt.PoolFeeBps, qt.MidPriceUSD, qt.RoundTripBps, qt.PriceImpactBps, *qt.DepthUSD, qt.DepthCapped, qt.Block)
	}
}
