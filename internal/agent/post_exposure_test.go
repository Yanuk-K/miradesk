package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/account"
	"github.com/Yanuk-K/miradesk/internal/strategy"
)

// A raw graph that names neither a market id nor a token id must still reach
// the policy as a leg with a metadata error. Dropping it before the gate would
// let an unclassifiable Polymarket BUY post silently.
func TestPostLegsFailsClosedWithoutMarketID(t *testing.T) {
	s := &strategy.Strategy{Nodes: []strategy.Node{{
		NodeID: "b", Type: "ACTION",
		Action: &strategy.Action{ActionType: strategy.ActBuy, Target: strategy.Target{
			Venue: strategy.VenuePolymarket, Market: &strategy.MarketRef{OutcomeToken: "YES"},
		}},
	}}}
	a := New(Deps{})
	c := &Call{Ctx: t.Context(), Run: &Run{A: a}}
	legs := postLegs(c, s, nil)
	if len(legs) != 1 {
		t.Fatalf("legs = %+v, want the unclassifiable BUY kept", legs)
	}
	if legs[0].MetaErr == "" {
		t.Fatalf("leg must carry the lookup failure: %+v", legs[0])
	}
	d := account.CheckPolicy(legs, nil, time.Now())
	if d.Allowed || d.Gate != "class_calibration" || !strings.Contains(d.Reason, "class check unavailable") {
		t.Fatalf("missing metadata must fail closed: %+v", d)
	}
}

// The exposure cap sees one underlying exposure per market, but the class
// gate must see every BUY: a cheap NO racing an expensive YES on the same
// market must not be dropped before classification.
func TestPostLegsKeepsOppositeSidesOnOneMarket(t *testing.T) {
	s := &strategy.Strategy{Nodes: []strategy.Node{
		{NodeID: "yes", Type: "ACTION", Action: &strategy.Action{ActionType: strategy.ActBuy, Target: strategy.Target{
			Venue: strategy.VenuePolymarket, Market: &strategy.MarketRef{MarketID: "m1", OutcomeToken: "YES", TokenID: "yes"},
		}}},
		{NodeID: "no", Type: "ACTION", Action: &strategy.Action{ActionType: strategy.ActBuy, Target: strategy.Target{
			Venue: strategy.VenuePolymarket, Market: &strategy.MarketRef{MarketID: "m1", OutcomeToken: "NO", TokenID: "no"},
		}}},
		// A second entry tier on the same token is the same leg, not a basket.
		{NodeID: "yes2", Type: "ACTION", Action: &strategy.Action{ActionType: strategy.ActBuy, Target: strategy.Target{
			Venue: strategy.VenuePolymarket, Market: &strategy.MarketRef{MarketID: "m1", OutcomeToken: "YES", TokenID: "yes"},
		}}},
	}}
	a := New(Deps{})
	c := &Call{Ctx: t.Context(), Run: &Run{A: a}}
	legs := postLegs(c, s, nil)
	if len(legs) != 2 {
		t.Fatalf("class legs = %d, want both sides of market m1", len(legs))
	}
	if got := exposureLegs(legs); len(got) != 1 {
		t.Fatalf("exposure legs = %d, want one underlying exposure", len(got))
	}
}
