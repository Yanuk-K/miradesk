package relations

import "testing"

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
