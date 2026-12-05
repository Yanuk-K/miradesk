package strategy

import "testing"

func TestClassifyNamesTheShallowShape(t *testing.T) {
	bet := Spec{Legs: []LegSpec{{Venue: "POLYMARKET", Market: "m1", Outcome: "NO",
		TakeProfits: []ExitSpec{{Threshold: 0.9}}}}}
	if got := Classify(bet).String(); got != "single-leg bet" {
		t.Fatalf("a leg with only a take-profit read as %q", got)
	}

	breakOut := Spec{Legs: []LegSpec{{Venue: "POLYMARKET", Market: "m1", Outcome: "NO",
		ExitWhen: []CondSpec{{Venue: "POLYMARKET", Market: "driver", Signal: "IMPLIED_PROBABILITY", Op: "gt", Threshold: 0.6}}}}}
	if got := Classify(breakOut).String(); got != "single-leg with a thesis break" {
		t.Fatalf("an exit on another market read as %q", got)
	}

	hedged := Spec{Legs: []LegSpec{
		{Venue: "POLYMARKET", Market: "m1", Outcome: "NO", AllocationPct: 60},
		{Venue: "HYPERLIQUID", Market: "xyz:NVDA", Outcome: "SHORT", AllocationPct: 40},
	}}
	if got := Classify(hedged).String(); got != "hedged(2 legs)" {
		t.Fatalf("two legs read as %q", got)
	}

	basket := Spec{Legs: []LegSpec{
		{Venue: "POLYMARKET", Market: "m1", Outcome: "YES", AllocationPct: 50},
		{Venue: "POLYMARKET", Market: "m2", Outcome: "NO", AllocationPct: 50},
	}}
	if got := Classify(basket).String(); got != "hedged(2 legs)" {
		t.Fatalf("a two-market basket read as %q", got)
	}

	// The same leg repeated is not a hedge, however many times it appears.
	same := Spec{Legs: []LegSpec{
		{Venue: "POLYMARKET", Market: "m1", Outcome: "NO"},
		{Venue: "POLYMARKET", Market: "m1", Outcome: "NO"},
	}}
	if got := Classify(same).String(); got != "basket(2 legs)" {
		t.Fatalf("a duplicated leg read as %q", got)
	}
}
