package thesis

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/strategy"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

func near(a, b, tol float64) bool { return math.Abs(a-b) <= tol }

func TestAggregateAndExtremize(t *testing.T) {
	med, iqr, ext, n := Aggregate([]Sample{{P: 0.6}, {P: 0.7}, {P: 0.65}, {P: 0.8}, {Err: "timeout"}, {P: 0}})
	if n != 4 || !near(med, 0.675, 1e-9) || !near(iqr, 0.0875, 1e-9) {
		t.Fatalf("median %v iqr %v n %v", med, iqr, n)
	}
	if ext <= med || !near(Extremize(0.5, math.Sqrt(3)), 0.5, 1e-9) || !near(Extremize(0.2, 1), 0.2, 1e-9) {
		t.Fatalf("extremize pushes away from 0.5: %v", ext)
	}
	if _, _, _, n := Aggregate(nil); n != 0 {
		t.Fatal("no samples")
	}
}

func TestBlendWeight(t *testing.T) {
	if BlendWeight(500_000, 0.4) != 0.3 || BlendWeight(20_000, 0.4) != 0.4 || BlendWeight(1_000, 0.4) != 0.5 || BlendWeight(1_000, 0.03) != 0.2 {
		t.Fatal("blend weights")
	}
	// Below 20 resolved theses the model weight is capped at 0.2; the
	// calibrated liquidity weighting returns at exactly 20 resolved.
	for _, resolved := range []int{0, 3, 19} {
		if got := BlendWeightWithCalibration(500_000, 0.4, resolved); got != UncalibratedBlendWeight {
			t.Fatalf("resolved %d weight = %v, want %v", resolved, got, UncalibratedBlendWeight)
		}
		if got := BlendWeightWithCalibration(1_000, 0.4, resolved); got != UncalibratedBlendWeight {
			t.Fatalf("thin market resolved %d weight = %v, want %v", resolved, got, UncalibratedBlendWeight)
		}
	}
	if got := BlendWeightWithCalibration(500_000, 0.4, 20); got != 0.3 {
		t.Fatalf("20 resolved liquid weight = %v, want 0.3", got)
	}
	if got := BlendWeightWithCalibration(1_000, 0.4, 20); got != 0.5 {
		t.Fatalf("20 resolved thin weight = %v, want 0.5", got)
	}
	if got := BlendWeightWithCalibration(1_000, 0.03, 20); got != 0.2 {
		t.Fatalf("extreme price weight = %v, want 0.2", got)
	}
}

func TestPriceKellyAndSize(t *testing.T) {
	// Fair 0.60 vs ask 0.50 with a 2% fee: edge 0.60 - 0.51 = 0.09 per share.
	pr := Price(0.60, 0.50, 0.52, 0.02, 30, 0.03)
	if pr.Side != "YES" || !near(pr.Edge, 0.09, 1e-9) || !near(pr.EdgeNo, 0.4-0.5304, 1e-9) {
		t.Fatalf("pricing: %+v", pr)
	}
	// Kelly for p=0.6 at cost 0.51: (0.6-0.51)/(0.49) = 0.1837, quarter = 0.0459.
	if !near(pr.Kelly, 0.0459, 1e-4) || !near(pr.ReturnPct, 17.647, 1e-3) || pr.AnnualizedPct < 500 {
		t.Fatalf("kelly/return: %+v", pr)
	}
	if pr := Price(0.30, 0.50, 0.52, 0.0, 30, 0.03); pr.Side != "NO" || !near(pr.Edge, 0.18, 1e-9) {
		t.Fatalf("NO side: %+v", pr)
	}
	if pr := Price(0.51, 0.50, 0.52, 0.02, 30, 0.03); pr.Side != "PASS" || pr.Kelly != 0 {
		t.Fatalf("no edge after fees should pass: %+v", pr)
	}
	usd, _ := Size(0.0459, 1000, 1_000_000, 0.51)
	if !near(usd, 45.9, 1e-9) {
		t.Fatalf("size %v", usd)
	}
	if usd, note := Size(0.0459, 1000, 1000, 0.51); usd != 20 || !strings.Contains(note, "2%") {
		t.Fatalf("liquidity cap: %v %q", usd, note)
	}
	if usd, note := Size(0.01, 20, 1e6, 0.5); usd != 0 || !strings.Contains(note, "minimum") {
		t.Fatalf("below minimum: %v %q", usd, note)
	}
}

type fakeRes struct{}

func (fakeRes) ResolveMarket(_ context.Context, venue, market, outcome string) (*strategy.ResolvedMarket, error) {
	switch venue {
	case strategy.VenuePolymarket:
		tok := market + "-yes"
		if strings.EqualFold(outcome, "No") {
			tok = market + "-no"
		}
		return &strategy.ResolvedMarket{Venue: venue, MarketID: market, TokenID: tok, Outcome: strings.ToUpper(outcome), Label: "m" + market, Price: 0.4,
			EndDate: "2026-12-31T00:00:00Z"}, nil
	case strategy.VenueHyperliquid:
		return &strategy.ResolvedMarket{Venue: venue, MarketID: "hl:" + market, TokenID: "hl:" + market, Outcome: "LONG", Label: market, Price: 100000, MaxLeverage: 40}, nil
	}
	return nil, errors.New("unknown venue")
}

func sampleThesis() *Thesis {
	return &Thesis{ID: "th_1", MarketID: "100", Question: "Will X happen?", Outcomes: []string{"Yes", "No"}, Side: "YES", PBlend: 0.62, PBlind: 0.7, PMarket: 0.55,
		Invalidations: []Invalidation{
			{Kind: "price", Venue: "polymarket", MarketID: "100", Outcome: "Yes", Op: "below", Threshold: 0.35, Description: "market prices it out"},
			{Kind: "price", Venue: "polymarket", MarketID: "200", Outcome: "Yes", Op: "above", Threshold: 0.8, Description: "rival wins primary"},
			{Kind: "price", Venue: "hyperliquid", Market: "BTC", Op: "below", Threshold: 70000, Description: "risk-off crash"},
			{Kind: "date", Date: "2026-11-30", Description: "no announcement by end of November"},
			{Kind: "news", Description: "candidate withdraws"},
		}}
}

func TestSuggestSpecCompilesAndCoversInvalidations(t *testing.T) {
	th := sampleThesis()
	spec := SuggestSpec(th, 25)
	if spec == nil || spec.PrincipalUSD != 25 || spec.Legs[0].Outcome != "Yes" || spec.Legs[0].TakeProfits[0].Threshold != 0.62 {
		t.Fatalf("spec: %+v", spec)
	}
	// The THIS-market stop is the leg's one stop; the other two price
	// invalidations stay as exits and the date is a time exit.
	if spec.Legs[0].StopLoss == nil || spec.Legs[0].StopLoss.Threshold != 0.35 || len(spec.Legs[0].ExitWhen) != 2 || spec.Legs[0].TimeExit == nil {
		t.Fatalf("every price invalidation should be an exit and the date a time exit: %+v", spec.Legs[0])
	}
	s, _, err := strategy.Compile(context.Background(), *spec, fakeRes{})
	if err != nil {
		t.Fatal(err)
	}
	if missing := Coverage(th, s); len(missing) != 0 {
		t.Fatalf("suggested spec should cover all compilable invalidations, missing %+v", missing)
	}
	for _, inv := range th.Invalidations[:4] {
		if inv.CoveredBy == "" {
			t.Errorf("%s not covered", inv.Description)
		}
	}
	// A strategy without the exits misses them.
	bare := *spec
	bare.Legs = []strategy.LegSpec{{Venue: "polymarket", Market: "100", Outcome: "Yes", AllocationPct: 100}}
	s2, _, err := strategy.Compile(context.Background(), bare, fakeRes{})
	if err != nil {
		t.Fatal(err)
	}
	if missing := Coverage(th, s2); len(missing) != 4 {
		t.Fatalf("bare strategy should miss 4 invalidations, got %d", len(missing))
	}
	if SuggestSpec(&Thesis{Side: "PASS"}, 10) != nil {
		t.Fatal("no spec for PASS")
	}
	no := sampleThesis()
	no.Side = "NO"
	if sp := SuggestSpec(no, 0); sp.Legs[0].Outcome != "No" || sp.Legs[0].TakeProfits[0].Threshold != 0.38 || sp.PrincipalUSD != 10 {
		t.Fatalf("NO spec: %+v", sp.Legs[0])
	}
}

func TestScoreAndCalibrate(t *testing.T) {
	var ts []Thesis
	for i := range 10 {
		th := Thesis{PBlind: 0.8, PExt: 0.87, PMarket: 0.6, PBlend: 0.66, Side: "YES"}
		outcome := 1.0
		if i >= 8 {
			outcome = 0
		}
		th.Scores = Score(&th, outcome)
		ts = append(ts, th)
	}
	ts = append(ts, Thesis{PBlind: 0.5}) // unresolved: ignored
	c := Calibrate(ts)
	if c.Resolved != 10 || c.Traded != 10 || c.WinRatePct != 80 || len(c.Buckets) != 1 || c.Buckets[0].HitRate != 0.8 {
		t.Fatalf("calibration: %+v", c)
	}
	// blind (0.8 on 80% hits) beats the market (0.6) here
	if !(c.BrierBlind < c.BrierMarket) || c.SkillBlend <= 0 || !strings.Contains(c.Note, "noise") {
		t.Fatalf("scores: %+v", c)
	}
}

// ---- pipeline with a fake LLM and search ----

type fakeLLM struct {
	mu      sync.Mutex
	prompts []string
}

func (f *fakeLLM) Complete(_ context.Context, model, system, user string, _ bool) (string, error) {
	f.mu.Lock()
	f.prompts = append(f.prompts, user)
	f.mu.Unlock()
	switch {
	case strings.Contains(system, "frame"):
		return `{"resolution":{"criteria":"X announces by Dec 31","source":"official site","deadline":"2026-12-31","edge_cases":["leaks don't count"],"status_quo":"NO"},
			"reference_class":"similar announcements","base_rate":0.3,"base_rate_query":"how often do X announce","sub_questions":["Will X decide?"],
			"search_queries":["X announcement","X plans"]}`, nil
	case strings.Contains(system, "risk manager"):
		return "```json\n" + `{"risks":["delay"],"kill_criteria":"no news by November","invalidations":[
			{"kind":"price","description":"market prices it out","market":"THIS","outcome":"Yes","op":"below","threshold":30},
			{"kind":"price","description":"rival favoured","market":"Will Y happen?","outcome":"Yes","op":"above","threshold":0.8},
			{"kind":"price","description":"unknown market","market":"Will Z?","op":"above","threshold":0.5},
			{"kind":"date","description":"deadline slips","date":"2026-11-30T00:00:00Z"}],
			"catalysts":[{"date":"2026-11-05","event":"conference"}]}` + "\n```", nil
	case strings.Contains(system, "superforecaster"):
		if strings.Contains(user, "OUTSIDE VIEW") {
			if model == "m2" {
				return `{"probability":"55%","rationale":"base rate","key_factors":["a"]}`, nil
			}
			return `{"probability":0.55,"rationale":"base rate","key_factors":["a"]}`, nil
		}
		if model == "m2" {
			return "not json", nil
		}
		return `{"probability":0.7,"rationale":"momentum","key_factors":["b"]}`, nil
	}
	return "", fmt.Errorf("unexpected prompt")
}

type fakeSearch struct{}

func (fakeSearch) News(_ context.Context, q string, _ research.NewsOptions) ([]research.Item, []string) {
	return []research.Item{
		{Title: "X plans announcement " + q, URL: "https://news.example/" + strings.ReplaceAll(q, " ", "-"), Source: "Example", Time: time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC),
			Text: "Polymarket traders give it a 62% chance. Officials said 40% of staff agree."},
		{Title: "Odds page", URL: "https://polymarket.com/event/x", Source: "Polymarket"},
	}, nil
}

func (fakeSearch) WebSearch(_ context.Context, q string, _ int, _ string, _ int) ([]research.WebResult, string, error) {
	return []research.WebResult{{Title: "Result for " + q, URL: "https://web.example/" + strings.ReplaceAll(q, " ", "-"), Snippet: "context", Provider: "ddg"}}, "ddg", nil
}

func TestPipelineForecast(t *testing.T) {
	f := &fakeLLM{}
	p := &Pipeline{LLM: f, Models: []string{"m1", "m2"}, FrameModel: "fast", Search: fakeSearch{}, RetryDelay: time.Nanosecond,
		Now: func() time.Time { return time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC) },
		Resolve: func(_ context.Context, ref string) (*polymarket.Market, error) {
			if ref == "Will Y happen?" {
				return &polymarket.Market{ID: "200", Question: ref, Outcomes: []string{"Yes", "No"}}, nil
			}
			return nil, errors.New("not found")
		}}
	m := &polymarket.Market{ID: "100", Question: "Will X happen?", Outcomes: []string{"Yes", "No"}, Prices: []float64{0.40, 0.60}, TokenIDs: []string{"t1", "t2"},
		BestBid: 0.39, BestAsk: 0.41, Liquidity: 200_000, EndDate: "2026-12-31T00:00:00Z", Description: "Resolves YES if X announces."}
	th, err := p.Forecast(context.Background(), m, Options{FeeRate: 0.02, Bankroll: 1000, Resolved: 40})
	if err != nil {
		t.Fatal(err)
	}
	// Samples: m1 outside .55, m1 inside .7, m2 outside .55; m2 inside answers
	// bad JSON twice and is retried on m1 (.7) → median .625.
	if len(th.Samples) != 4 || th.Samples[3].Err != "" || th.Samples[3].Model != "m1" || !strings.HasPrefix(th.Samples[3].Rationale, "(retry for m2)") || !near(th.PBlind, 0.625, 1e-9) {
		t.Fatalf("samples: %+v pblind %v", th.Samples, th.PBlind)
	}
	if th.PMarket != 0.40 || th.BlendWeight != 0.3 || !near(th.PBlend, 0.3*0.625+0.7*0.40, 1e-4) {
		t.Fatalf("blend: market %v w %v blend %v", th.PMarket, th.BlendWeight, th.PBlend)
	}
	// edge yes = 0.4675 - 0.41*1.02 = 0.0493 ≥ 0.03 → YES
	if th.Side != "YES" || !near(th.EdgeYes, 0.0493, 1e-4) || th.SuggestedSpec == nil {
		t.Fatalf("side %s edge %v", th.Side, th.EdgeYes)
	}
	for _, pr := range f.prompts {
		if strings.Contains(pr, "62%") || strings.Contains(pr, "0.40") || strings.Contains(pr, "0.41") {
			t.Fatalf("a prompt leaked the price: %s", pr)
		}
	}
	if !strings.Contains(strings.Join(f.prompts, " "), "40% of staff") {
		t.Fatal("non-odds numbers should survive the scrub")
	}
	for _, e := range th.Evidence {
		if PredictionSite(e.URL) {
			t.Fatalf("prediction-market page in evidence: %s", e.URL)
		}
	}
	inv := th.Invalidations
	if len(inv) != 4 || inv[0].MarketID != "100" || inv[0].Threshold != 0.30 || inv[1].MarketID != "200" || inv[2].Kind != "news" || !inv[2].Unresolved || inv[3].Date != "2026-11-30" {
		t.Fatalf("invalidations: %+v", inv)
	}
	if strings.Contains(strings.Join(th.Flags, " "), "uncalibrated") || th.DaysLeft != 77 {
		t.Fatalf("flags %v days %v", th.Flags, th.DaysLeft)
	}

	// With a richer ask no side clears the bar after fees.
	m.BestAsk, m.BestBid = 0.48, 0.46 // blend 0.5165 vs cost 0.4896: edge 0.027
	if th, err := p.Forecast(context.Background(), m, Options{FeeRate: 0.02, Bankroll: 1000, Resolved: 40}); err != nil || th.Side != "PASS" || th.SuggestedSpec != nil {
		t.Fatalf("expected PASS: %v %+v", err, th)
	}

	// With a lower ask the YES side clears the bar and gets a sized spec.
	m.BestAsk, m.BestBid = 0.33, 0.31
	th, err = p.Forecast(context.Background(), m, Options{FeeRate: 0.02, Bankroll: 1000, Resolved: 40})
	if err != nil {
		t.Fatal(err)
	}
	if th.Side != "YES" || th.SizeUSD <= 0 || th.SuggestedSpec == nil || th.SuggestedSpec.PrincipalUSD != th.SizeUSD {
		t.Fatalf("side %s size %v spec %+v", th.Side, th.SizeUSD, th.SuggestedSpec)
	}
	if len(th.SuggestedSpec.Legs[0].ExitWhen) != 1 || th.SuggestedSpec.Legs[0].TimeExit == nil {
		t.Fatalf("exits: %+v", th.SuggestedSpec.Legs[0])
	}
	// The red team's THIS stop at 0.30 is 2c from a 0.32 mid, inside the
	// fixed noise band, so it must not compile into a stop at all.
	if sl := th.SuggestedSpec.Legs[0].StopLoss; sl != nil {
		t.Fatalf("a stop 2c from mid should be dropped, got %+v", sl)
	}
	if len(th.Invalidations) != 3 {
		t.Fatalf("the noise-band THIS invalidation should be dropped, got %+v", th.Invalidations)
	}
}

// The result carries which volatility input priced the barrier, so a later
// reader can tell an ATR touch from a close-vol settlement.
func TestBarrierAnchorRecordsVolSource(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	m := &polymarket.Market{ID: "6507384", Question: "Will Bitcoin dip to $65,000 in November?", Outcomes: []string{"Yes", "No"},
		Prices: []float64{0.185, 0.815}, TokenIDs: []string{"y", "n"}, BestBid: 0.17, BestAsk: 0.20, Liquidity: 54976,
		EndDate: "2026-12-01T05:00:00Z"}
	p := &Pipeline{LLM: fixedSampleLLM{p: 0.35}, Models: []string{"m1", "m2"}, Now: func() time.Time { return now },
		Anchor: func(context.Context, string, time.Time) (VolInput, bool) {
			return VolInput{P: 0.20, Vol: 0.795, Source: "atr", Note: ""}, true
		}}
	th, err := p.Forecast(context.Background(), m, Options{FeeRate: 0.001, Bankroll: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if th.VolSource != "atr" || th.VolNote != "" {
		t.Fatalf("vol source not recorded: %+v", th)
	}
	// A callback that names no source is conservatively recorded as close.
	p.Anchor = func(context.Context, string, time.Time) (VolInput, bool) {
		return VolInput{P: 0.20, Vol: 0.795}, true
	}
	th, err = p.Forecast(context.Background(), m, Options{FeeRate: 0.001, Bankroll: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if th.VolSource != "close" {
		t.Fatalf("empty source should default to close: %+v", th)
	}
}

// fixedSampleLLM answers every blind sample with the same probability.
type fixedSampleLLM struct{ p float64 }

func (f fixedSampleLLM) Complete(_ context.Context, _, system, _ string, _ bool) (string, error) {
	switch {
	case strings.Contains(system, "You frame forecasting"):
		return `{"resolution":{"criteria":"c","source":"s","deadline":"2026-12-01","edge_cases":[],"status_quo":"NO"},"reference_class":"r","base_rate":null,"base_rate_query":"","sub_questions":[],"search_queries":[]}`, nil
	case strings.Contains(system, "calibrated superforecaster"):
		return fmt.Sprintf(`{"probability":%g,"rationale":"r","key_factors":[]}`, f.p), nil
	case strings.Contains(system, "skeptical risk manager"):
		return `{"risks":[],"kill_criteria":"","invalidations":[],"catalysts":[]}`, nil
	}
	return "", fmt.Errorf("unexpected system prompt: %s", system)
}

func TestBarrierAnchorClampsBlind(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	m := &polymarket.Market{ID: "6507384", Question: "Will Bitcoin dip to $65,000 in November?", Outcomes: []string{"Yes", "No"},
		Prices: []float64{0.185, 0.815}, TokenIDs: []string{"y", "n"}, BestBid: 0.17, BestAsk: 0.20, Liquidity: 54976,
		EndDate: "2026-12-01T05:00:00Z", Description: "Resolves YES if BTC touches 65,000."}
	p := &Pipeline{LLM: fixedSampleLLM{p: 0.35}, Models: []string{"m1", "m2"}, Now: func() time.Time { return now },
		Anchor: func(context.Context, string, time.Time) (VolInput, bool) {
			return VolInput{P: 0.109, Vol: 0.372, Source: "close"}, true
		}}
	th, err := p.Forecast(context.Background(), m, Options{FeeRate: 0.001, Bankroll: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if !near(th.PLLMRaw, 0.35, 1e-9) || !near(th.PBlind, 0.218, 1e-9) || !th.Clamped {
		t.Fatalf("clamp: raw %v blind %v clamped %v", th.PLLMRaw, th.PBlind, th.Clamped)
	}
	if th.Anchor != "barrier" || !near(th.PDet, 0.109, 1e-9) || !near(th.Vol, 0.372, 1e-9) || th.VolSource != "close" {
		t.Fatalf("anchor fields: %+v", th)
	}
	if !strings.Contains(strings.Join(th.Flags, " "), "clamped") {
		t.Fatalf("the clamp should be visible in flags: %v", th.Flags)
	}

	// Without an objective anchor the LLM median is untouched.
	p.Anchor = func(context.Context, string, time.Time) (VolInput, bool) { return VolInput{}, false }
	th, err = p.Forecast(context.Background(), m, Options{FeeRate: 0.001, Bankroll: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if !near(th.PBlind, 0.35, 1e-9) || th.Clamped || th.Anchor != "none" || th.PDet != 0 {
		t.Fatalf("the non-threshold path changed: %+v", th)
	}
}

func TestPriceGateOnROIAndCents(t *testing.T) {
	g := Gate{MinEdgeCents: 0.01, MinEdgeROI: 0.08}
	// 6.75c ask, p 0.0818, 0.35%/side: edge 1.406c, ROI 20.84%.
	pr := PriceWithGate(0.0818, 0.0675, 1-0.0675, 0.0035, 30, g)
	if pr.Side != "YES" || !near(pr.EdgeCents, 1.4064, 1e-3) || !near(pr.EdgeROI, 0.20835, 1e-4) {
		t.Fatalf("cheap contract should clear both bars: %+v", pr)
	}
	if pr.ReturnPct < 15 || pr.Kelly <= 0 {
		t.Fatalf("return and sizing: %+v", pr)
	}
	// The same side at 0.90 has a negative edge, so it clears neither bar.
	pr = PriceWithGate(0.0818, 0.90, 0, 0.0035, 30, g)
	if pr.Side != "PASS" || pr.EdgeCents >= 0 || pr.EdgeROI >= 0 || pr.GateNote == "" {
		t.Fatalf("0.90 ask must fail both bars: %+v", pr)
	}
	// A dust-price contract clears ROI (1c on 1c = 100%) but not the absolute
	// floor, which is exactly 1c.
	pr = PriceWithGate(0.02, 0.01, 0.99, 0, 30, g)
	if pr.Side != "PASS" || !near(pr.EdgeROI, 1, 1e-9) || !strings.Contains(pr.GateNote, "floor") {
		t.Fatalf("dust price must fail the cents floor: %+v", pr)
	}
}

func TestLegacyMinEdgeIsCentsOnly(t *testing.T) {
	o := Options{MinEdge: 0.03}
	g := o.edgeGate()
	if g.MinEdgeCents != 0.03 || g.MinEdgeROI != 0 || !g.LegacyCents {
		t.Fatalf("legacy override should disable the ROI gate: %+v", g)
	}
	// With only the legacy cents bar, a 3.25c edge on a 6.75c ask qualifies
	// even though the 8% ROI bar was not consulted.
	pr := PriceWithGate(0.10, 0.0675, 1-0.0675, 0, 30, g)
	if pr.Side != "YES" {
		t.Fatalf("legacy cents gate: %+v", pr)
	}
	o = Options{}
	g = o.edgeGate()
	if g.MinEdgeCents != 0.01 || g.MinEdgeROI != 0.08 {
		t.Fatalf("new defaults: %+v", g)
	}
}

// Charging the dearer side's fee to both sides billed every NO trade at up to
// twice the cost it would actually pay: at YES 0.335 the schedule is 4.65% of
// the spend on YES and 2.35% on NO.
func TestEachSidePaysItsOwnFee(t *testing.T) {
	// The ROI bar is left off: this test is about the fee arithmetic, and a 1.9c
	// edge on a 0.665 ask is a 2.9% return, under the desk's 8% bar.
	g := Gate{MinEdgeCents: 0.01}
	const yesAsk, noAsk = 0.335, 0.665
	feeYes, feeNo := 0.0465, 0.0235
	// p just under 1-p*(1+feeNo) so NO is marginally profitable only when its
	// own fee is used.
	p := 0.30
	own := PriceWithSidesFees(p, yesAsk, noAsk, feeYes, feeNo, 30, g)
	crude := PriceWithGate(p, yesAsk, noAsk, feeYes, 30, g) // old behaviour: dearer fee on both
	if own.EdgeNo <= crude.EdgeNo {
		t.Fatalf("NO edge with its own fee (%.4f) must beat the crude max-fee edge (%.4f)", own.EdgeNo, crude.EdgeNo)
	}
	if own.EdgeNo <= 0 {
		t.Fatalf("NO edge %.4f at p=%.2f should be positive with a 2.35%% fee", own.EdgeNo, p)
	}
	if own.Side != "NO" {
		t.Fatalf("side = %s, want NO", own.Side)
	}
}

// A short-dated trade can clear the economic bar with a smaller headline
// return: 5.7% over 9 days is ~200% annualized, and a flat 8% ROI bar refuses
// it for being short rather than for being bad.
func TestShortDatedTradeClearsOnAnnualized(t *testing.T) {
	// 1.3c edge on a 0.23 ask = 5.7% over 8.8 days -> ~1000% annualized.
	p := 0.245
	ask := 0.23
	cost := 0.23 * (1 + 0.0087)
	edge := p - cost
	if edge <= 0 {
		t.Fatalf("test setup: edge %.4f must be positive", edge)
	}
	strict := Gate{MinEdgeCents: 0.01, MinEdgeROI: 0.08}
	if got := PriceWithSidesFees(p, ask, 1-ask, 0.0087, 0.0087, 8.8, strict); got.Side != "PASS" {
		t.Fatalf("ROI-only gate should refuse a 5.7%% return, got %s", got.Side)
	}
	withAnn := strict
	withAnn.MinAnnualizedPct = 150
	if got := PriceWithSidesFees(p, ask, 1-ask, 0.0087, 0.0087, 8.8, withAnn); got.Side == "PASS" {
		t.Fatalf("annualized gate should accept a ~%.0f%% annualized trade", (math.Pow(1+edge/cost, 365/8.8)-1)*100)
	}
}

// viewLLM makes the two blind views disagree so the IQR stability gate can be
// exercised without relying on a model's real output.
type viewLLM struct{ outside, inside float64 }

func (v viewLLM) Complete(_ context.Context, _ string, system, user string, _ bool) (string, error) {
	switch {
	case strings.Contains(system, "You frame forecasting"):
		return `{"resolution":{"criteria":"c","source":"s","deadline":"2026-12-01","edge_cases":[],"status_quo":"NO"},"reference_class":"r","base_rate":null,"base_rate_query":"","sub_questions":[],"search_queries":[]}`, nil
	case strings.Contains(system, "calibrated superforecaster"):
		p := v.outside
		if strings.Contains(user, "INSIDE VIEW") {
			p = v.inside
		}
		return fmt.Sprintf(`{"probability":%g,"rationale":"r","key_factors":[]}`, p), nil
	case strings.Contains(system, "skeptical risk manager"):
		return `{"risks":[],"kill_criteria":"","invalidations":[],"catalysts":[]}`, nil
	}
	return "", fmt.Errorf("unexpected system prompt: %s", system)
}

func TestForecastSamplesTwoDistinctModelsAndViews(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	m := &polymarket.Market{ID: "div", Question: "Will X happen?", Outcomes: []string{"Yes", "No"},
		Prices: []float64{0.40, 0.60}, TokenIDs: []string{"y", "n"}, BestBid: 0.39, BestAsk: 0.41,
		Liquidity: 100_000, EndDate: now.AddDate(0, 0, 10).Format(time.RFC3339)}
	p := &Pipeline{LLM: fixedSampleLLM{p: 0.40}, Models: []string{"model-a", "model-b"}, Now: func() time.Time { return now }}
	th, err := p.Forecast(context.Background(), m, Options{Bankroll: 1000, Resolved: 0})
	if err != nil {
		t.Fatal(err)
	}
	models, views := map[string]bool{}, map[string]bool{}
	for _, s := range th.Samples {
		if s.Err != "" {
			t.Fatalf("unexpected sample error: %+v", s)
		}
		models[s.Model] = true
		views[s.View] = true
	}
	if len(th.Samples) != 4 || len(models) != 2 || len(views) != 2 {
		t.Fatalf("samples must be 2 distinct models x 2 views (4 total): samples=%+v models=%v views=%v", th.Samples, models, views)
	}
	// A caller cannot fake diversity by passing the same model twice.
	p.Models = []string{"model-a", "model-a"}
	if _, err := p.Forecast(context.Background(), m, Options{Bankroll: 1000}); err == nil || !strings.Contains(err.Error(), "two distinct forecast models") {
		t.Fatalf("one distinct model must be refused: %v", err)
	}
}

func TestPipelineCalibrationBlendWeightBoundary(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	m := &polymarket.Market{ID: "cal", Question: "Will X happen?", Outcomes: []string{"Yes", "No"},
		Prices: []float64{0.40, 0.60}, TokenIDs: []string{"y", "n"}, BestBid: 0.39, BestAsk: 0.41,
		Liquidity: 200_000, EndDate: now.AddDate(0, 0, 10).Format(time.RFC3339)}
	p := &Pipeline{LLM: fixedSampleLLM{p: 0.35}, Models: []string{"m1", "m2"}, Now: func() time.Time { return now }}
	uncal, err := p.Forecast(context.Background(), m, Options{Bankroll: 1000, Resolved: 19})
	if err != nil {
		t.Fatal(err)
	}
	if uncal.BlendWeight != UncalibratedBlendWeight || uncal.ResolvedTheses != 19 {
		t.Fatalf("19 resolved blend weight = %v (resolved %d), want %v", uncal.BlendWeight, uncal.ResolvedTheses, UncalibratedBlendWeight)
	}
	cal, err := p.Forecast(context.Background(), m, Options{Bankroll: 1000, Resolved: 20})
	if err != nil {
		t.Fatal(err)
	}
	if cal.BlendWeight != 0.3 || cal.ResolvedTheses != 20 {
		t.Fatalf("20 resolved liquid blend weight = %v (resolved %d), want 0.3", cal.BlendWeight, cal.ResolvedTheses)
	}
}

func TestForecastStabilityGateRejectsHighIQR(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	m := &polymarket.Market{ID: "iqr", Question: "Will X happen?", Outcomes: []string{"Yes", "No"},
		Prices: []float64{0.40, 0.60}, TokenIDs: []string{"y", "n"}, BestBid: 0.39, BestAsk: 0.41,
		Liquidity: 100_000, EndDate: now.AddDate(0, 0, 10).Format(time.RFC3339)}
	// 4 samples: .2, .6 from each model x view -> IQR .4 > .15.
	p := &Pipeline{LLM: viewLLM{outside: 0.20, inside: 0.60}, Models: []string{"m1", "m2"}, Now: func() time.Time { return now }}
	th, err := p.Forecast(context.Background(), m, Options{Bankroll: 1000, Resolved: 0})
	if err != nil {
		t.Fatal(err)
	}
	if !(th.IQR > MaxForecastIQR) {
		t.Fatalf("test setup: IQR = %v, want > %v", th.IQR, MaxForecastIQR)
	}
	if th.Side != "PASS" || th.SizeUSD != 0 || th.SuggestedSpec != nil || th.Kelly != 0 {
		t.Fatalf("an unstable forecast must not be sized or suggested: side=%s size=%v spec=%+v kelly=%v",
			th.Side, th.SizeUSD, th.SuggestedSpec, th.Kelly)
	}
	if !strings.Contains(th.SizingBlocked, "IQR") || !strings.Contains(strings.Join(th.Flags, " "), "sizing blocked") {
		t.Fatalf("IQR block should be recorded and flagged: blocked=%q flags=%v", th.SizingBlocked, th.Flags)
	}
	rec := Recommend(th, 1000)
	if !rec.Skipped || rec.USD != 0 || !strings.Contains(rec.Reason, "IQR") {
		t.Fatalf("sizing must be skipped with the stability reason: %+v", rec)
	}
}

func TestForecastReforecastSwingLockout(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	m := &polymarket.Market{ID: "swing", Question: "Will S happen?", Outcomes: []string{"Yes", "No"},
		Prices: []float64{0.165, 0.835}, TokenIDs: []string{"y", "n"}, BestBid: 0.16, BestAsk: 0.18,
		Liquidity: 100_000, EndDate: now.AddDate(0, 0, 10).Format(time.RFC3339)}
	p := &Pipeline{LLM: fixedSampleLLM{p: 0.50}, Models: []string{"m1", "m2"}, Now: func() time.Time { return now }}

	// A swing from 0.20 to 0.50 is 0.30 > 0.15: block sizing.
	prior := 0.20
	blocked, err := p.Forecast(context.Background(), m, Options{Bankroll: 1000, PriorPBlind: &prior})
	if err != nil {
		t.Fatal(err)
	}
	if !near(blocked.PriorPBlind, 0.20, 1e-9) || !near(blocked.PBlindSwing, 0.30, 1e-9) {
		t.Fatalf("swing not recorded: prior %v swing %v", blocked.PriorPBlind, blocked.PBlindSwing)
	}
	if blocked.Side != "PASS" || blocked.SizeUSD != 0 || blocked.SuggestedSpec != nil {
		t.Fatalf("a >0.15 re-forecast swing must lock out sizing: side=%s size=%v spec=%+v", blocked.Side, blocked.SizeUSD, blocked.SuggestedSpec)
	}
	if !strings.Contains(blocked.SizingBlocked, "swing") {
		t.Fatalf("swing block reason missing: %q", blocked.SizingBlocked)
	}
	rec := Recommend(blocked, 1000)
	if !rec.Skipped || rec.USD != 0 || !strings.Contains(rec.Reason, "swing") {
		t.Fatalf("sizing must report the swing lockout: %+v", rec)
	}

	// A swing of exactly 0.15 is allowed (the gate is strictly greater).
	prior = 0.35
	edge, err := p.Forecast(context.Background(), m, Options{Bankroll: 1000, PriorPBlind: &prior})
	if err != nil {
		t.Fatal(err)
	}
	if edge.SizingBlocked != "" || edge.Side != "YES" || edge.SizeUSD <= 0 || edge.SuggestedSpec == nil {
		t.Fatalf("a 0.15 swing / stable re-forecast should size: blocked=%q side=%s size=%v spec=%+v",
			edge.SizingBlocked, edge.Side, edge.SizeUSD, edge.SuggestedSpec)
	}
	if !near(edge.PBlindSwing, 0.15, 1e-9) {
		t.Fatalf("swing = %v, want 0.15", edge.PBlindSwing)
	}
}

// A re-forecast check against the real Anthropic fixture pair (r300 0.345 ->
// r310 0.515) would have been locked out by the 0.17 swing.
func TestAnthropicReforecastSwingWouldBeLockedOut(t *testing.T) {
	th := &Thesis{MarketID: "6072056", Side: "YES", PBlend: 0.437, PBlind: 0.515,
		PMarket: 0.385, AskYes: 0.386, AskNo: 0.616, FeeYes: 0.0317, Spread: 0.002,
		Liquidity: 1_000_000, PriorPBlind: 0.345, PBlindSwing: 0.17, ResolvedTheses: 0}
	th.SizingBlocked = "sizing blocked: re-forecast blind swing 0.17 exceeds 0.15 (prior 0.35)"
	th.Side = "PASS"
	rec := Recommend(th, 10_000)
	if !rec.Skipped || rec.USD != 0 || !strings.Contains(rec.Reason, "swing") {
		t.Fatalf("Anthropic re-forecast swing must lock out sizing: %+v", rec)
	}
}
