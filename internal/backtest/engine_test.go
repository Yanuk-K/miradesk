package backtest

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/strategy"
)

type res struct{}

func (res) ResolveMarket(_ context.Context, venue, market, outcome string) (*strategy.ResolvedMarket, error) {
	if venue == strategy.VenueHyperliquid {
		return &strategy.ResolvedMarket{Venue: venue, MarketID: "hl:ETH", TokenID: "hl:ETH", Outcome: strings.ToUpper(outcome), Label: "ETH", MaxLeverage: 25}, nil
	}
	return &strategy.ResolvedMarket{Venue: venue, MarketID: "1", TokenID: "yes", Outcome: "YES", Label: "Q", Price: 0.4}, nil
}

func series(token, venue string, start time.Time, step time.Duration, closes ...float64) *Series {
	s := &Series{Venue: venue, Token: token, Label: token}
	for i, c := range closes {
		s.T = append(s.T, start.Add(time.Duration(i)*step).Unix())
		s.Close = append(s.Close, c)
	}
	return s
}

func compile(t *testing.T, spec strategy.Spec) *strategy.Strategy {
	t.Helper()
	s, _, err := strategy.Compile(context.Background(), spec, res{})
	if err != nil {
		t.Fatal(err)
	}
	if r := strategy.Validate(s); !r.Valid {
		t.Fatal(r.Errors)
	}
	return s
}

func noCost(start, end time.Time) Params {
	return Params{Start: start, End: end,
		FeeBps:      map[string]float64{strategy.VenuePolymarket: 0, strategy.VenueHyperliquid: 0, strategy.VenueBaseStocks: 0},
		SlippageBps: map[string]float64{strategy.VenuePolymarket: 0, strategy.VenueHyperliquid: 0, strategy.VenueBaseStocks: 0}}
}

func TestTakeProfitWinsRace(t *testing.T) {
	s := compile(t, strategy.Spec{Name: "tp", PrincipalUSD: 100, Legs: []strategy.LegSpec{{
		Venue: "polymarket", Market: "q", Outcome: "YES",
		TakeProfits: []strategy.ExitSpec{{Threshold: 0.6}}, StopLoss: &strategy.ExitSpec{Threshold: 0.3},
	}}})
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := Data{Series: map[string]*Series{"yes": series("yes", "POLYMARKET", start, time.Hour, 0.40, 0.45, 0.55, 0.62, 0.20, 0.10)}}
	r, err := Run(s, d, noCost(start, start.Add(10*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	// bought 250 shares at 0.40, sold at 0.62 => 155; later crash must not matter.
	if math.Abs(r.Metrics.FinalEquity-155) > 0.01 {
		t.Fatalf("final equity = %v, want 155 (events %+v)", r.Metrics.FinalEquity, r.Events)
	}
	if r.Metrics.ConditionsArmed != 0 {
		t.Fatalf("stop-loss should have been cancelled by the TP race win")
	}
}

func TestLadderSplitsPosition(t *testing.T) {
	s := compile(t, strategy.Spec{Name: "ladder", PrincipalUSD: 100, Legs: []strategy.LegSpec{{
		Venue: "polymarket", Market: "q", Outcome: "YES",
		TakeProfits: []strategy.ExitSpec{{Threshold: 0.5, ClosePct: 50}, {Threshold: 0.8}},
	}}})
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := Data{Series: map[string]*Series{"yes": series("yes", "POLYMARKET", start, time.Hour, 0.40, 0.52, 0.60, 0.81)}}
	r, err := Run(s, d, noCost(start, start.Add(5*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	// 250 shares: 125 sold at 0.52 (65) + 125 sold at 0.81 (101.25) = 166.25
	if math.Abs(r.Metrics.FinalEquity-166.25) > 0.01 {
		t.Fatalf("final equity = %v, want 166.25; trades %+v", r.Metrics.FinalEquity, r.Trades)
	}
}

func TestPerpShortStopAndLeverage(t *testing.T) {
	s := compile(t, strategy.Spec{Name: "short", PrincipalUSD: 100, Legs: []strategy.LegSpec{{
		Venue: "hyperliquid", Market: "ETH", Outcome: "SHORT", Leverage: 3,
		StopLoss: &strategy.ExitSpec{Threshold: 3300},
	}}})
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := Data{Series: map[string]*Series{"hl:ETH": series("hl:ETH", "HYPERLIQUID", start, time.Hour, 3000, 3100, 3350, 2000)}}
	r, err := Run(s, d, noCost(start, start.Add(5*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	// notional 300 => 0.1 ETH short from 3000, stopped at close 3350: pnl -35 => 65
	if math.Abs(r.Metrics.FinalEquity-65) > 0.01 {
		t.Fatalf("final equity = %v, want 65; events %+v", r.Metrics.FinalEquity, r.Events)
	}
	if r.Metrics.BenchmarkPct >= 0 == false && r.Metrics.BenchmarkPct < -100 {
		t.Fatalf("bad benchmark %v", r.Metrics.BenchmarkPct)
	}
}

func TestGateNeverFiresKeepsCash(t *testing.T) {
	s := compile(t, strategy.Spec{Name: "gate", PrincipalUSD: 100,
		EntryConditions: []strategy.CondSpec{{Venue: "polymarket", Market: "q", Outcome: "YES", Signal: "probability", Op: "above", Threshold: 0.9}},
		Legs:            []strategy.LegSpec{{Venue: "hyperliquid", Market: "ETH", Outcome: "LONG", Leverage: 2}},
	})
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := Data{Series: map[string]*Series{
		"yes":    series("yes", "POLYMARKET", start, time.Hour, 0.4, 0.5, 0.6),
		"hl:ETH": series("hl:ETH", "HYPERLIQUID", start, time.Hour, 3000, 3100, 3200),
	}}
	r, err := Run(s, d, noCost(start, start.Add(3*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if r.Metrics.FinalEquity != 100 || r.Metrics.Trades != 0 {
		t.Fatalf("gate never met: want untouched $100, got %v with %d trades", r.Metrics.FinalEquity, r.Metrics.Trades)
	}
}

func TestEntryLadderAndEitherOr(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	// Ladder 50/50 at 2900 and 2700; price path dips to 2800 then 2600 then recovers to 3000.
	s := compile(t, strategy.Spec{Name: "ladder", PrincipalUSD: 100, Legs: []strategy.LegSpec{{
		Venue: "hyperliquid", Market: "ETH", Outcome: "LONG",
		EntryTiers: []strategy.EntryTier{{Op: "below", Threshold: 2900, Pct: 50}, {Op: "below", Threshold: 2700, Pct: 50}},
	}}})
	d := Data{Series: map[string]*Series{"hl:ETH": series("hl:ETH", "HYPERLIQUID", start, time.Hour, 3000, 2800, 2600, 3000)}}
	r, err := Run(s, d, noCost(start, start.Add(4*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	// 50 @2800 -> 0.017857 ETH, 50 @2600 -> 0.019231 ETH; at 3000: 53.57 + 57.69 = 111.26
	if r.Metrics.Trades != 2 || math.Abs(r.Metrics.FinalEquity-111.26) > 0.02 {
		t.Fatalf("ladder: trades=%d equity=%v events=%+v", r.Metrics.Trades, r.Metrics.FinalEquity, r.Events)
	}

	// Either/or: first branch to fire wins the full principal.
	s = compile(t, strategy.Spec{Name: "either", PrincipalUSD: 100, Branches: []strategy.Branch{
		{When: strategy.CondSpec{Venue: "polymarket", Market: "q", Outcome: "YES", Signal: "probability", Op: "above", Threshold: 0.6}, Legs: []strategy.LegSpec{{Venue: "polymarket", Market: "q", Outcome: "YES"}}},
		{When: strategy.CondSpec{Venue: "polymarket", Market: "q", Outcome: "YES", Signal: "probability", Op: "below", Threshold: 0.3}, Legs: []strategy.LegSpec{{Venue: "hyperliquid", Market: "ETH", Outcome: "SHORT"}}},
	}})
	d = Data{Series: map[string]*Series{
		"yes":    series("yes", "POLYMARKET", start, time.Hour, 0.4, 0.25, 0.7, 0.8),
		"hl:ETH": series("hl:ETH", "HYPERLIQUID", start, time.Hour, 3000, 3000, 2700, 2700),
	}}
	r, err = Run(s, d, noCost(start, start.Add(4*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	// Short branch fires at 0.25 (ETH 3000), YES branch is cancelled; ETH -10% => +10.
	if r.Metrics.Trades != 1 || math.Abs(r.Metrics.FinalEquity-110) > 0.01 {
		t.Fatalf("either/or: trades=%d equity=%v events=%+v", r.Metrics.Trades, r.Metrics.FinalEquity, r.Events)
	}
}

// A BUY below another BUY sells its share of the upstream position and buys
// with the proceeds (the runtime's __autosell), instead of being skipped for
// lack of capital.
func TestChainedBuyRotatesUpstreamPosition(t *testing.T) {
	alloc := 100.0
	s := &strategy.Strategy{Version: strategy.Version, PrincipalUSD: 100, RootNodeID: "buyA",
		Nodes: []strategy.Node{
			{NodeID: "buyA", Type: "ACTION", Action: &strategy.Action{ActionType: strategy.ActBuy, AllocationPct: &alloc,
				Target: strategy.Target{Venue: strategy.VenuePolymarket, Market: &strategy.MarketRef{MarketID: "1", OutcomeToken: "YES", TokenID: "a"}}}},
			{NodeID: "cond", Type: "CONDITION", Level: 1, Condition: &strategy.Condition{Watch: strategy.Watch{Venue: strategy.VenuePolymarket, MarketID: "1", OutcomeToken: "YES", TokenID: "a"},
				Signal: strategy.SigProbability, Trigger: "CROSS_ABOVE", Threshold: 0.5}},
			{NodeID: "buyB", Type: "ACTION", Level: 1, Action: &strategy.Action{ActionType: strategy.ActBuy, AllocationPct: &alloc,
				Target: strategy.Target{Venue: strategy.VenuePolymarket, Market: &strategy.MarketRef{MarketID: "2", OutcomeToken: "YES", TokenID: "b"}}}},
		},
		Edges:          []strategy.Edge{{EdgeID: "e0", FromNodeID: "buyA", ToNodeID: "cond"}},
		DecisionGroups: []strategy.DecisionGroup{{GroupID: "g", ConditionNodeID: "cond", ActionNodeIDs: []string{"buyB"}, Level: 1, Mode: "SINGLE"}},
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := Data{Series: map[string]*Series{
		"a": series("a", "POLYMARKET", start, time.Hour, 0.40, 0.60, 0.60),
		"b": series("b", "POLYMARKET", start, time.Hour, 0.20, 0.20, 0.30),
	}}
	r, err := Run(s, d, noCost(start, start.Add(3*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	// 250 A at 0.40 → sold at 0.60 for 150 → 750 B at 0.20 → marked at 0.30 = 225.
	if math.Abs(r.Metrics.FinalEquity-225) > 0.01 || r.Metrics.SkippedBuys != 0 {
		t.Fatalf("final equity = %v (skipped %d), want 225; trades %+v", r.Metrics.FinalEquity, r.Metrics.SkippedBuys, r.Trades)
	}
	if r.Trades[1].Node != "buyB__autosell" || r.Trades[1].Side != "CLOSE" {
		t.Fatalf("expected the autosell close before buyB, got %+v", r.Trades)
	}
}

// roiGraph is a BUY with an ROI_PCT exit under it, built by hand so the test
// exercises the engine's own handling of the signal (not the compiler's).
func roiGraph(venue, token, outcome string, entry float64, roiPct float64) *strategy.Strategy {
	alloc := 100.0
	buy := strategy.Node{NodeID: "buy", Type: "ACTION", Level: 0,
		Action: &strategy.Action{ActionType: strategy.ActBuy, AllocationPct: &alloc,
			Target: strategy.Target{Venue: venue, Market: &strategy.MarketRef{MarketID: token, OutcomeToken: outcome, TokenID: token, CurrentPrice: entry}}}}
	tp := strategy.Node{NodeID: "tp", Type: "CONDITION", Level: 1,
		Condition: &strategy.Condition{Watch: strategy.Watch{Venue: venue, MarketID: token, OutcomeToken: outcome, TokenID: token},
			Signal: strategy.SigROI, Trigger: "CROSS_ABOVE", Threshold: roiPct}}
	exit := strategy.Node{NodeID: "exit", Type: "ACTION", Level: 1,
		Action: &strategy.Action{ActionType: strategy.ActToWallet, AllocationPct: &alloc}}
	return &strategy.Strategy{Version: strategy.Version, StrategyID: "roi", PrincipalUSD: 100, RootNodeID: "buy",
		Nodes:          []strategy.Node{buy, tp, exit},
		Edges:          []strategy.Edge{{EdgeID: "e1", FromNodeID: "buy", ToNodeID: "tp"}},
		DecisionGroups: []strategy.DecisionGroup{{GroupID: "g1", ConditionNodeID: "tp", ActionNodeIDs: []string{"exit"}, Level: 1, Mode: "SINGLE"}}}
}

// ROI_PCT is read against the position's own cost, so a +25% take-profit on a
// 0.25 entry fills when the market reaches 0.3125, not never (the engine used
// to return false for every bar and ignore the exit).
func TestROITakeProfitFills(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := Data{Series: map[string]*Series{"yes": series("yes", "POLYMARKET", start, time.Hour, 0.25, 0.35, 0.19)}}
	r, err := Run(roiGraph("POLYMARKET", "yes", "YES", 0.25, 25), d, noCost(start, start.Add(3*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	// 400 shares bought at 0.25; the take-profit fires on bar 1 and sells at
	// its 0.35 close, so the crash to 0.19 never touches the equity.
	if math.Abs(r.Metrics.FinalEquity-140) > 0.01 {
		t.Fatalf("final equity = %v, want 140 (trades %+v, events %+v)", r.Metrics.FinalEquity, r.Trades, r.Events)
	}
	var closed bool
	for _, tr := range r.Trades {
		if tr.Side == "CLOSE" {
			closed = true
			if tr.T != start.Add(time.Hour).Unix() {
				t.Fatalf("take-profit closed at %s, want bar 1", tr.Time)
			}
		}
	}
	if !closed {
		t.Fatalf("no take-profit exit: %+v", r.Trades)
	}
}

// The entry bar is never a take-profit bar: a maker fill can land at a print
// price while the same bar closes past the target, and arm() evaluates the new
// condition immediately. Without the guard this exits on the entry bar.
func TestROITakeProfitSkipsEntryBar(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t0 := start.Unix()
	se := series("yes", "POLYMARKET", start, time.Hour, 0.25, 0.35, 0.45, 0.42)
	// A print two seconds into bar 0 fills the resting bid at 0.25; it is
	// applied when bar 1 is stepped, and bar 1 closes at 0.35 (past 0.3125).
	se.Prints = []Print{{T: (t0 + 2) * 1000, Price: 0.25, Size: 1000, Side: SideSell}}
	d := Data{Series: map[string]*Series{"yes": se}}
	p := noCost(start, start.Add(4*time.Hour))
	p.AsOf = start.Add(4 * time.Hour)
	p.FillModel = maker()
	p.MakerQueueAhead = 0
	r, err := Run(roiGraph("POLYMARKET", "yes", "YES", 0.25, 25), d, p)
	if err != nil {
		t.Fatal(err)
	}
	// The take-profit must wait for bar 2 (0.45): firing on bar 1 would sell
	// at 0.35, on data that belongs to the bar that armed it.
	var closes int
	for _, tr := range r.Trades {
		if tr.Side == "CLOSE" {
			closes++
			if tr.T != start.Add(2*time.Hour).Unix() {
				t.Fatalf("take-profit closed at %s, want bar 2", tr.Time)
			}
		}
	}
	if closes != 1 {
		t.Fatalf("want exactly one take-profit exit on bar 2, got %d (%+v)", closes, r.Trades)
	}
	// 400 shares sold at 0.45.
	if math.Abs(r.Metrics.FinalEquity-180) > 0.01 {
		t.Fatalf("final equity = %v, want 180", r.Metrics.FinalEquity)
	}
}

// A short's profit rises as the price falls, so a +20% ROI take-profit has to
// read the price in the opposite direction from a long's.
func TestROITakeProfitOnAShort(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	// The last bar recovers: without the exit the position ends at 2800 and
	// is worth 106.67, so an equity of 123.33 is only possible with the
	// take-profit filled at bar 2's 2300.
	d := Data{Series: map[string]*Series{"hl:ETH": series("hl:ETH", "HYPERLIQUID", start, time.Hour, 3000, 2500, 2300, 2800)}}
	r, err := Run(roiGraph("HYPERLIQUID", "hl:ETH", "SHORT", 3000, 20), d, noCost(start, start.Add(4*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	// $100 of margin at 1x shorts ~0.0333 ETH from 3000. +20% of cost needs
	// the mark at 2400; bar 2's 2300 is through it, so the exit fills there.
	// 100 + 0.03333*(3000-2300) = 123.33.
	if math.Abs(r.Metrics.FinalEquity-123.33) > 0.02 {
		t.Fatalf("final equity = %v, want 123.33 (trades %+v)", r.Metrics.FinalEquity, r.Trades)
	}
}
