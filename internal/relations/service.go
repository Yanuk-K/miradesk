package relations

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Service ties the thin fetcher to the pure measurement and the JSON repo.
type Service struct {
	Fetch *Fetcher
	Repo  *Repo
}

// MeasureRequest is what the agent tool and CLI both pass in.
type MeasureRequest struct {
	SignalMarketID string
	SignalTokenID  string
	Venue          string
	Symbol         string
	// Bucket is an explicit 5m/15m/30m/1h/4h/1d, or ""/"auto" to choose from
	// the signal's own print density after it has been fetched.
	Bucket string
	// From is optional. When zero the window starts at the market's creation,
	// capped at MaxLookback (180 days). Age is never a filter.
	From time.Time
	To   time.Time
	// AsOf is the causal cutoff. When zero it defaults to To (or now when To
	// is also zero). A requested window ending after AsOf is rejected.
	AsOf          time.Time
	MaxLagBuckets int
	MaxLagHours   float64 // converted after the bucket is resolved
	Permutations  int
	Seed          int64
}

// Result is the stored relation plus where a view is cheapest to express.
type Result struct {
	AsOf        string            `json:"as_of"`
	Relation    Relation          `json:"relation"`
	Market      *MarketMeta       `json:"market,omitempty"`
	MarketError string            `json:"market_error,omitempty"`
	Cost        *CostOfExpression `json:"cost_of_expression,omitempty"`
	CostError   string            `json:"cost_error,omitempty"`
}

// MaxLookback bounds the default measurement window. A market's creation is
// used when it is more recent than this cap; age is never a reason to exclude
// a market, only a reason to stop fetching irrelevant years.
const MaxLookback = 180 * 24 * time.Hour

// defaultWindowFrom is the measurement window's start: the market's own
// creation, capped at MaxLookback. A zero/future creation falls back to the
// cap. There is deliberately no minimum age.
func defaultWindowFrom(to, created time.Time) time.Time {
	capped := to.Add(-MaxLookback)
	if created.IsZero() {
		return capped
	}
	c := created.UTC()
	if c.After(capped) && c.Before(to) {
		return c
	}
	return capped
}

// Measure fetches both series, measures the relation, persists the metrics
// and adds the live cost of expressing the view.
func (s *Service) Measure(ctx context.Context, req MeasureRequest) (*Result, error) {
	if s == nil || s.Fetch == nil {
		return nil, fmt.Errorf("relations: service is not configured")
	}
	bucket, auto, err := ParseBucketRequest(req.Bucket)
	if err != nil {
		return nil, err
	}
	venue := strings.ToLower(strings.TrimSpace(req.Venue))
	if venue == "" {
		venue = "hyperliquid"
	}

	now := time.Now().UTC()
	to := req.To.UTC()
	asOf := req.AsOf.UTC()
	switch {
	case to.IsZero() && asOf.IsZero():
		to, asOf = now, now
	case to.IsZero():
		to = asOf
	case asOf.IsZero():
		asOf = to
	}
	if to.After(asOf) {
		return nil, LookAheadError("window_to", to, asOf)
	}
	if !req.From.IsZero() && req.From.UTC().After(asOf) {
		return nil, LookAheadError("window_from", req.From, asOf)
	}
	// Resolve venue metadata even when the caller pinned the window: volume is
	// part of the result either way. A lookup failure must not block a
	// measurement that can still be fetched.
	meta, metaErr := s.Fetch.MarketMeta(ctx, req.SignalMarketID, req.SignalTokenID)
	var metaWarning string
	if metaErr != nil {
		metaWarning = metaErr.Error()
	}
	if meta != nil && !meta.CreatedAt.IsZero() && meta.CreatedAt.After(asOf) {
		return nil, LookAheadError("market created_at", meta.CreatedAt, asOf)
	}
	from := req.From
	if from.IsZero() {
		var created time.Time
		if meta != nil {
			created = meta.CreatedAt
		}
		from = defaultWindowFrom(to, created)
	}
	if !from.Before(to) {
		return nil, fmt.Errorf("relations: from (%s) must be before to (%s)", from.Format(time.RFC3339), to.Format(time.RFC3339))
	}

	var series *Series
	if auto {
		series, err = s.Fetch.FetchAutoAsOf(ctx, req.SignalTokenID, venue, req.Symbol, from, to, asOf)
	} else {
		series, err = s.Fetch.FetchBucketAsOf(ctx, req.SignalTokenID, venue, req.Symbol, from, to, bucket, asOf)
	}
	if err != nil {
		return nil, err
	}
	bucket = series.Bucket

	maxLag := req.MaxLagBuckets
	if req.MaxLagHours > 0 {
		maxLag = maxLagBucketsFor(req.MaxLagHours, bucket)
	}
	opts := Options{
		SignalMarketID: req.SignalMarketID, SignalTokenID: req.SignalTokenID,
		InstrumentVenue: venue, InstrumentSymbol: series.InstrumentSymbol,
		Bucket: bucket, BucketReason: series.BucketReason, MaxLagBuckets: maxLag,
		Permutations: req.Permutations, Seed: req.Seed, AsOf: asOf,
	}
	if meta != nil {
		v24, vtot := meta.Volume24h, meta.VolumeTotal
		opts.Volume24h, opts.VolumeTotal = &v24, &vtot
	}
	rel, err := Measure(series.Signal, series.Instrument, opts)
	if err != nil {
		return nil, err
	}
	if req.MaxLagHours > 0 && rel.LeadLagHours != nil {
		dur, _ := BucketDuration(bucket)
		if effective := float64(maxLag) * dur.Hours(); effective > req.MaxLagHours {
			note := fmt.Sprintf("max_lag_hours %.1f is finer than one %s bucket; scanned ±%d bucket(s) (±%.0fh)",
				req.MaxLagHours, bucket, maxLag, effective)
			if rel.Note != "" {
				rel.Note += "; " + note
			} else {
				rel.Note = note
			}
		}
	}
	if asOf.Before(time.Now().Add(-10 * time.Minute)) {
		note := "volume and cost_of_expression are live venue snapshots, not measured as of " + asOf.Format(time.RFC3339) + "."
		if rel.Note != "" {
			rel.Note += "; " + note
		} else {
			rel.Note = note
		}
	}
	if s.Repo != nil {
		if err := s.Repo.Put(rel); err != nil {
			return nil, err
		}
	}
	if rel.AsOf == "" {
		rel.AsOf = asOf.Format(time.RFC3339)
	}
	res := &Result{AsOf: rel.AsOf, Relation: rel, Market: meta, MarketError: metaWarning}
	cost, err := s.Fetch.CostOfExpression(ctx, req.SignalMarketID, req.SignalTokenID, venue, series.InstrumentSymbol)
	if err != nil {
		res.CostError = err.Error()
	} else {
		res.Cost = cost
	}
	return res, nil
}

// maxLagBucketsFor floors an hour cap onto the resolved bucket. Flooring is
// deliberate: a "narrower" cap must never widen the scan. If the cap is
// narrower than one bucket, the scan still has to include one.
func maxLagBucketsFor(hours float64, bucket string) int {
	if hours <= 0 {
		return 0
	}
	dur, err := BucketDuration(bucket)
	if err != nil || dur <= 0 {
		return 0
	}
	n := int(hours / dur.Hours())
	if n < 1 {
		n = 1
	}
	return n
}

// ScanCandidates lists candidate pairs by recent volume and movement instead
// of asking the caller for market ids. No age filter is applied.
func (s *Service) ScanCandidates(ctx context.Context, opts CandidateOptions) (*CandidateScan, error) {
	if s == nil || s.Fetch == nil {
		return nil, fmt.Errorf("relations: service is not configured")
	}
	return s.Fetch.ScanCandidates(ctx, opts)
}

// List returns persisted metrics, newest first.
func (s *Service) List() []Relation {
	if s == nil || s.Repo == nil {
		return []Relation{}
	}
	return s.Repo.List()
}

// DataPath is the JSON file the service writes, for tool/CLI replies.
func (s *Service) DataPath() string {
	if s == nil || s.Repo == nil {
		return ""
	}
	return s.Repo.Path()
}
