//go:build live

// Live read of the stock-vs-perp board: go test -tags live ./internal/opps -run LiveBasis -v
package opps

import (
	"context"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/venues/basestocks"
	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
)

func TestLiveBasis(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	h := httpx.New()
	hub := &markets.Hub{HL: hyperliquid.New(h), BS: basestocks.New(h, "")}
	now := time.Now()
	rows, err := hub.StockBasis(ctx, markets.BasisOptions{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("StockBasis returned no rows")
	}
	for _, r := range rows {
		bps := 0.0
		if r.TokenVsPerp != nil {
			bps = *r.TokenVsPerp
		}
		t.Logf("%-6s token=%-6s token$=%8.2f perp=%-12s mark=%8.2f APR=%+7.1f%% OI=$%.0fM vol=$%.1fM basis=%+.0fbps note=%s",
			r.Symbol, r.Token, r.TokenPrice, r.Perp, r.PerpMark, r.FundingAPR,
			r.PerpOIUSD/1e6, r.PerpVolumeUSD/1e6, bps, r.Note)
	}
	os := Basis(rows, now)
	t.Logf("carry opportunities: %d", len(os))
	for _, o := range os {
		t.Logf("[%s %5.1f] %s\n    why: %s\n    details: %v", o.Kind, o.Score, o.Title, o.Why, o.Details)
	}
}
