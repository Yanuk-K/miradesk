//go:build live

package stream

import (
	"context"
	"testing"
	"time"
)

// go test -tags live ./internal/stream -run Live -v
func TestLiveStream(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	h := New(ctx)
	topics := []string{"hl:mids", "hl:book:BTC", "hl:trades:BTC", "hl:candle:BTC:1m", "pm:book:111061902544814266207267295505639408607400625795891618462682726460921782993748", "pm:trades:111061902544814266207267295505639408607400625795891618462682726460921782993748"}
	ch, stop, err := h.Subscribe(topics)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	n := map[string]int{}
	sample := map[string]string{}
	deadline := time.After(25 * time.Second)
	for {
		select {
		case ev := <-ch:
			n[ev.Topic]++
			if _, ok := sample[ev.Topic]; !ok {
				s := string(ev.Data)
				if len(s) > 160 {
					s = s[:160]
				}
				sample[ev.Topic] = s
			}
		case <-deadline:
			for _, tp := range topics {
				t.Logf("%-22.22s %4d  %s", tp, n[tp], sample[tp])
			}
			t.Logf("stats %v", h.Stats())
			return
		}
	}
}
