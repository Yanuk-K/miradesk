package strategy

import (
	"context"
	"strings"
	"testing"
)

// shapeResolver keeps each market id distinct so multi-rung specs compile to
// two legs (fakeResolver collapses every Polymarket market onto 561974).
type shapeResolver struct{}

func (shapeResolver) ResolveMarket(_ context.Context, venue, market, outcome string) (*ResolvedMarket, error) {
	venue = NormalizeVenue(venue)
	if venue == VenueHyperliquid {
		return &ResolvedMarket{Venue: venue, MarketID: "hl:" + market, TokenID: "hl:" + market,
			Outcome: strings.ToUpper(outcome), Label: market, Price: 3000, MaxLeverage: 25}, nil
	}
	return &ResolvedMarket{Venue: venue, MarketID: market, TokenID: market + "-" + strings.ToLower(outcome),
		Outcome: strings.ToUpper(outcome), Label: market, Price: 0.42}, nil
}

func compileShape(t *testing.T, spec Spec) *Strategy {
	t.Helper()
	s, _, err := Compile(context.Background(), spec, shapeResolver{})
	if err != nil {
		t.Fatalf("compile %q: %v", spec.Name, err)
	}
	return s
}

func TestClassifyAndClassifyStrategyTable(t *testing.T) {
	cond := CondSpec{Venue: "polymarket", Market: "gate", Outcome: "YES", Signal: "probability", Op: "above", Threshold: 0.55}
	cases := []struct {
		name      string
		spec      Spec
		want      ShapeClass
		hedged    bool
		arb       bool
		cond      bool
		thesisBrk bool
	}{
		{
			name: "plain single-leg bracket",
			spec: Spec{Name: "bracket", PrincipalUSD: 100, Legs: []LegSpec{
				{Venue: "polymarket", Market: "m1", Outcome: "YES", TakeProfits: []ExitSpec{{Threshold: 0.8}}}}},
			want: ShapeDirectionalBracket,
		},
		{
			name: "single leg with a thesis-break exit",
			spec: Spec{Name: "break", PrincipalUSD: 100, Legs: []LegSpec{
				{Venue: "polymarket", Market: "m1", Outcome: "NO", ExitWhen: []CondSpec{
					{Venue: "polymarket", Market: "driver", Outcome: "YES", Signal: "probability", Op: "above", Threshold: 0.7}}}}},
			want: ShapeDirectionalBracket, thesisBrk: true,
		},
		{
			name: "single leg with an entry condition",
			spec: Spec{Name: "entry-cond", PrincipalUSD: 100, EntryConditions: []CondSpec{cond},
				Legs: []LegSpec{{Venue: "polymarket", Market: "m1", Outcome: "YES"}}},
			want: ShapeConditionalStrategy, cond: true,
		},
		{
			name: "single leg with a limit_price maker entry",
			spec: Spec{Name: "limit", PrincipalUSD: 100, Legs: []LegSpec{
				{Venue: "polymarket", Market: "m1", Outcome: "YES", LimitPrice: 0.42}}},
			want: ShapeConditionalStrategy, cond: true,
		},
		{
			name: "single leg with branches",
			spec: Spec{Name: "branches", PrincipalUSD: 100, Branches: []Branch{{
				When: cond, Legs: []LegSpec{{Venue: "polymarket", Market: "m1", Outcome: "YES"}}}}},
			want: ShapeConditionalStrategy, cond: true,
		},
		{
			name: "single leg with an entry_join GATE",
			spec: Spec{Name: "gate", PrincipalUSD: 100,
				EntryJoin: &JoinSpec{Op: "all", When: []CondSpec{cond,
					{Venue: "polymarket", Market: "gate2", Outcome: "YES", Signal: "probability", Op: "above", Threshold: 0.6}}},
				Legs: []LegSpec{{Venue: "polymarket", Market: "m1", Outcome: "YES"}}},
			want: ShapeConditionalStrategy, cond: true,
		},
		{
			name: "UK CPI NO+NO rungs are not a hedge",
			spec: Spec{Name: "uk-cpi", PrincipalUSD: 84, Legs: []LegSpec{
				{Venue: "polymarket", Market: "7911559", Outcome: "NO", AllocationPct: 50, TakeProfits: []ExitSpec{{Threshold: 0.95}}},
				{Venue: "polymarket", Market: "7911558", Outcome: "NO", AllocationPct: 50, TakeProfits: []ExitSpec{{Threshold: 0.95}}},
			}},
			want: ShapeDirectionalMultiRung,
		},
		{
			name: "run 314 UK CPI ladder with entry gate is not a hedge",
			spec: Spec{Name: "uk-cpi-gate", PrincipalUSD: 84,
				EntryConditions: []CondSpec{{Venue: "polymarket", Market: "7911559", Outcome: "YES", Signal: "probability", Op: "below", Threshold: 0.5}},
				Legs: []LegSpec{
					{Venue: "polymarket", Market: "7911559", Outcome: "NO", AllocationPct: 50, TakeProfits: []ExitSpec{{Threshold: 0.95}}},
					{Venue: "polymarket", Market: "7911558", Outcome: "NO", AllocationPct: 50, TakeProfits: []ExitSpec{{Threshold: 0.95}}},
				}},
			want: ShapeConditionalStrategy, cond: true,
		},
		{
			name: "two arbitrary same-venue legs are not a hedge",
			spec: Spec{Name: "arbitrary", PrincipalUSD: 100, Legs: []LegSpec{
				{Venue: "polymarket", Market: "m1", Outcome: "YES", AllocationPct: 50},
				{Venue: "polymarket", Market: "m2", Outcome: "NO", AllocationPct: 50},
			}},
			want: ShapeDirectionalMultiRung,
		},
		{
			name: "opposing outcomes on one market are a hedged_pair",
			spec: Spec{Name: "opposing", PrincipalUSD: 100, Legs: []LegSpec{
				{Venue: "polymarket", Market: "m1", Outcome: "YES", AllocationPct: 50},
				{Venue: "polymarket", Market: "m1", Outcome: "NO", AllocationPct: 50},
			}},
			want: ShapeHedgedPair, hedged: true,
		},
		{
			name: "cross-venue pair is a hedged_pair",
			spec: Spec{Name: "cross", PrincipalUSD: 100, Legs: []LegSpec{
				{Venue: "polymarket", Market: "m1", Outcome: "NO", AllocationPct: 60},
				{Venue: "hyperliquid", Market: "NVDA", Outcome: "SHORT", AllocationPct: 40},
			}},
			want: ShapeHedgedPair, hedged: true,
		},
		{
			name: "hold-to-resolution same-direction basket is arb_basket",
			spec: Spec{Name: "basket", PrincipalUSD: 100, Legs: []LegSpec{
				{Venue: "polymarket", Market: "r1", Outcome: "YES", AllocationPct: 50, HoldToResolution: true},
				{Venue: "polymarket", Market: "r2", Outcome: "YES", AllocationPct: 50, HoldToResolution: true},
			}},
			want: ShapeArbBasket, arb: true,
		},
		{
			name: "duplicated same leg is not a hedge",
			spec: Spec{Name: "same", PrincipalUSD: 100, Legs: []LegSpec{
				{Venue: "polymarket", Market: "m1", Outcome: "NO"},
				{Venue: "polymarket", Market: "m1", Outcome: "NO"},
			}},
			want: ShapeDirectionalBracket,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Classify(c.spec)
			if got.Class != c.want {
				t.Fatalf("Classify = %q, want %q", got.Class, c.want)
			}
			if got.Hedged != c.hedged || got.ArbBasket != c.arb || got.Conditional != c.cond || got.ThesisBreak != c.thesisBrk {
				t.Fatalf("Classify flags = %+v", got)
			}
			if strings.Contains(got.String(), "hedged") && !c.hedged {
				t.Fatalf("non-hedge labelled hedged: %q", got.String())
			}
			compiled := ClassifyStrategy(compileShape(t, c.spec))
			if compiled.Class != c.want {
				t.Fatalf("ClassifyStrategy = %q, want %q (%+v)", compiled.Class, c.want, compiled)
			}
			if c.want == ShapeDirectionalMultiRung || c.want == ShapeConditionalStrategy {
				if compiled.Hedged || strings.Contains(compiled.String(), "hedged") {
					t.Fatalf("%s must not read hedged: %+v", c.name, compiled)
				}
			}
		})
	}
}

// The exact run 314 / 34575 UK CPI ladder: two NO rungs on one ladder with a
// root entry gate and per-leg take-profits. It is not a hedge.
func TestRun314UKCPINONOTNotHedged(t *testing.T) {
	spec := Spec{Name: "uk-cpi-dec-ge35-basket-84-1221", PrincipalUSD: 84,
		EntryConditions: []CondSpec{{Venue: "polymarket", Market: "7911559", Outcome: "YES", Signal: "probability", Op: "below", Threshold: 0.5}},
		Legs: []LegSpec{
			{Venue: "polymarket", Market: "7911559", Outcome: "NO", AllocationPct: 51,
				TakeProfits: []ExitSpec{{Threshold: 0.95}}, TimeExit: &CondSpec{Venue: "polymarket", Market: "7911559", Outcome: "NO", Signal: "at_time", At: "2027-01-20T12:35:00Z"}},
			{Venue: "polymarket", Market: "7911558", Outcome: "NO", AllocationPct: 49,
				TakeProfits: []ExitSpec{{Threshold: 0.95}}, TimeExit: &CondSpec{Venue: "polymarket", Market: "7911558", Outcome: "NO", Signal: "at_time", At: "2027-01-20T12:35:00Z"}},
		}}
	sh := Classify(spec)
	if sh.Hedged || sh.Class == ShapeHedgedPair || strings.Contains(sh.String(), "hedged") {
		t.Fatalf("UK CPI NO+NO must not be classified hedged: %+v", sh)
	}
	compiled := ClassifyStrategy(compileShape(t, spec))
	if compiled.Hedged || compiled.Class == ShapeHedgedPair || strings.Contains(compiled.String(), "hedged") {
		t.Fatalf("compiled UK CPI NO+NO must not be classified hedged: %+v", compiled)
	}
}
