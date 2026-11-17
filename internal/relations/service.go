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
	// Bucket is an explicit 1h/4h/1d, or ""/"auto" to choose from the
	// signal's own print density after it has been fetched.
	Bucket        string
	From          time.Time
	To            time.Time
	MaxLagBuckets int
	MaxLagHours   float64 // converted after the bucket is resolved
	Permutations  int
	Seed          int64
}

// Result is the stored relation plus where a view is cheapest to express.
type Result struct {
	Relation  Relation          `json:"relation"`
	Cost      *CostOfExpression `json:"cost_of_expression,omitempty"`
	CostError string            `json:"cost_error,omitempty"`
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

	to := req.To
	if to.IsZero() {
		to = time.Now()
	}
	from := req.From
	if from.IsZero() {
		from = to.AddDate(0, 0, -defaultLookback(bucket, auto))
	}
	if !from.Before(to) {
		return nil, fmt.Errorf("relations: from (%s) must be before to (%s)", from.Format(time.RFC3339), to.Format(time.RFC3339))
	}

	var series *Series
	if auto {
		series, err = s.Fetch.FetchAuto(ctx, req.SignalTokenID, venue, req.Symbol, from, to)
	} else {
		series, err = s.Fetch.FetchBucket(ctx, req.SignalTokenID, venue, req.Symbol, from, to, bucket)
	}
	if err != nil {
		return nil, err
	}
	bucket = series.Bucket

	maxLag := req.MaxLagBuckets
	if req.MaxLagHours > 0 {
		maxLag = maxLagBucketsFor(req.MaxLagHours, bucket)
	}
	rel, err := Measure(series.Signal, series.Instrument, Options{
		SignalMarketID: req.SignalMarketID, SignalTokenID: req.SignalTokenID,
		InstrumentVenue: venue, InstrumentSymbol: series.InstrumentSymbol,
		Bucket: bucket, BucketReason: series.BucketReason, MaxLagBuckets: maxLag,
		Permutations: req.Permutations, Seed: req.Seed,
	})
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
	if s.Repo != nil {
		if err := s.Repo.Put(rel); err != nil {
			return nil, err
		}
	}
	res := &Result{Relation: rel}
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

// defaultLookback keeps the existing 30-day default for intraday work and
// the one-year default for an explicit daily grid. Auto stays at 30 days so
// the window is the caller's choice, not a hidden extension; the reason
// reports honestly when that is too short for MinSamples.
func defaultLookback(bucket string, auto bool) int {
	if !auto && bucket == "1d" {
		return 365
	}
	return 30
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
