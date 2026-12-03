package runs

import (
	"context"
	"math"
	"strings"
	"testing"

	"github.com/Yanuk-K/miradesk/internal/miramarket"
)

// Shape and numbers of a real live run (`strategies show --verbose`): buy
// AAPLc, auto-sell it to fund a Polymarket buy, which then auto-sells.
const liveRun = `{
  "ok": true, "id": "jd7x", "name": "New Strategy", "status": "archived", "source": "app",
  "settlementPolicy": "redeem_and_hold", "initialPrincipalUsd": 1.4, "runId": "jh7x", "runStatus": "completed", "runCount": 1,
  "run": {"isDemo": false, "startedAt": "2026-09-27T14:17:38.403Z", "completedAt": "2026-09-27T14:18:38.094Z", "settledAt": "2026-09-27T14:18:38.094Z",
          "activeNodeKeys": [], "lastExecutedNodeKey": null, "finalNodeKeys": ["a", "b"], "failedNodeKey": null, "skippedNodes": [], "error": "; recovered:2026-09-27T14:18:55.866Z"},
  "nodeResults": {
    "node_a": {"costBasisUsd": 0, "fillPriceUsd": 340.2799, "marketId": "0xb200000000000000000000C2e324d24d7eEcd1fb", "shares": 0, "side": "buy",
               "lastMarkPriceUsd": 340.1, "tokenId": "0xb200000000000000000000C2e324d24d7eEcd1fb"},
    "node_b": {"costBasisUsd": 1.35, "feePaidUsd": 0.09035, "fillPriceUsd": 0.186, "marketId": "559653", "proceedsUsd": 1.34125, "shares": 0, "side": "buy", "tokenId": "1070649"},
    "node_b__autosell": {"costBasisUsd": 1.4, "fillPriceUsd": 339.9387, "proceedsUsd": 1.398596, "shares": 0.00411426, "side": "sell", "tokenId": "0xb200000000000000000000C2e324d24d7eEcd1fb"}
  },
  "executedTrades": [
    {"at": 1790518668809, "intentAt": 1790518661751, "costBasisUsd": 1.4, "fillPriceUsd": 340.2799, "nodeKey": "node_a", "shareSize": 0.00411426, "side": "buy", "status": "completed", "tokenId": "0xb200000000000000000000C2e324d24d7eEcd1fb"},
    {"at": 1790518692576, "costBasisUsd": 1.4, "fillPriceUsd": 339.9387, "nodeKey": "node_b__autosell", "proceedsUsd": 1.398596, "shareSize": 0.00411426, "side": "sell", "status": "completed", "tokenId": "0xb200000000000000000000C2e324d24d7eEcd1fb"},
    {"at": 1790518706212, "costBasisUsd": 1.35, "feePaidUsd": 0.04529, "fillPriceUsd": 0.186, "nodeKey": "node_b", "shareSize": 7.258065, "side": "buy", "status": "completed", "tokenId": "1070649"}
  ],
  "settlement": [{"feePaidUsd": 0.04506, "method": "auto_sell", "nodeKey": "node_b", "proceedsUsd": 1.34125, "tokenId": "1070649", "fillPriceUsd": 0.185}],
  "realizedPnlUsd": -0.100504
}`

func TestAnalyzeReconcilesLiveRun(t *testing.T) {
	d, err := miramarket.ParseDetail([]byte(liveRun))
	if err != nil {
		t.Fatal(err)
	}
	r := 1.0
	a := Analyze(d, map[string]Market{"1070649": {Venue: "polymarket", MarketID: "559653", Label: "Will AOC win the nomination? · Yes", Resolved: &r}})
	if math.Abs(a.CashFlowPnLUSD-(-0.100504)) > 1e-6 {
		t.Fatalf("cash-flow PnL %v should reconcile with realizedPnlUsd -0.100504", a.CashFlowPnLUSD)
	}
	if math.Abs(a.FeesUSD-0.09035) > 1e-9 || a.Mode != "live" || a.DurationMin != 1 {
		t.Fatalf("fees %v mode %v duration %v", a.FeesUSD, a.Mode, a.DurationMin)
	}
	if len(a.Legs) != 2 || a.Legs[0].Label != "AAPLc" || a.Legs[0].Exit != "rotated" || a.Legs[1].Exit != "auto_sell" {
		t.Fatalf("legs: %+v", a.Legs)
	}
	if a.Legs[1].EdgeAtEntry == nil || math.Abs(*a.Legs[1].EdgeAtEntry-0.814) > 0.001 {
		t.Fatalf("edge at entry: %v", a.Legs[1].EdgeAtEntry)
	}
	if a.Trades[0].LatencyS != 7.1 {
		t.Fatalf("latency: %v", a.Trades[0].LatencyS)
	}
	all := strings.Join(a.Findings, "\n")
	for _, want := range []string{"Fees were $0.090 (6.5% of principal), 90% of the loss", "AAPLc was auto-sold", "within minutes", "resolved YES"} {
		if !strings.Contains(all, want) {
			t.Errorf("findings missing %q:\n%s", want, all)
		}
	}
	if strings.Contains(all, "but fills and settlements add up") {
		t.Errorf("should reconcile:\n%s", all)
	}
}

func TestFailedRunClassified(t *testing.T) {
	raw := `{"id":"s1","name":"x","initialPrincipalUsd":1.4,"runId":"r1","runStatus":"failed",
	  "run":{"isDemo":false,"startedAt":"2026-09-27T13:24:53.940Z","completedAt":"2026-09-27T13:25:09.505Z","failedNodeKey":"node_a",
	         "error":"Error: Uncaught Error: Privy returned no transaction hash for transaction 1 of 2 (to 0x83 on chain 8453); got \"\". It may or may not have been submitted.\n    at async handler (../convex/stockTradeNode.ts:975:99)\n; recovered:2026-09-27T14:01:11.082Z"},
	  "executedTrades":[{"at":1,"nodeKey":"node_a","side":"buy","status":"pending","tokenId":"0xb200000000000000000000C2e324d24d7eEcd1fb","shareSize":0}],
	  "settlement":[],"realizedPnlUsd":null}`
	d, err := miramarket.ParseDetail([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	a := Analyze(d, nil)
	if a.Failure == nil || a.Failure.Category != "wallet / transaction" || !strings.HasPrefix(a.Failure.Message, "Privy returned no transaction hash") || strings.Contains(a.Failure.Message, "recovered") {
		t.Fatalf("failure: %+v", a.Failure)
	}
	if len(a.Legs) != 0 || len(a.Trades) != 1 {
		t.Fatalf("pending-only activity shouldn't make a leg: %+v", a.Legs)
	}
	if !strings.Contains(strings.Join(a.Findings, " "), "never confirmed") {
		t.Fatalf("findings: %v", a.Findings)
	}
}

func TestSummarize(t *testing.T) {
	rows := []Row{
		{Name: "a", Mode: "live", RunStatus: "completed", PnLUSD: 2, PrincipalUSD: 10, Venues: "polymarket", Trades: 2, Loaded: true, EndedAt: "2026-09-02"},
		{Name: "b", Mode: "live", RunStatus: "completed", PnLUSD: -1, PrincipalUSD: 10, Venues: "base_stocks, polymarket", Trades: 3, Loaded: true, EndedAt: "2026-09-01"},
		{Name: "c", Mode: "live", RunStatus: "failed", FailureCategory: "capital", Loaded: true},
		{Name: "d", Mode: "demo", RunStatus: "completed", PnLUSD: 0.5, Trades: 1, Loaded: true, EndedAt: "2026-09-03"},
		{Name: "e", Mode: "demo", RunStatus: "canceled"},
	}
	rec := Summarize(Filter(rows, "live"))
	if rec.Runs != 3 || rec.PnLUSD != 1 || rec.WinRatePct != 50 || rec.ProfitFactor == nil || *rec.ProfitFactor != 2 || rec.FailRatePct != 33.3 {
		t.Fatalf("record: %+v", rec)
	}
	if rec.Best.Name != "a" || rec.Worst.Name != "b" || len(rec.Failures) != 1 || rec.Failures[0].Key != "capital" {
		t.Fatalf("best/worst/failures: %+v %+v %+v", rec.Best, rec.Worst, rec.Failures)
	}
	cum := Cumulative(rows)
	if len(cum) != 3 || cum[0]["strategy"] != "b" || cum[2]["cum_all_usd"] != 1.5 {
		t.Fatalf("cumulative: %v", cum)
	}
}

func TestPendingBuySoldLaterCountsCost(t *testing.T) {
	raw := `{"id":"s2","name":"x","initialPrincipalUsd":1.4,"runId":"r2","runStatus":"failed",
	  "run":{"startedAt":"2026-09-27T13:24:53.940Z","completedAt":"2026-09-27T13:25:09.505Z","failedNodeKey":"node_a","error":"Error: Privy returned no transaction hash"},
	  "executedTrades":[
	    {"at":1790515507811,"nodeKey":"node_a","side":"buy","status":"pending","tokenId":"0xb200000000000000000000C2e324d24d7eEcd1fb","shareSize":0,"intentAmountAtomic":"1400000"},
	    {"at":1790518606560,"nodeKey":"node_a","side":"sell","status":"completed","fillPriceUsd":339.9378,"costBasisUsd":0,"proceedsUsd":1.3734,"shareSize":0.00404011,"tokenId":"0xb200000000000000000000C2e324d24d7eEcd1fb"}],
	  "settlement":[],"realizedPnlUsd":null}`
	d, err := miramarket.ParseDetail([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	a := Analyze(d, nil)
	if math.Abs(a.PnLUSD-(1.3734-1.4)) > 1e-9 {
		t.Fatalf("pending buy should cost its order amount: pnl %v", a.PnLUSD)
	}
	if a.Legs[0].EntryPrice != 0 || !strings.Contains(strings.Join(a.Findings, " "), "estimate") {
		t.Fatalf("entry price must stay unknown and the estimate flagged: %+v %v", a.Legs[0], a.Findings)
	}
}

func TestSettlementExitPrice(t *testing.T) {
	d, _ := miramarket.ParseDetail([]byte(liveRun))
	for i := range d.Settlement {
		d.Settlement[i].FillPriceUSD = nil // live settlements carry no fill price
	}
	a := Analyze(d, nil)
	if got := a.Legs[1].ExitPrice; math.Abs(got-0.191) > 0.001 {
		t.Fatalf("exit price from proceeds+fee over shares: %v", got)
	}
}

func TestClassify(t *testing.T) {
	for msg, want := range map[string]string{
		`Trade failed: errorMsg="not enough balance / allowance: the balance is not enough -> balance: 2500000, order amount: 483724"`: "balance / allowance",
		`400 {"error":"Execution reverted with reason: ERC20: transfer amount exceeds allowance"}`:                                     "balance / allowance",
		`A previous buy for node n1 is still in flight () and has not mined yet. Retry once it settles.`:                               "wallet / transaction",
		`No liquidity available`:               "liquidity",
		`Order size below minimum of 5 shares`: "order minimums",
	} {
		if got := Classify(msg); got != want {
			t.Errorf("Classify(%q) = %q, want %q", msg, got, want)
		}
	}
}

// ---- modelled fees ----

func num(v float64) *float64 { return &v }

// feeRun builds one Polymarket buy fixture: price 0.5, 100 shares, $50 spent.
func feeRun(t *testing.T, fee *float64, labels map[string]Market) *Analysis {
	t.Helper()
	d := &miramarket.StrategyDetail{
		ID: "s-fee", Name: "fee fixture", RunID: "r-fee", RunStatus: "completed", PrincipalUSD: 100,
		Run: &miramarket.RunInfo{IsDemo: true, StartedAt: "2026-11-07T00:00:00Z", CompletedAt: "2026-11-07T01:00:00Z"},
		Trades: []miramarket.RunTrade{{
			At: 1, NodeKey: "buy_1", Side: "buy", Status: "completed", TokenID: "tok",
			FillPriceUSD: num(0.5), CostBasisUSD: num(50), FeePaidUSD: fee, ShareSize: 100,
		}},
	}
	return Analyze(d, labels)
}

func TestRecordedFeeIsUsedAsIs(t *testing.T) {
	a := feeRun(t, num(0.35), map[string]Market{"tok": {
		Venue: "polymarket", MarketID: "m", Label: "Q · Yes", FeeKnown: true, FeeRate: 0.07, FeeExponent: 1,
	}})
	if a.FeesUSD != 0.35 || a.RecordedFeesUSD != 0.35 || a.ModelledFeesUSD != 0 {
		t.Fatalf("fees recorded=%v modelled=%v total=%v, want 0.35/0/0.35", a.RecordedFeesUSD, a.ModelledFeesUSD, a.FeesUSD)
	}
	if a.FeeSource != FeeSourceRecorded {
		t.Fatalf("fee source = %q, want %q", a.FeeSource, FeeSourceRecorded)
	}
	if a.PnLNetUSD != a.PnLUSD {
		t.Fatalf("net %v should equal gross %v when no fee was modelled", a.PnLNetUSD, a.PnLUSD)
	}
}

func TestZeroFeeOnChargingMarketIsModelled(t *testing.T) {
	a := feeRun(t, nil, map[string]Market{"tok": {
		Venue: "polymarket", MarketID: "m", Label: "Q · Yes", FeeKnown: true, FeeRate: 0.07, FeeExponent: 1,
	}})
	// 0.07 × 0.5 × (1−0.5) × 100 shares = 1.75, plus 0.1% of $50 = 0.05.
	wantFee := 1.80
	if math.Abs(a.ModelledFeesUSD-wantFee) > 1e-9 || math.Abs(a.FeesUSD-wantFee) > 1e-9 {
		t.Fatalf("modelled=%v total=%v, want %v", a.ModelledFeesUSD, a.FeesUSD, wantFee)
	}
	if a.FeeSource != FeeSourceModelled || a.FeeAssumed != 0 {
		t.Fatalf("source=%q assumed=%d, want modelled/0", a.FeeSource, a.FeeAssumed)
	}
	if math.Abs(a.PnLNetUSD-(a.PnLUSD-wantFee)) > 1e-9 {
		t.Fatalf("net %v, want gross %v minus %v", a.PnLNetUSD, a.PnLUSD, wantFee)
	}
	if len(a.Trades) != 1 || !a.Trades[0].FeeModelled || a.Trades[0].FeeUSD != wantFee {
		t.Fatalf("trade fee not modelled: %+v", a.Trades)
	}
}

func TestFeeFreeMarketChargesOnlyBuilderFee(t *testing.T) {
	a := feeRun(t, nil, map[string]Market{"tok": {
		Venue: "polymarket", MarketID: "m", Label: "Q · Yes", FeeKnown: true, FeeRate: 0, FeeExponent: 1,
	}})
	wantFee := 0.05 // 0.1% of the $50 notional
	if math.Abs(a.ModelledFeesUSD-wantFee) > 1e-9 {
		t.Fatalf("modelled=%v, want %v", a.ModelledFeesUSD, wantFee)
	}
	if a.FeeSource != FeeSourceModelled || a.FeeAssumed != 0 {
		t.Fatalf("source=%q assumed=%d, want modelled/0", a.FeeSource, a.FeeAssumed)
	}
}

func TestUnknownMarketFallsBackToBuilderAndSaysSo(t *testing.T) {
	a := feeRun(t, nil, nil) // no label: schedule unknown
	wantFee := 0.05
	if math.Abs(a.ModelledFeesUSD-wantFee) > 1e-9 {
		t.Fatalf("modelled=%v, want builder-only %v", a.ModelledFeesUSD, wantFee)
	}
	if a.FeeSource != FeeSourceModelled || a.FeeAssumed != 1 {
		t.Fatalf("source=%q assumed=%d, want modelled/1", a.FeeSource, a.FeeAssumed)
	}
	all := strings.Join(a.Findings, "\n")
	if !strings.Contains(all, "no known fee schedule") || !strings.Contains(all, "builder fee") {
		t.Fatalf("findings do not say the fee was assumed:\n%s", all)
	}
}

func TestMixedRecordedAndModelledFeesAreLabelled(t *testing.T) {
	d := &miramarket.StrategyDetail{
		ID: "s-mix", Name: "mixed", RunID: "r-mix", RunStatus: "completed", PrincipalUSD: 100,
		Run: &miramarket.RunInfo{IsDemo: true},
		Trades: []miramarket.RunTrade{
			{At: 1, NodeKey: "buy_1", Side: "buy", Status: "completed", TokenID: "tok", FillPriceUSD: num(0.5), CostBasisUSD: num(50), FeePaidUSD: num(0.35), ShareSize: 100},
			{At: 2, NodeKey: "buy_2", Side: "buy", Status: "completed", TokenID: "tok", FillPriceUSD: num(0.5), CostBasisUSD: num(50), ShareSize: 100},
		},
	}
	a := Analyze(d, map[string]Market{"tok": {Venue: "polymarket", MarketID: "m", Label: "Q · Yes", FeeKnown: true, FeeRate: 0.07, FeeExponent: 1}})
	if a.FeeSource != FeeSourceMixed || a.ModelledFeesUSD != 1.8 {
		t.Fatalf("source=%q modelled=%v, want mixed/1.8", a.FeeSource, a.ModelledFeesUSD)
	}
	if math.Abs(a.PnLNetUSD-(a.PnLUSD-1.8)) > 1e-9 {
		t.Fatalf("net %v, want gross %v minus 1.8", a.PnLNetUSD, a.PnLUSD)
	}
}

func TestNoFillsKeepsFeesNone(t *testing.T) {
	d := &miramarket.StrategyDetail{ID: "s-empty", Name: "empty", RunID: "r-empty", RunStatus: "completed", Run: &miramarket.RunInfo{IsDemo: true}}
	a := Analyze(d, nil)
	if a.FeesUSD != 0 || a.ModelledFeesUSD != 0 || a.FeeSource != FeeSourceNone {
		t.Fatalf("fees=%v modelled=%v source=%q, want 0/0/none", a.FeesUSD, a.ModelledFeesUSD, a.FeeSource)
	}
	if a.PnLNetUSD != 0 {
		t.Fatalf("net PnL = %v, want 0", a.PnLNetUSD)
	}
}

func TestSummarizeUsesNetForKPIs(t *testing.T) {
	rows := []Row{
		{Name: "gross win, fee drag", Mode: "demo", RunStatus: "completed", Loaded: true, Trades: 2, PnLUSD: 10, ModelledFeesUSD: 8, FeesUSD: 8, FeeSource: FeeSourceModelled},
		{Name: "recorded loss", Mode: "demo", RunStatus: "completed", Loaded: true, Trades: 2, PnLUSD: -2, FeeSource: FeeSourceRecorded},
	}
	rec := Summarize(rows)
	if rec.PnLUSD != 8 || rec.PnLNetUSD != 0 {
		t.Fatalf("record gross=%v net=%v, want 8/0", rec.PnLUSD, rec.PnLNetUSD)
	}
	if rec.WinRatePct != 50 || rec.ProfitFactor == nil || *rec.ProfitFactor != 1 {
		t.Fatalf("KPIs should be on net: win rate=%v pf=%v", rec.WinRatePct, rec.ProfitFactor)
	}
	if rec.FeeSource != FeeSourceMixed || rec.ModelledFeesUSD != 8 {
		t.Fatalf("source=%q modelled=%v, want mixed/8", rec.FeeSource, rec.ModelledFeesUSD)
	}
	if rec.Best == nil || rec.Best.Name != "gross win, fee drag" {
		t.Fatalf("best should be chosen on net PnL: %+v", rec.Best)
	}
}

// ---- open-leg marks ----

type testQuotes map[string]float64

func (q testQuotes) PolymarketMid(_ context.Context, tokenID string) (float64, bool) {
	v, ok := q[tokenID]
	return v, ok
}

func (q testQuotes) HyperliquidMark(_ context.Context, coin string) (float64, bool) {
	v, ok := q[coin]
	return v, ok
}

// demoOpenRun is the production shape that read as a total loss: a demo BUY
// with real shares but lastMarkPriceUsd = 0.
func demoOpenRun(shares, price, mark float64) *miramarket.StrategyDetail {
	zero := 0.0
	return &miramarket.StrategyDetail{
		ID: "s-demo", Name: "demo open", RunID: "r-demo", RunStatus: "completed", PrincipalUSD: 11,
		Run: &miramarket.RunInfo{IsDemo: true, StartedAt: "2026-11-07T00:00:00Z", CompletedAt: "2026-11-07T01:00:00Z"},
		Trades: []miramarket.RunTrade{{
			At: 1, NodeKey: "buy_1", Side: "buy", Status: "completed", TokenID: "tok",
			FillPriceUSD: num(price), CostBasisUSD: num(shares * price), ShareSize: shares,
		}},
		NodeResults: map[string]miramarket.NodeResult{"buy_1": {
			Side: "buy", TokenID: "tok", Shares: num(shares), FillPriceUSD: num(price), LastMarkPriceUSD: &zero,
		}},
	}
}

func pmLabel() map[string]Market {
	return map[string]Market{"tok": {Venue: "polymarket", MarketID: "1", Label: "Q · No", FeeKnown: true}}
}

func TestOpenDemoLegUsesMarketMark(t *testing.T) {
	const shares, price, mark = 12.161415, 0.90, 0.895
	d := demoOpenRun(shares, price, mark)
	// The production run that exposed this reported a realized figure (the entry
	// fee), so the analysis takes the RealizedPnlUSD path - the one that must not
	// add the raw open value as profit.
	fee := 0.054726
	realized := -fee
	d.RealizedPnlUSD = &realized
	a := AnalyzeWithMarks(context.Background(), d, pmLabel(), testQuotes{"tok": mark})
	if len(a.Legs) != 1 {
		t.Fatalf("legs: %+v", a.Legs)
	}
	l := a.Legs[0]
	wantOpen := shares * mark
	if l.MarkSource != MarkSourceMarket {
		t.Fatalf("mark source = %q, want %q", l.MarkSource, MarkSourceMarket)
	}
	if math.Abs(l.OpenValue-wantOpen) > 1e-6 || math.Abs(a.OpenValueUSD-wantOpen) > 1e-6 {
		t.Fatalf("open value = %.9f (analysis %.9f), want %.9f", l.OpenValue, a.OpenValueUSD, wantOpen)
	}
	// Run totals must agree with the leg: an open position's mark is not profit.
	wantPnL := -fee + (wantOpen - shares*price)
	if math.Abs(a.PnLUSD-wantPnL) > 1e-3 {
		t.Fatalf("analysis pnl = %.6f, want %.6f (realized fee plus the mark move, never the whole stake)", a.PnLUSD, wantPnL)
	}
	if a.ReturnPct > 1 || a.ReturnPct < -5 {
		t.Fatalf("analysis return = %.2f%%, want about -1%% - a +98%% return is the stake counted as profit", a.ReturnPct)
	}
	// PnL is the mark move minus the modelled fee, not -100% of the cost.
	if l.PnLUSD < -0.1 || l.PnLUSD > 0.05 {
		t.Fatalf("pnl = %v, want about -fee (-0.01) plus the mark move", l.PnLUSD)
	}
	if l.ReturnPct < -5 || l.ReturnPct > 5 {
		t.Fatalf("return = %.2f%%, want nowhere near -100%%", l.ReturnPct)
	}
	if l.CashFlowPnLUSD >= 0 || l.OpenPnLUSD == 0 || l.OpenCostUSD <= 0 {
		t.Fatalf("cash flow and mark-to-market must stay separable: %+v", l)
	}
}

func TestOpenDemoLegPrefersRunMark(t *testing.T) {
	d := demoOpenRun(10, 0.5, 0.6)
	mark := 0.6
	n := d.NodeResults["buy_1"]
	n.LastMarkPriceUSD = &mark
	d.NodeResults["buy_1"] = n
	a := AnalyzeWithMarks(context.Background(), d, pmLabel(), testQuotes{"tok": 0.9})
	if got := a.Legs[0]; got.MarkSource != MarkSourceRun || math.Abs(got.OpenValue-6) > 1e-9 {
		t.Fatalf("run mark should win: %+v", got)
	}
}

func TestOpenLegWithNoMarkSaysSo(t *testing.T) {
	a := AnalyzeWithMarks(context.Background(), demoOpenRun(10, 0.5, 0), pmLabel(), nil)
	l := a.Legs[0]
	if l.MarkSource != MarkSourceNone || l.OpenValue != 0 {
		t.Fatalf("no mark: source %q open %v", l.MarkSource, l.OpenValue)
	}
	if l.ReturnPct != 0 {
		t.Fatalf("an unmarked open leg must not report a -100%% return: %v", l.ReturnPct)
	}
	all := strings.Join(a.Findings, "\n")
	if !strings.Contains(all, "mark_source none") || !strings.Contains(all, "No mark is available") {
		t.Fatalf("findings must name the missing mark:\n%s", all)
	}
}

func TestReconcileNoteNamesTheMissingPiece(t *testing.T) {
	d := demoOpenRun(10, 0.5, 0)
	zero := 0.0
	d.RealizedPnlUSD = &zero
	a := AnalyzeWithMarks(context.Background(), d, pmLabel(), nil)
	all := strings.Join(a.Findings, "\n")
	if !strings.Contains(all, "Miramarket reports realized PnL") || !strings.Contains(all, "open leg(s) with no mark") {
		t.Fatalf("the reconciling note must name the unpriced open leg:\n%s", all)
	}
}

// fakeQuotes marks every perp coin at one price.
type fakeQuotes struct{ hl float64 }

func (f fakeQuotes) PolymarketMid(context.Context, string) (float64, bool) { return 0, false }
func (f fakeQuotes) HyperliquidMark(context.Context, string) (float64, bool) {
	return f.hl, f.hl > 0
}

// A Hyperliquid leg is valued as margin plus the move on the coins held, in the
// direction it was actually opened. Marking a short as if it were long is what
// reported seven BTC shorts as +$14.98 when they were -$13.62.
func TestAnalyzeValuesPerpLegsByTheirOwnSide(t *testing.T) {
	const detail = `{"ok":true,"id":"jd79rx","name":"btc-short","status":"active","source":"app","initialPrincipalUsd":100,
	  "runId":"run1","runStatus":"running","runCount":1,"run":{"isDemo":true},
	  "executedTrades":[{"at":1790000000000,"intentAt":1790000000000,"costBasisUsd":100,"fillPriceUsd":56740.5,
	    "nodeKey":"n1","shareSize":0.0017624,"side":"buy","status":"completed","tokenId":"hl:BTC"}],
	  "settlement":[]}`
	d, err := miramarket.ParseDetail([]byte(detail))
	if err != nil {
		t.Fatal(err)
	}
	labels := map[string]Market{"hl:BTC": {Venue: "hyperliquid", MarketID: "hl:BTC", Label: "BTC-PERP", Outcome: "SHORT"}}
	q := fakeQuotes{hl: 59307}

	short := AnalyzeWithMarks(context.Background(), d, labels, q, map[string]string{"hl:BTC": "short"})
	if len(short.Legs) != 1 {
		t.Fatalf("legs: %+v", short.Legs)
	}
	if got := short.Legs[0].OpenPnLUSD; math.Abs(got-(-4.5177)) > 0.01 {
		t.Fatalf("a short from 56,740.5 marked at 59,307 lost $4.52, got %v", got)
	}
	if short.Legs[0].OpenPnLUSD > 0 {
		t.Fatal("a rising mark must not make a short a profit")
	}

	long := AnalyzeWithMarks(context.Background(), d, labels, q, map[string]string{"hl:BTC": "long"})
	if got := long.Legs[0].OpenPnLUSD; math.Abs(got-4.5177) > 0.01 {
		t.Fatalf("the same leg as a long gained $4.52, got %v", got)
	}

	// With no side, a number would be a guess: the leg stays unmarked rather
	// than reporting a direction nobody checked.
	unknown := AnalyzeWithMarks(context.Background(), d, labels, q)
	if unknown.Legs[0].MarkSource != MarkSourceNone || unknown.Legs[0].OpenPnLUSD != 0 {
		t.Fatalf("unmarked leg: source %q pnl %v", unknown.Legs[0].MarkSource, unknown.Legs[0].OpenPnLUSD)
	}
}
