package relations

import (
	"math"
	"math/rand"
	"strings"
	"testing"
	"time"
)

const hourMS = int64(time.Hour / time.Millisecond)

// synthLead builds a probability random walk and an instrument whose change
// at bucket i equals the signal's change at i-lead. With lead 4 the signal
// leads the instrument by four buckets.
func synthLead(n, lead int, seed int64) ([]Point, []Point) {
	rng := rand.New(rand.NewSource(seed))
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	sig := make([]Point, n)
	p := 0.5
	prev := p
	for i := 0; i < n; i++ {
		p += rng.NormFloat64() * 0.004
		if p < 0.15 || p > 0.85 { // keep changes informative, not flat at a wall
			p = prev - (p - prev)
		}
		sig[i] = Point{T: start + int64(i)*hourMS, P: p}
		prev = p
	}
	ins := make([]Point, n)
	q := 100.0
	for i := 0; i < n; i++ {
		if i > lead {
			q += sig[i-lead].P - sig[i-lead-1].P
		}
		ins[i] = Point{T: start + int64(i)*hourMS, P: q}
	}
	return sig, ins
}

func TestKnownLag(t *testing.T) {
	sig, ins := synthLead(240, 4, 7)
	rel, err := Measure(sig, ins, Options{InstrumentVenue: "hyperliquid", InstrumentSymbol: "BTC", Bucket: "1h"})
	if err != nil {
		t.Fatal(err)
	}
	if rel.LeadLagHours == nil || rel.HitRate == nil || rel.Baseline == nil || rel.Z == nil {
		t.Fatalf("metrics are nil: %+v", rel)
	}
	if *rel.LeadLagHours != 4 {
		t.Fatalf("LeadLagHours = %v, want 4", *rel.LeadLagHours)
	}
	if *rel.HitRate < 0.95 {
		t.Fatalf("HitRate = %v, want > 0.95", *rel.HitRate)
	}
	if rel.SampleSize < MinSamples {
		t.Fatalf("SampleSize = %d", rel.SampleSize)
	}
	if rel.Note != "" {
		t.Fatalf("unexpected note %q", rel.Note)
	}
	if !rel.Significant || rel.PScan == nil || *rel.PScan > SignificanceLevel {
		t.Fatalf("clean synthetic lead was not significant: p_scan=%v significant=%v", rel.PScan, rel.Significant)
	}
}

func synthWalk(n int, seed int64, start, step float64) []Point {
	rng := rand.New(rand.NewSource(seed))
	startT := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	out := make([]Point, n)
	p := start
	for i := 0; i < n; i++ {
		p += rng.NormFloat64() * step
		out[i] = Point{T: startT + int64(i)*hourMS, P: p}
	}
	return out
}

func TestPermutationNullIsDeterministic(t *testing.T) {
	sig := synthWalk(400, 11, 0.5, 0.004)
	ins := synthWalk(400, 29, 100, 0.4)
	opts := Options{InstrumentVenue: "hyperliquid", InstrumentSymbol: "BTC", Bucket: "1h", Permutations: 300}
	a, err := Measure(sig, ins, opts)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Measure(sig, ins, opts)
	if err != nil {
		t.Fatal(err)
	}
	if a.PScan == nil || b.PScan == nil || a.NullMaxZP95 == nil || b.NullMaxZP95 == nil {
		t.Fatalf("null fields missing: %+v / %+v", a, b)
	}
	if *a.PScan != *b.PScan || *a.NullMaxZP95 != *b.NullMaxZP95 {
		t.Fatalf("seeded null is not deterministic: p_scan %v vs %v, p95 %v vs %v",
			*a.PScan, *b.PScan, *a.NullMaxZP95, *b.NullMaxZP95)
	}
	if a.NullPermutations != opts.Permutations || b.NullPermutations != opts.Permutations {
		t.Fatalf("permutation counts = %d/%d, want %d", a.NullPermutations, b.NullPermutations, opts.Permutations)
	}
}

func TestMeasureAutoUsesSignalDensity(t *testing.T) {
	sig, ins := synthLead(240, 4, 7)
	rel, err := Measure(sig, ins, Options{InstrumentVenue: "hyperliquid", InstrumentSymbol: "BTC", Bucket: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	if rel.Bucket != "1h" {
		t.Fatalf("auto bucket = %q, want 1h for hourly prints", rel.Bucket)
	}
	if !strings.Contains(rel.BucketReason, "median signal gap 1h → 1h") {
		t.Fatalf("auto bucket_reason = %q", rel.BucketReason)
	}

	sparse := pointsEvery(66, 30*24*time.Hour/65)
	dailyIns := pointsEvery(30, 24*time.Hour)
	rel, err = Measure(sparse, dailyIns, Options{InstrumentVenue: "hyperliquid", InstrumentSymbol: "xyz:NVDA", Bucket: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	if rel.Bucket != "1d" {
		t.Fatalf("auto bucket = %q, want 1d for sparse prints", rel.Bucket)
	}
	if !strings.Contains(rel.BucketReason, "median signal gap") || !strings.Contains(rel.BucketReason, "→ 1d") {
		t.Fatalf("auto bucket_reason = %q, want median-gap → 1d", rel.BucketReason)
	}
	if !strings.Contains(rel.Note, "insufficient_history") {
		t.Fatalf("auto sparse Note = %q, want insufficient_history", rel.Note)
	}
}

func TestPermutationCountHasAFloor(t *testing.T) {
	sig, ins := synthLead(120, 4, 7)
	rel, err := Measure(sig, ins, Options{InstrumentVenue: "hyperliquid", InstrumentSymbol: "BTC", Bucket: "1h", Permutations: 5})
	if err != nil {
		t.Fatal(err)
	}
	if rel.NullPermutations != MinPermutations {
		t.Fatalf("NullPermutations = %d, want the floor %d", rel.NullPermutations, MinPermutations)
	}
	if rel.PScan == nil {
		t.Fatalf("p_scan missing: %+v", rel)
	}
}

func TestCleanSyntheticLeadIsSignificant(t *testing.T) {
	sig, ins := synthLead(240, 4, 7)
	rel, err := Measure(sig, ins, Options{InstrumentVenue: "hyperliquid", InstrumentSymbol: "BTC", Bucket: "1h"})
	if err != nil {
		t.Fatal(err)
	}
	if rel.Verdict() != "significant" || !rel.Significant {
		t.Fatalf("Verdict = %q, significant = %v, p_scan = %v", rel.Verdict(), rel.Significant, rel.PScan)
	}
	if rel.PScan == nil || *rel.PScan > SignificanceLevel {
		t.Fatalf("p_scan = %v, want <= %v", rel.PScan, SignificanceLevel)
	}
	if rel.LeadLagHours == nil || *rel.LeadLagHours != 4 {
		t.Fatalf("lead lag = %v, want 4", rel.LeadLagHours)
	}
}

func TestReversePairDoesNotLookLikeALead(t *testing.T) {
	sig, ins := synthLead(240, 4, 7)
	// Swap roles: the price series is now the signal, the probability the
	// instrument. The true relation is -4, not +4.
	rel, err := Measure(ins, sig, Options{InstrumentVenue: "hyperliquid", InstrumentSymbol: "BTC", Bucket: "1h"})
	if err != nil {
		t.Fatal(err)
	}
	if rel.LeadLagHours == nil {
		t.Fatalf("metrics are nil: %+v", rel)
	}
	if *rel.LeadLagHours == 4 {
		t.Fatalf("reverse pair returned the same lead as the forward pair: %+v", rel)
	}
	if *rel.LeadLagHours > -3 {
		t.Fatalf("reverse LeadLagHours = %v, want about -4", *rel.LeadLagHours)
	}
}

func TestIndependentRandomWalksAreNotAStrongSignal(t *testing.T) {
	n := 1200
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	a := make([]Point, n)
	b := make([]Point, n)
	ra, rb := rand.New(rand.NewSource(11)), rand.New(rand.NewSource(29))
	pa, pb := 0.5, 100.0
	for i := 0; i < n; i++ {
		pa += ra.NormFloat64() * 0.004
		pb += rb.NormFloat64() * 0.4
		a[i] = Point{T: start + int64(i)*hourMS, P: pa}
		b[i] = Point{T: start + int64(i)*hourMS, P: pb}
	}
	rel, err := Measure(a, b, Options{InstrumentVenue: "hyperliquid", InstrumentSymbol: "BTC", Bucket: "1h"})
	if err != nil {
		t.Fatal(err)
	}
	if rel.HitRate == nil || rel.Baseline == nil || rel.Z == nil {
		t.Fatalf("metrics are nil: %+v", rel)
	}
	if *rel.HitRate > 0.60 {
		t.Fatalf("independent walks produced HitRate %v (baseline %v, z %v)", *rel.HitRate, *rel.Baseline, *rel.Z)
	}
	if math.Abs(*rel.Z) > 4 {
		t.Fatalf("independent walks produced |z| = %v (hit %v, baseline %v)", math.Abs(*rel.Z), *rel.HitRate, *rel.Baseline)
	}
	if rel.PScan == nil {
		t.Fatalf("scan-wide null missing: %+v", rel)
	}
	if rel.Significant || *rel.PScan <= SignificanceLevel {
		t.Fatalf("random walk returned significant=%v with p_scan=%v (z %v)", rel.Significant, *rel.PScan, *rel.Z)
	}
	if *rel.PScan < 0.10 {
		t.Fatalf("random-walk p_scan = %v, want comfortably not tiny", *rel.PScan)
	}
	if rel.NullMaxZP95 == nil || *rel.NullMaxZP95 <= math.Abs(*rel.Z) {
		t.Fatalf("null p95 = %v did not exceed observed |z| = %v", rel.NullMaxZP95, math.Abs(*rel.Z))
	}
}

func TestThinHistoryReturnsNilMetrics(t *testing.T) {
	sig, ins := synthLead(19, 4, 3)
	rel, err := Measure(sig, ins, Options{InstrumentVenue: "hyperliquid", InstrumentSymbol: "BTC", Bucket: "1h"})
	if err != nil {
		t.Fatal(err)
	}
	if rel.LeadLagHours != nil || rel.HitRate != nil || rel.Baseline != nil || rel.Z != nil {
		t.Fatalf("thin history was zero-filled: %+v", rel)
	}
	if !strings.Contains(rel.Note, "insufficient_history") {
		t.Fatalf("Note = %q, want insufficient_history", rel.Note)
	}
	if rel.SampleSize >= MinSamples {
		t.Fatalf("SampleSize = %d, want < %d", rel.SampleSize, MinSamples)
	}
	if rel.WindowFrom == 0 || rel.WindowTo <= rel.WindowFrom {
		t.Fatalf("window = %d..%d", rel.WindowFrom, rel.WindowTo)
	}
	if rel.PScan != nil || rel.NullMaxZP95 != nil || rel.Significant || rel.Verdict() != "not_measured" {
		t.Fatalf("thin history had significance fields: %+v", rel)
	}
}

func TestSecondsAndMillisecondsAlign(t *testing.T) {
	sigMS, insMS := synthLead(200, 4, 5)
	sigSec := make([]Point, len(sigMS))
	for i, p := range sigMS {
		sigSec[i] = Point{T: p.T / 1000, P: p.P}
	}
	if got := InMillis(sigSec[0].T, Seconds); got != sigMS[0].T {
		t.Fatalf("InMillis(seconds) = %d, want %d", got, sigMS[0].T)
	}
	if got := ToMillis(sigSec[0].T); got != sigMS[0].T {
		t.Fatalf("ToMillis(seconds) = %d, want %d", got, sigMS[0].T)
	}
	if got := InMillis(insMS[0].T, Milliseconds); got != insMS[0].T {
		t.Fatalf("InMillis(ms) changed a millisecond timestamp")
	}
	want, err := Measure(sigMS, insMS, Options{InstrumentVenue: "hyperliquid", InstrumentSymbol: "BTC", Bucket: "1h"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := Measure(sigSec, insMS, Options{InstrumentVenue: "hyperliquid", InstrumentSymbol: "BTC", Bucket: "1h"})
	if err != nil {
		t.Fatal(err)
	}
	if got.LeadLagHours == nil || want.LeadLagHours == nil || *got.LeadLagHours != *want.LeadLagHours {
		t.Fatalf("seconds series lag = %v, ms series lag = %v", got.LeadLagHours, want.LeadLagHours)
	}
	if got.HitRate == nil || want.HitRate == nil || *got.HitRate != *want.HitRate {
		t.Fatalf("seconds hit = %v, ms hit = %v", got.HitRate, want.HitRate)
	}
}

func TestDailyBucket(t *testing.T) {
	sig, ins := synthLead(120, 2, 13)
	// Spread each daily observation one day apart.
	for i := range sig {
		sig[i].T = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i).UnixMilli()
		ins[i].T = sig[i].T
	}
	rel, err := Measure(sig, ins, Options{InstrumentVenue: "hyperliquid", InstrumentSymbol: "xyz:NVDA", Bucket: "1d"})
	if err != nil {
		t.Fatal(err)
	}
	if rel.LeadLagHours == nil || *rel.LeadLagHours != 48 {
		t.Fatalf("daily LeadLagHours = %v, want 48", rel.LeadLagHours)
	}
}

func TestLagScanIsBounded(t *testing.T) {
	sig, ins := synthLead(200, 60, 17)
	rel, err := Measure(sig, ins, Options{InstrumentVenue: "hyperliquid", InstrumentSymbol: "BTC", Bucket: "1h", MaxLagBuckets: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if rel.LeadLagHours == nil {
		t.Fatalf("metrics are nil: %+v", rel)
	}
	if *rel.LeadLagHours == 60 {
		t.Fatalf("scan found a lag beyond MaxLagBuckets: %+v", rel)
	}
	if *rel.LeadLagHours < -MaxLagBuckets || *rel.LeadLagHours > MaxLagBuckets {
		t.Fatalf("lag %v escaped the bound", *rel.LeadLagHours)
	}
}

func TestArrayScanMatchesReferencePairsOnDenseGrid(t *testing.T) {
	sig, ins := synthLead(200, 4, 7)
	sg := grid(sig, hourMS)
	ig := grid(ins, hourMS)
	common := commonKeys(sg, ig)
	sd, sO := deltaArray(sg, hourMS)
	id, iO := deltaArray(ig, hourMS)
	s, d, _ := alignDeltas(sd, sO, id, iO)
	for lag := -12; lag <= 12; lag++ {
		want := lagPairs(sg, ig, common, hourMS, lag)
		got := countPairs(s, d, lag)
		if got.n != want.n || got.hits != want.hits {
			t.Fatalf("lag %d: array scan = %+v, reference = %+v", lag, got, want)
		}
	}
}

func TestArrayScanMatchesReferencePairsWithGaps(t *testing.T) {
	baseSig, baseIns := synthLead(240, 4, 7)
	var sig, ins []Point
	for i, p := range baseSig {
		if i%7 == 0 { // holes in the signal
			continue
		}
		sig = append(sig, p)
	}
	for i, p := range baseIns {
		if i%11 == 0 || (i >= 90 && i < 97) { // holes, including a block
			continue
		}
		ins = append(ins, p)
	}
	sg := grid(sig, hourMS)
	ig := grid(ins, hourMS)
	common := commonKeys(sg, ig)
	sd, sO := deltaArray(sg, hourMS)
	id, iO := deltaArray(ig, hourMS)
	s, d, origin := alignDeltas(sd, sO, id, iO)
	s = maskToCommon(s, common, hourMS, origin)
	for lag := -12; lag <= 12; lag++ {
		want := lagPairs(sg, ig, common, hourMS, lag)
		got := countPairs(s, d, lag)
		if got.n != want.n || got.hits != want.hits {
			t.Fatalf("lag %d: array scan = %+v, reference = %+v", lag, got, want)
		}
	}
}

func TestSparseLiveLikeSeriesIsNotAFlatteringZ(t *testing.T) {
	// The original Huang-style failure: ~66 signal prints over a month,
	// measured on an hourly grid, produced n=49 and a z of 2.5 by scanning
	// 97 lags. Auto sends this to 1d, where 30 days cannot hold MinSamples.
	sig := pointsEvery(66, 30*24*time.Hour/65)
	bucket := ChooseBucket(sig, 30*24*time.Hour)
	if bucket != "1d" {
		t.Fatalf("bucket = %q, want 1d", bucket)
	}
	ins := pointsEvery(30, 24*time.Hour)
	rel, err := Measure(sig, ins, Options{InstrumentVenue: "hyperliquid", InstrumentSymbol: "xyz:NVDA", Bucket: bucket})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rel.Note, "insufficient_history") {
		t.Fatalf("Note = %q, want insufficient_history at 30 daily buckets", rel.Note)
	}
	if rel.Verdict() != "not_measured" || rel.Significant || rel.PScan != nil {
		t.Fatalf("sparse month was reported as a finding: %+v", rel)
	}

	// The old explicit 1h grid still must not become a flattering z.
	hourly := pointsEvery(30*24, time.Hour)
	rel, err = Measure(sig, hourly, Options{InstrumentVenue: "hyperliquid", InstrumentSymbol: "xyz:NVDA", Bucket: "1h"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rel.Note, "insufficient_history") {
		t.Fatalf("explicit 1h sparse Note = %q, want insufficient_history", rel.Note)
	}
	if rel.Significant || (rel.PScan != nil && *rel.PScan < SignificanceLevel) {
		t.Fatalf("explicit 1h sparse series looked significant: %+v", rel)
	}
}

func TestMeasureReportsActivityAndChosenWindow(t *testing.T) {
	sig, ins := synthLead(240, 4, 7)
	v24, vtot := 123_456.0, 7_654_321.0
	rel, err := Measure(sig, ins, Options{
		InstrumentVenue: "hyperliquid", InstrumentSymbol: "BTC", Bucket: "1h",
		Volume24h: &v24, VolumeTotal: &vtot,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rel.DistinctPrices == nil || *rel.DistinctPrices <= 0 {
		t.Fatalf("DistinctPrices = %v, want the random walk's price levels", rel.DistinctPrices)
	}
	if rel.DistinctChanges == nil || *rel.DistinctChanges <= 0 {
		t.Fatalf("DistinctChanges = %v, want bucket-to-bucket movement", rel.DistinctChanges)
	}
	if rel.Volume24h == nil || *rel.Volume24h != v24 {
		t.Fatalf("Volume24h = %v, want %v", rel.Volume24h, v24)
	}
	if rel.VolumeTotal == nil || *rel.VolumeTotal != vtot {
		t.Fatalf("VolumeTotal = %v, want %v", rel.VolumeTotal, vtot)
	}
	if rel.WindowDays < 9.9 || rel.WindowDays > 10.0 {
		t.Fatalf("WindowDays = %v, want about 239h/24h", rel.WindowDays)
	}

	// A pinned market is the exact case the activity fields must expose: lots
	// of prints, one price level, zero changes.
	pinned := pointsEvery(200, time.Hour)
	pinnedRel, err := Measure(pinned, ins, Options{InstrumentVenue: "hyperliquid", InstrumentSymbol: "BTC", Bucket: "1h"})
	if err != nil {
		t.Fatal(err)
	}
	if pinnedRel.DistinctPrices == nil || pinnedRel.DistinctChanges == nil ||
		*pinnedRel.DistinctPrices != 1 || *pinnedRel.DistinctChanges != 0 {
		t.Fatalf("pinned activity = %v prices / %v changes, want 1 / 0",
			pinnedRel.DistinctPrices, pinnedRel.DistinctChanges)
	}
}
