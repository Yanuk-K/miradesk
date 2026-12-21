package thesis

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/backtest"
	"github.com/Yanuk-K/miradesk/internal/strategy"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// observedThesis is the trade that failed: ETH touch at 0.25 with 126%
// annualized vol and 8.8 days left. The premium was back at 0.18–0.21 an hour
// after a 0.13 stop-out, so 0.15 was inside the noise band.
func observedThesis(spread float64) *Thesis {
	return &Thesis{
		ID: "th_eth", MarketID: "m", Question: "Will ETH reach $1,900 by Dec 1?",
		Outcomes: []string{"Yes", "No"}, TokenIDs: []string{"m-yes", "m-no"},
		EndDate: "2026-12-01T00:00:00Z", Side: "YES",
		Anchor: "barrier", BarrierKind: "touch_down",
		PDet: 0.25, PMarket: 0.25, PBlend: 0.25, AskYes: 0.25, AskNo: 0.75,
		Spread: spread, DaysLeft: 8.8, Vol: 1.26, VolSource: "atr",
		Liquidity: 1_000_000,
	}
}

// TestVolStopSanity is the formula's sanity point: p=0.25, T=8.8d,
// vol=126% lands well under the 0.15 that stopped out.
func TestVolStopSanity(t *testing.T) {
	for _, th := range []*Thesis{
		observedThesis(0.01),
		{Anchor: "barrier", BarrierKind: "touch_down", PDet: 0.25, DaysLeft: 8.8, Vol: 1.26}, // no market quote: PDet is the anchor
	} {
		got, ok := VolStop(th, 0.01)
		if !ok || got < 0.05 || got > 0.09 {
			t.Fatalf("VolStop = %v, ok=%v; want inside [0.05, 0.09]", got, ok)
		}
	}
	// The algebra: 2Φ(Φ⁻¹(0.125) − 1.8√(1.32/8.8)) ≈ 0.0647.
	want := 2 * normCDF(invNorm(0.125)-1.8*math.Sqrt(1.32/8.8))
	if got, ok := VolStop(observedThesis(0.01), 0.01); !ok || math.Abs(got-want) > 0.001 {
		t.Fatalf("VolStop = %v, want %.4f", got, want)
	}
}

func TestVolStopOmitsStopsThatOnlyPayTheSpread(t *testing.T) {
	// The 6c book: the spread itself is the noise band.
	if got, ok := VolStop(observedThesis(0.06), 0.06); ok {
		t.Fatalf("6c book must omit the stop, got %.3f", got)
	}
	// spread/mid >= 10%: 3c on a 25c premium.
	if got, ok := VolStop(observedThesis(0.03), 0.03); ok {
		t.Fatalf("3c spread on 0.25 mid must omit the stop, got %.3f", got)
	}
	// p_stop below max(0.04, 2·spread): a 0.10 premium leaves a stop under 4c.
	low := observedThesis(0.02)
	low.PDet, low.PMarket, low.PBlend = 0.10, 0.10, 0.10
	if got, ok := VolStop(low, 0.02); ok {
		t.Fatalf("stop under the 4c floor must be omitted, got %.3f", got)
	}
	// No volatility input: no defensible stop.
	noVol := observedThesis(0.01)
	noVol.Vol, noVol.VolSource, noVol.BarrierKind = 0, "", ""
	if got, ok := VolStop(noVol, 0.01); ok {
		t.Fatalf("no volatility input must omit the stop, got %.3f", got)
	}
}

func TestVolStopNonBarrierUsesPremiumVol(t *testing.T) {
	th := &Thesis{Side: "YES", PMarket: 0.25, DaysLeft: 8.8,
		PremiumSeries: []float64{0.25, 0.24, 0.26, 0.23, 0.25}}
	got, ok := VolStop(th, 0.01)
	if !ok || got <= 0 || got >= 0.25 {
		t.Fatalf("premium-series stop = %v, ok=%v", got, ok)
	}
	// σ_daily = 0.0245; 0.25 − 1.8·0.0245·√1.32 ≈ 0.199.
	if math.Abs(got-0.199) > 0.002 {
		t.Fatalf("premium-series stop = %.4f, want ~0.199", got)
	}
	scalar := &Thesis{Side: "YES", PMarket: 0.25, DaysLeft: 8.8, PremiumVolDaily: 0.02}
	if got, ok := VolStop(scalar, 0.01); !ok || math.Abs(got-0.209) > 0.002 {
		t.Fatalf("scalar premium vol stop = %v, ok=%v, want ~0.209", got, ok)
	}
	if _, ok := VolStop(&Thesis{Side: "YES", PMarket: 0.25, DaysLeft: 8.8}, 0.01); ok {
		t.Fatal("a non-barrier thesis with no premium series has no stop")
	}
}

func TestVolStopNoSideOnATouchPosition(t *testing.T) {
	th := observedThesis(0.01)
	th.Side, th.PBlend = "NO", 0.75
	got, ok := VolStop(th, 0.01)
	if !ok || got <= 0 || got >= 0.75 {
		t.Fatalf("NO stop = %v, ok=%v", got, ok)
	}
	// The NO side is a no-touch contract: an adverse 1.8σ move takes the touch
	// probability from 0.25 to ~0.65, so NO stops at ~0.35.
	if math.Abs(got-0.35) > 0.01 {
		t.Fatalf("NO stop = %.3f, want ~0.35", got)
	}
}

// Replay: the trade that failed must not stop out.
func TestReplayNoiseBandDoesNotStopOut(t *testing.T) {
	spec := SuggestSpec(observedThesis(0.01), 54.54)
	if spec == nil || spec.Legs[0].StopLoss == nil {
		t.Fatalf("expected a vol stop, got %+v", spec)
	}
	if th := spec.Legs[0].StopLoss.Threshold; th < 0.05 || th > 0.09 {
		t.Fatalf("stop level %.3f is not the vol stop", th)
	}
	// The take-profit is not the subject of this replay.
	spec.Legs[0].TakeProfits = nil
	s := compileReplay(t, spec)

	start := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	path := []float64{0.25, 0.25, 0.20, 0.15, 0.13, 0.13, 0.20, 0.21}
	r := runReplay(t, s, start, path)

	if n := closeFills(r); n != 0 {
		t.Fatalf("%d exit fill(s) inside the noise band; trades %+v", n, r.Trades)
	}
	if r.Metrics.OpenAtEnd != 1 {
		t.Fatalf("position should still be open, OpenAtEnd=%d", r.Metrics.OpenAtEnd)
	}
	if r.Metrics.FinalEquity <= 40 {
		t.Fatalf("marked at 0.21 the position is still worth ~$45.8, got %.2f", r.Metrics.FinalEquity)
	}
}

// A real thesis failure still exits exactly once.
func TestReplayRealFailureExitsOnce(t *testing.T) {
	spec := SuggestSpec(observedThesis(0.01), 54.54)
	spec.Legs[0].TakeProfits = nil
	s := compileReplay(t, spec)

	start := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	path := []float64{0.25, 0.20, 0.12, 0.04, 0.04}
	r := runReplay(t, s, start, path)

	if n := closeFills(r); n != 1 {
		t.Fatalf("%d exit fill(s), want exactly 1; trades %+v", n, r.Trades)
	}
	if r.Metrics.ConditionsFired != 1 || r.Metrics.OpenAtEnd != 0 {
		t.Fatalf("fired=%d open=%d, want one exit and no open position", r.Metrics.ConditionsFired, r.Metrics.OpenAtEnd)
	}
}

// The 6c book omits the stop and holds to resolution.
func TestReplaySixCentBookHoldsToResolution(t *testing.T) {
	th := observedThesis(0.06)
	spec := SuggestSpec(th, 54.54)
	if spec == nil {
		t.Fatal("expected a spec")
	}
	if spec.Legs[0].StopLoss != nil {
		t.Fatalf("6c book must omit the stop, got %+v", spec.Legs[0].StopLoss)
	}
	spec.Legs[0].TakeProfits = nil
	s := compileReplay(t, spec)

	start := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	path := []float64{0.25, 0.20, 0.10, 0.04, 0.04}
	r := runReplay(t, s, start, path)

	if n := closeFills(r); n != 0 {
		t.Fatalf("%d exit fill(s) on a held-to-resolution leg; trades %+v", n, r.Trades)
	}
	if r.Metrics.OpenAtEnd != 1 {
		t.Fatalf("position should be held, OpenAtEnd=%d", r.Metrics.OpenAtEnd)
	}
}

// The red team may still propose a hand-picked THIS stop; only one outside the
// vol band survives, and it merges into the single stop condition.
func TestRedTeamStopInsideBandIsDropped(t *testing.T) {
	th := observedThesis(0.01)
	inside := Invalidation{Kind: "price", MarketID: "m", Outcome: "Yes", Op: "below", Threshold: 0.15}
	if !th.dropsNoiseStop(&inside, "YES") {
		t.Fatal("a 0.15 stop on a 0.25 premium is inside the noise band")
	}
	outside := Invalidation{Kind: "price", MarketID: "m", Outcome: "Yes", Op: "below", Threshold: 0.05}
	if th.dropsNoiseStop(&outside, "YES") {
		t.Fatal("a 0.05 stop is beyond the band and above the 4c floor")
	}
	// Below max(0.04, 2·spread) it only pays the spread, even outside the band.
	friction := Invalidation{Kind: "price", MarketID: "m", Outcome: "Yes", Op: "below", Threshold: 0.03}
	if !th.dropsNoiseStop(&friction, "YES") {
		t.Fatal("a 0.03 stop is inside the exit friction")
	}
	// On a NO leg the red team speaks in YES levels: YES above 0.40 is NO
	// below 0.60, inside the NO band; YES above 0.85 is NO below 0.15, outside.
	no := observedThesis(0.01)
	no.Side = "NO"
	insideNO := Invalidation{Kind: "price", MarketID: "m", Outcome: "Yes", Op: "above", Threshold: 0.40}
	if !no.dropsNoiseStop(&insideNO, "NO") {
		t.Fatal("YES above 0.40 is a NO stop inside the band")
	}
	outsideNO := Invalidation{Kind: "price", MarketID: "m", Outcome: "Yes", Op: "above", Threshold: 0.85}
	if no.dropsNoiseStop(&outsideNO, "NO") {
		t.Fatal("YES above 0.85 is a NO stop beyond the band")
	}

	// A normal move that wipes out the premium makes every stop inside the
	// band; the reason must not print a negative level.
	deep := observedThesis(0.01)
	deep.Side, deep.PMarket, deep.PDet, deep.PBlend = "NO", 0.60, 0.60, 0.60
	deepStop := Invalidation{Kind: "price", MarketID: "m", Outcome: "No", Op: "below", Threshold: 0.30}
	if reason := deep.stopDropReason(&deepStop, "NO"); !strings.Contains(reason, "wipes out") {
		t.Fatalf("negative vol stop reason = %q", reason)
	}

	// Non-Yes/No labels are still complements of the same binary market.
	updown := observedThesis(0.01)
	updown.Outcomes = []string{"Up", "Down"}
	updownInv := Invalidation{Kind: "price", MarketID: "m", Outcome: "Up", Op: "below", Threshold: 0.15}
	if !updown.dropsNoiseStop(&updownInv, "YES") {
		t.Fatal("Up/Down outcomes should behave like Yes/No")
	}
	updown.Side = "NO"
	if !updown.dropsNoiseStop(&Invalidation{Kind: "price", MarketID: "m", Outcome: "Up", Op: "above", Threshold: 0.40}, "NO") {
		t.Fatal("YES-style Up above 0.40 is a Down stop inside the band")
	}

	th.Invalidations = []Invalidation{outside}
	spec := SuggestSpec(th, 10)
	if spec.Legs[0].StopLoss == nil || spec.Legs[0].StopLoss.Threshold != 0.065 {
		t.Fatalf("the vol stop fires first and covers the outside level, got %+v", spec.Legs[0].StopLoss)
	}
	if len(spec.Legs[0].ExitWhen) != 0 {
		t.Fatalf("a same-market stop must not become a second condition: %+v", spec.Legs[0].ExitWhen)
	}

	// A level inside the band never becomes the stop: the vol stop wins.
	th.Invalidations = []Invalidation{inside}
	spec = SuggestSpec(th, 10)
	if spec.Legs[0].StopLoss == nil || spec.Legs[0].StopLoss.Threshold > 0.09 {
		t.Fatalf("the vol stop must survive a tighter hand-picked level: %+v", spec.Legs[0].StopLoss)
	}
}

func compileReplay(t *testing.T, spec *strategy.Spec) *strategy.Strategy {
	t.Helper()
	s, _, err := strategy.Compile(context.Background(), *spec, fakeRes{})
	if err != nil {
		t.Fatal(err)
	}
	if r := strategy.Validate(s); !r.Valid {
		t.Fatalf("compiled strategy is invalid: %v", r.Errors)
	}
	// One stop condition at most.
	n := 0
	for _, node := range s.Nodes {
		if node.Type == "CONDITION" && node.Condition != nil &&
			node.Condition.Signal == strategy.SigProbability && node.Condition.Trigger == "CROSS_BELOW" {
			n++
		}
	}
	if n > 1 {
		t.Fatalf("%d CROSS_BELOW conditions, want at most 1", n)
	}
	return s
}

func runReplay(t *testing.T, s *strategy.Strategy, start time.Time, path []float64) *backtest.Result {
	t.Helper()
	series := &backtest.Series{Venue: strategy.VenuePolymarket, Token: "m-yes", Label: "ETH touch"}
	for i, px := range path {
		series.T = append(series.T, start.Add(time.Duration(i)*time.Hour).Unix())
		series.Close = append(series.Close, px)
	}
	end := start.Add(time.Duration(len(path)+2) * time.Hour)
	r, err := backtest.Run(s, backtest.Data{Series: map[string]*backtest.Series{"m-yes": series}}, backtest.Params{
		Start: start, End: end,
		FeeBps: map[string]float64{strategy.VenuePolymarket: 0}, SlippageBps: map[string]float64{strategy.VenuePolymarket: 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func closeFills(r *backtest.Result) int {
	n := 0
	for _, tr := range r.Trades {
		if tr.Side == "CLOSE" || strings.HasPrefix(tr.Action, "MOVE_TO_WALLET") {
			n++
		}
	}
	return n
}

// A red-team stop expressed in YES terms on a NO leg must compile on the NO
// token, in NO units, not as a YES CROSS_ABOVE.
func TestSuggestSpecNoLegStopUsesLegUnits(t *testing.T) {
	th := observedThesis(0.01)
	th.Side, th.PBlend = "NO", 0.75
	th.Invalidations = []Invalidation{{Kind: "price", MarketID: "m", Outcome: "Yes", Op: "above", Threshold: 0.85}}
	spec := SuggestSpec(th, 10)
	if spec.Legs[0].StopLoss == nil || spec.Legs[0].StopLoss.Threshold != 0.35 {
		t.Fatalf("NO stop = %+v, want the 0.35 vol stop that fires first", spec.Legs[0].StopLoss)
	}
	if len(spec.Legs[0].ExitWhen) != 0 {
		t.Fatalf("the same-market stop became a second exit: %+v", spec.Legs[0].ExitWhen)
	}
	s := compileReplay(t, spec)
	if missing := Coverage(th, s); len(missing) != 0 {
		t.Fatalf("opposite-outcome stop should cover its invalidation, missing %+v", missing)
	}
	for _, n := range s.Nodes {
		if n.Type != "CONDITION" || n.Condition == nil || n.Condition.Trigger != "CROSS_BELOW" {
			continue
		}
		if n.Condition.Watch.TokenID != "m-no" || n.Condition.Threshold != 0.35 {
			t.Fatalf("stop watches %s at %v, want m-no at 0.35", n.Condition.Watch.TokenID, n.Condition.Threshold)
		}
	}

	// An invalidation with no explicit outcome defaults to the market's first
	// outcome (YES), and Coverage must read that the same way.
	th.Invalidations = []Invalidation{{Kind: "price", MarketID: "m", Op: "above", Threshold: 0.85}}
	spec = SuggestSpec(th, 10)
	if spec.Legs[0].StopLoss == nil || spec.Legs[0].StopLoss.Threshold != 0.35 {
		t.Fatalf("empty-outcome NO stop = %+v", spec.Legs[0].StopLoss)
	}
	s = compileReplay(t, spec)
	if missing := Coverage(th, s); len(missing) != 0 {
		t.Fatalf("empty-outcome stop should cover its invalidation, missing %+v", missing)
	}
}

func TestImpliedSpreadRoundsTheFiveCentBoundary(t *testing.T) {
	th := observedThesis(0)
	th.AskYes, th.AskNo = 0.20, 0.85 // 0.20 + 0.85 − 1 is 0.049999…
	if got := th.impliedSpread(); got != 0.05 {
		t.Fatalf("implied spread = %.17f, want 0.05", got)
	}
	if got, ok := VolStop(th, th.impliedSpread()); ok {
		t.Fatalf("a 5c book must omit the stop, got %.3f", got)
	}
}

func TestMergedStopsCoverEveryInvalidation(t *testing.T) {
	th := observedThesis(0.01)
	th.Invalidations = []Invalidation{
		{Kind: "price", MarketID: "m", Outcome: "Yes", Op: "below", Threshold: 0.08},
		{Kind: "price", MarketID: "m", Outcome: "Yes", Op: "below", Threshold: 0.05},
	}
	spec := SuggestSpec(th, 10)
	if spec.Legs[0].StopLoss == nil || spec.Legs[0].StopLoss.Threshold != 0.065 {
		t.Fatalf("the vol stop fires before both explicit levels: %+v", spec.Legs[0].StopLoss)
	}
	if len(spec.Legs[0].ExitWhen) != 0 {
		t.Fatalf("merged stops must not become extra conditions: %+v", spec.Legs[0].ExitWhen)
	}
	s := compileReplay(t, spec)
	if missing := Coverage(th, s); len(missing) != 0 {
		t.Fatalf("the vol stop covers both invalidations, missing %+v", missing)
	}
}

// A caller that supplies a premium series makes the non-barrier stop path live.
func TestForecastNonBarrierUsesSuppliedPremiumSeries(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	m := &polymarket.Market{ID: "np", Question: "Will X happen?", Outcomes: []string{"Yes", "No"},
		Prices: []float64{0.20, 0.80}, TokenIDs: []string{"y", "n"}, BestBid: 0.20, BestAsk: 0.21,
		Liquidity: 100_000, EndDate: now.AddDate(0, 0, 10).Format(time.RFC3339)}
	p := &Pipeline{LLM: fixedSampleLLM{p: 0.35}, Models: []string{"m1", "m2"}, Now: func() time.Time { return now }}
	th, err := p.Forecast(context.Background(), m, Options{Bankroll: 1000, PremiumSeries: []float64{0.20, 0.21, 0.19, 0.22, 0.20}})
	if err != nil {
		t.Fatal(err)
	}
	if th.Anchor != "none" || th.SuggestedSpec == nil || th.SuggestedSpec.Legs[0].StopLoss == nil {
		t.Fatalf("non-barrier premium-series stop missing: anchor=%s spec=%+v", th.Anchor, th.SuggestedSpec)
	}
	stop := th.SuggestedSpec.Legs[0].StopLoss.Threshold
	if stop <= 0 || stop >= th.PMarket {
		t.Fatalf("stop %.3f is not below the %0.3f premium", stop, th.PMarket)
	}
}

func TestNoVolRedTeamStopUsesFixedNoiseBand(t *testing.T) {
	th := observedThesis(0.01)
	th.Anchor, th.BarrierKind, th.PDet, th.Vol, th.VolSource = "", "", 0, 0, ""
	near := Invalidation{Kind: "price", MarketID: "m", Outcome: "Yes", Op: "below", Threshold: 0.22}
	if !th.dropsNoiseStop(&near, "YES") {
		t.Fatal("a 3c stop on a 25c mid is inside max(2×spread, 0.05)")
	}
	far := Invalidation{Kind: "price", MarketID: "m", Outcome: "Yes", Op: "below", Threshold: 0.15}
	if th.dropsNoiseStop(&far, "YES") {
		t.Fatal("a 10c stop is outside the fixed band")
	}
}

func TestCoverageDoesNotUseADipBuyAsAStop(t *testing.T) {
	spec := strategy.Spec{Name: "dip", PrincipalUSD: 50, Legs: []strategy.LegSpec{{
		Venue: "polymarket", Market: "m", Outcome: "Yes",
		EntryTiers: []strategy.EntryTier{{Op: "below", Threshold: 0.30, Pct: 100}},
	}}}
	s, _, err := strategy.Compile(context.Background(), spec, fakeRes{})
	if err != nil {
		t.Fatal(err)
	}
	th := observedThesis(0.01)
	th.Invalidations = []Invalidation{{Kind: "price", MarketID: "m", Outcome: "Yes", Op: "below", Threshold: 0.20}}
	if missing := Coverage(th, s); len(missing) != 1 {
		t.Fatalf("a CROSS_BELOW that buys is not a stop; missing = %+v", missing)
	}
}
