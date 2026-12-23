package edge

import (
	"context"
	"fmt"

	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// LiveScan performs one read-only pass against Gamma (targeted macro events)
// and the CLOB ask books. It never posts or writes the ledger.
func LiveScan(ctx context.Context, pm *polymarket.Client, targets []Target, opts ScanOptions) (Result, error) {
	if pm == nil {
		return Result{}, fmt.Errorf("edge live scan: Polymarket client is not configured")
	}
	if len(targets) == 0 {
		targets = DefaultTargets()
	}
	q := QueryForTargets(targets)
	evs, err := pm.TargetedEvents(ctx, q)
	if err != nil {
		return Result{}, err
	}
	// Keep only events matching the configured macro targets (the query's
	// keyword union may include an unrelated title).
	filtered := make([]polymarket.Event, 0, len(evs))
	for _, ev := range evs {
		if EventMatches(ev, targets) {
			filtered = append(filtered, ev)
		}
	}
	book := func(ctx context.Context, tokenID string) ([]polymarket.Level, error) {
		b, err := pm.Book(ctx, tokenID)
		if err != nil {
			return nil, err
		}
		return b.Asks, nil
	}
	return ScanEvents(ctx, filtered, book, opts), nil
}
