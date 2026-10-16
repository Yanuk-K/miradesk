//go:build live

package flow

import (
	"context"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// go test -tags live ./internal/flow -run Live -v
func TestLiveWhales(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	ws, err := Whales(ctx, polymarket.New(httpx.New()), Options{MinUSD: 3000, Hours: 6}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for i, w := range ws {
		if i == 12 {
			break
		}
		t.Logf("%5.1f $%7.0f %s %s @%.3f %q by %s (traded %d, value $%.0f) flags=%v", w.Score, w.USD, w.Side, w.Outcome, w.Price, w.Question, w.Name, w.Traded, w.Value, w.Flags)
	}
	for _, n := range NetFlow(ws, 5) {
		t.Logf("net %+.0f %s %q", n.NetUSD, n.Outcome, n.Question)
	}
}
