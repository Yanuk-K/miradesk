package agent

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/relations"
)

// relationTools exposes the lead/lag measurement the desk previously only
// asserted. It is a measurement, not a signal generator: thin history and
// noise return nil metrics or a weak z, never a confident number.
func relationTools() []*Tool {
	return []*Tool{
		{
			Name: "relations", Label: "Measuring prediction-market lead/lag",
			Description: "Measure whether a Polymarket probability leads a tradeable instrument (action=measure), or list saved measurements (action=list). " +
				"measure aligns the market's implied probability and the instrument's price on a 1h, 4h or 1d grid (default auto: the bucket comes from the signal's median print gap), scans lags only inside ±48 buckets, and returns the chosen bucket and bucket_reason, the best lag in hours, its hit rate (sign agreement), a shifted-lag baseline, the binomial z and the sample size. " +
				"Significance is scan-wide, not per lag: the instrument's bucket order is shuffled 1000 times, the same scan is re-run, and p_scan is the fraction of shuffles whose best |z| reaches the observed best; null_max_z_p95 is that null's 95th percentile. significant = p_scan <= 0.05. A low per-lag z is not significant by itself. " +
				"When significant is false, the result is inconclusive — the best lag is within what shuffling produces — and must not be reported as a finding. " +
				"With fewer than 48 usable changes the metrics are null and note says insufficient_history: report that, do not invent a link. " +
				"Also returns cost_of_expression for both legs from live fee schedules: Polymarket's Gamma rate/p(1−p), takerOnly and maker rebate, and Hyperliquid's live taker fee; cheapest says where the view is cheapest to express. " +
				"Get signal_token_id from polymarket_market (the YES outcome token). Supported instrument venue: hyperliquid (e.g. BTC, xyz:NVDA).",
			Schema: schema([]string{"action"}, map[string]string{
				"action":           "string(measure,list)|measure one relation or list saved ones",
				"signal_market_id": "string|Polymarket market/event id as given; used for the live fee schedule and as the persisted key",
				"signal_token_id":  "string|Polymarket CLOB outcome token id to measure (required for measure)",
				"venue":            "string(hyperliquid,base_stocks)|Instrument venue (default hyperliquid; base_stocks is rejected, it has no live fee schedule)",
				"symbol":           "string|Instrument symbol, e.g. BTC, ETH, xyz:NVDA",
				"bucket":           "string(auto,1h,4h,1d)|Grid bucket (default auto: median signal print gap, rounded up, with enough buckets for MinSamples)",
				"days":             "number|Lookback days (default 30 for auto/1h/4h, 365 for explicit 1d); ignored when from is set",
				"from":             "string|Start time (RFC3339 or YYYY-MM-DD); overrides days",
				"to":               "string|End time (RFC3339 or YYYY-MM-DD); default now",
				"max_lag_hours":    "number|Optional narrower lag cap in hours (still clamped to ±48 buckets)",
			}),
			Handler: relationsTool,
			Timeout: 120 * time.Second,
		},
	}
}

func relationsTool(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Action         string  `json:"action"`
		SignalMarketID string  `json:"signal_market_id"`
		SignalTokenID  string  `json:"signal_token_id"`
		Venue          string  `json:"venue"`
		Symbol         string  `json:"symbol"`
		Bucket         string  `json:"bucket"`
		Days           float64 `json:"days"`
		From           string  `json:"from"`
		To             string  `json:"to"`
		MaxLagHours    float64 `json:"max_lag_hours"`
	}](args)
	if err != nil {
		return nil, err
	}
	if c.A.d.Relations == nil {
		return nil, fmt.Errorf("relations service is not configured")
	}
	switch strings.ToLower(strings.TrimSpace(a.Action)) {
	case "", "list":
		return listRelations(c)
	case "measure":
		return measureRelation(c, a.SignalMarketID, a.SignalTokenID, a.Venue, a.Symbol, a.Bucket, a.Days, a.From, a.To, a.MaxLagHours)
	default:
		return nil, fmt.Errorf("unknown relations action %q (want measure or list)", a.Action)
	}
}

func listRelations(c *Call) (any, error) {
	recs := c.A.d.Relations.List()
	rows := make([]map[string]any, 0, len(recs))
	for _, rel := range recs {
		rows = append(rows, relationRow(rel))
	}
	_ = c.Out.Table(c.Name("Saved relations"), "Measured lead/lag links (stored metrics only)", rows)
	return map[string]any{
		"count": len(recs), "relations": recs, "data_file": c.A.d.Relations.DataPath(),
	}, nil
}

func measureRelation(c *Call, marketID, tokenID, venue, symbol, bucket string, days float64, from, to string, maxLagHours float64) (any, error) {
	if strings.TrimSpace(tokenID) == "" {
		return nil, fmt.Errorf("signal_token_id is required: use polymarket_market to get the outcome token id")
	}
	if strings.TrimSpace(symbol) == "" {
		return nil, fmt.Errorf("symbol is required, e.g. BTC or xyz:NVDA")
	}
	bucket, auto, err := relations.ParseBucketRequest(bucket)
	if err != nil {
		return nil, err
	}
	if venue == "" {
		venue = "hyperliquid"
	}
	now := time.Now().UTC()
	end := now
	if strings.TrimSpace(to) != "" {
		end, err = relationTime(to)
		if err != nil {
			return nil, fmt.Errorf("to: %w", err)
		}
	}
	start := time.Time{}
	if strings.TrimSpace(from) != "" {
		start, err = relationTime(from)
		if err != nil {
			return nil, fmt.Errorf("from: %w", err)
		}
	} else {
		if days <= 0 {
			days = 30
			if !auto && bucket == "1d" {
				days = 365
			}
		}
		start = end.Add(-time.Duration(days * 24 * float64(time.Hour)))
	}
	if !start.Before(end) {
		return nil, fmt.Errorf("from must be before to")
	}
	requested := bucket
	if auto {
		requested = relations.AutoBucket
	}
	res, err := c.A.d.Relations.Measure(c.Ctx, relations.MeasureRequest{
		SignalMarketID: marketID, SignalTokenID: tokenID, Venue: venue, Symbol: symbol,
		Bucket: requested, From: start, To: end, MaxLagHours: maxLagHours,
	})
	if err != nil {
		return nil, err
	}
	rel := res.Relation
	if rel.Note != "" {
		c.Warn("relations: " + rel.Note)
	}
	if rel.Verdict() == "inconclusive" {
		c.Warn("relations: inconclusive — the best lag is within what shuffling produces")
	}
	_ = c.Out.Table(c.Name("Relation: "+symbol+" ← "+marketID), "Best bounded lead/lag and its scan-wide null", []map[string]any{relationRow(rel)})
	return map[string]any{
		"relation":           rel,
		"cost_of_expression": res.Cost,
		"cost_error":         res.CostError,
		"data_file":          c.A.d.Relations.DataPath(),
		"interpretation":     relationInterpretation(rel),
	}, nil
}

func relationTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("parse %q as RFC3339 or YYYY-MM-DD", s)
}

func relationRow(rel relations.Relation) map[string]any {
	return map[string]any{
		"signal": rel.SignalMarketID, "token": short(rel.SignalTokenID, 14),
		"instrument": rel.InstrumentVenue + ":" + rel.InstrumentSymbol, "bucket": rel.Bucket,
		"bucket_reason": rel.BucketReason, "verdict": rel.Verdict(),
		"lead_lag_hours": nz(rel.LeadLagHours), "hit_rate": nz(rel.HitRate), "baseline": nz(rel.Baseline), "z": nz(rel.Z),
		"p_scan": nz(rel.PScan), "null_max_z_p95": nz(rel.NullMaxZP95), "significant": rel.Significant,
		"null_permutations": rel.NullPermutations,
		"n":                 rel.SampleSize, "note": rel.Note,
	}
}

// nz rounds a pointer for display without turning nil into zero.
func nz(f *float64) any {
	if f == nil {
		return nil
	}
	return r(*f, 3)
}

func relationInterpretation(rel relations.Relation) string {
	switch rel.Verdict() {
	case "not_measured":
		if rel.Note != "" {
			return "Not measured: " + rel.Note + ". Report insufficient history; do not claim a link."
		}
		return "Not measured: no usable paired changes."
	case "unverified":
		return "Measured before the scan-wide permutation test; treat as inconclusive and re-measure before reporting a link."
	case "inconclusive":
		p, p95 := 1.0, 0.0
		if rel.PScan != nil {
			p = *rel.PScan
		}
		if rel.NullMaxZP95 != nil {
			p95 = *rel.NullMaxZP95
		}
		return fmt.Sprintf("Inconclusive — the best lag is within what shuffling produces (best z %.2f vs shuffled-max |z| p95 %.2f; p_scan %.3f over %d shuffles; n %d). Do not report a lead/lag link.",
			*rel.Z, p95, p, rel.NullPermutations, rel.SampleSize)
	}
	dir := "leads"
	if *rel.LeadLagHours < 0 {
		dir = "lags"
	}
	p, p95 := 0.0, 0.0
	if rel.PScan != nil {
		p = *rel.PScan
	}
	if rel.NullMaxZP95 != nil {
		p95 = *rel.NullMaxZP95
	}
	return fmt.Sprintf("At the best bounded lag the signal %s the instrument by %.1f h; sign agreement %.1f%% vs a shifted-null baseline of %.1f%% (z %.2f, n %d). Only %.1f%% of shuffled scans matched or beat the observed best (p_scan %.3f vs shuffled-max |z| p95 %.2f), so significant=true. This is descriptive, not a trading edge: it is in-sample and says nothing about fees, execution or causation.",
		dir, math.Abs(*rel.LeadLagHours), *rel.HitRate*100, *rel.Baseline*100, *rel.Z, rel.SampleSize, p*100, p, p95)
}
