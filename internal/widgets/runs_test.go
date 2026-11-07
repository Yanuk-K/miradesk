package widgets

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Yanuk-K/miradesk/internal/miramarket"
	"github.com/Yanuk-K/miradesk/internal/runs"
	"github.com/Yanuk-K/miradesk/internal/store"
)

// fakeQuotes prices legs from maps: no network in these tests.
type fakeQuotes struct {
	pm map[string]float64
	hl map[string]float64
}

func (f fakeQuotes) PolymarketMid(_ context.Context, tokenID string) (float64, bool) {
	v, ok := f.pm[tokenID]
	return v, ok
}

func (f fakeQuotes) HyperliquidMark(_ context.Context, coin string) (float64, bool) {
	v, ok := f.hl[coin]
	return v, ok
}

func openLeg(token, venue string, shares, bought, entry float64) runs.Leg {
	return runs.Leg{Token: token, Venue: venue, Label: token, Shares: shares, BoughtUSD: bought, EntryPrice: entry, Exit: "open"}
}

func TestMarkLegsPricesOpenLeg(t *testing.T) {
	a := &runs.Analysis{Legs: []runs.Leg{openLeg("tok1", "polymarket", 100, 40, 0.40)}}
	marked, priced, unpriced := runs.MarkLegs(context.Background(), a, fakeQuotes{pm: map[string]float64{"tok1": 0.60}})
	if math.Abs(marked-20) > 1e-9 || priced != 1 || unpriced != 0 {
		t.Fatalf("marked=%v priced=%d unpriced=%d, want 20/1/0", marked, priced, unpriced)
	}
}

func TestMarkLegsCountsUnpricedWithoutMovingTotal(t *testing.T) {
	a := &runs.Analysis{Legs: []runs.Leg{
		openLeg("tok1", "polymarket", 100, 40, 0.40),
		openLeg("hl:ETH", "hyperliquid", 2, 5000, 2500),
	}}
	marked, priced, unpriced := runs.MarkLegs(context.Background(), a, fakeQuotes{pm: map[string]float64{"tok1": 0.60}})
	if math.Abs(marked-20) > 1e-9 || priced != 1 || unpriced != 1 {
		t.Fatalf("marked=%v priced=%d unpriced=%d, want 20/1/1 (unpriced leg adds nothing)", marked, priced, unpriced)
	}
}

func TestFullyUnpricedRunReportsUnpriced(t *testing.T) {
	a := &runs.Analysis{Legs: []runs.Leg{openLeg("tok1", "polymarket", 100, 40, 0.40)}}
	marked, priced, unpriced := runs.MarkLegs(context.Background(), a, fakeQuotes{})
	mark := runs.RunMark{MarkedUSD: marked, PricedLegs: priced, UnpricedLegs: unpriced, State: runs.MarkState(priced, unpriced)}
	if marked != 0 || mark.State != "unpriced" {
		t.Fatalf("mark=%+v, want zero marked and state unpriced", mark)
	}
	out := recordMetrics([]runs.Row{{Mode: "live", Loaded: true, PricedLegs: 0, UnpricedLegs: 1}}, "live", runs.Progress{})
	if v := kpiValue(out, "Live open P&L (marked)"); v != "unpriced" {
		t.Fatalf("open P&L KPI = %q, want %q (never $0.00)", v, "unpriced")
	}
	if v := kpiValue(out, "Live priced legs"); v != "0/1" {
		t.Fatalf("priced legs KPI = %q, want 0/1", v)
	}
}

func TestSettledRunMarkIsZeroAndRealisedUntouched(t *testing.T) {
	realized := -50.0
	a := &runs.Analysis{
		RealizedPnLUSD: &realized,
		PnLUSD:         -50,
		Legs: []runs.Leg{{
			Token: "tok1", Venue: "polymarket", Label: "tok1", Shares: 100, SoldUSD: 40,
			BoughtUSD: 40, EntryPrice: 0.40, Exit: "redeem",
		}},
	}
	marked, priced, unpriced := runs.MarkLegs(context.Background(), a, fakeQuotes{pm: map[string]float64{"tok1": 0.99}})
	if marked != 0 || priced != 0 || unpriced != 0 {
		t.Fatalf("settled run marked=%v priced=%d unpriced=%d, want 0/0/0", marked, priced, unpriced)
	}
	if a.RealizedPnLUSD == nil || *a.RealizedPnLUSD != -50 {
		t.Fatalf("realised figure changed: %v", a.RealizedPnLUSD)
	}
	out := recordMetrics([]runs.Row{{Mode: "live", Loaded: true, SettledUSD: -50}}, "live", runs.Progress{})
	if v := kpiValue(out, "Live PnL (gross)"); v != "-$50" {
		t.Fatalf("gross settled KPI = %q, want -$50", v)
	}
	if v := kpiValue(out, "Live PnL (net)"); v != "-$50" {
		t.Fatalf("net settled KPI = %q, want -$50", v)
	}
	if v := kpiValue(out, "Live open P&L (marked)"); v != "no open positions" {
		t.Fatalf("open KPI = %q, want no open positions", v)
	}
}

func TestRecordLabelsSettledBesideMarked(t *testing.T) {
	out := recordMetrics([]runs.Row{{Mode: "live", Loaded: true, PrincipalUSD: 100, SettledUSD: -50, SettledNetUSD: -55, FeesUSD: 5, ModelledFeesUSD: 5, FeeSource: runs.FeeSourceModelled, PricedLegs: 1, UnpricedLegs: 0, OpenPnLUSD: 20}}, "live", runs.Progress{})
	if v := kpiValue(out, "Live PnL (gross)"); v != "-$50" {
		t.Fatalf("gross KPI = %q", v)
	}
	if v := kpiValue(out, "Live PnL (net)"); v != "-$55" {
		t.Fatalf("net KPI = %q", v)
	}
	if v := kpiValue(out, "Live open P&L (marked)"); v != "+$20" {
		t.Fatalf("marked KPI = %q", v)
	}
	if v := kpiValue(out, "Live priced legs"); v != "1/0" {
		t.Fatalf("priced legs KPI = %q", v)
	}
	if v := kpiValue(out, "Live fee source"); v != "modelled · $5.00 modelled" {
		t.Fatalf("fee source KPI = %q", v)
	}
	for _, x := range out {
		if x["label"] == "Live PnL" {
			t.Fatal("an unlabelled realised figure sits next to the marked one")
		}
	}
}

func kpiValue(out []map[string]any, label string) string {
	for _, x := range out {
		if x["label"] == label {
			return x["value"].(string)
		}
	}
	return ""
}

// fakeRunCLI stands in for miramarket-cli: one running strategy with one
// Polymarket leg and one Hyperliquid leg open.
func fakeRunCLI(t *testing.T) *miramarket.CLI {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "fake-miramarket-cli")
	script := `#!/bin/sh
case "$1 $2" in
"strategies list") echo '{"ok":true,"command":"strategies list","strategies":[{"id":"s1","name":"Open book","status":"active","source":"app","liveMode":"live","runStatus":"running","runId":"r1","runCount":1}]}';;
"strategies show") cat <<'EOF'
{"ok":true,"id":"s1","name":"Open book","status":"active","source":"app","initialPrincipalUsd":100,
 "runId":"r1","runStatus":"running","runCount":1,
 "run":{"isDemo":false,"startedAt":"2026-09-27T14:17:38.403Z"},
 "nodeResults":{
   "node_a":{"side":"buy","marketId":"m1","tokenId":"tok1","shares":100},
   "node_b":{"side":"buy","marketId":"hl:ETH","tokenId":"hl:ETH","shares":2}
 },
 "executedTrades":[
   {"at":1,"nodeKey":"node_a","side":"buy","status":"completed","tokenId":"tok1","shareSize":100,"costBasisUsd":40,"fillPriceUsd":0.4},
   {"at":2,"nodeKey":"node_b","side":"buy","status":"completed","tokenId":"hl:ETH","shareSize":2,"costBasisUsd":5000,"fillPriceUsd":2500}
 ],
 "settlement":[],"realizedPnlUsd":null}
EOF
;;
*) echo '{"ok":false,"error":"unexpected command"}' >&2; exit 1;;
esac
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return miramarket.New(miramarket.Config{Command: path, WorkDir: filepath.Join(dir, "work")})
}

func TestRunHandlersMarkOneLegAndCountTheOther(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	book := &runs.Book{CLI: fakeRunCLI(t), Store: st, Quotes: fakeQuotes{pm: map[string]float64{"tok1": 0.60}}}
	if _, err := book.Analysis(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	s := &Server{Runs: book}

	table, err := s.runsTable(ctx, query{v: map[string]string{"mode": "live"}})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(table)
	t.Logf("table JSON: %s", raw)
	var payload struct {
		Rows   []map[string]any `json:"rows"`
		Footer string           `json:"_footer"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Rows) != 1 {
		t.Fatalf("rows = %d, want 1: %s", len(payload.Rows), raw)
	}
	row := payload.Rows[0]
	if row["open_pnl_usd"] != 20.0 || row["marks"] != "partial" {
		t.Fatalf("row marks = %v %v, want 20 partial: %s", row["open_pnl_usd"], row["marks"], raw)
	}
	if row["priced_legs"] != 1.0 || row["unpriced_legs"] != 1.0 {
		t.Fatalf("row leg counts = %v/%v, want 1/1: %s", row["priced_legs"], row["unpriced_legs"], raw)
	}
	if row["pnl_usd"] != 0.0 {
		t.Fatalf("settled PnL = %v, want 0 (open cost is not a loss): %s", row["pnl_usd"], raw)
	}
	if row["pnl_net_usd"] != -0.04 {
		t.Fatalf("net settled PnL = %v, want -0.04 (0.1%% builder on the unlabelled $40 fill): %s", row["pnl_net_usd"], raw)
	}
	if row["fee_source"] != "modelled" {
		t.Fatalf("fee source = %v, want modelled: %s", row["fee_source"], raw)
	}
	if !strings.Contains(payload.Footer, "recorded no fee") || !strings.Contains(payload.Footer, "market's schedule") {
		t.Fatalf("footer does not say the fee was modelled: %q", payload.Footer)
	}
	if !strings.Contains(payload.Footer, "1 of 2 open leg(s) could not be priced") || !strings.Contains(payload.Footer, "not a sale price") {
		t.Fatalf("footer = %q", payload.Footer)
	}

	record, err := s.runRecord(ctx, query{v: map[string]string{"mode": "live"}})
	if err != nil {
		t.Fatal(err)
	}
	kpis := record.([]map[string]any)
	if v := kpiValue(kpis, "Live open P&L (marked)"); v != "+$20" {
		t.Fatalf("open KPI = %q", v)
	}
	if v := kpiValue(kpis, "Live priced legs"); v != "1/1" {
		t.Fatalf("priced legs KPI = %q", v)
	}
}
