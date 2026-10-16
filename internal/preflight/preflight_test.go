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
