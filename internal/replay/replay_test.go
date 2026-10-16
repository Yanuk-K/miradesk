package replay

import (
	"math"
	"testing"

	"github.com/Yanuk-K/miradesk/internal/backtest"
	"github.com/Yanuk-K/miradesk/internal/runs"
	"github.com/Yanuk-K/miradesk/internal/strategy"
)

func TestOrderNodesFollowsTheGraph(t *testing.T) {
	a := 100.0
	s := &strategy.Strategy{RootNodeID: "buy",
		Nodes: []strategy.Node{
			{NodeID: "exit", Type: "ACTION", Action: &strategy.Action{ActionType: strategy.ActToWallet, AllocationPct: &a}},
			{NodeID: "tp", Type: "CONDITION", Condition: &strategy.Condition{Signal: strategy.SigProbability, Trigger: "CROSS_ABOVE", Threshold: 0.6}},
			{NodeID: "buy", Type: "ACTION", Action: &strategy.Action{ActionType: strategy.ActBuy, AllocationPct: &a}},
			{NodeID: "orphan", Type: "CONDITION", Condition: &strategy.Condition{}},
		},
		Edges:          []strategy.Edge{{FromNodeID: "buy", ToNodeID: "tp"}},
		DecisionGroups: []strategy.DecisionGroup{{ConditionNodeID: "tp", ActionNodeIDs: []string{"exit"}}},
	}
	var ids []string
	for _, n := range orderNodes(s) {
		ids = append(ids, n.NodeID)
	}
	want := []string{"buy", "tp", "exit", "orphan"}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("order = %v, want %v", ids, want)
		}
	}
}

func TestLegDiffsMarksOpenReplayPositions(t *testing.T) {
	an := &runs.Analysis{Legs: []runs.Leg{{Label: "Q · Yes", Token: "tok", Venue: "polymarket", PnLUSD: -0.10, EntryPrice: 0.40, ExitPrice: 0.38}}}
	bt := &backtest.Result{
		Trades: []backtest.Trade{{Market: "Q [Yes]", Side: "BUY YES", Qty: 10, Price: 0.40, Fee: 0.05}},
		Equity: []backtest.Point{{T: 100}},
	}
	data := backtest.Data{Series: map[string]*backtest.Series{"tok": {Label: "Q [Yes]", T: []int64{50, 100}, Close: []float64{0.40, 0.45}}}}
	legs := legDiffs(an, bt, data)
	if len(legs) != 1 {
		t.Fatalf("legs = %+v", legs)
	}
	// −0.05 fee + 10 × (0.45 − 0.40) = 0.45
	if math.Abs(legs[0].ReplayPnL-0.45) > 1e-9 || math.Abs(legs[0].DeltaUSD-(-0.55)) > 1e-9 {
		t.Fatalf("leg = %+v", legs[0])
	}
}
