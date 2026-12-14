package strategy

import (
	"strings"
	"testing"
)

// The picture must carry the distinction that matters: an either/or group is
// one condition choosing among actions, and an AND is not.
func TestMermaidDrawsAnEitherOrGroup(t *testing.T) {
	s := &Strategy{
		RootNodeID: "c1",
		Nodes: []Node{
			{NodeID: "c1", Type: "CONDITION", Condition: &Condition{
				Watch: Watch{Venue: "polymarket", TokenID: "111"}, Signal: "IMPLIED_PROBABILITY",
				Trigger: "CROSS_ABOVE", Threshold: 0.42,
			}},
			{NodeID: "a1", Type: "ACTION", Action: &Action{ActionType: "buy", AllocationPct: ptr(60.0),
				Target: Target{Venue: "polymarket", Market: &MarketRef{OutcomeToken: "yes"}}}},
			{NodeID: "a2", Type: "ACTION", Action: &Action{ActionType: "hold"}},
		},
		DecisionGroups: []DecisionGroup{{GroupID: "g1", ConditionNodeID: "c1", ActionNodeIDs: []string{"a1", "a2"}, Mode: "SINGLE"}},
	}

	got := s.Mermaid()
	for _, want := range []string{
		"flowchart TD",
		"subgraph g1",
		"SINGLE",
		`c1{{"IMPLIED_PROBABILITY CROSS_ABOVE 0.42<br/>polymarket<br/>111"}}`,
		`a1["BUY 60% polymarket YES"]`,
		`a2["HOLD"]`,
		"c1 -.->|either/or| a1",
		"class c1 root",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the diagram is missing %q:\n%s", want, got)
		}
	}
	// A group draws its own links, so no separate edge is invented for it.
	if strings.Contains(got, "c1 --> a1") {
		t.Errorf("a plain edge appeared where the group link belongs:\n%s", got)
	}
}

// A document edge wins over the group's dotted link: one arrow per relationship.
func TestMermaidPrefersADeclaredEdge(t *testing.T) {
	s := &Strategy{
		RootNodeID: "c1",
		Nodes: []Node{
			{NodeID: "c1", Type: "CONDITION", Condition: &Condition{Signal: "PRICE", Trigger: "CROSS_BELOW", Threshold: 0.3}},
			{NodeID: "a1", Type: "ACTION", Action: &Action{ActionType: "sell"}},
		},
		Edges:          []Edge{{EdgeID: "e1", FromNodeID: "c1", ToNodeID: "a1"}},
		DecisionGroups: []DecisionGroup{{GroupID: "g1", ConditionNodeID: "c1", ActionNodeIDs: []string{"a1"}, Mode: "SINGLE"}},
	}
	got := s.Mermaid()
	if strings.Contains(got, "either/or") {
		t.Errorf("a dotted group link was drawn over a real edge:\n%s", got)
	}
	if !strings.Contains(got, "c1 --> a1") {
		t.Errorf("the declared edge is missing:\n%s", got)
	}
}

// A key Mermaid would reject is escaped rather than breaking the whole diagram.
func TestMermaidEscapesHostileKeys(t *testing.T) {
	s := &Strategy{
		RootNodeID: "c-1",
		Nodes:      []Node{{NodeID: "c-1", Type: "CONDITION", Condition: &Condition{Signal: "TIME", Trigger: "CROSS_ABOVE", Threshold: 1}}},
	}
	got := s.Mermaid()
	if strings.Contains(got, "c-1{") {
		t.Fatalf("a hyphenated id was emitted verbatim:\n%s", got)
	}
	if !strings.Contains(got, "class ") || !strings.Contains(got, "root") {
		t.Fatalf("the root styling is missing:\n%s", got)
	}
}

func TestMermaidSaysWhenThereIsNothingToDraw(t *testing.T) {
	if got := (&Strategy{}).Mermaid(); !strings.Contains(got, "no nodes") {
		t.Fatalf("got %q", got)
	}
}

func ptr(f float64) *float64 { return &f }
