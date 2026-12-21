package preflight

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/strategy"
	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

func TestWalkUSDAveragesAcrossLevels(t *testing.T) {
	asks := []lvl{{0.40, 10}, {0.50, 10}, {0.60, 100}}
	w := walkUSD(asks, 7) // 4 at 0.40, then 3 at 0.50
	if math.Abs(w.Qty-16) > 1e-9 || w.Worst != 0.50 || w.Unfilled != 0 {
		t.Fatalf("walk = %+v", w)
	}
	if math.Abs(w.Avg-7.0/16) > 1e-9 {
		t.Fatalf("avg = %v", w.Avg)
	}
	thin := walkUSD([]lvl{{0.5, 2}}, 5)
	if math.Abs(thin.Unfilled-4) > 1e-9 {
		t.Fatalf("unfilled = %v, want 4", thin.Unfilled)
	}
}

func TestWalkQtySellsIntoBids(t *testing.T) {
	w := walkQty([]lvl{{0.60, 5}, {0.55, 5}}, 8)
	if math.Abs(w.Avg-(5*0.60+3*0.55)/8) > 1e-9 || w.Unfilled != 0 || w.Worst != 0.55 {
		t.Fatalf("walk = %+v", w)
	}
}

func alloc(v float64) *float64 { return &v }

func TestDescribeExits(t *testing.T) {
	buy := strategy.Node{NodeID: "buy", Type: "ACTION", Action: &strategy.Action{ActionType: strategy.ActBuy, AllocationPct: alloc(100),
		Target: strategy.Target{Venue: strategy.VenueHyperliquid, Leverage: 5, Market: &strategy.MarketRef{MarketID: "hl:ETH", OutcomeToken: "LONG", TokenID: "hl:ETH"}}}}
	tp := strategy.Node{NodeID: "tp", Type: "CONDITION", Condition: &strategy.Condition{Watch: strategy.Watch{Venue: strategy.VenueHyperliquid, TokenID: "hl:ETH"},
		Signal: strategy.SigPriceUSD, Trigger: "CROSS_ABOVE", Threshold: 5000}}
	sell := strategy.Node{NodeID: "sell", Type: "ACTION", Action: &strategy.Action{ActionType: strategy.ActToWallet, AllocationPct: alloc(100)}}
	s := &strategy.Strategy{RootNodeID: "buy", Nodes: []strategy.Node{buy, tp, sell}, Edges: []strategy.Edge{{FromNodeID: "buy", ToNodeID: "tp"}},
		DecisionGroups: []strategy.DecisionGroup{{ConditionNodeID: "tp", ActionNodeIDs: []string{"sell"}}}}
	got := describeExits(s, s.NodeMap(), "buy", "hl:ETH", strategy.VenueHyperliquid, false)
	if got != "take-profit (no stop)" {
		t.Fatalf("exits = %q", got)
	}
	var checks []Check
	add := func(level, code, node, title, detail string) {
		checks = append(checks, Check{Level: level, Code: code})
	}
	leg := &Leg{Label: "ETH-PERP", Exits: got, Leverage: 5}
	exitChecks(add, leg, "buy", strategy.VenueHyperliquid, true, false)
	if len(checks) != 1 || checks[0].Code != "no_stop" || checks[0].Level != Warn {
		t.Fatalf("checks = %+v", checks)
	}
	// A short's stop is a cross above.
	tp.Condition.Trigger = "CROSS_ABOVE"
	if got := describeExits(s, s.NodeMap(), "buy", "hl:ETH", strategy.VenueHyperliquid, true); !strings.HasPrefix(got, "stop") {
		t.Fatalf("short exits = %q", got)
	}
}

func TestFillChecksFlagThinBooks(t *testing.T) {
	var codes []string
	add := func(level, code, node, title, detail string) { codes = append(codes, level+":"+code) }
	leg := &Leg{Label: "Q"}
	fillChecks(add, leg, walk{Qty: 2, Spent: 1, Avg: 0.5, Worst: 0.5, Unfilled: 3}, 0.5, "n")
	if len(codes) != 1 || codes[0] != "fail:book_depth" {
		t.Fatalf("codes = %v", codes)
	}
	codes = nil
	fillChecks(add, &Leg{Label: "Q"}, walk{Qty: 1, Spent: 0.6, Avg: 0.6, Best: 0.51, Worst: 0.62}, 0.5, "n") // 18% past the touch
	if len(codes) != 1 || codes[0] != "fail:slippage" {
		t.Fatalf("codes = %v", codes)
	}
}

func TestCrossingTheSpreadIsNotSlippage(t *testing.T) {
	var codes []string
	add := func(level, code, node, title, detail string) { codes = append(codes, code) }
	fillChecks(add, &Leg{Label: "Q"}, walk{Qty: 10, Spent: 2.8, Avg: 0.28, Best: 0.28, Worst: 0.28}, 0.275, "n")
	if len(codes) != 0 {
		t.Fatalf("a fill at the best ask is not slippage: %v", codes)
	}
}

type checkLog []Check

func (l *checkLog) add(level, code, node, title, detail string) {
	*l = append(*l, Check{Level: level, Code: code, Node: node, Title: title, Detail: detail})
}

func TestMinimumIsLotAware(t *testing.T) {
	// Miramarket #420: $1 at 10x on xyz:XYZ100 (~$30,440, 0.0001 lot) is
	// $10 of notional but floors to 0.0003 = $9.13, which the exchange
	// refuses; the margin that sizes to the minimum is ~$1.22.
	p := hyperliquid.Perp{Coin: "xyz:XYZ100", Dex: "xyz", SzDecimals: 4}
	var l checkLog
	minimumCheck(l.add, "buy", p, 30440, 1, 10)
	if len(l) != 1 || l[0].Code != "minimum" || !strings.Contains(l[0].Detail, "$9.13") || !strings.Contains(l[0].Detail, "$1.22") {
		t.Fatalf("checks = %+v", l)
	}
	l = nil
	minimumCheck(l.add, "buy", p, 30440, 1.22, 10)
	if len(l) != 0 {
		t.Fatalf("$1.22 at 10x should pass: %+v", l)
	}
}

func TestHIP3Checks(t *testing.T) {
	p := hyperliquid.Perp{Coin: "xyz:NVDA", Dex: "xyz", DexName: "XYZ", Category: "stocks", TakerFeeBps: 0.9, GrowthMode: true}
	var l checkLog
	saturday := time.Date(2026, 10, 17, 15, 0, 0, 0, time.UTC)
	hip3Checks(l.add, "buy", p, true, saturday)
	codes := map[string]string{}
	for _, c := range l {
		codes[c.Code] = c.Level
	}
	if codes["oi_cap"] != Fail || codes["hip3"] != Info || codes["market_closed"] != Info {
		t.Fatalf("checks = %+v", l)
	}
	l = nil
	hip3Checks(l.add, "buy", hyperliquid.Perp{Coin: "BTC", Category: "crypto"}, false, saturday)
	if len(l) != 0 {
		t.Fatalf("main-dex coin got %+v", l)
	}
}

func TestUMALegChecks(t *testing.T) {
	pm := &polymarket.Market{TokenIDs: []string{"yes", "no"}, Outcomes: []string{"Yes", "No"}}
	v := &polymarket.Review{State: "proposed", Proposed: "Yes", ProposedIndex: 0, Summary: "Outcome proposed: Yes."}
	for token, code := range map[string]string{"yes": "uma_carry", "no": "uma_against"} {
		var l checkLog
		umaLegChecks(l.add, "buy", "X", pm, v, token)
		if len(l) != 1 || l[0].Code != code {
			t.Errorf("%s: %+v", token, l)
		}
	}
	var l checkLog
	umaLegChecks(l.add, "buy", "X", pm, &polymarket.Review{State: "disputed", Summary: "disputed"}, "yes")
	if len(l) != 1 || l[0].Level != Fail {
		t.Errorf("disputed: %+v", l)
	}
}

func TestPolymarketFeeSourceAndBilling(t *testing.T) {
	// At a 0.25 mid, p(1−p)/p = 0.75, so a side costs 0.75 × rate plus the
	// 0.1% builder fee. Two sides on $100 of notional.
	const notional, sides = 100.0, 2.0
	bill := func(rate float64) float64 { return notional * sides * (rate*0.75 + 0.001) }

	// No market row at all: the schedule could not be read, so the assumed
	// 2.5% applies and the leg says so. It must not bill the 7% cap.
	unreadable := &Leg{NotionalUSD: notional, Mid: 0.25}
	polymarketFee(unreadable, nil, sides)
	if unreadable.FeeSource != feeSourceAssumed {
		t.Fatalf("unreadable market: fee source = %q, want %q", unreadable.FeeSource, feeSourceAssumed)
	}
	if want := bill(0.025); math.Abs(unreadable.FeeUSD-want) > 1e-6 {
		t.Fatalf("unreadable market: fee = %.4f, want %.4f", unreadable.FeeUSD, want)
	}

	// A market row that exists but did not report its schedule is also
	// unknown, not fee-free: a 0 rate would be a lie.
	unknown := &Leg{NotionalUSD: notional, Mid: 0.25}
	polymarketFee(unknown, &polymarket.Market{FeeRate: 0}, sides)
	if unknown.FeeSource != feeSourceAssumed || math.Abs(unknown.FeeUSD-bill(0.025)) > 1e-6 {
		t.Fatalf("market with no schedule: %+v, want assumed %.4f", unknown, bill(0.025))
	}

	// A readable schedule bills its own rate, exactly as before.
	readable := &Leg{NotionalUSD: notional, Mid: 0.25}
	polymarketFee(readable, &polymarket.Market{FeeKnown: true, FeeRate: 0.01, FeeExponent: 1}, sides)
	if readable.FeeSource != feeSourceMarket {
		t.Fatalf("readable market: fee source = %q, want %q", readable.FeeSource, feeSourceMarket)
	}
	if want := bill(0.01); math.Abs(readable.FeeUSD-want) > 1e-6 {
		t.Fatalf("readable market: fee = %.4f, want %.4f", readable.FeeUSD, want)
	}

	// An explicit fee-free schedule is a real answer, not a missing one:
	// only the builder fee is charged, and it still reads "market".
	free := &Leg{NotionalUSD: notional, Mid: 0.25}
	polymarketFee(free, &polymarket.Market{FeeKnown: true}, sides)
	if free.FeeSource != feeSourceMarket || math.Abs(free.FeeUSD-bill(0)) > 1e-6 {
		t.Fatalf("fee-free market: %+v, want market %.4f", free, bill(0))
	}

	// A schedule above the platform cap is clamped, not honoured.
	capped := &Leg{NotionalUSD: notional, Mid: 0.25}
	polymarketFee(capped, &polymarket.Market{FeeKnown: true, FeeRate: 0.10, FeeExponent: 1}, sides)
	if capped.FeeSource != feeSourceMarket {
		t.Fatalf("capped market: fee source = %q, want %q", capped.FeeSource, feeSourceMarket)
	}
	if want := bill(0.07); math.Abs(capped.FeeUSD-want) > 1e-6 {
		t.Fatalf("capped market: fee = %.4f, want %.4f", capped.FeeUSD, want)
	}
	if capped.FeeUSD >= bill(0.10) {
		t.Fatalf("a 10%% schedule was honoured (%.4f), not clamped", capped.FeeUSD)
	}
	// A negative rate is bad data, not a discount.
	negative := &Leg{NotionalUSD: notional, Mid: 0.25}
	polymarketFee(negative, &polymarket.Market{FeeKnown: true, FeeRate: -0.02, FeeExponent: 1}, sides)
	if want := bill(0); math.Abs(negative.FeeUSD-want) > 1e-6 {
		t.Fatalf("negative rate: fee = %.4f, want %.4f", negative.FeeUSD, want)
	}
}

func TestAssumedFeeCheckNamesMarkets(t *testing.T) {
	// Keyed by market id, so two legs on one market count once.
	c := feeAssumedCheck(map[string]string{"m1": "Will A win?", "m2": "Will B win?"})
	if c.Level != Info || c.Code != "fee_assumed" {
		t.Fatalf("check = %+v", c)
	}
	if !strings.Contains(c.Title, "2 market") || !strings.Contains(c.Detail, "Will A win?") || !strings.Contains(c.Detail, "Will B win?") {
		t.Fatalf("check does not name the markets: %+v", c)
	}
	dup := feeAssumedCheck(map[string]string{"m1": "Same market", "m2": "Same market"})
	if !strings.Contains(dup.Title, "2 market") || strings.Count(dup.Detail, "Same market") != 1 {
		t.Fatalf("duplicate labels should count once and print once: %+v", dup)
	}
}

func TestTightStopWarnsWithoutFailing(t *testing.T) {
	var l checkLog
	tightStopChecks(l.add, &Leg{Label: "Q"}, "buy", 0.01, 0.25, 0.21, false)
	if len(l) != 1 || l[0].Code != "tight_stop" || l[0].Level != Warn {
		t.Fatalf("a 4c stop on a 1c book should warn, got %+v", l)
	}
	l = nil
	tightStopChecks(l.add, &Leg{Label: "Q"}, "buy", 0.01, 0.25, 0.13, false)
	if len(l) != 0 {
		t.Fatalf("a 12c stop is outside the 5c band: %+v", l)
	}
	// A 6c book is noise whatever the distance.
	l = nil
	tightStopChecks(l.add, &Leg{Label: "Q"}, "buy", 0.06, 0.25, 0.10, false)
	if len(l) != 1 || l[0].Code != "tight_stop" || l[0].Level != Warn {
		t.Fatalf("a 6c book should warn, got %+v", l)
	}
	// Exactly on the band boundary still warns.
	l = nil
	tightStopChecks(l.add, &Leg{Label: "Q"}, "buy", 0.02, 0.25, 0.20, false)
	if len(l) != 1 {
		t.Fatalf("a stop exactly 5c from mid should warn: %+v", l)
	}
}

func TestStopLevelFindsTheAdverseExit(t *testing.T) {
	buy := strategy.Node{NodeID: "buy", Type: "ACTION", Action: &strategy.Action{ActionType: strategy.ActBuy, AllocationPct: alloc(100),
		Target: strategy.Target{Venue: strategy.VenuePolymarket, Market: &strategy.MarketRef{MarketID: "1", OutcomeToken: "YES", TokenID: "t"}}}}
	tp := strategy.Node{NodeID: "tp", Type: "CONDITION", Condition: &strategy.Condition{Watch: strategy.Watch{Venue: strategy.VenuePolymarket, TokenID: "t"},
		Signal: strategy.SigProbability, Trigger: "CROSS_ABOVE", Threshold: 0.8}}
	sl := strategy.Node{NodeID: "sl", Type: "CONDITION", Condition: &strategy.Condition{Watch: strategy.Watch{Venue: strategy.VenuePolymarket, TokenID: "t"},
		Signal: strategy.SigProbability, Trigger: "CROSS_BELOW", Threshold: 0.2}}
	other := strategy.Node{NodeID: "other", Type: "CONDITION", Condition: &strategy.Condition{Watch: strategy.Watch{Venue: strategy.VenuePolymarket, TokenID: "u"},
		Signal: strategy.SigProbability, Trigger: "CROSS_BELOW", Threshold: 0.1}}
	sell := strategy.Node{NodeID: "sell", Type: "ACTION", Action: &strategy.Action{ActionType: strategy.ActToWallet, AllocationPct: alloc(100)}}
	s := &strategy.Strategy{RootNodeID: "buy", Nodes: []strategy.Node{buy, tp, sl, other, sell},
		Edges: []strategy.Edge{{FromNodeID: "buy", ToNodeID: "tp"}, {FromNodeID: "buy", ToNodeID: "sl"}, {FromNodeID: "buy", ToNodeID: "other"}},
		DecisionGroups: []strategy.DecisionGroup{
			{ConditionNodeID: "tp", ActionNodeIDs: []string{"sell"}},
			{ConditionNodeID: "sl", ActionNodeIDs: []string{"sell"}},
			{ConditionNodeID: "other", ActionNodeIDs: []string{"sell"}},
		}}
	lvl, ok := stopLevel(s, s.NodeMap(), "buy", "t", false)
	if !ok || lvl != 0.2 {
		t.Fatalf("stopLevel = %v, %v; want the leg's own 0.2 stop", lvl, ok)
	}
}

func TestStopLevelIgnoresEntryLadders(t *testing.T) {
	buy := strategy.Node{NodeID: "buy", Type: "ACTION", Action: &strategy.Action{ActionType: strategy.ActBuy, AllocationPct: alloc(100),
		Target: strategy.Target{Venue: strategy.VenuePolymarket, Market: &strategy.MarketRef{MarketID: "1", OutcomeToken: "YES", TokenID: "t"}}}}
	dip := strategy.Node{NodeID: "dip", Type: "CONDITION", Condition: &strategy.Condition{Watch: strategy.Watch{Venue: strategy.VenuePolymarket, TokenID: "t"},
		Signal: strategy.SigProbability, Trigger: "CROSS_BELOW", Threshold: 0.22}}
	buy2 := strategy.Node{NodeID: "buy2", Type: "ACTION", Action: &strategy.Action{ActionType: strategy.ActBuy, AllocationPct: alloc(100),
		Target: strategy.Target{Venue: strategy.VenuePolymarket, Market: &strategy.MarketRef{MarketID: "1", OutcomeToken: "YES", TokenID: "t"}}}}
	s := &strategy.Strategy{RootNodeID: "buy", Nodes: []strategy.Node{buy, dip, buy2},
		Edges:          []strategy.Edge{{FromNodeID: "buy", ToNodeID: "dip"}, {FromNodeID: "buy2", ToNodeID: "dip"}},
		DecisionGroups: []strategy.DecisionGroup{{ConditionNodeID: "dip", ActionNodeIDs: []string{"buy2"}}}}
	if lvl, ok := stopLevel(s, s.NodeMap(), "buy", "t", false); ok {
		t.Fatalf("a dip-buy ladder is not a stop, got %v", lvl)
	}
	// A real stop further down is still found.
	sl := strategy.Node{NodeID: "sl", Type: "CONDITION", Condition: &strategy.Condition{Watch: strategy.Watch{Venue: strategy.VenuePolymarket, TokenID: "t"},
		Signal: strategy.SigProbability, Trigger: "CROSS_BELOW", Threshold: 0.10}}
	sell := strategy.Node{NodeID: "sell", Type: "ACTION", Action: &strategy.Action{ActionType: strategy.ActToWallet, AllocationPct: alloc(100)}}
	s.Nodes = append(s.Nodes, sl, sell)
	s.Edges = append(s.Edges, strategy.Edge{FromNodeID: "buy", ToNodeID: "sl"})
	s.DecisionGroups = append(s.DecisionGroups, strategy.DecisionGroup{ConditionNodeID: "sl", ActionNodeIDs: []string{"sell"}})
	if lvl, ok := stopLevel(s, s.NodeMap(), "buy", "t", false); !ok || lvl != 0.10 {
		t.Fatalf("real stop = %v, %v; want 0.10", lvl, ok)
	}
}

func TestStopLevelIgnoresLaterStageStops(t *testing.T) {
	buy := strategy.Node{NodeID: "buy", Type: "ACTION", Action: &strategy.Action{ActionType: strategy.ActBuy, AllocationPct: alloc(100),
		Target: strategy.Target{Venue: strategy.VenuePolymarket, Market: &strategy.MarketRef{MarketID: "1", OutcomeToken: "YES", TokenID: "t"}}}}
	sl := strategy.Node{NodeID: "sl", Type: "CONDITION", Condition: &strategy.Condition{Watch: strategy.Watch{Venue: strategy.VenuePolymarket, TokenID: "t"},
		Signal: strategy.SigProbability, Trigger: "CROSS_BELOW", Threshold: 0.15}}
	tp := strategy.Node{NodeID: "tp", Type: "CONDITION", Condition: &strategy.Condition{Watch: strategy.Watch{Venue: strategy.VenuePolymarket, TokenID: "t"},
		Signal: strategy.SigProbability, Trigger: "CROSS_ABOVE", Threshold: 0.60}}
	sl2 := strategy.Node{NodeID: "sl2", Type: "CONDITION", Condition: &strategy.Condition{Watch: strategy.Watch{Venue: strategy.VenuePolymarket, TokenID: "t"},
		Signal: strategy.SigProbability, Trigger: "CROSS_BELOW", Threshold: 0.45}}
	sell := strategy.Node{NodeID: "sell", Type: "ACTION", Action: &strategy.Action{ActionType: strategy.ActToWallet, AllocationPct: alloc(100)}}
	hold := strategy.Node{NodeID: "hold", Type: "ACTION", Action: &strategy.Action{ActionType: strategy.ActHold, AllocationPct: alloc(50)}}
	s := &strategy.Strategy{RootNodeID: "buy", Nodes: []strategy.Node{buy, sl, tp, sl2, sell, hold},
		Edges: []strategy.Edge{{FromNodeID: "buy", ToNodeID: "sl"}, {FromNodeID: "buy", ToNodeID: "tp"}, {FromNodeID: "hold", ToNodeID: "sl2"}},
		DecisionGroups: []strategy.DecisionGroup{
			{ConditionNodeID: "sl", ActionNodeIDs: []string{"sell"}},
			{ConditionNodeID: "tp", ActionNodeIDs: []string{"sell", "hold"}},
			{ConditionNodeID: "sl2", ActionNodeIDs: []string{"sell"}},
		}}
	if lvl, ok := stopLevel(s, s.NodeMap(), "buy", "t", false); !ok || lvl != 0.15 {
		t.Fatalf("initial stop = %v, %v; a raised later-stage stop (0.45) must not be attributed to the BUY", lvl, ok)
	}
}

func TestTightStopIgnoresAnAlreadyCrossedStop(t *testing.T) {
	var l checkLog
	tightStopChecks(l.add, &Leg{Label: "Q"}, "buy", 0.01, 0.25, 0.30, false)
	if len(l) != 0 {
		t.Fatalf("a stop above mid is the already-true check's job: %+v", l)
	}
}

// pmBuyGraph is one directional Polymarket BUY with, optionally, an ROI
// take-profit race under it.
func pmBuyGraph(withTP bool) *strategy.Strategy {
	a := alloc(100)
	buy := strategy.Node{NodeID: "buy", Type: "ACTION", Level: 0,
		Action: &strategy.Action{ActionType: strategy.ActBuy, AllocationPct: a,
			Target: strategy.Target{Venue: strategy.VenuePolymarket,
				Market: &strategy.MarketRef{MarketID: "1", OutcomeToken: "YES", TokenID: "t", CurrentPrice: 0.25}}}}
	s := &strategy.Strategy{Version: strategy.Version, StrategyID: "s", PrincipalUSD: 100, RootNodeID: "buy", Nodes: []strategy.Node{buy}}
	if !withTP {
		return s
	}
	tp := strategy.Node{NodeID: "tp", Type: "CONDITION", Level: 1,
		Condition: &strategy.Condition{Watch: strategy.Watch{Venue: strategy.VenuePolymarket, MarketID: "1", OutcomeToken: "YES", TokenID: "t"},
			Signal: strategy.SigROI, Trigger: "CROSS_ABOVE", Threshold: 25}}
	exit := strategy.Node{NodeID: "exit", Type: "ACTION", Level: 1,
		Action: &strategy.Action{ActionType: strategy.ActToWallet, AllocationPct: alloc(100)}}
	s.Nodes = append(s.Nodes, tp, exit)
	s.Edges = append(s.Edges, strategy.Edge{EdgeID: "e1", FromNodeID: "buy", ToNodeID: "tp"})
	s.DecisionGroups = append(s.DecisionGroups, strategy.DecisionGroup{GroupID: "g1", ConditionNodeID: "tp", ActionNodeIDs: []string{"exit"}, Level: 1, Mode: "SINGLE"})
	return s
}

func codesOf(rep *Report) map[string]string {
	out := map[string]string{}
	for _, c := range rep.Checks {
		out[c.Code] = c.Level
	}
	return out
}

// A directional BUY with no take-profit is a blocking pre-flight failure, not
// a warning: nothing else about the graph can stop a winner round-tripping.
func TestNoTakeProfitFailsDirectionalLeg(t *testing.T) {
	rep := Run(t.Context(), pmBuyGraph(false), "s", nil, Inputs{Markets: &markets.Hub{}})
	if got := codesOf(rep)["no_take_profit"]; got != Fail {
		t.Fatalf("directional BUY without a take-profit = %q, want fail; checks %+v", got, rep.Checks)
	}
	if rep.Verdict != Fail {
		t.Fatalf("verdict = %q, want fail", rep.Verdict)
	}

	rep = Run(t.Context(), pmBuyGraph(true), "s", nil, Inputs{Markets: &markets.Hub{}})
	if got, ok := codesOf(rep)["no_take_profit"]; ok {
		t.Fatalf("a take-profit must satisfy the gate, got %q", got)
	}
	for _, c := range rep.Checks {
		if c.Level == Fail {
			t.Fatalf("a take-protected leg should not fail: %+v", c)
		}
	}
}

// A basket leg is held to settlement by design: closing one leg early
// unhedges the trade, so the gate must not demand a take-profit there.
func TestNoTakeProfitExemptsSettlementBasket(t *testing.T) {
	spec := strategy.Spec{Name: "basket", PrincipalUSD: 100, Legs: []strategy.LegSpec{
		{Venue: "polymarket", Market: "a", Outcome: "YES", AllocationPct: 50, HoldToResolution: true},
		{Venue: "polymarket", Market: "b", Outcome: "YES", AllocationPct: 50, HoldToResolution: true},
	}}
	s, _, err := strategy.Compile(t.Context(), spec, fixedPrice{0.25})
	if err != nil {
		t.Fatal(err)
	}
	rep := Run(t.Context(), s, "basket", nil, Inputs{Markets: &markets.Hub{}})
	if got, ok := codesOf(rep)["no_take_profit"]; ok {
		t.Fatalf("hold_to_resolution basket leg failed the take-profit gate (%q): %+v", got, rep.Checks)
	}
	if rep.Verdict == Fail {
		t.Fatalf("a settlement basket should not fail pre-flight: %+v", rep.Checks)
	}
}

// fixedPrice resolves every Polymarket market at one price.
type fixedPrice struct{ price float64 }

func (f fixedPrice) ResolveMarket(_ context.Context, venue, market, outcome string) (*strategy.ResolvedMarket, error) {
	return &strategy.ResolvedMarket{Venue: venue, MarketID: market, TokenID: "tok-" + market,
		Outcome: strings.ToUpper(outcome), Label: market, Price: f.price}, nil
}

// A graph compiled at a price with no headroom keeps its exemption after the
// market moves: the compile-time price is part of the graph.
func TestNoTakeProfitExemptsCompiledNoHeadroom(t *testing.T) {
	s := pmBuyGraph(false)
	s.Nodes[0].Action.Target.Market.CurrentPrice = 0.92
	rep := Run(t.Context(), s, "s", nil, Inputs{Markets: &markets.Hub{}})
	if got, ok := codesOf(rep)["no_take_profit"]; ok {
		t.Fatalf("a graph compiled at 0.92 has no headroom and must be exempt, got %q", got)
	}
}

func compilePreflight(t *testing.T, spec strategy.Spec) *strategy.Strategy {
	t.Helper()
	s, _, err := strategy.Compile(t.Context(), spec, fixedPrice{0.25})
	if err != nil {
		t.Fatalf("compile %q: %v", spec.Name, err)
	}
	return s
}

// EnforceShape refuses a plain directional bracket (including a single leg
// with a cross-market thesis-break exit) but allows genuine single-leg
// conditional strategies: entry gate, GATE join, branches, limit_price maker.
func TestShapeGateTable(t *testing.T) {
	cond := strategy.CondSpec{Venue: "polymarket", Market: "gate", Outcome: "YES", Signal: "probability", Op: "above", Threshold: 0.55}
	cases := []struct {
		name     string
		spec     strategy.Spec
		wantFail bool
	}{
		{
			name: "plain bracket is rejected",
			spec: strategy.Spec{Name: "bracket", PrincipalUSD: 100, Legs: []strategy.LegSpec{
				{Venue: "polymarket", Market: "1", Outcome: "YES"}}},
			wantFail: true,
		},
		{
			name: "single-leg entry condition passes",
			spec: strategy.Spec{Name: "entry-cond", PrincipalUSD: 100, EntryConditions: []strategy.CondSpec{cond},
				Legs: []strategy.LegSpec{{Venue: "polymarket", Market: "1", Outcome: "YES"}}},
		},
		{
			name: "single-leg GATE entry_join passes",
			spec: strategy.Spec{Name: "gate", PrincipalUSD: 100,
				EntryJoin: &strategy.JoinSpec{Op: "all", When: []strategy.CondSpec{cond,
					{Venue: "polymarket", Market: "gate2", Outcome: "YES", Signal: "probability", Op: "above", Threshold: 0.6}}},
				Legs: []strategy.LegSpec{{Venue: "polymarket", Market: "1", Outcome: "YES"}}},
		},
		{
			name: "single-leg branches pass",
			spec: strategy.Spec{Name: "branches", PrincipalUSD: 100, Branches: []strategy.Branch{
				{When: cond, Legs: []strategy.LegSpec{{Venue: "polymarket", Market: "1", Outcome: "YES"}}}}},
		},
		{
			name: "single-leg limit_price maker passes",
			spec: strategy.Spec{Name: "limit", PrincipalUSD: 100, Legs: []strategy.LegSpec{
				{Venue: "polymarket", Market: "1", Outcome: "YES", LimitPrice: 0.22}}},
		},
	}
	in := Inputs{Markets: &markets.Hub{}, EnforceShape: true}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := compilePreflight(t, c.spec)
			rep := Run(t.Context(), s, c.spec.Name, nil, in)
			got := codesOf(rep)["shape"]
			if c.wantFail {
				if got != Fail || rep.Verdict != Fail {
					t.Fatalf("plain bracket shape = %q verdict %q, want fail; checks %+v", got, rep.Verdict, rep.Checks)
				}
				return
			}
			if got == Fail {
				t.Fatalf("genuine single-leg conditional strategy must pass the shape gate: %+v", rep.Checks)
			}
			if rep.Verdict == Fail {
				t.Fatalf("conditional strategy should not fail pre-flight: %+v", rep.Checks)
			}
		})
	}

	// A single leg with a cross-market thesis-break exit is still a bracket.
	brk := pmBuyGraph(true)
	brk.Nodes = append(brk.Nodes, strategy.Node{NodeID: "brk", Type: "CONDITION", Level: 1,
		Condition: &strategy.Condition{Watch: strategy.Watch{Venue: strategy.VenuePolymarket, MarketID: "2", OutcomeToken: "YES", TokenID: "t2"},
			Signal: strategy.SigProbability, Trigger: "CROSS_BELOW", Threshold: 0.2}})
	brk.Edges = append(brk.Edges, strategy.Edge{EdgeID: "e2", FromNodeID: "buy", ToNodeID: "brk"})
	brk.DecisionGroups = append(brk.DecisionGroups, strategy.DecisionGroup{GroupID: "g2", ConditionNodeID: "brk", ActionNodeIDs: []string{"exit"}, Level: 1, Mode: "SINGLE"})
	if got := codesOf(Run(t.Context(), brk, "s", nil, in))["shape"]; got != Fail {
		t.Fatalf("single-leg thesis break shape = %q, want fail", got)
	}
	// A second leg on another market (multi-rung) passes the shape gate.
	twoLeg := pmBuyGraph(true)
	twoLeg.Nodes = append(twoLeg.Nodes, strategy.Node{NodeID: "buy2", Type: "ACTION", Level: 0,
		Action: &strategy.Action{ActionType: "BUY_MARKET_OUTCOME", Target: strategy.Target{Venue: strategy.VenuePolymarket,
			Market: &strategy.MarketRef{MarketID: "512346", OutcomeToken: "YES", TokenID: "t2"}}}})
	if got := codesOf(Run(t.Context(), twoLeg, "s", nil, in))["shape"]; got != "" {
		t.Fatalf("two-leg strategy must pass the shape gate, got %q", got)
	}
	// Without the agent-facing enforcement the library verdict is unchanged.
	if got := codesOf(Run(t.Context(), pmBuyGraph(true), "s", nil, Inputs{Markets: &markets.Hub{}}))["shape"]; got != "" {
		t.Fatalf("EnforceShape=false must not fail shape, got %q", got)
	}
}

type preflightRedirect struct{ target *url.URL }

func (r preflightRedirect) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.URL.Scheme, req.URL.Host = r.target.Scheme, r.target.Host
	return http.DefaultTransport.RoundTrip(req)
}

// An already-true root entry gate fires the moment the strategy starts, so
// under EnforceShape it is a blocking failure; the same graph with the shape
// gate off keeps the advisory warning.
func TestEnforceShapeFailsAlreadyTrueRootEntryGate(t *testing.T) {
	end := time.Now().Add(15 * 24 * time.Hour).UTC().Format(time.RFC3339)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/markets"):
			fmt.Fprintf(w, `[{"id":"777","question":"Will ETH touch $4,000?","conditionId":"0xabc",`+
				`"outcomes":"[\"Yes\",\"No\"]","outcomePrices":"[\"0.80\",\"0.20\"]","clobTokenIds":"[\"yes777\",\"no777\"]",`+
				`"endDate":%q,"active":true,"closed":false,"negRisk":false,"liquidity":"10000","volume":"10000",`+
				`"bestBid":"0.79","bestAsk":"0.81"}]`, end)
		case strings.HasSuffix(r.URL.Path, "/book"):
			fmt.Fprint(w, `{"bids":[{"price":"0.79","size":"1000"}],"asks":[{"price":"0.81","size":"1000"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	h := httpx.New()
	h.HTTP().Transport = preflightRedirect{u}

	s := &strategy.Strategy{Version: strategy.Version, StrategyID: "gate", PrincipalUSD: 100, RootNodeID: "gate",
		Nodes: []strategy.Node{
			{NodeID: "gate", Type: "CONDITION", Level: 0, Condition: &strategy.Condition{
				Watch:  strategy.Watch{Venue: strategy.VenuePolymarket, MarketID: "777", OutcomeToken: "YES", TokenID: "yes777"},
				Signal: strategy.SigProbability, Trigger: "CROSS_ABOVE", Threshold: 0.60}},
			{NodeID: "buy", Type: "ACTION", Level: 0, Action: &strategy.Action{ActionType: strategy.ActBuy, AllocationPct: alloc(100),
				Target: strategy.Target{Venue: strategy.VenuePolymarket,
					Market: &strategy.MarketRef{MarketID: "777", OutcomeToken: "YES", TokenID: "yes777", CurrentPrice: 0.80}}}},
			{NodeID: "tp", Type: "CONDITION", Level: 1, Condition: &strategy.Condition{
				Watch:  strategy.Watch{Venue: strategy.VenuePolymarket, MarketID: "777", OutcomeToken: "YES", TokenID: "yes777"},
				Signal: strategy.SigROI, Trigger: "CROSS_ABOVE", Threshold: 25}},
			{NodeID: "exit", Type: "ACTION", Level: 1, Action: &strategy.Action{ActionType: strategy.ActToWallet, AllocationPct: alloc(100)}},
		},
		Edges: []strategy.Edge{{EdgeID: "e1", FromNodeID: "buy", ToNodeID: "tp"}},
		DecisionGroups: []strategy.DecisionGroup{
			{GroupID: "g1", ConditionNodeID: "gate", ActionNodeIDs: []string{"buy"}, Level: 0, Mode: "SINGLE"},
			{GroupID: "g2", ConditionNodeID: "tp", ActionNodeIDs: []string{"exit"}, Level: 1, Mode: "SINGLE"},
		}}
	hub := &markets.Hub{PM: polymarket.New(h)}
	rep := Run(t.Context(), s, "already-true-gate", nil, Inputs{Markets: hub, EnforceShape: true})
	if got := codesOf(rep)["already_true"]; got != Fail {
		t.Fatalf("already-true root entry gate = %q, want fail; checks %+v", got, rep.Checks)
	}
	if got := codesOf(rep)["shape"]; got == Fail {
		t.Fatalf("a single-leg conditional strategy must not also fail shape: %+v", rep.Checks)
	}
	if rep.Verdict != Fail {
		t.Fatalf("verdict = %q, want fail", rep.Verdict)
	}
	advisory := Run(t.Context(), s, "already-true-gate", nil, Inputs{Markets: hub})
	if got := codesOf(advisory)["already_true"]; got != Warn {
		t.Fatalf("EnforceShape=false keeps already_true as a warning, got %q", got)
	}
}
