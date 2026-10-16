package runs

import (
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
