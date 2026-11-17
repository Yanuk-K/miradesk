package relations

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// AutoBucket asks the caller to resolve the signal first and let
// ChooseBucket pick the grid from the signal's own print density.
const AutoBucket = "auto"

// supportedBuckets is ordered fine to coarse. ChooseBucket only ever returns
// one of these. The minute rungs exist so a young, fast market can reach
// MinSamples at its own resolution instead of being written off as too short.
var supportedBuckets = []string{"5m", "15m", "30m", "1h", "4h", "1d"}

// ParseBucketRequest separates an explicit bucket from the auto sentinel.
// An empty request means auto: that is what the CLI and the agent tool use.
func ParseBucketRequest(bucket string) (resolved string, auto bool, err error) {
	b := strings.ToLower(strings.TrimSpace(bucket))
	if b == "" || b == AutoBucket {
		return "", true, nil
	}
	resolved, err = NormalizeBucket(b)
	return resolved, false, err
}

// ChooseBucket picks the finest supported bucket the signal can actually
// support. The cost of one bucket is the median gap between consecutive
// signal prints, rounded up to 5m, 15m, 30m, 1h, 4h or 1d. A bucket is only
// accepted when the window holds at least MinSamples of them; if it does not,
// the next coarser bucket is tried. If even 1d cannot reach MinSamples, 1d is
// returned so the measurement can report insufficient_history honestly.
//
// The function is pure and does not look at the instrument.
func ChooseBucket(signalPoints []Point, span time.Duration) string {
	bucket, _ := ChooseBucketReason(signalPoints, span)
	return bucket
}

// ChooseBucketReason is ChooseBucket plus an explanation suitable for a
// bucket_reason field, for example "median signal gap 10h34m → 1d".
func ChooseBucketReason(signalPoints []Point, span time.Duration) (bucket, reason string) {
	times := signalTimes(signalPoints)
	if span <= 0 && len(times) >= 2 {
		span = time.Duration(times[len(times)-1]-times[0]) * time.Millisecond
	}
	if len(times) < 2 {
		return "1d", "fewer than 2 signal points → 1d (insufficient_history)"
	}

	median := medianGap(times)
	start := len(supportedBuckets) - 1
	for i, name := range supportedBuckets {
		d, _ := BucketDuration(name)
		if median <= d {
			start = i
			break
		}
	}
	lead := fmt.Sprintf("median signal gap %s", formatGap(median))

	// Fewer than MinSamples+1 distinct prints can never provide MinSamples
	// changes at any resolution; say so rather than implying the window
	// alone made the choice.
	if len(times) <= MinSamples {
		return "1d", fmt.Sprintf("%s → 1d (only %d signal points, need at least %d for %d changes — insufficient_history)",
			lead, len(times), MinSamples+1, MinSamples)
	}

	for i := start; i < len(supportedBuckets); i++ {
		name := supportedBuckets[i]
		d, _ := BucketDuration(name)
		fit := int64(span / d)
		if fit >= MinSamples {
			reason := fmt.Sprintf("%s → %s", lead, name)
			if i != start {
				reason += fmt.Sprintf(" (coarsened from %s: %s holds only %d buckets, need %d)",
					supportedBuckets[start], formatSpan(span), fit, MinSamples)
			}
			return name, reason
		}
	}

	coarsest := supportedBuckets[len(supportedBuckets)-1]
	d, _ := BucketDuration(coarsest)
	fit := int64(span / d)
	return coarsest, fmt.Sprintf("%s → %s (coarsest: %s holds only %d buckets, need %d — insufficient_history)",
		lead, coarsest, formatSpan(span), fit, MinSamples)
}

// signalTimes returns sorted, de-duplicated signal timestamps in unix
// milliseconds, dropping the same invalid points grid drops.
func signalTimes(points []Point) []int64 {
	out := make([]int64, 0, len(points))
	for _, p := range points {
		if p.T == 0 || math.IsNaN(p.P) || math.IsInf(p.P, 0) || p.P < 0 {
			continue
		}
		out = append(out, ToMillis(p.T))
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	n := 0
	for _, t := range out {
		if n == 0 || t != out[n-1] {
			out[n] = t
			n++
		}
	}
	return out[:n]
}

// medianGap is the median of the positive gaps between sorted timestamps.
// Duplicate timestamps are filtered by signalTimes, so every gap is > 0.
func medianGap(sorted []int64) time.Duration {
	if len(sorted) < 2 {
		return 0
	}
	gaps := make([]int64, 0, len(sorted)-1)
	for i := 1; i < len(sorted); i++ {
		if d := sorted[i] - sorted[i-1]; d > 0 {
			gaps = append(gaps, d)
		}
	}
	if len(gaps) == 0 {
		return 0
	}
	sort.Slice(gaps, func(i, j int) bool { return gaps[i] < gaps[j] })
	mid := len(gaps) / 2
	if len(gaps)%2 == 1 {
		return time.Duration(gaps[mid]) * time.Millisecond
	}
	return time.Duration(gaps[mid-1]+gaps[mid]) / 2 * time.Millisecond
}

// formatGap renders a duration for a bucket_reason: 10h34m, 1h, 45s.
func formatGap(d time.Duration) string {
	if d < time.Minute {
		if d <= 0 {
			return "0s"
		}
		return d.Round(time.Second).String()
	}
	d = d.Round(time.Minute)
	h, m := d/time.Hour, (d%time.Hour)/time.Minute
	switch {
	case h > 0 && m > 0:
		return fmt.Sprintf("%dh%dm", h, m)
	case h > 0:
		return fmt.Sprintf("%dh", h)
	default:
		return fmt.Sprintf("%dm", m)
	}
}

// formatSpan renders a window length for a bucket_reason: 30d, 90d, 36h.
func formatSpan(d time.Duration) string {
	if d >= 24*time.Hour && d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	}
	return formatGap(d)
}
