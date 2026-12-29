package carry

import (
	"math"
	"strings"
	"testing"
	"time"
)

func hourlyFundingRange(from, to time.Time, rate func(time.Time) float64) []FundingPoint {
	var out []FundingPoint
	for t := from.Truncate(time.Hour).Add(time.Hour); !t.After(to); t = t.Add(time.Hour) {
		out = append(out, FundingPoint{T: t.Unix(), Rate: rate(t)})
	}
	return out
}

const hour = int64(86400)

func makeBars(start time.Time, days int, token, perp func(day int) (open, close float64)) ([]DailyBar, []DailyBar) {
	var tb, pb []DailyBar
	for i := 0; i < days; i++ {
		t := start.AddDate(0, 0, i).Unix()
		to, tc := token(i)
		po, pc := perp(i)
		tb = append(tb, DailyBar{T: t, Open: to, High: math.Max(to, tc), Low: math.Min(to, tc), Close: tc})
		pb = append(pb, DailyBar{T: t, Open: po, High: math.Max(po, pc), Low: math.Min(po, pc), Close: pc})
	}
	return tb, pb
}

func TestRulesEntryExitEvaluation(t *testing.T) {
	r := DefaultRules()
	if ok, reasons := EvaluateEntry(r, fp(7), fp(8), fp(20)); !ok || len(reasons) != 0 {
		t.Fatalf("eligible = %v %v", ok, reasons)
	}
	if ok, reasons := EvaluateEntry(r, nil, fp(8), fp(20)); ok || !containsString(reasons, "missing_funding_7d") {
		t.Fatalf("nil funding = %v %v", ok, reasons)
	}
	if ok, reasons := EvaluateEntry(r, fp(3), fp(8), fp(20)); ok || !containsString(reasons, "funding_7d_below_threshold") {
		t.Fatalf("low 7d = %v %v", ok, reasons)
	}
	if ok, reasons := EvaluateEntry(r, fp(7), fp(8), fp(150)); ok || !containsString(reasons, "basis_outside_band") {
		t.Fatalf("basis = %v %v", ok, reasons)
	}
	if why := EvaluateExit(r, fp(-0.1), fp(7), fp(0), 1); why != "funding_flip" {
		t.Fatalf("funding flip exit = %q", why)
	}
	if why := EvaluateExit(r, fp(7), fp(8), fp(301), 1); why != "basis_blowout" {
		t.Fatalf("basis blowout exit = %q", why)
	}
	if why := EvaluateExit(r, fp(7), fp(8), fp(0), 30); why != "max_holding_days" {
		t.Fatalf("max hold exit = %q", why)
	}
	if why := EvaluateExit(r, fp(7), fp(8), fp(0), 10); why != "" {
		t.Fatalf("keep = %q", why)
	}
}

func TestBacktestMaxHoldExactPnlAndDailyConsistency(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tb, pb := makeBars(start, 4,
		func(i int) (float64, float64) {
			return []float64{100, 100, 110, 110}[i], []float64{100, 105, 110, 110}[i]
		},
		func(i int) (float64, float64) {
			return []float64{100, 100, 105, 105}[i], []float64{100, 102.5, 105, 105}[i]
		})
	funding := hourlyFundingRange(start.Add(-35*24*time.Hour), start.Add(4*24*time.Hour), func(time.Time) float64 { return 0.00001 })
	m := SymbolMarketData{
		Symbol: "NVDA", Token: "NVDAc", PerpCoin: "xyz:NVDA", PriceSource: "token_pool",
		TokenBars: tb, PerpBars: pb, Funding: funding,
		TokenCostBps: 4.5, TokenCostSource: "fixture", TokenDepthUSD: fp(200000), PerpDepthUSD: fp(500000),
	}
	rules := DefaultRules()
	rules.MaxHoldingDays = 1
	res, err := RunBacktest([]SymbolMarketData{m}, nil, BacktestOptions{Rules: rules, NotionalUSD: 500})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Trades) != 1 {
		t.Fatalf("trades = %d: %+v", len(res.Trades), res.Trades)
	}
	tr := res.Trades[0]
	if tr.EntryDate != "2026-01-02" || tr.ExitDate != "2026-01-03" || tr.ExitReason != "max_holding_days" || tr.HoldingDays != 1 {
		t.Fatalf("trade timing = %+v", tr)
	}
	// token +10%, short perp -5%, funding 24h * 0.00001 = 2.4bps, costs 4.5 + 2*0.9 = 6.3 bps
	if tr.TokenLegReturnBps != 1000 || tr.PerpLegReturnBps != -500 || tr.FundingReceivedBps != 2.4 || tr.TotalCostBps != 6.3 {
		t.Fatalf("trade components = %+v", tr)
	}
	if math.Abs(tr.NetReturnBps-496.1) > 1e-6 || math.Abs(tr.NetReturnPct-4.961) > 1e-6 {
		t.Fatalf("trade net = %v bps / %v%%", tr.NetReturnBps, tr.NetReturnPct)
	}
	daily := res.PerName[0].Daily
	if len(daily) != 4 {
		t.Fatalf("daily = %d", len(daily))
	}
	want := []float64{0, 0.024925, 0.024685, 0}
	for i, w := range want {
		if math.Abs(daily[i].Return-w) > 1e-9 {
			t.Fatalf("day %d return = %.9f, want %.9f", i, daily[i].Return, w)
		}
	}
	sum := 0.0
	for _, d := range daily {
		sum += d.Return
	}
	if math.Abs(sum-tr.NetReturnPct/100) > 1e-9 {
		t.Fatalf("daily sum %.9f != trade net %.9f", sum, tr.NetReturnPct/100)
	}
	met := res.PerName[0].Metrics
	if met.Days != 4 || met.Trades != 1 || math.Abs(met.TotalReturnPct-4.961) > 1e-6 {
		t.Fatalf("metrics = %+v", met)
	}
	if met.HitRatePct == nil || *met.HitRatePct != 100 || met.AvgHoldingDays == nil || *met.AvgHoldingDays != 1 {
		t.Fatalf("trade metrics = %+v", met)
	}
	if met.WorstMonthPct == nil || math.Abs(*met.WorstMonthPct-4.961) > 1e-6 {
		t.Fatalf("worst month = %v", met.WorstMonthPct)
	}
	if res.Basket.Trades != 1 || res.Window.Days != 4 || res.Window.Start != "2026-01-01" || res.Window.End != "2026-01-04" {
		t.Fatalf("basket/window = %+v / %+v", res.Basket, res.Window)
	}
	if len(res.Monthly) != 1 || res.Monthly[0].Month != "2026-01" || math.Abs(res.Monthly[0].ReturnPct-4.961) > 1e-6 {
		t.Fatalf("monthly = %+v", res.Monthly)
	}
	if len(res.MissingData) == 0 || !strings.Contains(strings.Join(res.MissingData, " "), "Token-pool history is only 4 aligned days") {
		t.Fatalf("missing history note = %v", res.MissingData)
	}
}

func TestBacktestExitReasonsFundingFlipBasisBlowoutEndOfWindow(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	// Funding flip: constant prices, positive funding until Jan 5 then strongly negative.
	tb, pb := makeBars(start, 15,
		func(int) (float64, float64) { return 100, 100 },
		func(int) (float64, float64) { return 100, 100 })
	turn := time.Date(2026, 1, 5, 1, 0, 0, 0, time.UTC)
	funding := hourlyFundingRange(start.Add(-35*24*time.Hour), start.Add(16*24*time.Hour), func(t time.Time) float64 {
		if t.Before(turn) {
			return 0.00001
		}
		return -0.00002
	})
	rules := DefaultRules()
	rules.MaxHoldingDays = 30
	flip := SymbolMarketData{Symbol: "NVDA", Token: "NVDAc", PerpCoin: "xyz:NVDA", TokenBars: tb, PerpBars: pb, Funding: funding, TokenCostBps: 4.5}
	res, err := RunBacktest([]SymbolMarketData{flip}, nil, BacktestOptions{Rules: rules})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Trades) != 1 || res.Trades[0].ExitReason != "funding_flip" || res.Trades[0].ExitDate != "2026-01-08" {
		t.Fatalf("funding flip trades = %+v", res.Trades)
	}
	if res.Trades[0].ExitFunding7d == nil || *res.Trades[0].ExitFunding7d >= 0 {
		t.Fatalf("exit funding7d = %v", res.Trades[0].ExitFunding7d)
	}

	// Basis blowout: token close 10% above perp close on Jan 2 -> exit Jan 3.
	tb2, pb2 := makeBars(start, 5,
		func(i int) (float64, float64) {
			return []float64{100, 100, 110, 110, 110}[i], []float64{100, 105, 110, 110, 110}[i]
		},
		func(i int) (float64, float64) {
			return []float64{100, 100, 100, 100, 100}[i], []float64{100, 100, 100, 100, 100}[i]
		})
	// Above, day1 token close 105 vs perp close 100 = 500 bps > 300 -> exit day2.
	posFund := hourlyFundingRange(start.Add(-35*24*time.Hour), start.Add(6*24*time.Hour), func(time.Time) float64 { return 0.00001 })
	blow := SymbolMarketData{Symbol: "GOOGL", Token: "GOOGLc", PerpCoin: "xyz:GOOGL", TokenBars: tb2, PerpBars: pb2, Funding: posFund, TokenCostBps: 5.0}
	res2, err := RunBacktest([]SymbolMarketData{blow}, nil, BacktestOptions{Rules: rules})
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Trades) != 1 || res2.Trades[0].ExitReason != "basis_blowout" || res2.Trades[0].ExitDate != "2026-01-03" {
		t.Fatalf("basis blowout trades = %+v", res2.Trades)
	}

	// End of window: constant prices, positive funding, position open at end.
	tb3, pb3 := makeBars(start, 5,
		func(int) (float64, float64) { return 100, 100 },
		func(int) (float64, float64) { return 100, 100 })
	end := SymbolMarketData{Symbol: "MU", Token: "MUc", PerpCoin: "xyz:MU", TokenBars: tb3, PerpBars: pb3, Funding: posFund, TokenCostBps: 6.0}
	res3, err := RunBacktest([]SymbolMarketData{end}, nil, BacktestOptions{Rules: rules})
	if err != nil {
		t.Fatal(err)
	}
	if len(res3.Trades) != 1 || res3.Trades[0].ExitReason != "end_of_window" || res3.Trades[0].ExitDate != "2026-01-05" || res3.Trades[0].HoldingDays != 4 {
		t.Fatalf("end-of-window trades = %+v", res3.Trades)
	}
}

func TestBacktestBasketStabilityCorrelationCapacity(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	days := 60
	// Two names with equal token/perp returns (basis ~0), different volatility.
	mk := func(sym, token string, amp float64, tokenDepth, perpDepth float64) SymbolMarketData {
		var tokenPx, perpPx float64 = 100, 100
		var tb, pb []DailyBar
		for i := 0; i < days; i++ {
			t := start.AddDate(0, 0, i).Unix()
			to := tokenPx
			po := perpPx
			if i > 0 {
				r := amp
				if i%2 == 1 {
					r = -amp
				}
				tokenPx *= 1 + r
				perpPx *= 1 + r
			}
			tb = append(tb, DailyBar{T: t, Open: to, Close: tokenPx, High: math.Max(to, tokenPx), Low: math.Min(to, tokenPx)})
			pb = append(pb, DailyBar{T: t, Open: po, Close: perpPx, High: math.Max(po, perpPx), Low: math.Min(po, perpPx)})
		}
		return SymbolMarketData{
			Symbol: sym, Token: token, PerpCoin: "xyz:" + sym, PriceSource: "token_pool",
			TokenBars: tb, PerpBars: pb,
			Funding:      hourlyFundingRange(start.Add(-35*24*time.Hour), start.Add(time.Duration(days+1)*24*time.Hour), func(time.Time) float64 { return 0.00001 }),
			TokenCostBps: 4.5, TokenDepthUSD: fp(tokenDepth), PerpDepthUSD: fp(perpDepth),
		}
	}
	mA := mk("NVDA", "NVDAc", 0.005, 200000, 500000)
	mB := mk("GOOGL", "GOOGLc", 0.002, 150000, 100000)
	// Benchmark with 60 daily bars.
	var bmBars []DailyBar
	for i := 0; i < days; i++ {
		t := start.AddDate(0, 0, i).Unix()
		px := 100 * math.Pow(1.001, float64(i))
		bmBars = append(bmBars, DailyBar{T: t, Open: px, Close: px * 1.0005, High: px * 1.001, Low: px})
	}
	bm := []BenchmarkData{{Name: "SPY", Source: "fixture", Bars: bmBars}, {Name: "^GSPC", Source: "fixture", Bars: bmBars}}
	rules := DefaultRules()
	rules.MaxHoldingDays = 10
	res, err := RunBacktest([]SymbolMarketData{mA, mB}, bm, BacktestOptions{Rules: rules, NotionalUSD: 500})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.PerName) != 2 || len(res.Window.PerSymbol) != 2 {
		t.Fatalf("per-name = %d", len(res.PerName))
	}
	if res.Window.Days != days || res.Window.Start != "2026-01-01" || res.Window.End != "2026-03-01" {
		t.Fatalf("window = %+v", res.Window)
	}
	if res.Basket.Trades < 2 || res.Trades == nil {
		t.Fatalf("basket trades = %d", res.Basket.Trades)
	}
	// Earliest trade must start after the first day (signal from day 0 close, executed day 1 open).
	for _, tr := range res.Trades {
		if tr.EntryDate == "2026-01-01" {
			t.Fatalf("look-ahead: entered on first bar close date: %+v", tr)
		}
		if tr.ExitReason != "max_holding_days" && tr.ExitReason != "end_of_window" && tr.ExitReason != "basis_blowout" && tr.ExitReason != "funding_flip" && tr.ExitReason != "funding_missing" {
			t.Fatalf("unexpected exit reason %q", tr.ExitReason)
		}
	}
	if res.Basket.HitRatePct == nil || *res.Basket.HitRatePct != 100 {
		t.Fatalf("basket hit rate = %v (all funding-positive equal-return trades should win)", res.Basket.HitRatePct)
	}
	if res.Basket.AvgHoldingDays == nil || *res.Basket.AvgHoldingDays < 9 || *res.Basket.AvgHoldingDays > 11 {
		t.Fatalf("avg holding = %v", res.Basket.AvgHoldingDays)
	}
	if res.Basket.TurnoverX == nil || *res.Basket.TurnoverX <= 0 {
		t.Fatalf("turnover = %v", res.Basket.TurnoverX)
	}
	if len(res.Monthly) < 2 {
		t.Fatalf("monthly = %+v", res.Monthly)
	}
	monthSum := 0.0
	for _, mo := range res.Monthly {
		monthSum += mo.ReturnPct
	}
	if math.Abs(monthSum-res.Basket.TotalReturnPct) > 1e-3 {
		t.Fatalf("monthly sum %.4f != total %.4f", monthSum, res.Basket.TotalReturnPct)
	}
	if len(res.Correlations) != 2 || res.Correlations[0].Name != "SPY" || res.Correlations[0].Points < 30 || res.Correlations[0].Correlation == nil {
		t.Fatalf("correlations = %+v", res.Correlations)
	}
	if res.Stability.FirstHalf.Days != days/2 || res.Stability.SecondHalf.Days != days-days/2 || res.Stability.SplitDate != "2026-01-31" {
		t.Fatalf("stability halves = %+v / %s", res.Stability, res.Stability.SplitDate)
	}
	if len(res.Stability.FirstHalfRanks) != 2 || len(res.Stability.SecondHalfRanks) != 2 || res.Stability.RankSpearman == nil {
		t.Fatalf("rank stability = %+v", res.Stability)
	}
	if res.Capacity.CapacityUSD == nil || *res.Capacity.CapacityUSD != 300000 || res.Capacity.LimitedBy != "token" {
		t.Fatalf("capacity = %+v", res.Capacity)
	}
	if res.Capacity.PerNameUSD["NVDA"] != 200000 || res.Capacity.PerNameUSD["GOOGL"] != 100000 {
		t.Fatalf("per-name capacity = %+v", res.Capacity.PerNameUSD)
	}
	if len(res.Costs) != 2 || res.Costs[0].TokenRoundTripBps != 4.5 || res.Costs[1].TokenRoundTripBps != 4.5 {
		t.Fatalf("costs = %+v", res.Costs)
	}
	if len(res.EntryRules) == 0 || len(res.ExitRules) != 3 || len(res.Assumptions) == 0 || res.CapitalModel == "" {
		t.Fatalf("metadata missing: entry=%v exit=%v assump=%v", res.EntryRules, res.ExitRules, res.Assumptions)
	}
}

func TestCloseToCloseProxyBarsAlignUTC(t *testing.T) {
	start := time.Date(2026, 1, 2, 14, 30, 0, 0, time.UTC) // Yahoo daily stamp at session open
	bars := []DailyBar{
		{T: start.Unix(), Open: 100, High: 101, Low: 99, Close: 100.5},
		{T: start.AddDate(0, 0, 1).Unix(), Open: 101, High: 103, Low: 100, Close: 102},
		{T: start.AddDate(0, 0, 2).Unix(), Open: 102, High: 104, Low: 101, Close: 103},
	}
	got := closeToCloseBars(bars)
	if len(got) != 3 {
		t.Fatalf("bars = %d", len(got))
	}
	if got[0].T != time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC).Unix() || got[0].Open != got[0].Close {
		t.Fatalf("first bar = %+v", got[0])
	}
	if got[1].Open != got[0].Close || got[1].Close != 102 || got[2].Open != 102 || got[2].Close != 103 {
		t.Fatalf("proxy bars = %+v", got)
	}
}
