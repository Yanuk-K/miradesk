package backtest

import (
	"math"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/strategy"
)

func ohlc(token, venue string, start time.Time, step time.Duration, rows ...[3]float64) *Series {
	s := &Series{Venue: venue, Token: token, Label: token}
	for i, r := range rows {
		s.T = append(s.T, start.Add(time.Duration(i)*step).Unix())
		s.Low = append(s.Low, r[0])
		s.High = append(s.High, r[1])
		s.Close = append(s.Close, r[2])
		s.Open = append(s.Open, r[2])
	}
	return s
}

// Root BUY fills at the close of bar 0, but liquidation is then checked
// against bar 0's low, which happened BEFORE the entry.
func TestRegressionLiquidationOnPreEntryLow(t *testing.T) {
	s := compile(t, strategy.Spec{Name: "lev", PrincipalUSD: 100, Legs: []strategy.LegSpec{{
		Venue: "hyperliquid", Market: "ETH", Outcome: "LONG", Leverage: 20,
	}}})
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := Data{Series: map[string]*Series{"hl:ETH": ohlc("hl:ETH", "HYPERLIQUID", start, time.Hour,
		[3]float64{2800, 3000, 3000}, // bar 0 (closed at t0): low 2800 before we buy at 3000
		[3]float64{2995, 3010, 3005},
		[3]float64{3000, 3020, 3010},
	)}}
	r, err := Run(s, d, noCost(start, start.Add(5*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("liquidations=%d final=%v events=%+v", r.Metrics.Liquidations, r.Metrics.FinalEquity, r.Events)
	if r.Metrics.Liquidations > 0 {
		t.Errorf("liquidated by pre-entry low; final equity %v (expected ~ 100 + 20*100*(10/3000) = 106.67)", r.Metrics.FinalEquity)
	}
}

// Intrabar SL touch: fires but closes at bar close, not at the trigger level.
func TestRegressionIntrabarFillUsesClose(t *testing.T) {
	s := compile(t, strategy.Spec{Name: "sl", PrincipalUSD: 100, Legs: []strategy.LegSpec{{
		Venue: "hyperliquid", Market: "ETH", Outcome: "LONG", Leverage: 1,
		TakeProfits: []strategy.ExitSpec{{Threshold: 3300}},
	}}})
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := Data{Series: map[string]*Series{"hl:ETH": ohlc("hl:ETH", "HYPERLIQUID", start, time.Hour,
		[3]float64{3000, 3000, 3000},
		[3]float64{2990, 3310, 3010}, // high touches TP 3300, closes 3010
		[3]float64{3000, 3020, 3010},
	)}}
	r, err := Run(s, d, noCost(start, start.Add(5*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("final=%v trades=%+v", r.Metrics.FinalEquity, r.Trades)
	if math.Abs(r.Metrics.FinalEquity-110) > 0.01 {
		t.Errorf("TP touched at 3300 intrabar but filled at %v; equity %v want 110", r.Trades[len(r.Trades)-1].Price, r.Metrics.FinalEquity)
	}
}

// Window ends before the market resolved: settle() still pays the final price.
func TestRegressionSettleLookahead(t *testing.T) {
	s := compile(t, strategy.Spec{Name: "pm", PrincipalUSD: 100, Legs: []strategy.LegSpec{{
		Venue: "polymarket", Market: "q", Outcome: "YES",
	}}})
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := Data{
		Series: map[string]*Series{"yes": series("yes", "POLYMARKET", start, time.Hour, 0.40, 0.41, 0.42)},
		Meta:   map[string]*MarketMeta{"1": {Resolved: true, ResolvedAt: start.Add(30 * 24 * time.Hour).Unix(), FinalPrice: map[string]float64{"yes": 1}}},
	}
	r, err := Run(s, d, noCost(start, start.Add(3*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("final=%v", r.Metrics.FinalEquity)
	if r.Metrics.FinalEquity > 106 {
		t.Errorf("settled at resolution price 30 days after window end: equity %v want 105 (250 * 0.42)", r.Metrics.FinalEquity)
	}
}

func p100(f float64) *float64 { return &f }

// Same HOLD reached from two different races: second execution reuses the
// raceKey, so its cash is never parked/fired (vanishes from equity).
func TestRegressionSharedActionLosesCash(t *testing.T) {
	w := strategy.Watch{Venue: "POLYMARKET", MarketID: "1", OutcomeToken: "YES", TokenID: "yes"}
	cond := func(id string, lvl int, th float64) strategy.Node {
		return strategy.Node{NodeID: id, Type: "CONDITION", Level: lvl, Condition: &strategy.Condition{Watch: w, Signal: strategy.SigProbability, Trigger: "CROSS_ABOVE", Threshold: th}}
	}
	act := func(id, typ string, lvl int, a float64) strategy.Node {
		return strategy.Node{NodeID: id, Type: "ACTION", Level: lvl, Action: &strategy.Action{ActionType: typ, AllocationPct: p100(a)}}
	}
	s := &strategy.Strategy{Version: "1", StrategyID: "x", PrincipalUSD: 100, RootNodeID: "R",
		Nodes: []strategy.Node{cond("R", 0, 0.01), act("H1", "HOLD", 0, 50), act("H2", "HOLD", 0, 50),
			cond("cA", 1, 0.5), cond("cB", 1, 0.6), act("H3", "HOLD", 1, 100), cond("cC", 2, 0.99), act("W", "MOVE_TO_WALLET", 2, 100)},
		Edges: []strategy.Edge{{EdgeID: "e1", FromNodeID: "H1", ToNodeID: "cA"}, {EdgeID: "e2", FromNodeID: "H2", ToNodeID: "cB"}, {EdgeID: "e3", FromNodeID: "H3", ToNodeID: "cC"}},
		DecisionGroups: []strategy.DecisionGroup{
			{GroupID: "g0", ConditionNodeID: "R", ActionNodeIDs: []string{"H1", "H2"}, Level: 0, Mode: "SPLIT_100"},
			{GroupID: "gA", ConditionNodeID: "cA", ActionNodeIDs: []string{"H3"}, Level: 1, Mode: "SINGLE"},
			{GroupID: "gB", ConditionNodeID: "cB", ActionNodeIDs: []string{"H3"}, Level: 1, Mode: "SINGLE"},
			{GroupID: "gC", ConditionNodeID: "cC", ActionNodeIDs: []string{"W"}, Level: 2, Mode: "SINGLE"},
		}}
	if r := strategy.Validate(s); !r.Valid {
		t.Fatalf("invalid: %v", r.Errors)
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := Data{Series: map[string]*Series{"yes": series("yes", "POLYMARKET", start, time.Hour, 0.4, 0.55, 0.65, 0.7)}}
	r, err := Run(s, d, noCost(start, start.Add(5*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("final=%v events=%+v", r.Metrics.FinalEquity, r.Events)
	if r.Metrics.FinalEquity != 100 {
		t.Errorf("no trades, but equity %v != 100", r.Metrics.FinalEquity)
	}
}

// Stop-loss above the liquidation price is hit first in the same bar, but
// checkLiquidations runs before step(), so the whole margin is lost.
func TestRegressionLiquidationBeatsStop(t *testing.T) {
	s := compile(t, strategy.Spec{Name: "lev", PrincipalUSD: 100, Legs: []strategy.LegSpec{{
		Venue: "hyperliquid", Market: "ETH", Outcome: "LONG", Leverage: 10,
		StopLoss: &strategy.ExitSpec{Threshold: 2900},
	}}})
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := Data{Series: map[string]*Series{"hl:ETH": ohlc("hl:ETH", "HYPERLIQUID", start, time.Hour,
		[3]float64{3000, 3000, 3000},
		[3]float64{2650, 3000, 2950}, // falls through the 2900 stop to 2650 and recovers
		[3]float64{2900, 3000, 2950},
	)}}
	r, err := Run(s, d, noCost(start, start.Add(5*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("liq=%d final=%v events=%+v", r.Metrics.Liquidations, r.Metrics.FinalEquity, r.Events)
	if r.Metrics.Liquidations > 0 {
		t.Errorf("liquidated (equity %v) although the 2900 stop (equity ~66.7) triggers first on the way down", r.Metrics.FinalEquity)
	}
}

func TestRegressionDoubleSettle(t *testing.T) {
	s := compile(t, strategy.Spec{Name: "pm", PrincipalUSD: 100, Legs: []strategy.LegSpec{{Venue: "polymarket", Market: "q", Outcome: "YES"}}})
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := Data{
		Series: map[string]*Series{"yes": series("yes", "POLYMARKET", start, time.Hour, 0.40, 0.41, 0.42)},
		Meta: map[string]*MarketMeta{
			"1":         {Resolved: true, ResolvedAt: start.Unix(), FinalPrice: map[string]float64{"yes": 1, "no": 0}},
			"some-slug": {Resolved: true, ResolvedAt: start.Unix(), FinalPrice: map[string]float64{"yes": 1, "no": 0}},
		},
	}
	r, _ := Run(s, d, noCost(start, start.Add(3*time.Hour)))
	t.Logf("final=%v", r.Metrics.FinalEquity)
	if r.Metrics.FinalEquity != 250 {
		t.Errorf("double settlement, equity %v want 250", r.Metrics.FinalEquity)
	}
}

// A bar that touches both the take-profit and the stop resolves to the stop
// (intrabar order is unknown; assume the worse outcome).
func TestRegressionSameBarTPAndStopPrefersStop(t *testing.T) {
	s := compile(t, strategy.Spec{Name: "both", PrincipalUSD: 100, Legs: []strategy.LegSpec{{
		Venue: "hyperliquid", Market: "ETH", Outcome: "LONG", Leverage: 1,
		TakeProfits: []strategy.ExitSpec{{Threshold: 3300}}, StopLoss: &strategy.ExitSpec{Threshold: 2900},
	}}})
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := Data{Series: map[string]*Series{"hl:ETH": ohlc("hl:ETH", "HYPERLIQUID", start, time.Hour,
		[3]float64{3000, 3000, 3000},
		[3]float64{2890, 3310, 3000},
		[3]float64{3000, 3400, 3350},
	)}}
	r, err := Run(s, d, noCost(start, start.Add(5*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(r.Metrics.FinalEquity-96.67) > 0.01 {
		t.Errorf("equity %v, want 96.67 (stopped at 2900)", r.Metrics.FinalEquity)
	}
}

// A run whose position is still open at the end has no realized result, however
// far the mark has moved. The +21.84% backtest that started this work was one
// unclosed taker fill reported as a result.
func TestOpenPositionIsMarkedNotRealized(t *testing.T) {
	s := compile(t, strategy.Spec{Name: "open", PrincipalUSD: 100, Legs: []strategy.LegSpec{{
		Venue: "polymarket", Market: "q", Outcome: "YES",
	}}})
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	// Flat: nothing fires a take-profit, so the position is genuinely still open
	// at the end of the window and the run has nothing realized to report.
	d := Data{Series: map[string]*Series{"yes": ohlc("yes", "POLYMARKET", start, time.Hour,
		[3]float64{0.5, 0.5, 0.5},
		[3]float64{0.5, 0.5, 0.5},
		[3]float64{0.5, 0.5, 0.5},
	)}}
	r, err := Run(s, d, noCost(start, start.Add(5*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	m := r.Metrics
	if m.ClosedTrades != 0 {
		t.Fatalf("closed trades %d, want 0", m.ClosedTrades)
	}
	if m.RealizedPnLUSD != 0 {
		t.Fatalf("an open position realized %v", m.RealizedPnLUSD)
	}
	if m.Sharpe != 0 {
		t.Fatalf("Sharle %v reported without a closed trade", m.Sharpe)
	}
	t.Logf("metrics: %+v", m)
	if m.MarkToMarketUSD != 0 {
		t.Fatalf("a flat market moved the mark by %v", m.MarkToMarketUSD)
	}
}
