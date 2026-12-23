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
	"strings"
	"sync"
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

// DefaultMaxAssets caps the watch list so one desk cannot subscribe the
// engine to hundreds of stale tokens: old thesis tokens crowded out the
// active edge candidates, and the tick archive filled with markets nobody
// traded.
const DefaultMaxAssets = 40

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

	mu         sync.RWMutex
	candidates []string
}

// SetCandidates replaces the active edge candidate/rung token list the scanner
// wants subscribed. Candidates are subscribed before thesis tokens and take
// the first MaxAssets slots, so active edge books win over stale theses.
func (r *Runner) SetCandidates(ids []string) {
	out := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	r.mu.Lock()
	r.candidates = out
	r.mu.Unlock()
}

// Candidates returns a copy of the registered candidate token ids.
func (r *Runner) Candidates() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]string(nil), r.candidates...)
}

// OpenStatuses are the thesis states that are still being tracked.
var OpenStatuses = []string{"drafted", "forecast"}

// Assets is the de-duplicated token list for the open theses, in first-seen
// order, capped at MaxAssets (zero means no cap).
func Assets(theses []thesis.Thesis, max int) []string {
	return AssetsWithCandidates(theses, nil, max)
}

// AssetsWithCandidates builds the watch list candidates-first: the active edge
// candidates take priority, then open thesis tokens fill the remaining slots,
// deduplicated and capped at max (zero means no cap).
func AssetsWithCandidates(theses []thesis.Thesis, candidates []string, max int) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(candidates)+len(theses)*2)
	add := func(id string) bool {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return false
		}
		seen[id] = true
		out = append(out, id)
		return max > 0 && len(out) >= max
	}
	for _, id := range candidates {
		if add(id) {
			return out
		}
	}
	for _, t := range theses {
		for _, id := range t.TokenIDs {
			if add(id) {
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
	max := r.MaxAssets
	if max <= 0 {
		max = DefaultMaxAssets
	}
	assets := AssetsWithCandidates(ts, r.Candidates(), max)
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
			r.log().Info("watching desk markets", "assets", n, "venue", r.venue())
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
