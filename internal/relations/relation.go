// Package relations measures whether a prediction-market probability leads a
// tradeable instrument. The maths here is pure: it takes timestamped prices
// (milliseconds) and returns metrics. Fetching and persistence live in
// sibling files.
package relations

import (
	"fmt"
	"math"
	"math/rand"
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
	// DefaultBucket is the grid explicit callers get when they do not ask
	// for auto. The CLI and agent tool default to AutoBucket instead.
	DefaultBucket = "1h"
	// DefaultPermutations is how many instrument-order shuffles the
	// scan-wide null uses. It is deliberately fixed so p_scan is
	// reproducible across runs.
	DefaultPermutations = 1000
	// MinPermutations is the least usable shuffle count that may support a
	// significant result. Below it the Monte Carlo resolution is too coarse
	// to distinguish a real 0.05 tail from zero.
	MinPermutations = 100
	// DefaultNullSeed makes the permutation stream deterministic.
	DefaultNullSeed int64 = 0x5EED
	// SignificanceLevel is the p_scan cutoff for significant.
	SignificanceLevel = 0.05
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
	BucketReason     string   `json:"bucket_reason,omitempty"`
	LeadLagHours     *float64 `json:"lead_lag_hours"`
	HitRate          *float64 `json:"hit_rate"`
	Baseline         *float64 `json:"baseline_hit_rate"`
	Z                *float64 `json:"z"`
	// PScan is the fraction of instrument-order shuffles whose best scan
	// value was at least the observed best. It is the multiplicity-aware
	// number; the per-lag z is not a significance test.
	PScan       *float64 `json:"p_scan"`
	NullMaxZP95 *float64 `json:"null_max_z_p95"`
	// Significant is PScan <= SignificanceLevel. False also covers
	// unmeasured/legacy records; use Verdict to tell those apart.
	Significant      bool `json:"significant"`
	NullPermutations int  `json:"null_permutations,omitempty"`
	SampleSize       int  `json:"sample_size"`
	// Activity context: an inconclusive verdict on a market with 6 distinct
	// prices is uninformative; on one with 900 it is evidence. These describe
	// the movement the test actually saw, not the market's age. They are nil on
	// records measured before the fields existed, never zero as a stand-in.
	DistinctPrices  *int     `json:"distinct_prices,omitempty"`
	DistinctChanges *int     `json:"distinct_price_changes,omitempty"`
	Volume24h       *float64 `json:"volume_24h,omitempty"`
	VolumeTotal     *float64 `json:"volume_total,omitempty"`
	WindowFrom      int64    `json:"window_from"`
	WindowTo        int64    `json:"window_to"`
	WindowDays      float64  `json:"window_days,omitempty"`
	MeasuredAt      int64    `json:"measured_at"`
	AsOf            string   `json:"as_of"`
	Note            string   `json:"note,omitempty"`
}

// Verdict classifies a Relation for downstream text. Only "significant"
// may be rendered as a measured lead/lag finding.
func (r Relation) Verdict() string {
	if r.HitRate == nil || r.LeadLagHours == nil || r.Baseline == nil || r.Z == nil {
		return "not_measured"
	}
	if r.PScan == nil {
		return "unverified"
	}
	if r.Significant {
		return "significant"
	}
	return "inconclusive"
}

// Options describes what to measure. Bucket is "5m", "15m", "30m", "1h",
// "4h", "1d" or "auto" (empty also means auto). MaxLagBuckets is clamped to
// MaxLagBuckets. Permutations and Seed exist so tests can pin the null; the
// defaults are DefaultPermutations and DefaultNullSeed. Volume24h and
// VolumeTotal are optional market metadata carried onto the result so an
// inconclusive verdict can be read against the venue's activity.
type Options struct {
	SignalMarketID   string
	SignalTokenID    string
	InstrumentVenue  string
	InstrumentSymbol string
	Bucket           string
	BucketReason     string
	MaxLagBuckets    int
	Permutations     int
	Seed             int64
	MeasuredAt       int64
	AsOf             time.Time
	Volume24h        *float64
	VolumeTotal      *float64
}

// LookAheadError is the one spelling of a point-in-time violation. It names
// the offending data and timestamp instead of quietly truncating the window.
func LookAheadError(what string, when, asOf time.Time) error {
	return fmt.Errorf("look_ahead: %s %s > as_of %s",
		what, when.UTC().Format(time.RFC3339Nano), asOf.UTC().Format(time.RFC3339))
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
	case "5m", "5min", "5mins", "5minute", "5minutes":
		return 5 * time.Minute, nil
	case "15m", "15min", "15mins", "15minute", "15minutes":
		return 15 * time.Minute, nil
	case "30m", "30min", "30mins", "30minute", "30minutes":
		return 30 * time.Minute, nil
	case "", "1h", "h", "hour", "hourly", "60m":
		return time.Hour, nil
	case "4h", "4hr", "4hour", "4hours", "240m":
		return 4 * time.Hour, nil
	case "1d", "d", "day", "daily", "24h":
		return 24 * time.Hour, nil
	}
	return 0, fmt.Errorf("invalid bucket %q (want 5m, 15m, 30m, 1h, 4h or 1d)", bucket)
}

// NormalizeBucket returns the canonical bucket name. Auto is intentionally
// not a bucket here: ParseBucketRequest resolves the request first.
func NormalizeBucket(bucket string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(bucket)) {
	case "5m", "5min", "5mins", "5minute", "5minutes":
		return "5m", nil
	case "15m", "15min", "15mins", "15minute", "15minutes":
		return "15m", nil
	case "30m", "30min", "30mins", "30minute", "30minutes":
		return "30m", nil
	case "", "1h", "h", "hour", "hourly", "60m":
		return "1h", nil
	case "4h", "4hr", "4hour", "4hours", "240m":
		return "4h", nil
	case "1d", "d", "day", "daily", "24h":
		return "1d", nil
	}
	return "", fmt.Errorf("invalid bucket %q (want 5m, 15m, 30m, 1h, 4h or 1d)", bucket)
}

type lagStat struct {
	n    int
	hits int
}

type scanStats struct {
	stats   []lagStat // indexed by lag + maxLag
	bestLag int
	bestHit float64
	bestN   int
	maxN    int
}

// Measure aligns the two series on a common bucket grid, scans lags in
// [-maxLag, +maxLag] buckets, and reports the best one. A positive
// LeadLagHours means the signal moved first: signal change at bucket t is
// compared with instrument change at t+lag.
//
// The best z is the maximum of many trials, so it is not its own p-value.
// Measure shuffles the instrument's bucket order DefaultPermutations times
// with a fixed seed, repeats the whole bounded scan on each shuffle, and
// reports how often the shuffled best reaches the observed best (p_scan) and
// the 95th percentile of the shuffled best |z|.
func Measure(signal, instrument []Point, opts Options) (Relation, error) {
	bucket, auto, err := ParseBucketRequest(opts.Bucket)
	if err != nil {
		return Relation{}, err
	}
	if !opts.AsOf.IsZero() {
		asOfMs := opts.AsOf.UTC().UnixMilli()
		for _, p := range signal {
			if t := ToMillis(p.T); t > asOfMs {
				return Relation{}, LookAheadError("signal", time.UnixMilli(t), opts.AsOf)
			}
		}
		for _, p := range instrument {
			if t := ToMillis(p.T); t > asOfMs {
				return Relation{}, LookAheadError("instrument", time.UnixMilli(t), opts.AsOf)
			}
		}
	}
	reason := strings.TrimSpace(opts.BucketReason)
	if auto {
		chosen, autoReason := ChooseBucketReason(signal, signalSpan(signal))
		bucket = chosen
		if reason == "" {
			reason = autoReason
		}
	} else if reason == "" {
		reason = "explicit " + bucket + " override"
	}
	dur, _ := BucketDuration(bucket)
	durMS := dur.Milliseconds()

	rel := Relation{
		SignalMarketID: opts.SignalMarketID, SignalTokenID: opts.SignalTokenID,
		InstrumentVenue:  strings.ToLower(strings.TrimSpace(opts.InstrumentVenue)),
		InstrumentSymbol: opts.InstrumentSymbol, Bucket: bucket, BucketReason: reason,
		MeasuredAt: opts.MeasuredAt,
	}
	if !opts.AsOf.IsZero() {
		rel.AsOf = opts.AsOf.UTC().Format(time.RFC3339)
	}
	if rel.MeasuredAt == 0 {
		rel.MeasuredAt = time.Now().UnixMilli()
	}
	distinct, changes := signalMovementCounts(signal, durMS)
	rel.DistinctPrices, rel.DistinctChanges = &distinct, &changes
	if opts.Volume24h != nil {
		v := *opts.Volume24h
		rel.Volume24h = &v
	}
	if opts.VolumeTotal != nil {
		v := *opts.VolumeTotal
		rel.VolumeTotal = &v
	}

	sg := grid(signal, durMS)
	ig := grid(instrument, durMS)
	common := commonKeys(sg, ig)
	if len(common) > 0 {
		rel.WindowFrom, rel.WindowTo = common[0], common[len(common)-1]
		rel.WindowDays = math.Round(float64(rel.WindowTo-rel.WindowFrom)/float64((24*time.Hour).Milliseconds())*100) / 100
		if rel.AsOf == "" {
			// A direct Measure caller that did not pin a cutoff still gets a
			// recorded one: the last observation it was allowed to see.
			rel.AsOf = time.UnixMilli(rel.WindowTo).UTC().Format(time.RFC3339)
		}
	}

	maxLag := opts.MaxLagBuckets
	if maxLag <= 0 || maxLag > MaxLagBuckets {
		maxLag = MaxLagBuckets
	}

	sigDelta, sigOrigin := deltaArray(sg, durMS)
	insDelta, insOrigin := deltaArray(ig, durMS)
	sigAligned, insAligned, origin := alignDeltas(sigDelta, sigOrigin, insDelta, insOrigin)
	// Preserve the original pairing rule: a signal change is only
	// considered where the instrument also has a bucket at the signal's
	// timestamp. Dropping this would add pairs for gappy instruments and
	// silently change n and the hit rate.
	sigAligned = maskToCommon(sigAligned, common, durMS, origin)

	sc := scanLags(sigAligned, insAligned, maxLag)
	if sc.bestHit < 0 {
		rel.SampleSize = sc.maxN
		rel.Note = fmt.Sprintf("insufficient_history (%d/%d)", sc.maxN, MinSamples)
		ensureAsOf(&rel, signal, instrument)
		return rel, nil
	}

	// The null is the same statistic on shifted lags, not a hardcoded 0.5.
	// Leave out the best lag and its neighbours so a real lead cannot lift
	// its own baseline.
	baseline, z := baselineZ(sc.stats, sc.bestLag, sc.bestHit, sc.bestN, maxLag)

	leadHours := float64(sc.bestLag) * dur.Hours()
	hitRate := sc.bestHit
	rel.LeadLagHours, rel.HitRate, rel.Baseline, rel.Z = &leadHours, &hitRate, &baseline, &z
	rel.SampleSize = sc.bestN
	if absInt(sc.bestLag) == maxLag {
		rel.Note = fmt.Sprintf("best_lag_at_scan_boundary (±%d buckets)", maxLag)
	}

	perms := opts.Permutations
	if perms <= 0 {
		perms = DefaultPermutations
	}
	if perms < MinPermutations {
		perms = MinPermutations
	}
	if perms > 10_000 {
		perms = 10_000
	}
	seed := opts.Seed
	if seed == 0 {
		seed = DefaultNullSeed
	}
	if keys, vals := sortedValues(ig); len(keys) >= 2 && len(sigAligned) > 0 {
		if p, p95, used := permutationNull(sigAligned, insAligned, keys, vals, durMS, origin,
			maxLag, math.Abs(z), perms, seed); used > 0 {
			rel.PScan, rel.NullMaxZP95 = &p, &p95
			rel.NullPermutations = used
			rel.Significant = used >= MinPermutations && p <= SignificanceLevel
		}
	}
	ensureAsOf(&rel, signal, instrument)
	return rel, nil
}

// ensureAsOf makes every result self-describing, including an insufficient
// history result that never had a window to derive the cutoff from.
func ensureAsOf(rel *Relation, feeds ...[]Point) {
	if rel.AsOf != "" {
		return
	}
	var latest int64
	for _, feed := range feeds {
		for _, p := range feed {
			if t := ToMillis(p.T); t > latest {
				latest = t
			}
		}
	}
	if latest > 0 {
		rel.AsOf = time.UnixMilli(latest).UTC().Format(time.RFC3339)
		return
	}
	rel.AsOf = time.Now().UTC().Format(time.RFC3339)
}

// signalSpan is the span of the signal's own observations, used when Measure
// is called directly with bucket="auto". The service passes the requested
// window instead.
func signalSpan(points []Point) time.Duration {
	times := signalTimes(points)
	if len(times) < 2 {
		return 0
	}
	return time.Duration(times[len(times)-1]-times[0]) * time.Millisecond
}

// scanLags runs the bounded scan over aligned per-bucket sign changes. The
// signal's non-zero buckets are indexed once and reused for every lag and every
// permutation: on a fine grid most buckets are zero, and rescanning them 97
// times per shuffle would make the minute rungs unusable.
func scanLags(sig, ins []int8, maxLag int) scanStats {
	out := scanStats{
		stats:   make([]lagStat, 2*maxLag+1),
		bestLag: 0,
		bestHit: -1,
	}
	active := activeDeltas(sig)
	for lag := -maxLag; lag <= maxLag; lag++ {
		st := countPairsActive(active, ins, lag, len(sig))
		out.stats[lag+maxLag] = st
		if st.n > out.maxN {
			out.maxN = st.n
		}
		if st.n < MinSamples {
			continue
		}
		hit := float64(st.hits) / float64(st.n)
		if better(lag, hit, out.bestLag, out.bestHit) {
			out.bestLag, out.bestHit, out.bestN = lag, hit, st.n
		}
	}
	return out
}

type activeDelta struct {
	i int
	v int8
}

func activeDeltas(sig []int8) []activeDelta {
	out := make([]activeDelta, 0, len(sig))
	for i, v := range sig {
		if v != 0 {
			out = append(out, activeDelta{i: i, v: v})
		}
	}
	return out
}

// countPairs counts sign agreements for one lag. sig and ins are aligned on
// the same bucket-index origin; sig[i] != 0 means the signal changed between
// buckets i-1 and i, and likewise for ins.
func countPairs(sig, ins []int8, lag int) lagStat {
	return countPairsActive(activeDeltas(sig), ins, lag, len(sig))
}

func countPairsActive(active []activeDelta, ins []int8, lag, n int) lagStat {
	var st lagStat
	start, end := 0, n
	if lag > 0 {
		end -= lag
	} else if lag < 0 {
		start = -lag
	}
	if start < 0 {
		start = 0
	}
	if end > n {
		end = n
	}
	insLen := len(ins)
	for _, s := range active {
		if s.i < start || s.i >= end {
			continue
		}
		j := s.i + lag
		if j < 0 || j >= insLen {
			continue
		}
		di := ins[j]
		if di == 0 {
			continue
		}
		st.n++
		if s.v == di {
			st.hits++
		}
	}
	return st
}

// baselineZ is the shifted-lag baseline and binomial z for one chosen lag.
func baselineZ(stats []lagStat, bestLag int, bestHit float64, bestN, maxLag int) (float64, float64) {
	nullHits, nullN := 0, 0
	for lag := -maxLag; lag <= maxLag; lag++ {
		idx := lag + maxLag
		if idx < 0 || idx >= len(stats) {
			continue
		}
		st := stats[idx]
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
	return baseline, z
}

// permutationNull shuffles the instrument's bucket order (its prices among
// its sorted bucket keys), rebuilds its change array, and repeats the same
// bounded scan. It returns p_scan = fraction of shuffles whose best |z| is at
// least the observed |z|, the 95th percentile of that null best |z|, and the
// number of usable shuffles.
func permutationNull(sigAligned, insAligned []int8, keys []int64, vals []float64, durMS, origin int64,
	maxLag int, observedAbsZ float64, perms int, seed int64) (pScan, p95 float64, used int) {
	if perms <= 0 || len(keys) < 2 || len(sigAligned) == 0 {
		return 0, 0, 0
	}
	work := append([]float64(nil), vals...)
	permIns := make([]int8, len(insAligned))
	rng := rand.New(rand.NewSource(seed))
	null := make([]float64, 0, perms)
	for n := 0; n < perms; n++ {
		rng.Shuffle(len(work), func(i, j int) { work[i], work[j] = work[j], work[i] })
		fillDeltas(keys, work, durMS, origin, permIns)
		sc := scanLags(sigAligned, permIns, maxLag)
		if sc.bestHit < 0 {
			continue
		}
		_, z := baselineZ(sc.stats, sc.bestLag, sc.bestHit, sc.bestN, maxLag)
		null = append(null, math.Abs(z))
	}
	used = len(null)
	if used == 0 {
		return 0, 0, 0
	}
	exceed := 0
	for _, z := range null {
		if z >= observedAbsZ-1e-12 {
			exceed++
		}
	}
	pScan = float64(exceed) / float64(used)
	sort.Float64s(null)
	idx := int(math.Ceil(0.95*float64(used))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= used {
		idx = used - 1
	}
	return pScan, null[idx], used
}

// deltaArray turns a bucket grid into per-bucket sign changes. A change
// exists only when both adjacent buckets exist; it never bridges a gap. The
// returned origin is the bucket index of the first array element.
func deltaArray(g map[int64]float64, durMS int64) ([]int8, int64) {
	keys, vals := sortedValues(g)
	if len(keys) < 2 {
		return nil, 0
	}
	minK := keys[0] / durMS
	maxK := keys[len(keys)-1] / durMS
	out := make([]int8, int(maxK-minK+1))
	for i := 1; i < len(keys); i++ {
		if keys[i]-keys[i-1] != durMS {
			continue
		}
		k := keys[i]/durMS - minK
		if k < 0 || k >= int64(len(out)) {
			continue
		}
		out[k] = signOf(vals[i] - vals[i-1])
	}
	return out, minK
}

// fillDeltas rewrites out with the sign changes of vals at keys, using the
// same global bucket-index origin as the observed instrument array.
func fillDeltas(keys []int64, vals []float64, durMS, origin int64, out []int8) {
	clear(out)
	for i := 1; i < len(keys); i++ {
		if keys[i]-keys[i-1] != durMS {
			continue
		}
		k := keys[i]/durMS - origin
		if k < 0 || k >= int64(len(out)) {
			continue
		}
		out[k] = signOf(vals[i] - vals[i-1])
	}
}

func signOf(d float64) int8 {
	switch {
	case d > 0:
		return 1
	case d < 0:
		return -1
	default:
		return 0
	}
}

// sortedValues returns a grid's bucket starts in order and their values.
func sortedValues(g map[int64]float64) ([]int64, []float64) {
	keys := make([]int64, 0, len(g))
	for k := range g {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	vals := make([]float64, len(keys))
	for i, k := range keys {
		vals[i] = g[k]
	}
	return keys, vals
}

// alignDeltas places both change arrays on one bucket-index origin. The
// instrument must extend past the signal window, because a shifted lag can
// read buckets after the last shared timestamp.
func alignDeltas(sig []int8, sigOrigin int64, ins []int8, insOrigin int64) ([]int8, []int8, int64) {
	if len(sig) == 0 || len(ins) == 0 {
		return nil, nil, 0
	}
	origin := sigOrigin
	if insOrigin < origin {
		origin = insOrigin
	}
	end := sigOrigin + int64(len(sig))
	if insEnd := insOrigin + int64(len(ins)); insEnd > end {
		end = insEnd
	}
	s := make([]int8, int(end-origin))
	d := make([]int8, int(end-origin))
	copy(s[sigOrigin-origin:], sig)
	copy(d[insOrigin-origin:], ins)
	return s, d, origin
}

// maskToCommon zeroes signal changes at buckets where the instrument has no
// observation. The old map scan iterated only shared buckets; keeping that
// rule makes the array scan a drop-in replacement rather than a quiet change
// to n and the hit rate on instruments with gaps.
func maskToCommon(sig []int8, common []int64, durMS, origin int64) []int8 {
	if len(sig) == 0 || len(common) == 0 {
		return sig
	}
	present := make(map[int64]struct{}, len(common))
	for _, t := range common {
		present[t/durMS] = struct{}{}
	}
	out := append([]int8(nil), sig...)
	for i := range out {
		if _, ok := present[origin+int64(i)]; !ok {
			out[i] = 0
		}
	}
	return out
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

// lagPairs is the original map-based pair counter. It is kept as a reference
// implementation for the array-scan parity test; Measure uses countPairs.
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
