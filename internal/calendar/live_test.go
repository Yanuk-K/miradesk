//go:build live

package calendar

import (
	"context"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// go test -tags live ./internal/calendar -run Live -v
func TestLiveCalendar(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	h := httpx.New()
	c := &Calendar{H: h, PM: polymarket.New(h)}
	evs, errs := c.Events(ctx, 21, append(Kinds, KindFunding))
	t.Logf("errors: %v", errs)
	n := map[string]int{}
	for _, e := range evs {
		n[e.Kind]++
	}
	t.Logf("counts: %v", n)
	for i, e := range evs {
		if i == 25 {
			break
		}
		t.Logf("%s %-10s %d %s | %s", e.Time.Format("Mon 01-02 15:04"), e.Kind, e.Importance, e.Title, e.Detail)
	}
}
