package agent

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/Yanuk-K/miradesk/internal/viz"
)

func testLookup() func(string) (*viz.Dataset, bool) {
	px := []map[string]any{}
	odds := []map[string]any{}
	for i := range 10 {
		h := "2026-10-15 " + string(rune('0'+i/10)) + string(rune('0'+i%10)) + ":00"
		px = append(px, map[string]any{"time": h, "close": 100.0 + float64(i), "coin": "BTC"})
		odds = append(odds, map[string]any{"time": h, "probability_pct": 40.0 + 2*float64(i)})
	}
	sets := map[string]*viz.Dataset{"d1": viz.NewDataset("d1", "BTC", px), "d2": viz.NewDataset("d2", "odds", odds)}
	return func(id string) (*viz.Dataset, bool) { ds, ok := sets[id]; return ds, ok }
}

func TestRunQuery(t *testing.T) {
	ctx := context.Background()
	rows, cols, err := RunQuery(ctx, `SELECT a.time, a.close, b.probability_pct, a.close / LAG(a.close) OVER (ORDER BY a.time) - 1 AS ret
		FROM d1 a JOIN d2 b ON a.time = b.time ORDER BY a.time`, testLookup(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 10 || len(cols) != 4 || rows[0]["ret"] != nil || math.Abs(rows[1]["ret"].(float64)-0.01) > 1e-9 {
		t.Fatalf("join/window: %v %v", cols, rows[:2])
	}
	rows, _, err = RunQuery(ctx, `SELECT corr(a.close, b.probability_pct) AS c, stdev(a.close) AS sd, count(*) AS n FROM d1 a JOIN d2 b USING (time)`, testLookup(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(rows[0]["c"].(float64)-1) > 1e-9 || math.Abs(rows[0]["sd"].(float64)-3.0277) > 1e-3 || rows[0]["n"] != int64(10) {
		t.Fatalf("aggregates: %v", rows)
	}
	for q, want := range map[string]string{
		"DELETE FROM d1":          "only SELECT",
		"SELECT 1; DROP TABLE d1": "one statement",
		"SELECT * FROM d1 WHERE 1 IN (SELECT 1) UNION SELECT load_extension('x')": "isn't allowed",
		"WITH x AS (SELECT 1) SELECT * FROM x":                                    "names no dataset",
		"SELECT * FROM d9":                                                        "unknown dataset",
		"SELECT nope FROM d1":                                                     "sql:",
	} {
		if _, _, err := RunQuery(ctx, q, testLookup(), 10); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: want error containing %q, got %v", q, want, err)
		}
	}
	// replace() is a function, not a write.
	if rows, _, err := RunQuery(ctx, `SELECT replace(time, ':00', 'h') AS t FROM d1 LIMIT 1`, testLookup(), 10); err != nil || rows[0]["t"] != "2026-10-15 00h" {
		t.Fatalf("replace(): %v %v", rows, err)
	}
	if _, _, err := RunQuery(ctx, `WITH x AS (SELECT 1) REPLACE INTO d1 SELECT * FROM d1`, testLookup(), 10); err == nil {
		t.Fatal("REPLACE INTO must be refused")
	}
	// Keywords inside string literals are fine.
	if _, _, err := RunQuery(ctx, `SELECT * FROM d1 WHERE coin != 'delete me'`, testLookup(), 10); err != nil {
		t.Fatalf("literal keyword: %v", err)
	}
}

func TestMergePatch(t *testing.T) {
	var base any
	_ = json.Unmarshal([]byte(`{"type":"line","y":["close"],"log_y":false,"hlines":[{"value":1}],"title":"x"}`), &base)
	var patch map[string]any
	_ = json.Unmarshal([]byte(`{"y":["close","sma20"],"log_y":true,"hlines":null,"type":"area"}`), &patch)
	got, _ := json.Marshal(mergePatch(base, patch))
	if string(got) != `{"log_y":true,"title":"x","type":"area","y":["close","sma20"]}` {
		t.Fatalf("merge patch: %s", got)
	}
}

func TestStaleHIP3Error(t *testing.T) {
	old := "Action market_id of buy_1 names hl:xyz:NVDA, which is not a Hyperliquid perp id. Use the form hl:<COIN>, e.g. hl:BTC or hl:ETH."
	if !staleHIP3Error(old) {
		t.Error("HIP-3 id complaint not recognised")
	}
	if staleHIP3Error("Action market_id of buy_1 names hl:0xabc, which is not a Hyperliquid perp id. Use the form hl:<COIN>, e.g. hl:BTC or hl:ETH.") {
		t.Error("a malformed main-dex id must stay an error")
	}
}
