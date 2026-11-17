package relations

import (
	"testing"
	"time"
)

func TestMaxLagBucketsForFloorsAndNeverWidens(t *testing.T) {
	cases := []struct {
		hours  float64
		bucket string
		want   int
	}{
		{48, "1h", 48},
		{6, "4h", 1},  // 1.5 buckets -> floor 1, not 2
		{7, "4h", 1},  // still one full bucket
		{8, "4h", 2},  // exactly two
		{2, "1d", 1},  // narrower than a bucket -> the unavoidable minimum
		{72, "1d", 3}, // three days
	}
	for _, c := range cases {
		if got := maxLagBucketsFor(c.hours, c.bucket); got != c.want {
			t.Fatalf("maxLagBucketsFor(%v, %q) = %d, want %d", c.hours, c.bucket, got, c.want)
		}
	}
	if got := maxLagBucketsFor(0, "1h"); got != 0 {
		t.Fatalf("zero hours = %d, want 0 (use the caller's bucket cap)", got)
	}
}

func TestDefaultWindowFromUsesCreationAndCapsAt180Days(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	capped := now.Add(-MaxLookback)

	young := now.Add(-72 * time.Hour)
	if got := defaultWindowFrom(now, young); !got.Equal(young) {
		t.Fatalf("three-day-old window from = %s, want creation %s", got, young)
	}

	old := now.AddDate(-5, 0, 0)
	if got := defaultWindowFrom(now, old); !got.Equal(capped) {
		t.Fatalf("five-year-old window from = %s, want cap %s", got, capped)
	}

	if got := defaultWindowFrom(now, time.Time{}); !got.Equal(capped) {
		t.Fatalf("unknown creation window from = %s, want cap %s", got, capped)
	}

	future := now.Add(24 * time.Hour)
	if got := defaultWindowFrom(now, future); !got.Equal(capped) {
		t.Fatalf("future creation window from = %s, want cap %s", got, capped)
	}
}
