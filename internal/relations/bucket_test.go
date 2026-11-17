package relations

import (
	"strings"
	"testing"
	"time"
)

func pointsEvery(n int, gap time.Duration) []Point {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	out := make([]Point, n)
	for i := range out {
		out[i] = Point{T: start.Add(time.Duration(i) * gap).UnixMilli(), P: 0.5}
	}
	return out
}

func TestChooseBucketDenseHourly(t *testing.T) {
	pts := pointsEvery(30*24+1, time.Hour)
	got, reason := ChooseBucketReason(pts, 30*24*time.Hour)
	if got != "1h" {
		t.Fatalf("bucket = %q, want 1h (reason %q)", got, reason)
	}
	if !strings.Contains(reason, "median signal gap 1h → 1h") {
		t.Fatalf("reason = %q, want the median-gap explanation", reason)
	}
}

func TestChooseBucketSparseMonthCoarsensToDaily(t *testing.T) {
	// 66 prints over 30 days: a median gap of about 11h, which is above 4h,
	// so the finest supported bucket is 1d.
	pts := pointsEvery(66, 30*24*time.Hour/65)
	got, reason := ChooseBucketReason(pts, 30*24*time.Hour)
	if got != "1d" {
		t.Fatalf("bucket = %q, want 1d (reason %q)", got, reason)
	}
	if !strings.Contains(reason, "median signal gap") || !strings.Contains(reason, "→ 1d") {
		t.Fatalf("reason = %q, want a median-gap → 1d explanation", reason)
	}
	if !strings.Contains(reason, "insufficient_history") {
		t.Fatalf("reason = %q, want the 30-day window's shortfall stated", reason)
	}
}

func TestChooseBucketThreePointsIsCoarsestAndInsufficient(t *testing.T) {
	sig := pointsEvery(3, time.Hour)
	got, reason := ChooseBucketReason(sig, 2*time.Hour)
	if got != "1d" {
		t.Fatalf("bucket = %q, want the coarsest bucket 1d", got)
	}
	if !strings.Contains(reason, "insufficient_history") {
		t.Fatalf("reason = %q, want insufficient_history", reason)
	}
	ins := pointsEvery(3, time.Hour)
	rel, err := Measure(sig, ins, Options{InstrumentVenue: "hyperliquid", InstrumentSymbol: "BTC", Bucket: got})
	if err != nil {
		t.Fatal(err)
	}
	if rel.LeadLagHours != nil || rel.PScan != nil || rel.Significant {
		t.Fatalf("three points were reported as a measurement: %+v", rel)
	}
	if !strings.Contains(rel.Note, "insufficient_history") {
		t.Fatalf("Note = %q, want insufficient_history", rel.Note)
	}
}

func TestChooseBucketDenseYoungPicks15m(t *testing.T) {
	// Ten-minute prints over a three-day life: the finest supported bucket the
	// median gap supports is 15m, and 288 buckets comfortably hold MinSamples.
	pts := pointsEvery(3*24*6, 10*time.Minute)
	got, reason := ChooseBucketReason(pts, 3*24*time.Hour)
	if got != "15m" {
		t.Fatalf("bucket = %q, want 15m (reason %q)", got, reason)
	}
	if !strings.Contains(reason, "median signal gap 10m → 15m") {
		t.Fatalf("reason = %q, want the 10m-gap → 15m explanation", reason)
	}
}

func TestChooseBucketSparseOldPicksDaily(t *testing.T) {
	// A two-day print cadence over a year is the sparse old series the minute
	// rungs must not pretend to resolve.
	pts := pointsEvery(180, 48*time.Hour)
	got, reason := ChooseBucketReason(pts, 365*24*time.Hour)
	if got != "1d" {
		t.Fatalf("bucket = %q, want 1d (reason %q)", got, reason)
	}
	if !strings.Contains(reason, "→ 1d") {
		t.Fatalf("reason = %q, want → 1d", reason)
	}
}

func TestChooseBucketMinuteRungFitsShortDenseWindow(t *testing.T) {
	// Half-hourly prints over 30 hours used to be written off as 1d. With the
	// minute rungs, 30m holds 60 buckets and is the honest grid.
	pts := pointsEvery(60, 30*time.Minute)
	got, reason := ChooseBucketReason(pts, 30*time.Hour)
	if got != "30m" {
		t.Fatalf("bucket = %q, want 30m (reason %q)", got, reason)
	}
	if !strings.Contains(reason, "median signal gap 30m → 30m") {
		t.Fatalf("reason = %q, want → 30m", reason)
	}
}

func TestChooseBucketCoarsensWhenWindowIsShort(t *testing.T) {
	// Dense ten-second prints, but only two hours of window: no bucket from
	// 5m to 1d can hold 48 of them, so the honest answer is the coarsest grid
	// with insufficient_history.
	pts := pointsEvery(2*360+1, 10*time.Second)
	got, reason := ChooseBucketReason(pts, 2*time.Hour)
	if got != "1d" {
		t.Fatalf("bucket = %q, want 1d (reason %q)", got, reason)
	}
	if !strings.Contains(reason, "coarsest") {
		t.Fatalf("reason = %q, want the coarsest-bucket explanation", reason)
	}
}

func TestChooseBucketEveryThreeHoursFitsFourHour(t *testing.T) {
	pts := pointsEvery(30*8+1, 3*time.Hour)
	got, reason := ChooseBucketReason(pts, 30*24*time.Hour)
	if got != "4h" {
		t.Fatalf("bucket = %q, want 4h (reason %q)", got, reason)
	}
	if !strings.Contains(reason, "→ 4h") {
		t.Fatalf("reason = %q, want → 4h", reason)
	}
}
