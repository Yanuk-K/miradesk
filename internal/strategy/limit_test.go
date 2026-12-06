package strategy

import "testing"

// A leg with a limit_price must enter through a LIMIT_PRICE condition, with the
// BUY under it. Without this the desk models maker fills in its backtests and
// posts strategies that can only take the touch.
func TestLimitPriceRestsTheWholeEntry(t *testing.T) {
	s := mustCompile(t, Spec{
		Name: "rest", PrincipalUSD: 100,
		Legs: []LegSpec{{Venue: VenuePolymarket, Market: "561974", Outcome: "NO", LimitPrice: 0.42}},
	})
	var cond *Condition
	var buy *Action
	for i := range s.Nodes {
		n := &s.Nodes[i]
		if n.Type == "CONDITION" && n.Condition.Signal == SigLimit {
			cond = n.Condition
		}
		if n.Type == "ACTION" && n.Action.ActionType == ActBuy {
			buy = n.Action
		}
	}
	if cond == nil {
		t.Fatal("no LIMIT_PRICE condition in the graph")
	}
	if cond.Threshold != 0.42 || cond.Trigger != "CROSS_BELOW" {
		t.Fatalf("condition = %+v, want CROSS_BELOW at 0.42", cond)
	}
	if cond.Watch.TokenID != "222" {
		t.Fatalf("condition watches %q, want the NO token", cond.Watch.TokenID)
	}
	if buy == nil || buy.Target.Market.CurrentPrice != 0.42 {
		t.Fatalf("the buy must record the price it will pay, got %+v", buy)
	}
}

func TestLimitPriceRefusesADollarPriceOnPolymarket(t *testing.T) {
	_, _, err := Compile(t.Context(), Spec{Name: "bad", PrincipalUSD: 100,
		Legs: []LegSpec{{Venue: VenuePolymarket, Market: "561974", Outcome: "NO", LimitPrice: 42}}}, fakeResolver{})
	if err == nil {
		t.Fatal("42 was accepted as a fraction of a dollar")
	}
}

// A short perp rests its entry above the market, so the trigger is the opposite
// one.
func TestLimitPriceOnAShortPerpCrossesAbove(t *testing.T) {
	s := mustCompile(t, Spec{Name: "short", PrincipalUSD: 100,
		Legs: []LegSpec{{Venue: VenueHyperliquid, Market: "hl:ETH", Outcome: "SHORT", Leverage: 3, LimitPrice: 3200}}})
	for i := range s.Nodes {
		n := &s.Nodes[i]
		if n.Type == "CONDITION" && n.Condition.Signal == SigLimit {
			if n.Condition.Trigger != "CROSS_ABOVE" || n.Condition.Threshold != 3200 {
				t.Fatalf("short condition = %+v", n.Condition)
			}
			return
		}
	}
	t.Fatal("no LIMIT_PRICE condition for the short perp")
}
