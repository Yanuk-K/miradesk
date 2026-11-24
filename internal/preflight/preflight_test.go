package preflight

import (
	"math"
	"strings"
	"testing"
	"time"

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
	exitChecks(add, leg, "buy", strategy.VenueHyperliquid)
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
