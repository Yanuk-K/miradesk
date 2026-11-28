package account

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func testNow() time.Time { return time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC) }

func testEnd(now time.Time, days float64) string {
	return now.Add(time.Duration(days * 24 * float64(time.Hour))).UTC().Format(time.RFC3339)
}

func ethTouchLeg(now time.Time) PostLeg {
	return PostLeg{
		Market: "Will ETH dip to $3,000 by Friday?", MarketID: "eth-3000", EventID: "ev-eth",
		Venue: "polymarket", Outcome: "YES", TokenID: "yes",
		Outcomes: []string{"Yes", "No"}, TokenIDs: []string{"yes", "no"}, Prices: []float64{0.25, 0.75},
		EndDate: testEnd(now, 5), IsTouch: true,
	}
}

func basketLeg(now time.Time, market, outcome, token string) PostLeg {
	bought := token + "y"
	if strings.EqualFold(outcome, "NO") {
		bought = token + "n"
	}
	return PostLeg{
		Market: "Will " + market + " win?", MarketID: market, EventID: "ev-election",
		Venue: "polymarket", Outcome: outcome, TokenID: bought,
		Outcomes: []string{"Yes", "No"}, TokenIDs: []string{token + "y", token + "n"}, Prices: []float64{0.25, 0.75},
		EndDate: testEnd(now, 5), GroupID: "g-basket", HoldToResolution: true, NegRisk: true,
	}
}

func TestClassifyShortTouchLongshotAndCalibration(t *testing.T) {
	now := testNow()
	leg := ethTouchLeg(now)
	if got := ClassifyLeg(leg, now); got != ClassPolymarketShortTouchLongshot {
		t.Fatalf("25c 5-day ETH touch = %q, want %q", got, ClassPolymarketShortTouchLongshot)
	}

	cases := []struct {
		name string
		cal  map[LegClass]ClassCalibration
		want bool
	}{
		{"six resolved", map[LegClass]ClassCalibration{ClassPolymarketShortTouchLongshot: {Resolved: 6, Skill: 0.05}}, false},
		{"twenty and positive", map[LegClass]ClassCalibration{ClassPolymarketShortTouchLongshot: {Resolved: 20, Skill: 0.04}}, true},
		{"twenty and negative", map[LegClass]ClassCalibration{ClassPolymarketShortTouchLongshot: {Resolved: 20, Skill: -0.01}}, false},
		{"twenty and zero", map[LegClass]ClassCalibration{ClassPolymarketShortTouchLongshot: {Resolved: 20, Skill: 0}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := CheckPolicy([]PostLeg{leg}, tc.cal, now)
			if d.Allowed != tc.want {
				t.Fatalf("allowed = %v, want %v (%s)", d.Allowed, tc.want, d.Reason)
			}
			if !tc.want {
				if d.Gate != "class_calibration" || !strings.Contains(d.Reason, "is paused") {
					t.Fatalf("unexpected refusal: %+v", d)
				}
				if d.Required != RequiredResolved {
					t.Fatalf("required = %d, want %d", d.Required, RequiredResolved)
				}
			}
		})
	}

	d := CheckPolicy([]PostLeg{leg}, map[LegClass]ClassCalibration{ClassPolymarketShortTouchLongshot: {Resolved: 6}}, now)
	if !strings.Contains(d.Reason, "6 of 20 resolved legs") || !strings.Contains(d.Reason, "skill not yet positive") {
		t.Fatalf("reason should explain the count and the missing skill: %q", d.Reason)
	}
	if len(d.Legs) != 1 || d.Legs[0].Class != ClassPolymarketShortTouchLongshot {
		t.Fatalf("leg decisions = %+v", d.Legs)
	}
}

func TestPolicyAllowsExemptShapesAtZeroCalibration(t *testing.T) {
	now := testNow()
	tests := []struct {
		name  string
		legs  []PostLeg
		class LegClass
	}{
		{
			name: "three-leg neg-risk YES basket",
			legs: []PostLeg{
				basketLeg(now, "a", "YES", "a"),
				basketLeg(now, "b", "YES", "b"),
				basketLeg(now, "c", "YES", "c"),
			},
			class: ClassArbBasket,
		},
		{
			name: "two-leg opposing-outcome ladder",
			legs: []PostLeg{
				basketLeg(now, "a", "YES", "a"),
				basketLeg(now, "b", "NO", "b"),
			},
			class: ClassArbBasket,
		},
		{
			name: "NO at 0.96 on a UMA-proposed market",
			legs: []PostLeg{{
				Market: "Will the thing happen?", MarketID: "uma", EventID: "ev-uma", Venue: "polymarket",
				Outcome: "NO", TokenID: "no", Outcomes: []string{"Yes", "No"}, TokenIDs: []string{"yes", "no"},
				Prices: []float64{0.04, 0.96}, EndDate: testEnd(now, 5), UMAStatus: "proposed", UMAProposedIndex: 1,
			}},
			class: ClassSettlementCarry,
		},
		{
			name:  "perp leg",
			legs:  []PostLeg{{Market: "ETH-PERP", Venue: "hyperliquid", Outcome: "LONG", TokenID: "hl:ETH"}},
			class: ClassDirectionalOther,
		},
		{
			name: "0.92 favourite with 8 days left",
			legs: []PostLeg{{
				Market: "Will ETH close above $4,000?", MarketID: "fav", EventID: "ev-fav", Venue: "polymarket",
				Outcome: "YES", TokenID: "yes", Outcomes: []string{"Yes", "No"}, TokenIDs: []string{"yes", "no"},
				Prices: []float64{0.92, 0.08}, EndDate: testEnd(now, 8),
			}},
			class: ClassDirectionalOther,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := CheckPolicy(tc.legs, nil, now)
			if !d.Allowed {
				t.Fatalf("should be allowed at zero calibration: %+v", d)
			}
			for _, ld := range d.Legs {
				if ld.Class != tc.class {
					t.Fatalf("class = %q, want %q", ld.Class, tc.class)
				}
			}
		})
	}
}

// TestBoughtPriceResolvesByToken is the price-index trap. A NO leg is priced by
// its own token, not by Prices[0]. The 0.20 NO on an 0.80 YES market is a cheap
// longshot and must be caught; the 0.94 NO on a 0.06 market is a favourite and
// must not be. (The task's prose sentence for this case reads the other way
// round, but the trap paragraph and the classification formula both require
// the bought token's price, so this is the behaviour that keeps the gate
// closed on the class it is meant to pause.)
func TestBoughtPriceResolvesByToken(t *testing.T) {
	now := testNow()
	cases := []struct {
		name string
		leg  PostLeg
		want LegClass
	}{
		{
			name: "NO at 0.20 on an 0.80 YES market",
			leg: PostLeg{Market: "Will ETH close above $3,000?", MarketID: "m1", EventID: "e1", Venue: "polymarket",
				Outcome: "NO", TokenID: "no", Outcomes: []string{"Yes", "No"}, TokenIDs: []string{"yes", "no"},
				Prices: []float64{0.80, 0.20}, EndDate: testEnd(now, 5)},
			want: ClassPolymarketShortTouchLongshot,
		},
		{
			name: "NO at 0.94 on an 0.06 YES market",
			leg: PostLeg{Market: "Will ETH close above $3,000?", MarketID: "m2", EventID: "e2", Venue: "polymarket",
				Outcome: "NO", TokenID: "no", Outcomes: []string{"Yes", "No"}, TokenIDs: []string{"yes", "no"},
				Prices: []float64{0.06, 0.94}, EndDate: testEnd(now, 5)},
			want: ClassDirectionalOther,
		},
		{
			name: "reversed token order, NO at 0.20",
			leg: PostLeg{Market: "Will ETH close above $3,000?", MarketID: "m3", EventID: "e3", Venue: "polymarket",
				Outcome: "NO", TokenID: "no", Outcomes: []string{"No", "Yes"}, TokenIDs: []string{"no", "yes"},
				Prices: []float64{0.20, 0.80}, EndDate: testEnd(now, 5)},
			want: ClassPolymarketShortTouchLongshot,
		},
		{
			name: "reversed token order, NO at 0.94",
			leg: PostLeg{Market: "Will ETH close above $3,000?", MarketID: "m4", EventID: "e4", Venue: "polymarket",
				Outcome: "NO", TokenID: "no", Outcomes: []string{"No", "Yes"}, TokenIDs: []string{"no", "yes"},
				Prices: []float64{0.94, 0.06}, EndDate: testEnd(now, 5)},
			want: ClassDirectionalOther,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyLeg(tc.leg, now); got != tc.want {
				t.Fatalf("class = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPolicyNegRiskExemptionOnlyAsBasket(t *testing.T) {
	now := testNow()
	single := basketLeg(now, "a", "YES", "a")
	single.GroupID, single.HoldToResolution = "", false
	d := CheckPolicy([]PostLeg{single}, nil, now)
	if d.Allowed {
		t.Fatalf("a single longshot inside a neg-risk event must be paused: %+v", d)
	}
	if d.Legs[0].Class != ClassPolymarketShortTouchLongshot {
		t.Fatalf("single neg-risk leg class = %q", d.Legs[0].Class)
	}

	// Same event and polarity are not enough: without a SPLIT_100 group (or
	// the carried-to-resolution basket marker) these are two independent
	// longshots, not an arbitrage.
	l1, l2 := basketLeg(now, "a", "YES", "a"), basketLeg(now, "b", "YES", "b")
	l1.GroupID, l1.HoldToResolution = "", false
	l2.GroupID, l2.HoldToResolution = "", false
	d = CheckPolicy([]PostLeg{l1, l2}, nil, now)
	if d.Allowed || d.Legs[0].Class != ClassPolymarketShortTouchLongshot {
		t.Fatalf("two ungrouped longshots must stay paused: %+v", d)
	}

	// Held, same event, same polarity, but no SPLIT_100 group: two directional
	// holds, not a basket. A basket needs the group the compiler creates.
	h1, h2 := basketLeg(now, "a", "YES", "a"), basketLeg(now, "b", "YES", "b")
	h1.GroupID, h2.GroupID = "", ""
	d = CheckPolicy([]PostLeg{h1, h2}, nil, now)
	if d.Allowed || d.Legs[0].Class != ClassPolymarketShortTouchLongshot {
		t.Fatalf("a hold pair without a group must stay paused: %+v", d)
	}
}

func TestPolicyUMAExemptionOnlyForProposedSide(t *testing.T) {
	now := testNow()
	// UMA proposed YES, buying NO at 0.20: a cheap longshot against the
	// proposal, not a settlement carry.
	against := PostLeg{Market: "Will the thing happen?", MarketID: "u1", EventID: "e1", Venue: "polymarket",
		Outcome: "NO", TokenID: "no", Outcomes: []string{"Yes", "No"}, TokenIDs: []string{"yes", "no"},
		Prices: []float64{0.80, 0.20}, EndDate: testEnd(now, 5), UMAStatus: "proposed", UMAProposedIndex: 0}
	if got := ClassifyLeg(against, now); got != ClassPolymarketShortTouchLongshot {
		t.Fatalf("buying against a proposal class = %q, want paused", got)
	}
	if d := CheckPolicy([]PostLeg{against}, nil, now); d.Allowed {
		t.Fatalf("buying against a proposal must be paused at zero calibration: %+v", d)
	}

	// UMA proposed YES, buying YES at 0.96: the proposed side, a carry.
	with := against
	with.MarketID, with.Outcome, with.TokenID = "u2", "YES", "yes"
	with.Prices = []float64{0.96, 0.04}
	if got := ClassifyLeg(with, now); got != ClassSettlementCarry {
		t.Fatalf("buying the proposed side class = %q, want settlement carry", got)
	}
	if d := CheckPolicy([]PostLeg{with}, nil, now); !d.Allowed {
		t.Fatalf("settlement carry must be allowed: %+v", d)
	}
}

func TestPolicyFailsClosedOnMissingMetadata(t *testing.T) {
	now := testNow()
	base := ethTouchLeg(now)
	cases := []struct {
		name string
		leg  PostLeg
		want string
	}{
		{"lookup error", func() PostLeg { l := base; l.MetaErr = "gamma: timeout"; return l }(), "class check unavailable: gamma: timeout"},
		{"empty end date", func() PostLeg { l := base; l.EndDate = ""; return l }(), "class check unavailable:"},
		{"bad end date", func() PostLeg { l := base; l.EndDate = "not-a-date"; return l }(), "class check unavailable:"},
		{"token not in market", func() PostLeg { l := base; l.TokenID = "missing"; return l }(), "class check unavailable:"},
		{"unknown proposed side", func() PostLeg { l := base; l.UMAStatus = "proposed"; l.UMAProposedIndex = -1; return l }(), "class check unavailable:"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := CheckPolicy([]PostLeg{tc.leg}, nil, now)
			if d.Allowed || d.Gate != "class_calibration" {
				t.Fatalf("missing metadata must fail closed: %+v", d)
			}
			if !strings.Contains(d.Reason, tc.want) {
				t.Fatalf("reason = %q, want contains %q", d.Reason, tc.want)
			}
		})
	}
}

func TestBuildCalibrationDedupesAndScoresSkill(t *testing.T) {
	var samples []CalibrationSample
	for i := 0; i < RequiredResolved; i++ {
		samples = append(samples, CalibrationSample{MarketID: fmt.Sprintf("m%d", i), Outcome: "YES",
			Class: ClassPolymarketShortTouchLongshot, BrierMarket: 0.25, BrierBlend: 0.20, Scored: true})
	}
	// The same market resolved once as a run leg must not be counted twice,
	// and the scored thesis version must win.
	samples = append(samples, CalibrationSample{MarketID: "m0", Outcome: "yes", Class: ClassDirectionalOther})
	cal := BuildCalibration(samples)
	got := cal[ClassPolymarketShortTouchLongshot]
	if got.Resolved != RequiredResolved {
		t.Fatalf("resolved = %d, want %d", got.Resolved, RequiredResolved)
	}
	if got.Skill != 0.05 {
		t.Fatalf("skill = %v, want 0.05", got.Skill)
	}
	if cal[ClassDirectionalOther].Resolved != 0 {
		t.Fatalf("duplicate was counted in the other class: %+v", cal[ClassDirectionalOther])
	}

	// Run legs carry no model probability: twenty of them resolve the count
	// but leave Skill at zero, so the gate stays closed.
	var runsOnly []CalibrationSample
	for i := 0; i < RequiredResolved; i++ {
		runsOnly = append(runsOnly, CalibrationSample{MarketID: fmt.Sprintf("r%d", i), Outcome: "YES", Class: ClassPolymarketShortTouchLongshot})
	}
	cal = BuildCalibration(runsOnly)
	if cal[ClassPolymarketShortTouchLongshot].Resolved != RequiredResolved || cal[ClassPolymarketShortTouchLongshot].Skill != 0 {
		t.Fatalf("run-only calibration = %+v", cal[ClassPolymarketShortTouchLongshot])
	}
	now := testNow()
	if d := CheckPolicy([]PostLeg{ethTouchLeg(now)}, cal, now); d.Allowed {
		t.Fatalf("twenty unscored legs must not reopen the gate: %+v", d)
	}
}
