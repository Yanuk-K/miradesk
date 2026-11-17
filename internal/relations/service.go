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
	Bucket         string
	From           time.Time
	To             time.Time
	MaxLagBuckets  int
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
	bucket, err := NormalizeBucket(req.Bucket)
	if err != nil {
		return nil, err
	}
	venue := strings.ToLower(strings.TrimSpace(req.Venue))
	if venue == "" {
		venue = "hyperliquid"
	}
	series, err := s.Fetch.FetchBucket(ctx, req.SignalTokenID, venue, req.Symbol, req.From, req.To, bucket)
	if err != nil {
		return nil, err
	}
	rel, err := Measure(series.Signal, series.Instrument, Options{
		SignalMarketID: req.SignalMarketID, SignalTokenID: req.SignalTokenID,
		InstrumentVenue: venue, InstrumentSymbol: series.InstrumentSymbol,
		Bucket: bucket, MaxLagBuckets: req.MaxLagBuckets,
	})
	if err != nil {
		return nil, err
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
