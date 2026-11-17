package relations

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepoPersistsMetricsOnlyAndUpdatesInPlace(t *testing.T) {
	dir := t.TempDir()
	repo, err := OpenRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	hit, base, z, lag := 0.58, 0.51, 2.1, 4.0
	rel := Relation{
		SignalMarketID: "559651", SignalTokenID: "token-1", InstrumentVenue: "hyperliquid", InstrumentSymbol: "BTC", Bucket: "1h",
		LeadLagHours: &lag, HitRate: &hit, Baseline: &base, Z: &z, SampleSize: 120,
		WindowFrom: 1, WindowTo: 2, MeasuredAt: 3,
	}
	if err := repo.Put(rel); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "relations.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"signal"`) || strings.Contains(string(b), `"prices"`) || strings.Contains(string(b), `"points"`) {
		t.Fatalf("price series leaked into persistence: %s", b)
	}
	var disk diskFile
	if err := json.Unmarshal(b, &disk); err != nil {
		t.Fatal(err)
	}
	key := Key(rel)
	if _, ok := disk.Relations[key]; !ok {
		t.Fatalf("key %q missing from %v", key, disk.Relations)
	}

	hit = 0.61
	rel.HitRate = &hit
	if err := repo.Put(rel); err != nil {
		t.Fatal(err)
	}
	reloaded, err := OpenRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	list := reloaded.List()
	if len(list) != 1 {
		t.Fatalf("got %d records, want 1 (updated in place)", len(list))
	}
	if list[0].HitRate == nil || *list[0].HitRate != 0.61 {
		t.Fatalf("updated hit rate not persisted: %+v", list[0])
	}
	if got, ok := reloaded.Get(key); !ok || got.SignalTokenID != "token-1" {
		t.Fatalf("Get(%q) = %+v, %v", key, got, ok)
	}
}

func TestKeyIncludesEveryAxis(t *testing.T) {
	r := Relation{SignalMarketID: "m", SignalTokenID: "t", InstrumentVenue: "hyperliquid", InstrumentSymbol: "BTC", Bucket: "1h"}
	k := Key(r)
	for _, want := range []string{"m", "t", "hyperliquid", "BTC", "1h"} {
		if !strings.Contains(k, want) {
			t.Fatalf("key %q is missing %q", k, want)
		}
	}
}

func TestBucketParsing(t *testing.T) {
	for in, want := range map[string]string{"": "1h", "1h": "1h", "hour": "1h", "4h": "4h", "4hour": "4h", "1d": "1d", "day": "1d"} {
		if got, err := NormalizeBucket(in); err != nil || got != want {
			t.Fatalf("NormalizeBucket(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := NormalizeBucket("2h"); err == nil {
		t.Fatal("2h should be rejected")
	}
	for in, wantAuto := range map[string]bool{"": true, "auto": true, "AUTO": true, "1h": false} {
		got, auto, err := ParseBucketRequest(in)
		if err != nil || auto != wantAuto {
			t.Fatalf("ParseBucketRequest(%q) = %q, %v, %v", in, got, auto, err)
		}
	}
}
