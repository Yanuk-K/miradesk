package account

import (
	"fmt"
	"strings"
	"testing"
)

func leg(u, end, market string) PostLeg {
	return PostLeg{Market: market, Venue: "polymarket", Underlying: u, EndDate: end}
}

// The ladder that lost five times in one night: five BTC NO legs, different
// strikes and weeks, one bet. The first two may stand; the third is refused.
func TestFiveBTCLegsThirdRefused(t *testing.T) {
	legs := []PostLeg{
		leg("BTC", "2026-11-07T23:59:00Z", "Will Bitcoin dip to $60,000 on November 7?"),
		leg("BTC", "2026-11-14T23:59:00Z", "Will Bitcoin dip to $62,500 on November 14?"),
		leg("BTC", "2026-11-21T23:59:00Z", "Will Bitcoin dip to $65,000 on November 21?"),
		leg("BTC", "2026-11-28T23:59:00Z", "Will Bitcoin dip to $76,000 on November 28?"),
		leg("BTC", "2026-12-05T23:59:00Z", "Will Bitcoin dip to $78,000 on December 5?"),
	}
	d := CheckPost(nil, legs)
	if d.Allowed || d.Reason != "underlying BTC already at 2 open legs" {
		t.Fatalf("third BTC leg must be refused with the underlying rule, got %+v", d)
	}
	if len(d.Legs) != 5 || !d.Legs[0].Allowed || !d.Legs[1].Allowed || d.Legs[2].Allowed {
		t.Fatalf("first two allowed, third refused: %+v", d.Legs)
	}
	if d.Underlying != "BTC" || d.Open != 2 || d.Limit != MaxOpenPerUnderlying {
		t.Fatalf("structured refusal lost its context: %+v", d)
	}
}

// Two BTC legs whose resolution dates are in different weeks are different
// bets, so one may be added to an existing open BTC leg.
func TestTwoBTCLegsDifferentExpiriesAllowed(t *testing.T) {
	open := []Position{{Venue: "polymarket", Market: "Will Bitcoin dip to $60,000 on November 7?", Underlying: "BTC", Status: "open", EndDate: "2026-11-07T23:59:00Z"}}
	d := CheckPost(open, []PostLeg{leg("BTC", "2026-12-31T23:59:00Z", "Will Bitcoin dip to $55,000 in December?")})
	if !d.Allowed {
		t.Fatalf("different expiries must be allowed: %+v", d)
	}
}

// The cap is per underlying, not per asset class: BTC, ETH and WTI in one
// book are three views, not one.
func TestBTCETHWTIAllowed(t *testing.T) {
	d := CheckPost(nil, []PostLeg{
		leg("BTC", "2026-11-07T00:00:00Z", "BTC"),
		leg("ETH", "2026-11-07T00:00:00Z", "ETH"),
		leg("WTI", "2026-11-07T00:00:00Z", "WTI"),
	})
	if !d.Allowed {
		t.Fatalf("three different underlyings must be allowed: %+v", d)
	}
}

// Same underlying, same resolution week: the ladder shape itself is refused
// even though the underlying count is still below two.
func TestSameExpiryFamilyRefused(t *testing.T) {
	open := []Position{{Venue: "polymarket", Market: "Will Bitcoin dip to $60,000 this week?", Underlying: "BTC", Status: "open", EndDate: "2026-11-07T23:59:00Z"}}
	d := CheckPost(open, []PostLeg{leg("BTC", "2026-11-08T23:59:00Z", "Will Bitcoin reach $70,000 this week?")})
	if d.Allowed || !strings.Contains(d.Reason, "expiry family") || !strings.Contains(d.Reason, "2026-W45") {
		t.Fatalf("same expiry family must be refused: %+v", d)
	}
}

// An unclassifiable underlying must be refused with its reason, not silently
// treated as a new asset and allowed.
func TestUnclassifiableUnderlyingRefused(t *testing.T) {
	d := CheckPost(nil, []PostLeg{{Market: "Will the thing happen by Friday?", Venue: "polymarket"}})
	if d.Allowed || !strings.Contains(d.Reason, "underlying could not be derived") {
		t.Fatalf("unknown underlying must be a structured refusal: %+v", d)
	}
	if got := ExposureByUnderlying([]Position{{Market: "Will the thing happen by Friday?", Status: "open"}}); len(got) != 0 {
		t.Fatalf("an unknown underlying must not become a bucket: %v", got)
	}
}

func TestUnderlyingNoteCarriesTheDerivationFailure(t *testing.T) {
	d := CheckPost(nil, []PostLeg{{Market: "Which team wins?", UnderlyingNote: "not a price market"}})
	if d.Allowed || !strings.Contains(d.Reason, "not a price market") {
		t.Fatalf("the leg's note must reach the reason: %+v", d)
	}
}

func TestExposureByUnderlyingCountsOnlyOpen(t *testing.T) {
	open := []Position{
		{Venue: "polymarket", Market: "Will Bitcoin dip to $60,000?", Status: "open"},
		{Venue: "polymarket", Market: "Will Bitcoin dip to $65,000?", Status: "settled"},
		{Venue: "polymarket", Market: "Will Ethereum dip to $1,600?", Status: "open"},
		{Venue: "polymarket", Market: "Which team wins?", Status: "open"},
	}
	got := ExposureByUnderlying(open)
	if got["BTC"] != 1 || got["ETH"] != 1 || len(got) != 2 {
		t.Fatalf("exposure = %v, want one open BTC and one open ETH", got)
	}
}

func TestEnsureUnderlyingFromVenue(t *testing.T) {
	cases := []struct{ venue, market, asset, want string }{
		{"polymarket", "Will Bitcoin dip to $60,000 in November?", "", "BTC"},
		{"polymarket", "Will Ethereum reach $2,300 November 2-8?", "", "ETH"},
		{"polymarket", "Will WTI Crude Oil hit $105 in November?", "", "WTI"},
		{"polymarket", "Will the S&P 500 close above 7,000?", "", "SPX"},
		{"polymarket", "Will Apple be the largest company by market cap?", "", "AAPL"},
		{"hyperliquid", "BTC-PERP", "", "BTC"},
		{"hyperliquid", "kPEPE-PERP", "", "PEPE"},
		{"base_stocks", "TSLAc", "", "TSLA"},
	}
	for _, tc := range cases {
		p := Position{Venue: tc.venue, Market: tc.market, Asset: tc.asset, Status: "open"}
		p.EnsureUnderlying()
		if p.Underlying != tc.want {
			t.Errorf("%s %q → %q (%s), want %q", tc.venue, tc.market, p.Underlying, p.UnderlyingNote, tc.want)
		}
	}
	p := Position{Venue: "polymarket", Market: "Will the thing happen?", Status: "open"}
	p.EnsureUnderlying()
	if p.Underlying != "" || p.UnderlyingNote == "" {
		t.Fatalf("unknown must say so on the struct: %+v", p)
	}
}

// The same five legs arriving one post at a time are still refused on the
// third: the rule reads the open book, not the size of one draft.
func TestFiveBTCLegsAcrossPosts(t *testing.T) {
	legs := []PostLeg{
		leg("BTC", "2026-11-07T23:59:00Z", "BTC 60k"),
		leg("BTC", "2026-11-14T23:59:00Z", "BTC 62.5k"),
		leg("BTC", "2026-11-21T23:59:00Z", "BTC 65k"),
		leg("BTC", "2026-11-28T23:59:00Z", "BTC 76k"),
		leg("BTC", "2026-12-05T23:59:00Z", "BTC 78k"),
	}
	var open []Position
	for i, l := range legs {
		d := CheckPost(open, []PostLeg{l})
		if i < 2 {
			if !d.Allowed {
				t.Fatalf("leg %d should be allowed: %+v", i+1, d)
			}
			open = append(open, Position{Venue: "polymarket", Market: l.Market, Underlying: "BTC", Status: "open", EndDate: l.EndDate})
			continue
		}
		if d.Allowed || !strings.Contains(d.Reason, "already at 2 open legs") {
			t.Fatalf("leg %d should be refused: %+v", i+1, d)
		}
	}
}

func sixLegMacroBasket() []PostLeg {
	end := "2026-12-15T23:59:00Z"
	out := make([]PostLeg, 0, 6)
	for i := 0; i < 6; i++ {
		id := fmt.Sprintf("77%d", 100+i)
		out = append(out, PostLeg{Market: "Will US CPI YoY be in rung?", MarketID: id, EventID: "900001",
			GroupID: "g1", Outcome: "YES", TokenID: "y" + id, Venue: "polymarket",
			Underlying: "CPI", EndDate: end, HoldToResolution: true})
	}
	return out
}

func TestSixLegArbBasketCountsAsOneExposureUnit(t *testing.T) {
	legs := sixLegMacroBasket()
	keys := ExposureUnits(legs)
	for i, k := range keys {
		if k != "polymarket|event:900001" {
			t.Fatalf("leg %d unit=%q, want event unit", i, k)
		}
	}
	d := CheckPost(nil, legs)
	if !d.Allowed {
		t.Fatalf("6-leg complete-set basket must be allowed as one unit: %+v", d)
	}
	if len(d.Legs) != 6 {
		t.Fatalf("all legs still get a decision: %d", len(d.Legs))
	}

	// One existing CPI position in another expiry week + the 6-leg unit = 2
	// units, allowed; counting legs individually would refuse at leg 2/3.
	open1 := []Position{{Venue: "polymarket", Market: "Old CPI", Underlying: "CPI", Status: "open", EndDate: "2026-11-01T00:00:00Z"}}
	if d := CheckPost(open1, legs); !d.Allowed {
		t.Fatalf("one open CPI position + one basket unit must be allowed (cap 2): %+v", d)
	}
	// Two existing CPI positions already hit the cap, so the basket is refused.
	open2 := append(open1, Position{Venue: "polymarket", Market: "Older CPI", Underlying: "CPI", Status: "open", EndDate: "2026-11-08T00:00:00Z"})
	if d := CheckPost(open2, legs); d.Allowed || !strings.Contains(d.Reason, "already at 2 open legs") {
		t.Fatalf("basket over the underlying cap must be refused: %+v", d)
	}

	// Without an event id a held SPLIT_100 group still collapses as one unit.
	noEv := sixLegMacroBasket()
	for i := range noEv {
		noEv[i].EventID = ""
	}
	if d := CheckPost(nil, noEv); !d.Allowed {
		t.Fatalf("group-only basket must still be one unit: %+v", d)
	}

	// The same six rungs with per-leg exits (directional_multi_rung, not a
	// held complete-set basket) still trip the >2-leg / same-family block.
	dir := sixLegMacroBasket()
	for i := range dir {
		dir[i].HoldToResolution = false
		dir[i].GroupID = "g-dir"
	}
	if d := CheckPost(nil, dir); d.Allowed || !strings.Contains(d.Reason, "expiry family") {
		t.Fatalf("directional multi-rung legs must still be refused: %+v", d)
	}
}
