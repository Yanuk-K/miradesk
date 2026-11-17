package relations

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestBaseStocksIsRejectedNotStubbed(t *testing.T) {
	f := &Fetcher{}
	_, _, err := f.fetchInstrument(context.Background(), "base_stocks", "TSLA", time.Now().Add(-time.Hour), time.Now(), "1h")
	if err == nil || !strings.Contains(err.Error(), "no live execution fee schedule") {
		t.Fatalf("base_stocks error = %v, want an explicit no-fee-schedule rejection", err)
	}
}

func TestUnsupportedVenueIsRejected(t *testing.T) {
	f := &Fetcher{}
	if _, _, err := f.fetchInstrument(context.Background(), "nasdaq", "TSLA", time.Now(), time.Now(), "1h"); err == nil {
		t.Fatal("unsupported venue should fail")
	}
}

func TestBucketAndIntervalMappingsCoverMinuteRungs(t *testing.T) {
	for _, bucket := range []string{"5m", "15m", "30m", "1h", "4h", "1d"} {
		interval, fidelity, err := bucketInterval(bucket)
		if err != nil {
			t.Fatalf("bucketInterval(%q): %v", bucket, err)
		}
		if interval != bucket || fidelity <= 0 {
			t.Fatalf("bucketInterval(%q) = (%q, %d), want the matching interval and a positive fidelity", bucket, interval, fidelity)
		}
		want, err := BucketDuration(bucket)
		if err != nil {
			t.Fatal(err)
		}
		got, err := intervalDuration(interval)
		if err != nil {
			t.Fatalf("intervalDuration(%q): %v", interval, err)
		}
		if got != want {
			t.Fatalf("intervalDuration(%q) = %s, want bucket duration %s", interval, got, want)
		}
		canonical, err := NormalizeBucket(bucket)
		if err != nil || canonical != bucket {
			t.Fatalf("NormalizeBucket(%q) = %q, %v", bucket, canonical, err)
		}
	}
}
