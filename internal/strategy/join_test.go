package strategy

import (
	"context"
	"strings"
	"testing"
)

func joinSpec(op string, when ...CondSpec) Spec {
	return Spec{
		Name: "join", PrincipalUSD: 100,
		EntryJoin: &JoinSpec{Op: op, When: when},
		Legs: []LegSpec{{Venue: "polymarket", Market: "m1", Outcome: "YES",
			TakeProfits: []ExitSpec{{Threshold: 0.9}}}},
	}
}

func TestJoinCompilesToAGateRoot(t *testing.T) {
	s, _, err := Compile(context.Background(), joinSpec("all",
		CondSpec{Venue: "polymarket", Market: "a", Outcome: "YES", Signal: "probability", Op: "above", Threshold: 0.55},
		CondSpec{Venue: "polymarket", Market: "b", Outcome: "YES", Signal: "probability", Op: "above", Threshold: 0.60},
	), fakeResolver{})
	if err != nil {
		t.Fatal(err)
	}
	root := s.NodeMap()[s.RootNodeID]
	if root == nil || root.Type != NodeGate || root.Gate == nil {
		t.Fatalf("root is %+v, want a gate", root)
	}
	if root.Gate.Op != "AND" || len(root.Gate.Inputs) != 2 {
		t.Fatalf("gate = %+v", root.Gate)
	}
	for _, in := range root.Gate.Inputs {
		if n := s.NodeMap()[in]; n == nil || n.Type != "CONDITION" {
			t.Fatalf("input %q is not a condition in the document", in)
		}
	}
	if r := Validate(s); !r.Valid {
		t.Fatalf("a compiled join does not validate: %v", r.Errors)
	}
	if !strings.Contains(s.Mermaid(), `{{"AND"}}`) {
		t.Fatalf("the diagram does not show the gate:\n%s", s.Mermaid())
	}
}

func TestJoinAnyCompilesToAnOr(t *testing.T) {
	s, _, err := Compile(context.Background(), joinSpec("any",
		CondSpec{Venue: "polymarket", Market: "a", Outcome: "YES", Signal: "probability", Op: "above", Threshold: 0.7},
		CondSpec{Venue: "polymarket", Market: "b", Outcome: "YES", Signal: "probability", Op: "above", Threshold: 0.7},
	), fakeResolver{})
	if err != nil {
		t.Fatal(err)
	}
	if g := s.NodeMap()[s.RootNodeID].Gate; g == nil || g.Op != "OR" {
		t.Fatalf("gate = %+v, want OR", g)
	}
	if r := Validate(s); !r.Valid {
		t.Fatalf("an OR join does not validate: %v", r.Errors)
	}
}

func TestJoinRefusesWhatTheServerWouldRefuse(t *testing.T) {
	base := []CondSpec{
		{Venue: "polymarket", Market: "a", Outcome: "YES", Signal: "probability", Op: "above", Threshold: 0.5},
		{Venue: "polymarket", Market: "b", Outcome: "YES", Signal: "probability", Op: "above", Threshold: 0.5},
	}
	cases := map[string]func(*Spec){
		"a latched OR":    func(s *Spec) { s.EntryJoin.Op = "any"; s.EntryJoin.Mode = "latched" },
		"an unknown op":   func(s *Spec) { s.EntryJoin.Op = "xor" },
		"an unknown mode": func(s *Spec) { s.EntryJoin.Mode = "sometimes" },
		"no conditions":   func(s *Spec) { s.EntryJoin.When = nil },
		"no legs":         func(s *Spec) { s.Legs = nil },
		"combined with entry_conditions": func(s *Spec) {
			s.EntryConditions = []CondSpec{{Venue: "polymarket", Market: "a", Outcome: "YES", Signal: "probability", Op: "above", Threshold: 0.5}}
		},
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			spec := joinSpec("all", base...)
			breakIt(&spec)
			if _, _, err := Compile(context.Background(), spec, fakeResolver{}); err == nil {
				t.Fatal("the compiler accepted it")
			}
		})
	}
}

// Without entry_join nothing changes: a single condition entry is still a
// condition root, not a one-legged gate.
func TestNoJoinKeepsTheOldShape(t *testing.T) {
	s, _, err := Compile(context.Background(), Spec{
		Name: "plain", PrincipalUSD: 100,
		EntryConditions: []CondSpec{{Venue: "polymarket", Market: "a", Outcome: "YES", Signal: "probability", Op: "above", Threshold: 0.6}},
		Legs:            []LegSpec{{Venue: "polymarket", Market: "m1", Outcome: "YES"}},
	}, fakeResolver{})
	if err != nil {
		t.Fatal(err)
	}
	if n := s.NodeMap()[s.RootNodeID]; n == nil || n.Type != "CONDITION" {
		t.Fatalf("root = %+v, want a condition", n)
	}
}
