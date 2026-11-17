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
