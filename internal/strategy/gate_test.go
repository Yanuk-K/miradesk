package strategy

import (
	"strings"
	"testing"
)

func gateStrategy() *Strategy {
	return &Strategy{
		Version:      "1",
		StrategyID:   "gate-test",
		PrincipalUSD: 100,
		RootNodeIDs:  []string{"g1"},
		Nodes: []Node{
			{NodeID: "c1", Type: "CONDITION", Condition: &Condition{
				Watch:  Watch{Venue: "POLYMARKET", MarketID: "m1", OutcomeToken: "YES", TokenID: "t1"},
				Signal: SigProbability, Trigger: "CROSS_ABOVE", Threshold: 0.55,
			}},
			{NodeID: "c2", Type: "CONDITION", Condition: &Condition{
				Watch:  Watch{Venue: "POLYMARKET", MarketID: "m2", OutcomeToken: "YES", TokenID: "t2"},
				Signal: SigProbability, Trigger: "CROSS_ABOVE", Threshold: 0.60,
			}},
			{NodeID: "g1", Type: NodeGate, Gate: &GateSpec{Op: "AND", Inputs: []string{"c1", "c2"}}},
			{NodeID: "a1", Type: "ACTION", Action: &Action{ActionType: ActBuy, AllocationPct: ptr(100),
				Target: Target{Venue: "POLYMARKET", Market: &MarketRef{MarketID: "m1", OutcomeToken: "YES", TokenID: "t1"}}}},
		},
		DecisionGroups: []DecisionGroup{{GroupID: "grp", ConditionNodeID: "g1", ActionNodeIDs: []string{"a1"}, Mode: "SINGLE"}},
	}
}

func TestAGateRootIsValid(t *testing.T) {
	s := gateStrategy()
	if r := Validate(s); !r.Valid {
		t.Fatalf("a valid gate strategy was refused: %v", r.Errors)
	}
}

func TestAGateRefusesWhatItCannotJoin(t *testing.T) {
	cases := map[string]func(*Strategy){
		"an action as an input": func(s *Strategy) { s.Nodes[2].Gate.Inputs = []string{"c1", "a1"} },
		"a missing input":       func(s *Strategy) { s.Nodes[2].Gate.Inputs = []string{"c1", "nope"} },
		"no inputs":             func(s *Strategy) { s.Nodes[2].Gate.Inputs = nil },
		"an unknown op":         func(s *Strategy) { s.Nodes[2].Gate.Op = "XOR" },
		"a latched OR":          func(s *Strategy) { s.Nodes[2].Gate.Op = "OR"; s.Nodes[2].Gate.Mode = "LATCHED" },
		"a gate with no spec":   func(s *Strategy) { s.Nodes[2].Gate = nil },
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			s := gateStrategy()
			breakIt(s)
			if r := Validate(s); r.Valid {
				t.Fatal("the gate was accepted")
			}
		})
	}
}

// The picture must say which join it is: AND and OR look alike otherwise.
func TestMermaidDrawsAGateAndEveryRoot(t *testing.T) {
	s := gateStrategy()
	s.RootNodeIDs = []string{"g1", "c2"}
	got := s.Mermaid()
	for _, want := range []string{`g1{{"AND"}}`, "class g1 root", "class c2 root", "classDef root"} {
		if !strings.Contains(got, want) {
			t.Errorf("the diagram is missing %q:\n%s", want, got)
		}
	}
}

func TestADescriptionNamesTheJoin(t *testing.T) {
	s := gateStrategy()
	text := Describe(s, nil)
	if !strings.Contains(strings.ToUpper(text), "WHEN") || !strings.Contains(text, " and ") {
		t.Fatalf("the flow does not read as a join:\n%s", text)
	}
	plain := Plain(s, nil)
	if !strings.Contains(plain, "when") {
		t.Fatalf("the plain description says nothing about the gate:\n%s", plain)
	}
}

// A legacy document is unaffected: one root, no gate, same reads.
func TestALegacyRootStillReads(t *testing.T) {
	s := gateStrategy()
	s.RootNodeIDs = nil
	s.RootNodeID = "c1"
	s.Nodes = s.Nodes[:2]
	s.DecisionGroups[0].ConditionNodeID = "c1"
	if got := s.Roots(); len(got) != 1 || got[0] != "c1" {
		t.Fatalf("Roots() = %v", got)
	}
	if !strings.Contains(Describe(s, nil), "WHEN") {
		t.Fatal("a legacy root lost its flow")
	}
}
