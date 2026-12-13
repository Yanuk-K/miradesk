package account

import (
	"context"
	"testing"

	"github.com/Yanuk-K/miradesk/internal/miramarket"
)

func TestSimulatedSnapshot(t *testing.T) {
	sim := &miramarket.SimulatedBook{
		Positions: []map[string]any{
			{"tokenId": "123456789012345678901234567890", "shares": 32.0, "fillPriceUsd": 0.62, "costBasisUsd": 19.84, "valueUsd": 19.84, "unrealizedPnlUsd": 0.0},
			{"tokenId": "hl:xyz:TSLA", "shares": 0.1, "fillPriceUsd": 400.0, "costBasisUsd": 20.0, "valueUsd": 20.0, "lastMarkPriceUsd": 410.0, "unrealizedPnlUsd": 1.0},
		},
		Trades: []map[string]any{
			{"side": "sell", "status": "completed", "tokenId": "hl:BTC", "at": 1797143332694.0, "shareSize": 0.002, "fillPriceUsd": 48629.5, "costBasisUsd": 50.0, "proceedsUsd": 50.37},
			{"side": "buy", "status": "completed", "tokenId": "hl:BTC", "at": 1797140874000.0, "shareSize": 0.002, "fillPriceUsd": 48451.5, "costBasisUsd": 50.0},
			{"side": "sell", "status": "pending", "tokenId": "hl:ETH", "costBasisUsd": 10.0},
		},
	}
	s := (&Book{}).simulatedSnapshot(context.Background(), &Snapshot{}, sim)
	if len(s.Positions) != 2 || s.Positions[0].Venue != "polymarket" || s.Positions[0].Price != 0.62 {
		t.Fatalf("an unmarked outcome token stays at its fill price: %+v", s.Positions[0])
	}
	if p := s.Positions[1]; p.Venue != "hyperliquid" || p.Market != "xyz:TSLA" || p.Price != 410 || p.PnLPct != 5 {
		t.Fatalf("a marked perp keeps the service's mark: %+v", p)
	}
	if s.RealizedUSD != 0.37 || s.OpenPnLUSD != 1 || len(s.Activity) != 3 || s.Activity[0].Market != "BTC" || s.Activity[0].Side != "SELL" {
		t.Fatalf("realized %v open %v activity %+v", s.RealizedUSD, s.OpenPnLUSD, s.Activity)
	}
}
