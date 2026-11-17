package relations

import (
	"math"
	"strings"
	"testing"
	"time"
)

func TestCandidateFilterInvertsAge(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	// The old, heavily traded market is pinned: only three price levels all
	// window. It must lose to a younger market with far more movement even
	// though its volume is two orders of magnitude larger.
	pinned := Candidate{
		CandidateMarket: CandidateMarket{
			MarketID: "pinned-old", Volume24h: 5_000_000, VolumeTotal: 80_000_000,
			CreatedAt: now.AddDate(-2, 0, 0),
		},
		MovementStats: MovementStats{DistinctPrices: 3, DistinctChanges: 2},
	}
	moving := Candidate{
		CandidateMarket: CandidateMarket{
			MarketID: "moving-young", Volume24h: 25_000, VolumeTotal: 40_000,
			CreatedAt: now.Add(-72 * time.Hour),
		},
		MovementStats: MovementStats{DistinctPrices: 200, DistinctChanges: 180},
	}
	kept, volumeRejected, movementRejected := RankCandidates(
		[]Candidate{pinned, moving},
		CandidateOptions{MinVolume24h: 20_000, MinDistinctChanges: 20},
	)
	if len(kept) != 1 || kept[0].MarketID != "moving-young" {
		t.Fatalf("kept = %+v, want only moving-young", kept)
	}
	if volumeRejected != 0 {
		t.Fatalf("volumeRejected = %d, want 0 (the pinned market is rejected for movement, not volume)", volumeRejected)
	}
	if movementRejected != 1 {
		t.Fatalf("movementRejected = %d, want 1", movementRejected)
	}
	if kept[0].ActivityScore <= 0 || !strings.Contains(kept[0].RankReason, "180 distinct price changes") {
		t.Fatalf("rank reason missing: %+v", kept[0])
	}
}

func TestNoAgeFilterForYoungMarket(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	young := Candidate{
		CandidateMarket: CandidateMarket{
			MarketID: "three-days-old", Volume24h: 45_000, VolumeTotal: 60_000,
			CreatedAt: now.Add(-72 * time.Hour),
		},
		MovementStats: MovementStats{DistinctPrices: 60, DistinctChanges: 45},
	}
	// The same activity at the other end of the age range must also pass: the
	// scan has no upper age bound either.
	old := Candidate{
		CandidateMarket: CandidateMarket{
			MarketID: "ten-years-old", Volume24h: 30_000, VolumeTotal: 90_000,
			CreatedAt: now.AddDate(-10, 0, 0),
		},
		MovementStats: MovementStats{DistinctPrices: 40, DistinctChanges: 30},
	}
	kept, volumeRejected, movementRejected := RankCandidates(
		[]Candidate{young, old},
		CandidateOptions{MinVolume24h: 20_000, MinDistinctChanges: 20},
	)
	if len(kept) != 2 {
		t.Fatalf("age excluded a moving market: kept=%+v volumeRejected=%d movementRejected=%d",
			kept, volumeRejected, movementRejected)
	}
	if kept[0].MarketID != "three-days-old" || kept[1].MarketID != "ten-years-old" {
		t.Fatalf("kept = %+v, want both moving markets", kept)
	}
	if kept[1].CreatedAt.IsZero() || !kept[1].CreatedAt.Equal(old.CreatedAt) {
		t.Fatalf("CreatedAt was altered by ranking: %+v", kept[1].CreatedAt)
	}
}

func TestCandidateRankingIsMovementTimesLogVolume(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	a := Candidate{
		CandidateMarket: CandidateMarket{MarketID: "a", Volume24h: 1_000_000, CreatedAt: now},
		MovementStats:   MovementStats{DistinctPrices: 120, DistinctChanges: 100},
	}
	b := Candidate{
		// More volume, but half the repricing: the composite keeps it behind.
		CandidateMarket: CandidateMarket{MarketID: "b", Volume24h: 2_000_000, CreatedAt: now},
		MovementStats:   MovementStats{DistinctPrices: 70, DistinctChanges: 50},
	}
	kept, _, _ := RankCandidates([]Candidate{b, a}, CandidateOptions{MinVolume24h: 20_000, MinDistinctChanges: 20, Limit: 2})
	if len(kept) != 2 || kept[0].MarketID != "a" {
		t.Fatalf("ranking = %+v, want a first", kept)
	}
	want := ActivityScore(100, 1_000_000)
	if math.Abs(kept[0].ActivityScore-want) > 1e-9 {
		t.Fatalf("ActivityScore = %v, want %v", kept[0].ActivityScore, want)
	}
	if !strings.Contains(kept[0].RankReason, "ln(1 + $1000000 24h volume)") {
		t.Fatalf("RankReason = %q, want the stated formula with the volume", kept[0].RankReason)
	}
}

func TestMeasureMovementYoungDenseSeries(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	pts := make([]Point, 0, 3*24*6)
	for i := 0; i < 3*24*6; i++ {
		p := 0.5 + 0.2*math.Sin(float64(i)/5)
		pts = append(pts, Point{T: start.Add(time.Duration(i) * 10 * time.Minute).UnixMilli(), P: p})
	}
	stats := MeasureMovement(pts, 3*24*time.Hour)
	if stats.Bucket != "15m" {
		t.Fatalf("bucket = %q (reason %q), want 15m for a 10m print gap", stats.Bucket, stats.BucketReason)
	}
	if stats.DistinctPrices < 50 {
		t.Fatalf("DistinctPrices = %d, want the dense series' many levels", stats.DistinctPrices)
	}
	if stats.DistinctChanges < 20 {
		t.Fatalf("DistinctChanges = %d, want >= 20", stats.DistinctChanges)
	}
	if stats.BucketReturnStdev <= 0 {
		t.Fatalf("BucketReturnStdev = %v, want > 0", stats.BucketReturnStdev)
	}
	if stats.LargestBucketMove <= 0 {
		t.Fatalf("LargestBucketMove = %v, want > 0", stats.LargestBucketMove)
	}
	if stats.WindowDays < 2.9 || stats.WindowDays > 3.1 {
		t.Fatalf("WindowDays = %v, want about 3", stats.WindowDays)
	}
}
