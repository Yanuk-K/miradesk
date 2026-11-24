package strategy

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

type fakeResolver struct{}

func (fakeResolver) ResolveMarket(_ context.Context, venue, market, outcome string) (*ResolvedMarket, error) {
	switch venue {
	case VenuePolymarket:
		tok := "111"
		if strings.EqualFold(outcome, "NO") {
			tok = "222"
		}
		return &ResolvedMarket{Venue: venue, MarketID: "561974", TokenID: tok, Outcome: strings.ToUpper(outcome), Label: "Will X happen?", Price: 0.42}, nil
	case VenueHyperliquid:
		return &ResolvedMarket{Venue: venue, MarketID: "hl:ETH", TokenID: "hl:ETH", Outcome: strings.ToUpper(outcome), Label: "ETH", Price: 3000, MaxLeverage: 25}, nil
	case VenueBaseStocks:
		return &ResolvedMarket{Venue: venue, MarketID: "0xb2000000000000000000001e800a7f5189430cD0", TokenID: "0xb2000000000000000000001e800a7f5189430cD0", Outcome: "LONG", Label: "TSLAc", Price: 400}, nil
	}
	return nil, nil
}

func mustCompile(t *testing.T, spec Spec) *Strategy {
	t.Helper()
	s, _, err := Compile(context.Background(), spec, fakeResolver{})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	r := Validate(s)
	if !r.Valid {
		b, _ := json.MarshalIndent(s, "", " ")
		t.Fatalf("compiled strategy invalid: %v\n%s", r.Errors, b)
	}
	return s
}

func TestCompileTPSL(t *testing.T) {
	s := mustCompile(t, Spec{Name: "PM tp sl", PrincipalUSD: 50, Legs: []LegSpec{{
		Venue: "polymarket", Market: "x", Outcome: "YES",
		TakeProfits: []ExitSpec{{Threshold: 0.6}}, StopLoss: &ExitSpec{Threshold: 0.35},
	}}})
	if s.Nodes[0].Action.ActionType != ActBuy || s.RootNodeID != s.Nodes[0].NodeID {
		t.Fatalf("root should be the BUY")
	}
	if got := len(s.Next(s.RootNodeID)); got != 2 {
		t.Fatalf("BUY should race 2 exits, got %d", got)
	}
}

func TestZeroStopIsNotManufactured(t *testing.T) {
	// A zero-threshold Polymarket stop used to become p/2 silently. It now
	// emits no stop at all: the author must supply a level or omit the stop.
	s := mustCompile(t, Spec{Name: "no stop", PrincipalUSD: 50, Legs: []LegSpec{{
		Venue: "polymarket", Market: "x", Outcome: "YES",
		StopLoss: &ExitSpec{Threshold: 0},
	}}})
	if got := len(s.Next(s.RootNodeID)); got != 0 {
		t.Fatalf("zero stop manufactured %d exit condition(s)", got)
	}
	if len(s.Nodes) != 1 || s.Nodes[0].Action == nil || s.Nodes[0].Action.ActionType != ActBuy {
		t.Fatalf("expected a bare BUY, got %+v", s.Nodes)
	}

	// The old rule is still available, but only when explicitly asked for.
	s = mustCompile(t, Spec{Name: "auto stop", PrincipalUSD: 50, Legs: []LegSpec{{
		Venue: "polymarket", Market: "x", Outcome: "YES",
		StopLoss: &ExitSpec{Threshold: 0, AutoFloor: true},
	}}})
	next := s.Next(s.RootNodeID)
	if len(next) != 1 {
		t.Fatalf("opt-in stop should emit one condition, got %d", len(next))
	}
	if got := s.NodeMap()[next[0]].Condition.Threshold; got != 0.21 { // 0.42 / 2
		t.Fatalf("opt-in floor stop = %v, want 0.21", got)
	}
}

func TestCompileLadderPerpWithGate(t *testing.T) {
	s := mustCompile(t, Spec{Name: "eth short on pm", PrincipalUSD: 200,
		EntryConditions: []CondSpec{{Venue: "polymarket", Market: "x", Outcome: "YES", Signal: "probability", Op: "above", Threshold: 70}},
		Legs: []LegSpec{{Venue: "hl", Market: "ETH", Outcome: "SHORT", Leverage: 40,
			TakeProfits: []ExitSpec{{Threshold: 2800, ClosePct: 50}, {Threshold: 2600}},
			StopLoss:    &ExitSpec{Threshold: 3200}}},
	})
	nm := s.NodeMap()
	if nm[s.RootNodeID].Type != "CONDITION" {
		t.Fatal("root should be the gate condition")
	}
	if nm[s.RootNodeID].Condition.Threshold != 0.7 {
		t.Fatalf("percent threshold should normalize to 0.7, got %v", nm[s.RootNodeID].Condition.Threshold)
	}
	var buy *Node
	for i := range s.Nodes {
		if s.Nodes[i].Action != nil && s.Nodes[i].Action.ActionType == ActBuy {
			buy = &s.Nodes[i]
		}
	}
	if buy.Action.Target.Leverage != 25 {
		t.Fatalf("leverage should clamp to max 25, got %d", buy.Action.Target.Leverage)
	}
	// SHORT: take-profit triggers below, stop above.
	for _, c := range s.Next(buy.NodeID) {
		cond := nm[c].Condition
		if cond.Threshold == 2800 && cond.Trigger != "CROSS_BELOW" {
			t.Fatal("short TP must be CROSS_BELOW")
		}
		if cond.Threshold == 3200 && cond.Trigger != "CROSS_ABOVE" {
			t.Fatal("short SL must be CROSS_ABOVE")
		}
	}
	if !strings.Contains(Describe(s, nil), "race") {
		t.Fatal("description should mention the exit race")
	}
}

func TestCompileMultiLeg(t *testing.T) {
	s := mustCompile(t, Spec{Name: "hedge", PrincipalUSD: 100, Legs: []LegSpec{
		{Venue: "polymarket", Market: "x", Outcome: "NO", AllocationPct: 60},
		{Venue: "stocks", Market: "TSLA", Outcome: "LONG", AllocationPct: 40, StopLoss: &ExitSpec{Threshold: 350}},
	}})
	g := s.GroupFor(s.RootNodeID)
	if g == nil || g.Mode != "SPLIT_100" || len(g.ActionNodeIDs) != 2 {
		t.Fatalf("expected SPLIT_100 root group, got %+v", g)
	}
}

func TestValidateCatchesFootguns(t *testing.T) {
	raw := `{"version":"1.1.0","strategy_id":"bad","initial_principal_usd":10,"root_node_id":"a",
	 "nodes":[
	  {"node_id":"a","type":"ACTION","level":0,"action":{"action_type":"BUY_MARKET_OUTCOME","allocation_pct":100,
	    "target":{"venue":"POLYMARKET","market":{"market_id":"0xabc","outcome_token":"YES","token_id":"1"}}}},
	  {"node_id":"c","type":"CONDITION","level":1,"condition":{"watch":{"venue":"POLYMARKET","market_id":"1","outcome_token":"YES","token_id":"1"},"signal":"ROI_PCT","trigger":"CROSS_ABOVE","threshold":20}},
	  {"node_id":"x","type":"ACTION","level":1,"action":{"action_type":"MOVE_TO_WALLET","target":{}}}],
	 "edges":[{"edge_id":"e","from_node_id":"a","to_node_id":"c"}],
	 "decision_groups":[{"group_id":"g","condition_node_id":"c","action_node_ids":["x"],"level":1,"mode":"SINGLE"}]}`
	s, err := Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	r := Validate(s)
	if r.Valid {
		t.Fatal("expected errors")
	}
	joined := strings.Join(r.Errors, "\n")
	for _, want := range []string{"allocation_pct"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing error about %s in:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "ROI_PCT") {
		t.Errorf("ROI_PCT under a BUY must validate now:\n%s", joined)
	}
	if !strings.Contains(strings.Join(r.Warnings, "\n"), "Gamma numeric id") {
		t.Errorf("expected warning about non-numeric Polymarket market_id: %v", r.Warnings)
	}
}

func TestValidateRejectsCycleAndUnreachable(t *testing.T) {
	s := &Strategy{Version: Version, StrategyID: "x", PrincipalUSD: 10, RootNodeID: "a",
		Nodes: []Node{
			{NodeID: "a", Type: "ACTION", Action: &Action{ActionType: ActHold, AllocationPct: pct(100)}},
			{NodeID: "orphan", Type: "ACTION", Action: &Action{ActionType: ActHold, AllocationPct: pct(100)}},
		},
		Edges: []Edge{}, DecisionGroups: []DecisionGroup{}}
	r := Validate(s)
	if r.Valid || !strings.Contains(strings.Join(r.Errors, " "), "unreachable") {
		t.Fatalf("expected unreachable error, got %v", r.Errors)
	}
}

func TestCompileEntryLadderBranchesAndThesisExit(t *testing.T) {
	// Entry ladder: buy ETH in 3 tiers as it drops, each tier with a stop.
	s := mustCompile(t, Spec{Name: "eth dip ladder", PrincipalUSD: 300, Legs: []LegSpec{{
		Venue: "hl", Market: "ETH", Outcome: "LONG", Leverage: 2,
		EntryTiers: []EntryTier{{Op: "below", Threshold: 2900, Pct: 50}, {Op: "below", Threshold: 2700, Pct: 30}, {Op: "below", Threshold: 2500, Pct: 20}},
		StopLoss:   &ExitSpec{Threshold: 2300},
	}}})
	buys := 0
	for _, f := range EstimateCapital(s) {
		if s.NodeMap()[f.NodeID].Action.ActionType == ActBuy {
			buys++
			if f.CapitalUSD < 59 || f.CapitalUSD > 151 {
				t.Errorf("tier capital %v out of expected 60..150", f.CapitalUSD)
			}
		}
	}
	if buys != 3 {
		t.Fatalf("want 3 tier buys, got %d", buys)
	}

	// Either/or: Fed-cut odds > 60% -> buy YES; < 30% -> short ETH instead.
	s = mustCompile(t, Spec{Name: "either", PrincipalUSD: 100, Branches: []Branch{
		{When: CondSpec{Venue: "polymarket", Market: "x", Outcome: "YES", Signal: "probability", Op: "above", Threshold: 0.6}, Legs: []LegSpec{{Venue: "polymarket", Market: "x", Outcome: "YES"}}},
		{When: CondSpec{Venue: "polymarket", Market: "x", Outcome: "YES", Signal: "probability", Op: "below", Threshold: 0.3}, Legs: []LegSpec{{Venue: "hl", Market: "ETH", Outcome: "SHORT", Leverage: 2}}},
	}})
	if got := len(s.Next(s.RootNodeID)); got != 2 {
		t.Fatalf("root should race 2 branches, got %d", got)
	}

	// Thesis-break exit on another market + auto (floor rule) take-profit.
	s = mustCompile(t, Spec{Name: "thesis", PrincipalUSD: 50, Legs: []LegSpec{{
		Venue: "polymarket", Market: "x", Outcome: "YES",
		TakeProfits: []ExitSpec{{Threshold: 0}},
		ExitWhen:    []CondSpec{{Venue: "hl", Market: "ETH", Signal: "price", Op: "below", Threshold: 2000}},
	}}})
	var autoTP float64
	for _, c := range s.Next(s.RootNodeID) {
		cond := s.NodeMap()[c].Condition
		if cond.Signal == SigProbability {
			autoTP = cond.Threshold
		}
	}
	if autoTP != 0.71 { // price 0.42 -> (0.42+1)/2
		t.Fatalf("auto take-profit = %v, want 0.71", autoTP)
	}
}

func TestThirdsAllocationValidates(t *testing.T) {
	mustCompile(t, Spec{Name: "thirds", PrincipalUSD: 90, Legs: []LegSpec{
		{Venue: "polymarket", Market: "x", Outcome: "YES", AllocationPct: 33.3333},
		{Venue: "hl", Market: "ETH", Outcome: "LONG", AllocationPct: 33.3333},
		{Venue: "stocks", Market: "TSLA", Outcome: "LONG", AllocationPct: 33.3333},
	}})
}

func TestEstimateCapitalFundsChainedBuy(t *testing.T) {
	a := 100.0
	s := &Strategy{PrincipalUSD: 50, RootNodeID: "b1",
		Nodes: []Node{
			{NodeID: "b1", Type: "ACTION", Action: &Action{ActionType: ActBuy, AllocationPct: &a, Target: Target{Venue: VenuePolymarket, Market: &MarketRef{TokenID: "x"}}}},
			{NodeID: "c", Type: "CONDITION", Condition: &Condition{Signal: SigProbability, Trigger: "CROSS_ABOVE", Threshold: 0.5}},
			{NodeID: "b2", Type: "ACTION", Action: &Action{ActionType: ActBuy, AllocationPct: &a, Target: Target{Venue: VenuePolymarket, Market: &MarketRef{TokenID: "y"}}}},
		},
		Edges:          []Edge{{FromNodeID: "b1", ToNodeID: "c"}},
		DecisionGroups: []DecisionGroup{{ConditionNodeID: "c", ActionNodeIDs: []string{"b2"}, Mode: "SINGLE"}},
	}
	got := map[string]float64{}
	for _, f := range EstimateCapital(s) {
		got[f.NodeID] = f.CapitalUSD
	}
	if got["b1"] != 50 || got["b2"] != 50 {
		t.Fatalf("capital = %v; a BUY below a BUY is funded by selling the position", got)
	}
}

func TestValidateAllowsROIPCTUnderBuy(t *testing.T) {
	raw := `{"version":"1.1.0","strategy_id":"roi","initial_principal_usd":10,"root_node_id":"buy",
	 "nodes":[
	  {"node_id":"buy","type":"ACTION","level":0,"action":{"action_type":"BUY_MARKET_OUTCOME","allocation_pct":100,
	    "target":{"venue":"POLYMARKET","market":{"market_id":"1","outcome_token":"YES","token_id":"1"}}}},
	  {"node_id":"tp","type":"CONDITION","level":1,"condition":{"watch":{"venue":"POLYMARKET","market_id":"1","outcome_token":"YES","token_id":"1"},"signal":"ROI_PCT","trigger":"CROSS_ABOVE","threshold":20}},
	  {"node_id":"sell","type":"ACTION","level":1,"action":{"action_type":"SELL_MARKET_OUTCOME","allocation_pct":100,
	    "target":{"venue":"POLYMARKET","market":{"market_id":"1","outcome_token":"YES","token_id":"1"}}}}],
	 "edges":[{"edge_id":"e1","from_node_id":"buy","to_node_id":"tp"}],
	 "decision_groups":[{"group_id":"g","condition_node_id":"tp","action_node_ids":["sell"],"level":1,"mode":"SINGLE"}]}`
	s, err := Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	r := Validate(s)
	if !r.Valid {
		t.Fatalf("ROI_PCT +20 under its BUY should validate: %v", r.Errors)
	}
}

func TestValidateRejectsROIPCTWithoutBuy(t *testing.T) {
	raw := `{"version":"1.1.0","strategy_id":"roi","initial_principal_usd":10,"root_node_id":"tp",
	 "nodes":[
	  {"node_id":"tp","type":"CONDITION","level":0,"condition":{"watch":{"venue":"POLYMARKET","market_id":"1","outcome_token":"YES","token_id":"1"},"signal":"ROI_PCT","trigger":"CROSS_ABOVE","threshold":20}},
	  {"node_id":"sell","type":"ACTION","level":0,"action":{"action_type":"SELL_MARKET_OUTCOME","allocation_pct":100,
	    "target":{"venue":"POLYMARKET","market":{"market_id":"1","outcome_token":"YES","token_id":"1"}}}}],
	 "edges":[],
	 "decision_groups":[{"group_id":"g","condition_node_id":"tp","action_node_ids":["sell"],"level":0,"mode":"SINGLE"}]}`
	s, err := Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	r := Validate(s)
	if r.Valid {
		t.Fatal("ROI_PCT with no BUY above it must be rejected")
	}
	joined := strings.Join(r.Errors, "\n")
	if !strings.Contains(joined, "ROI_PCT") || !strings.Contains(joined, "no BUY above it") {
		t.Fatalf("error must name the missing BUY parent:\n%s", joined)
	}
}
