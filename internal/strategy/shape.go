package strategy

import (
	"fmt"
	"strings"
)

// Shape names what a spec actually is, in the terms a strategy is judged by:
// how many positions it opens, whether it is hedged, and whether anything can
// close it other than the price the author typed in at authoring time.
//
// It exists because the compiler happily accepts a single leg with a
// take-profit, and the pre-flight gate only demands an exit. So every idea
// collapses into the same shallow shape — one market, one direction, one stop —
// and calling that a strategy makes the book flatter than it is.
type Shape struct {
	Legs        int
	Hedged      bool // a second leg whose direction opposes or offsets the first
	ThesisBreak bool // an exit that fires on a market other than the leg's own
	Reasoned    bool // the author stated why there is no hedge
}

// String is the label a strategy row carries.
func (s Shape) String() string {
	switch {
	case s.Legs >= 2 && s.Hedged:
		return fmt.Sprintf("hedged(%d legs)", s.Legs)
	case s.Legs >= 2:
		return fmt.Sprintf("basket(%d legs)", s.Legs)
	case s.ThesisBreak:
		return "single-leg with a thesis break"
	case s.Reasoned:
		return "single-leg, no hedge stated"
	default:
		return "single-leg bet"
	}
}

// Classify reads a spec and reports the shape it will trade in. A hedge is a
// leg that is not the entry: it may be the same market's other outcome, a
// related market, or the same ticker's other venue. Anything that is not the
// entry leg and is bought rather than sold counts, because the compiler cannot
// know which two markets are related — the author does, and says so by adding
// the leg.
func Classify(spec Spec) Shape {
	legs := spec.Legs
	for _, b := range spec.Branches {
		if len(b.Legs) > len(legs) {
			legs = b.Legs
		}
	}
	sh := Shape{Legs: len(legs)}
	if len(legs) >= 2 {
		first := legs[0]
		for _, l := range legs[1:] {
			if l.Venue == first.Venue && l.Market == first.Market && l.Outcome == first.Outcome {
				continue
			}
			sh.Hedged = true
			break
		}
	}
	for _, l := range legs {
		if len(l.ExitWhen) > 0 {
			sh.ThesisBreak = true
			break
		}
	}
	return sh
}

// ClassifyStrategy reads the compiled graph, which is what will actually run.
// Unlike Classify it cannot be fooled by a spec that named a leg and then
// dropped it: an entry is an ACTION node that opens a position.
func ClassifyStrategy(s *Strategy) Shape {
	type legKey struct{ venue, market, outcome string }
	var legs []legKey
	watched := map[string]bool{}
	for i := range s.Nodes {
		n := &s.Nodes[i]
		if n.Type == "ACTION" && n.Action != nil {
			at := strings.ToUpper(n.Action.ActionType)
			if strings.Contains(at, "BUY") || strings.Contains(at, "OPEN") || strings.Contains(at, "LONG") || strings.Contains(at, "SHORT") {
				k := legKey{venue: n.Action.Target.Venue, outcome: at}
				if m := n.Action.Target.Market; m != nil {
					k.market = m.MarketID
					if k.market == "" {
						k.market = m.OutcomeToken
					}
				}
				legs = append(legs, k)
			}
		}
		if n.Type == "CONDITION" && n.Condition != nil {
			watched[n.Condition.Watch.MarketID] = true
		}
	}
	sh := Shape{Legs: len(legs)}
	seen := map[legKey]bool{}
	for _, l := range legs {
		if seen[l] {
			continue
		}
		if len(seen) >= 1 {
			sh.Hedged = true
		}
		seen[l] = true
	}
	if len(legs) == 1 {
		// A condition on any other market is the only thing that can close the
		// position for a reason the author did not type in as a price.
		for m := range watched {
			if m != legs[0].market {
				sh.ThesisBreak = true
			}
		}
	}
	return sh
}
