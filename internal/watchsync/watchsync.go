// Package watchsync keeps a self-hosted Miramarket's feeds subscribed to the
// markets the desk is tracking.
//
// Nothing else asks the engine to watch anything: a feed plugin subscribes
// only what a strategy arms, so a desk that is researching but has not posted
// anything leaves the engine with zero subscriptions — no ticks, no tick
// archive to replay, no price under the router. This runner polls the open
// theses and asks the engine to observe their tokens.
package watchsync

import (
	"context"
	"log/slog"
	"time"

	"github.com/Yanuk-K/miradesk/internal/thesis"
)

// Theses is the store side: the theses the desk still cares about.
type Theses interface {
	List(ctx context.Context, statuses []string, limit int) ([]thesis.Thesis, error)
}

// Engine is the Miramarket side. Watch returns how many assets the service
// is watching after the call; on a hosted (non-self-hosted) Miramarket it
// reports 0 and does nothing.
type Engine interface {
	Watch(ctx context.Context, venue string, assetIDs []string) (int, error)
}

// Runner polls and re-subscribes on a timer.
type Runner struct {
	Theses    Theses
	Engine    Engine
	Every     time.Duration
	Venue     string
	Statuses  []string
	Limit     int
	MaxAssets int
	Log       *slog.Logger
}

// OpenStatuses are the thesis states that are still being tracked.
var OpenStatuses = []string{"drafted", "forecast"}

// Assets is the de-duplicated token list for the open theses, in first-seen
// order, capped at MaxAssets (zero means no cap).
func Assets(theses []thesis.Thesis, max int) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(theses)*2)
	for _, t := range theses {
		for _, id := range t.TokenIDs {
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, id)
			if max > 0 && len(out) >= max {
				return out
			}
		}
	}
	return out
}

// Sync runs one pass: read the open theses and ask the engine to watch them.
func (r *Runner) Sync(ctx context.Context) (int, error) {
	statuses := r.Statuses
	if len(statuses) == 0 {
		statuses = OpenStatuses
	}
	venue := r.Venue
	if venue == "" {
		venue = "polymarket"
	}
	limit := r.Limit
	if limit == 0 {
		limit = 2000
	}
	ts, err := r.Theses.List(ctx, statuses, limit)
	if err != nil {
		return 0, err
	}
	assets := Assets(ts, r.MaxAssets)
	if len(assets) == 0 {
		return 0, nil
	}
	return r.Engine.Watch(ctx, venue, assets)
}

// Run syncs immediately and then every Every until ctx ends. A failure is
// logged and retried on the next tick; it never stops the loop.
func (r *Runner) Run(ctx context.Context) {
	every := r.Every
	if every <= 0 {
		every = 15 * time.Minute
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if n, err := r.Sync(ctx); err != nil {
			if ctx.Err() == nil {
				r.log().Warn("watch sync failed", "err", err)
			}
		} else if n > 0 {
			r.log().Info("watching desk theses", "assets", n, "venue", r.venue())
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (r *Runner) venue() string {
	if r.Venue != "" {
		return r.Venue
	}
	return "polymarket"
}

func (r *Runner) log() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}
