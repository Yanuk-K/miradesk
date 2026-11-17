// Package relations measures whether a prediction-market probability leads a
// tradeable instrument. The maths here is pure: it takes timestamped prices
// (milliseconds) and returns metrics. Fetching and persistence live in
// sibling files.
package relations

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

const (
	// MinSamples is the least history a Relation may report metrics from.
	// Below it the metrics are nil, never zero-filled.
	MinSamples = 48
	// MaxLagBuckets bounds the lead/lag scan. A wider scan always finds a
	// "significant" lag in noise; callers may narrow it but never widen it.
	MaxLagBuckets = 48
	// DefaultBucket is the grid the desk compares on.
	DefaultBucket = "1h"
)

// Point is one price observation. T is unix milliseconds; P is a probability
// in [0,1] for a signal and a price in the instrument's own units.
type Point struct {
	T int64   `json:"t"`
	P float64 `json:"p"`
}

// Relation is one measured signal→instrument link. Pointers are nil when the
// history was too thin (or the scan had no usable pairs); they are never 0 as
// a stand-in for "unknown".
type Relation struct {
	SignalMarketID   string   `json:"signal_market_id"`
	SignalTokenID    string   `json:"signal_token_id"`
	InstrumentVenue  string   `json:"instrument_venue"`
	InstrumentSymbol string   `json:"instrument_symbol"`
	Bucket           string   `json:"bucket"`
	LeadLagHours     *float64 `json:"lead_lag_hours"`
	HitRate          *float64 `json:"hit_rate"`
	Baseline         *float64 `json:"baseline_hit_rate"`
	Z                *float64 `json:"z"`
	SampleSize       int      `json:"sample_size"`
	WindowFrom       int64    `json:"window_from"`
	WindowTo         int64    `json:"window_to"`
	MeasuredAt       int64    `json:"measured_at"`
	Note             string   `json:"note,omitempty"`
}

// Options describes what to measure. Bucket is "1h" (default) or "1d";
// MaxLagBuckets is clamped to MaxLagBuckets.
type Options struct {
	SignalMarketID   string
	SignalTokenID    string
	InstrumentVenue  string
	InstrumentSymbol string
	Bucket           string
	MaxLagBuckets    int
	MeasuredAt       int64
}

// Unit distinguishes the two feeds' timestamp spelling.
type Unit int

const (
	Seconds Unit = iota
	Milliseconds
)

// InMillis normalises a timestamp from a known unit to unix milliseconds.
// Polymarket's History returns seconds; Hyperliquid's Candles returns ms.
func InMillis(t int64, u Unit) int64 {
	if u == Seconds {
		return t * 1000
	}
	return t
}

// ToMillis is the defensive spelling for callers that did not say which unit
// they had. Anything before 2001 is assumed to be seconds (a current seconds
// timestamp is ~1.8e9, a current millisecond one ~1.8e12).
func ToMillis(t int64) int64 {
	if t > -1_000_000_000_000 && t < 1_000_000_000_000 {
		return t * 1000
	}
	return t
}

// BucketDuration maps a bucket name to its span.
func BucketDuration(bucket string) (time.Duration, error) {
	switch strings.ToLower(strings.TrimSpace(bucket)) {
	case "", "1h", "h", "hour", "hourly", "60m":
		return time.Hour, nil
	case "1d", "d", "day", "daily", "24h":
		return 24 * time.Hour, nil
	}
	return 0, fmt.Errorf("invalid bucket %q (want 1h or 1d)", bucket)
}

// NormalizeBucket returns the canonical bucket name.
func NormalizeBucket(bucket string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(bucket)) {
	case "", "1h", "h", "hour", "hourly", "60m":
		return "1h", nil
	case "1d", "d", "day", "daily", "24h":
		return "1d", nil
	}
	return "", fmt.Errorf("invalid bucket %q (want 1h or 1d)", bucket)
}

type lagStat struct {
	n    int
	hits int
}

// Measure aligns the two series on a common bucket grid, scans lags in
// [-maxLag, +maxLag] buckets, and reports the best one. A positive
// LeadLagHours means the signal moved first: signal change at bucket t is
// compared with instrument change at t+lag.
func Measure(signal, instrument []Point, opts Options) (Relation, error) {
	bucket, err := NormalizeBucket(opts.Bucket)
	if err != nil {
		return Relation{}, err
	}
	dur, _ := BucketDuration(bucket)
	durMS := dur.Milliseconds()

	rel := Relation{
		SignalMarketID: opts.SignalMarketID, SignalTokenID: opts.SignalTokenID,
		InstrumentVenue:  strings.ToLower(strings.TrimSpace(opts.InstrumentVenue)),
		InstrumentSymbol: opts.InstrumentSymbol, Bucket: bucket,
		MeasuredAt: opts.MeasuredAt,
	}
	if rel.MeasuredAt == 0 {
		rel.MeasuredAt = time.Now().UnixMilli()
	}

	sg := grid(signal, durMS)
	ig := grid(instrument, durMS)
	common := commonKeys(sg, ig)
	if len(common) > 0 {
		rel.WindowFrom, rel.WindowTo = common[0], common[len(common)-1]
	}

	maxLag := opts.MaxLagBuckets
	if maxLag <= 0 || maxLag > MaxLagBuckets {
		maxLag = MaxLagBuckets
	}

	stats := make(map[int]lagStat, 2*maxLag+1)
	bestLag, bestHit := 0, -1.0
	bestN := 0
	maxN := 0
	for lag := -maxLag; lag <= maxLag; lag++ {
		st := lagPairs(sg, ig, common, durMS, lag)
		stats[lag] = st
		if st.n > maxN {
			maxN = st.n
		}
		if st.n < MinSamples {
			continue
		}
		hit := float64(st.hits) / float64(st.n)
		if better(lag, hit, bestLag, bestHit) {
			bestLag, bestHit, bestN = lag, hit, st.n
		}
	}
	if bestHit < 0 {
		rel.SampleSize = maxN
		rel.Note = fmt.Sprintf("insufficient_history (%d/%d)", maxN, MinSamples)
		return rel, nil
	}

	// The null is the same statistic on shifted lags, not a hardcoded 0.5.
	// Leave out the best lag and its neighbours so a real lead cannot lift
	// its own baseline.
	nullHits, nullN := 0, 0
	for lag, st := range stats {
		if st.n < MinSamples || absInt(lag-bestLag) <= 2 {
			continue
		}
		nullHits += st.hits
		nullN += st.n
	}
	baseline := bestHit
	if nullN > 0 {
		baseline = float64(nullHits) / float64(nullN)
	}
	if baseline <= 0 {
		baseline = 1e-9
	}
	if baseline >= 1 {
		baseline = 1 - 1e-9
	}
	z := 0.0
	if se := math.Sqrt(baseline * (1 - baseline) / float64(bestN)); se > 0 {
		z = (bestHit - baseline) / se
	}

	leadHours := float64(bestLag) * dur.Hours()
	hitRate := bestHit
	rel.LeadLagHours, rel.HitRate, rel.Baseline, rel.Z = &leadHours, &hitRate, &baseline, &z
	rel.SampleSize = bestN
	if absInt(bestLag) == maxLag {
		rel.Note = fmt.Sprintf("best_lag_at_scan_boundary (±%d buckets)", maxLag)
	}
	return rel, nil
}

// better prefers a higher hit rate, then a smaller absolute lag, then a
// positive lag (signal leads) over a negative one.
func better(lag int, hit float64, bestLag int, bestHit float64) bool {
	if hit > bestHit+1e-12 {
		return true
	}
	if math.Abs(hit-bestHit) > 1e-12 {
		return false
	}
	if absInt(lag) != absInt(bestLag) {
		return absInt(lag) < absInt(bestLag)
	}
	return lag > bestLag
}

func absInt(i int) int {
	if i < 0 {
		return -i
	}
	return i
}

func nowMillis() int64 { return time.Now().UnixMilli() }

// grid buckets normalized points and keeps the last price in each bucket.
func grid(points []Point, durMS int64) map[int64]float64 {
	ps := append([]Point(nil), points...)
	sort.SliceStable(ps, func(i, j int) bool { return ToMillis(ps[i].T) < ToMillis(ps[j].T) })
	out := make(map[int64]float64, len(ps))
	for _, p := range ps {
		if p.T == 0 || math.IsNaN(p.P) || math.IsInf(p.P, 0) || p.P < 0 {
			continue
		}
		t := ToMillis(p.T)
		b := t - mod(t, durMS)
		out[b] = p.P
	}
	return out
}

func mod(a, b int64) int64 {
	m := a % b
	if m < 0 {
		m += b
	}
	return m
}

func commonKeys(a, b map[int64]float64) []int64 {
	out := make([]int64, 0, min(len(a), len(b)))
	for k := range a {
		if _, ok := b[k]; ok {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// lagPairs counts sign agreements when the signal's change at t is compared
// with the instrument's change at t+lag*dur. Both changes must exist at
// exactly adjacent buckets; flat changes are skipped rather than counted as
// a hit, which keeps an illiquid market's repeated prints from manufacturing
// a high hit rate.
func lagPairs(sg, ig map[int64]float64, common []int64, durMS int64, lag int) lagStat {
	var st lagStat
	shift := int64(lag) * durMS
	for _, t := range common {
		s0, ok1 := sg[t-durMS]
		s1, ok2 := sg[t]
		if !ok1 || !ok2 {
			continue
		}
		u := t + shift
		i0, ok3 := ig[u-durMS]
		i1, ok4 := ig[u]
		if !ok3 || !ok4 {
			continue
		}
		ds, di := s1-s0, i1-i0
		if ds == 0 || di == 0 {
			continue
		}
		st.n++
		if (ds > 0) == (di > 0) {
			st.hits++
		}
	}
	return st
}
