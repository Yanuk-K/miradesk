package relations

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestMeasureRejectsPointAfterAsOf(t *testing.T) {
	asOf := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	late := asOf.Add(time.Second)
	signal := []Point{{T: asOf.Add(-time.Hour).UnixMilli(), P: 0.4}, {T: late.UnixMilli(), P: 0.5}}
	_, err := Measure(signal, nil, Options{AsOf: asOf, Permutations: MinPermutations})
	if err == nil || !strings.Contains(err.Error(), "look_ahead: signal") ||
		!strings.Contains(err.Error(), late.Format(time.RFC3339)) ||
		!strings.Contains(err.Error(), "> as_of "+asOf.Format(time.RFC3339)) {
		t.Fatalf("error = %v, want look_ahead: signal %s > as_of %s", err, late.Format(time.RFC3339), asOf.Format(time.RFC3339))
	}
}

func TestMeasureRecordsAsOf(t *testing.T) {
	asOf := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	base := asOf.Add(-3 * time.Hour).UnixMilli()
	signal := []Point{{T: base, P: 0.4}, {T: base + 3600_000, P: 0.5}, {T: base + 7200_000, P: 0.45}}
	instrument := []Point{{T: base, P: 100}, {T: base + 3600_000, P: 101}, {T: base + 7200_000, P: 99}}
	rel, err := Measure(signal, instrument, Options{
		SignalMarketID: "m", SignalTokenID: "tok", InstrumentVenue: "hyperliquid", InstrumentSymbol: "BTC",
		AsOf: asOf, Permutations: MinPermutations,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rel.AsOf != asOf.Format(time.RFC3339) {
		t.Fatalf("relation as_of = %q, want %q", rel.AsOf, asOf.Format(time.RFC3339))
	}
	b, _ := json.Marshal(rel)
	if !strings.Contains(string(b), `"as_of":"`+asOf.Format(time.RFC3339)+`"`) {
		t.Fatalf("relation JSON = %s, want an as_of", b)
	}
}

// The service rejects a requested window that ends after AsOf before it calls
// a venue, and the error names the window timestamp.
func TestServiceRejectsWindowAfterAsOf(t *testing.T) {
	asOf := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	to := asOf.Add(time.Hour)
	svc := &Service{Fetch: &Fetcher{}}
	_, err := svc.Measure(context.Background(), MeasureRequest{
		SignalTokenID: "tok", Symbol: "BTC", To: to, AsOf: asOf,
	})
	if err == nil || !strings.Contains(err.Error(), "look_ahead: window_to") ||
		!strings.Contains(err.Error(), to.Format(time.RFC3339)) ||
		!strings.Contains(err.Error(), "> as_of "+asOf.Format(time.RFC3339)) {
		t.Fatalf("error = %v, want look_ahead: window_to %s > as_of %s", err, to.Format(time.RFC3339), asOf.Format(time.RFC3339))
	}
}

func TestResultJSONRecordsAsOf(t *testing.T) {
	asOf := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC).Format(time.RFC3339)
	b, err := json.Marshal(Result{AsOf: asOf, Relation: Relation{AsOf: asOf}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"as_of":"`+asOf+`"`) {
		t.Fatalf("result JSON = %s, want as_of", b)
	}
}
