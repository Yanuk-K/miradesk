package httpx

import (
	"context"
	"sync"
	"time"
)

// Data freshness: a request context can carry an AsOf tracker that records
// when each upstream response it used was actually fetched (a cache hit
// reports the time the entry was stored, not now). Widgets report the
// oldest one as their "as of" time.

type asOfKey struct{}

type AsOf struct {
	mu     sync.Mutex
	oldest time.Time
}

// WithAsOf returns a context that records upstream fetch times.
func WithAsOf(ctx context.Context) (context.Context, *AsOf) {
	a := &AsOf{}
	return context.WithValue(ctx, asOfKey{}, a), a
}

// Note records that data fetched at t was used (no-op without a tracker).
// Packages with their own caches call it with their cache time.
func Note(ctx context.Context, t time.Time) {
	a, _ := ctx.Value(asOfKey{}).(*AsOf)
	if a == nil || t.IsZero() {
		return
	}
	a.mu.Lock()
	if a.oldest.IsZero() || t.Before(a.oldest) {
		a.oldest = t
	}
	a.mu.Unlock()
}

// Time is the oldest recorded fetch time; ok is false when nothing was noted.
func (a *AsOf) Time() (time.Time, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.oldest, !a.oldest.IsZero()
}
