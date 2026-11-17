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
