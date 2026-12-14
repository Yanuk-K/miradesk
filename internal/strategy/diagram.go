package strategy

import (
	"fmt"
	"strconv"
	"strings"
)

// Mermaid renders the strategy as a Mermaid flowchart: nodes in the order the
// document lists them, edges in the order the execution uses them, decision
// groups as subgraphs. It is a picture of the document, not of a run — nothing
// here is inferred, so a shape that looks wrong in the drawing is wrong in the
// strategy.
//
// The reason to render it at all: an either/or group and an AND read as the
// same arrows when you skim the JSON, and the difference is where the money
// goes.
func (s *Strategy) Mermaid() string {
	if s == nil || len(s.Nodes) == 0 {
		return "flowchart TD\n  empty[\"no nodes\"]"
	}
	var b strings.Builder
	b.WriteString("flowchart TD\n")

	inGroup := map[string]string{}
	for _, g := range s.DecisionGroups {
		inGroup[g.ConditionNodeID] = g.GroupID
		for _, id := range g.ActionNodeIDs {
			inGroup[id] = g.GroupID
		}
	}

	// Groups first, so their children land inside them.
	rendered := map[string]bool{}
	for _, g := range s.DecisionGroups {
		fmt.Fprintf(&b, "  subgraph %s[\"%s · %s\"]\n", id(g.GroupID), escape(g.GroupID), escape(g.Mode))
		b.WriteString("    direction TB\n")
		if n := s.node(g.ConditionNodeID); n != nil {
			b.WriteString("    " + s.mermaidNode(n) + "\n")
			rendered[g.ConditionNodeID] = true
		}
		for _, id := range g.ActionNodeIDs {
			if n := s.node(id); n != nil {
				b.WriteString("    " + s.mermaidNode(n) + "\n")
				rendered[id] = true
			}
		}
		b.WriteString("  end\n")
	}
	for i := range s.Nodes {
		n := &s.Nodes[i]
		if rendered[n.NodeID] {
			continue
		}
		b.WriteString("  " + s.mermaidNode(n) + "\n")
	}

	for _, e := range s.Edges {
		fmt.Fprintf(&b, "  %s --> %s\n", id(e.FromNodeID), id(e.ToNodeID))
	}
	// A group's actions are reachable from its condition even when no edge says
	// so; draw that, labelled, rather than leaving the arrows to imply it.
	for _, g := range s.DecisionGroups {
		for _, to := range g.ActionNodeIDs {
			if !s.hasEdge(g.ConditionNodeID, to) {
				fmt.Fprintf(&b, "  %s -.->|either/or| %s\n", id(g.ConditionNodeID), id(to))
			}
		}
	}

	if roots := s.Roots(); len(roots) > 0 {
		b.WriteString("  classDef root stroke-width:3px\n")
		for _, root := range roots {
			fmt.Fprintf(&b, "  class %s root\n", id(root))
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func (s *Strategy) node(nodeID string) *Node {
	for i := range s.Nodes {
		if s.Nodes[i].NodeID == nodeID {
			return &s.Nodes[i]
		}
	}
	return nil
}

func (s *Strategy) hasEdge(from, to string) bool {
	for _, e := range s.Edges {
		if e.FromNodeID == from && e.ToNodeID == to {
			return true
		}
	}
	return false
}

func (s *Strategy) mermaidNode(n *Node) string {
	switch n.Type {
	case NodeGate:
		if n.Gate == nil {
			return fmt.Sprintf("%s{{\"GATE\"}}", id(n.NodeID))
		}
		op := strings.ToUpper(n.Gate.Op)
		if strings.EqualFold(n.Gate.Mode, "LATCHED") {
			op += " LATCHED"
		}
		return fmt.Sprintf("%s{{\"%s\"}}", id(n.NodeID), escape(op))
	case "CONDITION":
		return fmt.Sprintf("%s{{\"%s\"}}", id(n.NodeID), escape(conditionLabel(n)))
	case "ACTION":
		return fmt.Sprintf("%s[\"%s\"]", id(n.NodeID), escape(actionLabel(n)))
	default:
		return fmt.Sprintf("%s([\"%s\"])", id(n.NodeID), escape(n.Type))
	}
}

func conditionLabel(n *Node) string {
	c := n.Condition
	if c == nil {
		return n.NodeID
	}
	parts := []string{strings.ToUpper(c.Signal + " " + c.Trigger + " " + trim(c.Threshold))}
	if c.Watch.Venue != "" {
		parts = append(parts, c.Watch.Venue)
	}
	if c.Watch.TokenID != "" {
		parts = append(parts, c.Watch.TokenID)
	}
	if len(c.Conjuncts) > 0 {
		parts = append(parts, fmt.Sprintf("and %d more", len(c.Conjuncts)))
	}
	return strings.Join(parts, "<br/>")
}

func actionLabel(n *Node) string {
	a := n.Action
	if a == nil {
		return n.NodeID
	}
	label := strings.ToUpper(a.ActionType)
	if a.AllocationPct != nil {
		label += " " + trim(*a.AllocationPct) + "%"
	}
	if a.Target.Venue != "" {
		label += " " + a.Target.Venue
	}
	if a.Target.Market != nil && a.Target.Market.OutcomeToken != "" {
		label += " " + strings.ToUpper(a.Target.Market.OutcomeToken)
	}
	if a.Target.Leverage > 0 {
		label += fmt.Sprintf(" x%d", a.Target.Leverage)
	}
	return label
}

func trim(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// id is a Mermaid-safe node id: the document's own key when it is, a hashed
// one when it is not, so a picture never depends on a key's punctuation.
func id(key string) string {
	if key == "" {
		return "n0"
	}
	safe := true
	for _, r := range key {
		if !(r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			safe = false
			break
		}
	}
	if safe {
		return key
	}
	var b strings.Builder
	b.WriteString("n")
	for _, r := range key {
		fmt.Fprintf(&b, "%x", r)
	}
	return b.String()
}

func escape(s string) string {
	return strings.NewReplacer("\"", "'", "\n", " ").Replace(s)
}
