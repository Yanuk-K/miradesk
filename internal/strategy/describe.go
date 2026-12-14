package strategy

import (
	"fmt"
	"math"
	"strings"
)

// Describe renders a strategy as indented plain English, following the
// runtime flow from the root.
func Describe(s *Strategy, labels map[string]string) string {
	nodes := s.NodeMap()
	var b strings.Builder
	fmt.Fprintf(&b, "Strategy %q — principal $%.2f%s\n", s.StrategyID, s.PrincipalUSD, map[bool]string{true: " (demo)", false: ""}[s.IsDemo])
	seen := map[string]bool{}
	var walk func(id string, depth int, prefix string)
	walk = func(id string, depth int, prefix string) {
		n := nodes[id]
		if n == nil || seen[id] || depth > 40 {
			return
		}
		seen[id] = true
		ind := strings.Repeat("  ", depth)
		switch n.Type {
		case NodeGate:
			fmt.Fprintf(&b, "%s%sWHEN %s\n", ind, prefix, gateText(n.Gate, nodes, labels))
			if g := s.GroupFor(id); g != nil {
				for _, a := range g.ActionNodeIDs {
					walk(a, depth+1, "")
				}
			}
		case "CONDITION":
			fmt.Fprintf(&b, "%s%sWHEN %s\n", ind, prefix, condText(n.Condition, labels))
			if g := s.GroupFor(id); g != nil {
				for _, a := range g.ActionNodeIDs {
					walk(a, depth+1, "")
				}
			}
		case "ACTION":
			fmt.Fprintf(&b, "%s%s%s\n", ind, prefix, actionText(n, labels))
			next := s.Next(id)
			for i, c := range next {
				p := "then "
				if len(next) > 1 {
					p = fmt.Sprintf("race %d/%d: ", i+1, len(next))
				}
				walk(c, depth+1, p)
			}
		}
	}
	roots := s.Roots()
	if len(roots) == 0 {
		roots = []string{s.RootNodeID}
	}
	for i, root := range roots {
		prefix := ""
		if len(roots) > 1 {
			prefix = fmt.Sprintf("entry %d/%d: ", i+1, len(roots))
		}
		walk(root, 0, prefix)
	}
	return b.String()
}

func condText(c *Condition, labels map[string]string) string {
	if c == nil {
		return "?"
	}
	mkt := marketText(c.Watch.Venue, c.Watch.MarketID, c.Watch.OutcomeToken, labels)
	op := map[string]string{"CROSS_ABOVE": ">", "CROSS_BELOW": "<"}[c.Trigger]
	switch c.Signal {
	case SigProbability:
		return fmt.Sprintf("%s probability %s %.1f%%", mkt, op, c.Threshold*100)
	case SigPriceUSD:
		return fmt.Sprintf("%s price %s $%s", mkt, op, trimFloat(c.Threshold))
	case SigTime:
		if c.Timing != nil && c.Timing.Mode == "BEFORE_CLOSE" {
			return fmt.Sprintf("%s is %s before close", mkt, humanDur(c.Timing.SecondsBeforeClose))
		}
		if c.Timing != nil {
			return "time reaches " + c.Timing.AbsoluteTimeISO
		}
	case SigResolution:
		return mkt + " resolves"
	case SigROI:
		// ROI is measured on the position the BUY opened, not on a price to
		// watch, so naming the market again would be noise.
		if c.Trigger == "CROSS_BELOW" || c.Threshold < 0 {
			return fmt.Sprintf("stop-loss when the position is down %s%% (ROI)", trimFloat(math.Abs(c.Threshold)))
		}
		return fmt.Sprintf("take-profit when the position is up %s%% (ROI)", trimFloat(c.Threshold))
	}
	return fmt.Sprintf("%s %s %s %g", mkt, c.Signal, op, c.Threshold)
}

func actionText(n *Node, labels map[string]string) string {
	a := n.Action
	alloc := ""
	if a.AllocationPct != nil {
		alloc = fmt.Sprintf(" (%s%%)", trimFloat(*a.AllocationPct))
	}
	switch a.ActionType {
	case ActBuy:
		m := a.Target.Market
		lev := ""
		if a.Target.Leverage > 1 {
			lev = fmt.Sprintf(" %dx", a.Target.Leverage)
		}
		if m == nil {
			return "BUY ?" + alloc
		}
		return fmt.Sprintf("BUY %s%s%s", marketText(a.Target.Venue, m.MarketID, m.OutcomeToken, labels), lev, alloc)
	case ActSell:
		return "SELL position" + alloc
	case ActHold:
		return "HOLD remainder" + alloc
	case ActToWallet:
		return "CLOSE → wallet" + alloc
	}
	return a.ActionType + alloc
}

func marketText(venue, marketID, outcome string, labels map[string]string) string {
	name := marketID
	if l, ok := labels[venue+"|"+marketID]; ok && l != "" {
		name = l
	}
	switch venue {
	case VenueHyperliquid:
		return fmt.Sprintf("%s-PERP %s", strings.TrimPrefix(name, "hl:"), outcome)
	case VenueBaseStocks:
		return name
	}
	if len(name) > 70 {
		name = name[:67] + "…"
	}
	return fmt.Sprintf("[%s] %s", outcome, name)
}

// Mermaid renders the graph as a flowchart.
func Mermaid(s *Strategy, labels map[string]string) string {
	var b strings.Builder
	b.WriteString("flowchart TD\n")
	esc := func(t string) string { return strings.NewReplacer(`"`, "'", "\n", " ").Replace(t) }
	for _, n := range s.Nodes {
		switch n.Type {
		case "CONDITION":
			fmt.Fprintf(&b, "  %s{\"%s\"}\n", n.NodeID, esc(condText(n.Condition, labels)))
		default:
			if n.Action != nil {
				fmt.Fprintf(&b, "  %s[\"%s\"]\n", n.NodeID, esc(actionText(&n, labels)))
			}
		}
	}
	for _, e := range s.Edges {
		fmt.Fprintf(&b, "  %s --> %s\n", e.FromNodeID, e.ToNodeID)
	}
	for _, g := range s.DecisionGroups {
		for _, a := range g.ActionNodeIDs {
			fmt.Fprintf(&b, "  %s -- met --> %s\n", g.ConditionNodeID, a)
		}
	}
	return b.String()
}

func trimFloat(f float64) string {
	s := fmt.Sprintf("%.6f", f)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	return s
}

func humanDur(sec int64) string {
	switch {
	case sec%86400 == 0:
		return fmt.Sprintf("%dd", sec/86400)
	case sec%3600 == 0:
		return fmt.Sprintf("%dh", sec/3600)
	case sec%60 == 0:
		return fmt.Sprintf("%dm", sec/60)
	}
	return fmt.Sprintf("%ds", sec)
}

// MarketLabels builds the label map Describe/Mermaid use from resolved markets.
func MarketLabels(resolved map[string]*ResolvedMarket) map[string]string {
	out := map[string]string{}
	for _, m := range resolved {
		if m != nil {
			out[m.Venue+"|"+m.MarketID] = m.Label
		}
	}
	return out
}

// gateText names a gate's join in one line: the legs, and whether all or any
// of them have to hold.
func gateText(g *GateSpec, nodes map[string]*Node, labels map[string]string) string {
	if g == nil {
		return "a gate with no spec"
	}
	op := strings.ToUpper(g.Op)
	join := " and "
	if op == "OR" {
		join = " or "
	}
	var legs []string
	for _, in := range g.Inputs {
		if n := nodes[in]; n != nil && n.Condition != nil {
			legs = append(legs, condText(n.Condition, labels))
			continue
		}
		legs = append(legs, in)
	}
	text := strings.Join(legs, join)
	if strings.EqualFold(g.Mode, "LATCHED") {
		text += " (each need only have been true once)"
	}
	return text
}
