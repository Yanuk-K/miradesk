package runs

import "testing"

// A perp leg holds a fraction of a coin: the 6-decimal rounding of its
// bought shares must not read as a position still open once it is sold.
func TestHeldSharesIgnoresRoundingResidueOnSmallLegs(t *testing.T) {
	sold := 0.0020639195896927855 // BTC on a $50 2x perp, bought and sold in full
	l := &Leg{Shares: round(sold, 6), soldShares: sold, Exit: "sold"}
	if h := openShares(l); h != 0 {
		t.Fatalf("a fully sold perp leg holds %g", h)
	}
	l = &Leg{Shares: 0.004, soldShares: 0.002, Exit: "sold"}
	if h := openShares(l); h != 0.002 {
		t.Fatalf("half sold holds %g, want 0.002", h)
	}
}
