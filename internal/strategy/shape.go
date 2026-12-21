package strategy

import "strings"

// ShapeClass is the honest label a strategy earns from its actual structure.
type ShapeClass string

const (
	// ShapeHedgedPair is two or more legs with genuinely opposing exposure
	// (both sides of one market) or a cross-venue pair.
	ShapeHedgedPair ShapeClass = "hedged_pair"
	// ShapeArbBasket is a payoff-bounded multi-leg basket carried to
	// resolution (SPLIT_100 buys with no early exits, or hold_to_resolution
	// legs in a spec).
	ShapeArbBasket ShapeClass = "arb_basket"
	// ShapeConditionalStrategy waits on a real entry gate, branches, or a
	// limit_price maker entry before buying.
	ShapeConditionalStrategy ShapeClass = "conditional_strategy"
	// ShapeDirectionalBracket is a plain single-leg buy with only its own
	// take-profit/stop/time exits (and possibly a thesis-break exit).
	ShapeDirectionalBracket ShapeClass = "directional_bracket"
	// ShapeDirectionalMultiRung is two or more legs that are not a hedge, an
	// arbitrage basket or a conditional strategy (for example two NO rungs on
	// one ladder).
	ShapeDirectionalMultiRung ShapeClass = "directional_multi_rung"
)

// Shape names what a spec actually is, in the terms a strategy is judged by:
// how many positions it opens, whether it is genuinely hedged, whether it is
// conditional, and whether anything can close it other than the price the
// author typed in at authoring time.
type Shape struct {
	Legs        int
	Class       ShapeClass
	Hedged      bool // true only for hedged_pair
	ArbBasket   bool // true only for arb_basket
	Conditional bool // true only for conditional_strategy
	ThesisBreak bool // an exit that fires on a market other than the leg's own
	Reasoned    bool // the author stated why there is no hedge
}

// String is the label a strategy row carries.
func (s Shape) String() string {
	if s.Class != "" {
		return string(s.Class)
	}
	switch {
	case s.Legs >= 2:
		return string(ShapeDirectionalMultiRung)
	case s.Legs == 1:
		return string(ShapeDirectionalBracket)
	}
	return "none"
}

type shapeLeg struct {
	venue, market, outcome string
}

func newShapeLeg(venue, market, outcome string) shapeLeg {
	return shapeLeg{
		venue:   NormalizeVenue(venue),
		market:  strings.ToLower(strings.TrimSpace(market)),
		outcome: strings.ToUpper(strings.TrimSpace(outcome)),
	}
}

func legPolarity(outcome string) int {
	switch strings.ToUpper(strings.TrimSpace(outcome)) {
	case "YES", "Y", "LONG", "TRUE", "1", "UP", "ABOVE":
		return 1
	case "NO", "N", "SHORT", "FALSE", "0", "DOWN", "BELOW":
		return -1
	}
	return 0
}

func opposingLegs(a, b shapeLeg) bool {
	if a.venue != "" && b.venue != "" && a.venue != b.venue {
		return false
	}
	if a.market == "" || b.market == "" || a.market != b.market || a.outcome == b.outcome {
		return false
	}
	pa, pb := legPolarity(a.outcome), legPolarity(b.outcome)
	if pa != 0 && pb != 0 {
		return pa == -pb
	}
	// Two distinct outcome labels on one market are its two sides.
	return true
}

func dedupeShapeLegs(legs []shapeLeg) []shapeLeg {
	seen := map[shapeLeg]bool{}
	var out []shapeLeg
	for _, l := range legs {
		if seen[l] {
			continue
		}
		seen[l] = true
		out = append(out, l)
	}
	return out
}

func classifyShapeLegs(legs []shapeLeg, conditional, arbBasket bool) Shape {
	uniq := dedupeShapeLegs(legs)
	sh := Shape{Legs: len(uniq)}
	if len(uniq) == 0 {
		return sh
	}
	if len(uniq) >= 2 {
		venues := map[string]bool{}
		for _, l := range uniq {
			venues[l.venue] = true
		}
		opposing := false
		for i := range uniq {
			for j := i + 1; j < len(uniq); j++ {
				if opposingLegs(uniq[i], uniq[j]) {
					opposing = true
				}
			}
		}
		switch {
		case arbBasket:
			sh.Class, sh.ArbBasket = ShapeArbBasket, true
		case opposing:
			sh.Class, sh.Hedged = ShapeHedgedPair, true
		case len(venues) > 1:
			sh.Class, sh.Hedged = ShapeHedgedPair, true
		case conditional:
			sh.Class, sh.Conditional = ShapeConditionalStrategy, true
		default:
			sh.Class = ShapeDirectionalMultiRung
		}
		return sh
	}
	if conditional {
		sh.Class, sh.Conditional = ShapeConditionalStrategy, true
	} else {
		sh.Class = ShapeDirectionalBracket
	}
	return sh
}

// Classify reads a spec and reports the shape it will trade in. Two legs on
// different markets are not a hedge just because there are two of them: only
// opposing exposure on one market or a cross-venue pair earns hedged_pair.
func Classify(spec Spec) Shape {
	var legs []LegSpec
	if len(spec.Branches) > 0 {
		for _, b := range spec.Branches {
			if len(b.Legs) > len(legs) {
				legs = b.Legs
			}
		}
	} else {
		legs = spec.Legs
	}
	conditional := len(spec.EntryConditions) > 0 || spec.EntryJoin != nil || len(spec.Branches) > 0
	thesisBreak := false
	allHold := len(legs) > 0
	for _, l := range legs {
		if l.LimitPrice > 0 {
			conditional = true
		}
		for _, t := range l.EntryTiers {
			if t.LimitPrice > 0 {
				conditional = true
			}
		}
		if len(l.ExitWhen) > 0 {
			thesisBreak = true
		}
		if !l.HoldToResolution {
			allHold = false
		}
	}
	// The other branch may carry a thesis-break exit too.
	for _, b := range spec.Branches {
		for _, l := range b.Legs {
			if len(l.ExitWhen) > 0 {
				thesisBreak = true
			}
			if l.LimitPrice > 0 {
				conditional = true
			}
		}
	}
	shapeLegs := make([]shapeLeg, 0, len(legs))
	for _, l := range legs {
		shapeLegs = append(shapeLegs, newShapeLeg(l.Venue, l.Market, l.Outcome))
	}
	arb := allHold && len(dedupeShapeLegs(shapeLegs)) >= 2
	sh := classifyShapeLegs(shapeLegs, conditional, arb)
	if len(spec.Branches) > 0 {
		sh.Class, sh.Conditional, sh.Hedged, sh.ArbBasket = ShapeConditionalStrategy, true, false, false
	}
	sh.ThesisBreak = thesisBreak
	return sh
}

// ClassifyStrategy reads the compiled graph, which is what will actually run.
// Unlike Classify it cannot be fooled by a spec that named a leg and then
// dropped it: an entry is an ACTION node that opens a position. Duplicate BUY
// nodes for one market/outcome (an entry ladder) count as one position.
func ClassifyStrategy(s *Strategy) Shape {
	if s == nil {
		return Shape{}
	}
	nodes := s.NodeMap()
	var rawLegs []shapeLeg
	byNode := map[string]shapeLeg{}
	for i := range s.Nodes {
		n := &s.Nodes[i]
		if n.Type != "ACTION" || n.Action == nil {
			continue
		}
		at := strings.ToUpper(n.Action.ActionType)
		if !strings.Contains(at, "BUY") && !strings.Contains(at, "OPEN") && !strings.Contains(at, "LONG") && !strings.Contains(at, "SHORT") {
			continue
		}
		t := n.Action.Target
		market, outcome := "", ""
		if t.Market != nil {
			market = t.Market.MarketID
			if market == "" {
				market = t.Market.TokenID
			}
			outcome = t.Market.OutcomeToken
		}
		if outcome == "" {
			outcome = at
		}
		l := newShapeLeg(t.Venue, market, outcome)
		rawLegs = append(rawLegs, l)
		byNode[n.NodeID] = l
	}

	// Conditional features: a non-trivial root entry condition/GATE, branches
	// (a root HOLD with racing conditions or multiple roots), or a limit_price
	// maker entry condition feeding a BUY.
	conditional := false
	branches := false
	roots := s.Roots()
	if len(roots) > 1 {
		conditional, branches = true, true
	}
	for _, rid := range roots {
		n := nodes[rid]
		if n == nil {
			continue
		}
		switch {
		case n.Type == NodeGate && n.Gate != nil && len(n.Gate.Inputs) >= 2:
			conditional = true
		case n.Type == "CONDITION" && n.Condition != nil && !startsAtOnce(n.Condition):
			conditional = true
		case n.Type == "ACTION" && n.Action != nil && strings.EqualFold(n.Action.ActionType, ActHold) && len(s.Next(n.NodeID)) > 0:
			conditional, branches = true, true
		}
	}
	if !conditional {
		for i := range s.Nodes {
			n := &s.Nodes[i]
			if n.Type == NodeGate && n.Gate != nil && len(n.Gate.Inputs) >= 2 {
				conditional = true
				break
			}
			if n.Type == "CONDITION" && n.Condition != nil && n.Condition.Signal == SigLimit && conditionFeedsBuy(s, nodes, n.NodeID) {
				conditional = true
				break
			}
		}
	}

	// Payoff-bounded basket: a SPLIT_100 group of BUY legs with no early
	// exits (the compiled hold-to-resolution form).
	arbBasket := false
	for _, g := range s.DecisionGroups {
		if g.Mode != "SPLIT_100" || len(g.ActionNodeIDs) < 2 {
			continue
		}
		allBuys, allHold := true, true
		uniq := map[shapeLeg]bool{}
		for _, aid := range g.ActionNodeIDs {
			an := nodes[aid]
			if an == nil || an.Action == nil || !strings.Contains(strings.ToUpper(an.Action.ActionType), "BUY") {
				allBuys = false
				break
			}
			if len(s.Next(aid)) > 0 {
				allHold = false
			}
			if l, ok := byNode[aid]; ok {
				uniq[l] = true
			}
		}
		if allBuys && allHold && len(uniq) >= 2 {
			arbBasket = true
			break
		}
	}

	sh := classifyShapeLegs(rawLegs, conditional, arbBasket)
	if branches {
		sh.Class, sh.Conditional, sh.Hedged, sh.ArbBasket = ShapeConditionalStrategy, true, false, false
	}
	if sh.Legs == 1 {
		uniq := dedupeShapeLegs(rawLegs)
		if len(uniq) == 1 {
			only := uniq[0]
			for i := range s.Nodes {
				n := &s.Nodes[i]
				if n.Type != "CONDITION" || n.Condition == nil {
					continue
				}
				w := n.Condition.Watch
				wl := newShapeLeg(w.Venue, w.MarketID, "")
				if wl.venue != only.venue || wl.market != only.market {
					if wl.market != "" {
						sh.ThesisBreak = true
					}
				}
			}
		}
	}
	return sh
}

func conditionFeedsBuy(s *Strategy, nodes map[string]*Node, condID string) bool {
	g := s.GroupFor(condID)
	if g == nil {
		return false
	}
	for _, aid := range g.ActionNodeIDs {
		an := nodes[aid]
		if an != nil && an.Action != nil && strings.Contains(strings.ToUpper(an.Action.ActionType), "BUY") {
			return true
		}
	}
	return false
}
