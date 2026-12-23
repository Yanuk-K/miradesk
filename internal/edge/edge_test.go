package edge

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/strategy"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

func approx(a, b, tol float64) bool { return math.Abs(a-b) <= tol }

func testRungs(now time.Time, asks []float64, noAsks []float64, depth float64, feeRate, feeExp float64) (polymarket.Event, map[string][]polymarket.Level) {
	labels := []string{"≤2.7%", "2.8%", "2.9%", "3.0%", "3.1%", "≥3.2%"}
	rungs := make([]FixtureMarket, len(labels))
	for i, lab := range labels {
		no := 0.85
		if len(noAsks) > i {
			no = noAsks[i]
		}
		rungs[i] = FixtureMarket{ID: "100" + string(rune('1'+i)), Label: lab, YesToken: "y" + string(rune('1'+i)), NoToken: "n" + string(rune('1'+i)),
			YesAsk: asks[i], NoAsk: no, Depth: depth, FeeRate: feeRate, FeeExponent: feeExp}
	}
	ev := FixtureEvent("900001", "US CPI YoY - Test Ladder", true, false, now.Add(30*24*time.Hour), rungs)
	return ev, FixtureBooks(rungs)
}

func TestDepthFeeMath(t *testing.T) {
	mf, bf := FeeForFill(0.5, 100, 0.01, 1)
	if !approx(mf, 0.25, 1e-9) || !approx(bf, 0.05, 1e-9) {
		t.Fatalf("fee c=0.01: market=%g builder=%g, want 0.25/0.05", mf, bf)
	}
	mf0, bf0 := FeeForFill(0.5, 100, 0, 1)
	if mf0 != 0 || !approx(bf0, 0.05, 1e-9) {
		t.Fatalf("fee c=0: market=%g builder=%g, want 0/0.05", mf0, bf0)
	}

	// Multi-level VWAP walk and exact fee: 10 @ .40 + 5 @ .50.
	legs := []LegBook{{MarketID: "m1", TokenID: "t1", Outcome: "YES", FeeKnown: true, FeeRate: 0.01, FeeExponent: 1,
		Asks: []polymarket.Level{{Price: 0.50, Size: 10}, {Price: 0.40, Size: 10}}}} // unsorted on purpose
	sets, vwap, fee, marginal, err := WalkBasket(legs, 15)
	if err != nil {
		t.Fatal(err)
	}
	if sets != 15 {
		t.Fatalf("sets=%g, want 15", sets)
	}
	wantVWAP := 10*0.40 + 5*0.50
	if !approx(vwap, wantVWAP, 1e-9) {
		t.Fatalf("vwap cost=%g, want %g", vwap, wantVWAP)
	}
	wantFee := 10*(0.01*0.4*0.6+0.001*0.4) + 5*(0.01*0.5*0.5+0.001*0.5)
	if !approx(fee, wantFee, 1e-9) {
		t.Fatalf("fee=%g, want %g", fee, wantFee)
	}
	// Next set after 15 buys 1 @ .50: .5 + .0025 + .0005.
	if !approx(marginal, 0.503, 1e-9) {
		t.Fatalf("marginal=%g, want 0.503", marginal)
	}
}

func TestDepthTailMinimumAndBudget(t *testing.T) {
	now := time.Now().UTC()
	asks := []float64{0.15, 0.15, 0.15, 0.15, 0.15, 0.03} // sum .78; tail 0.03
	ev, books := testRungs(now, asks, nil, 20, 0.01, 1)
	_ = ev
	legs := make([]LegBook, 0, 6)
	for i, tok := range []string{"y1", "y2", "y3", "y4", "y5", "y6"} {
		legs = append(legs, LegBook{MarketID: "m" + tok, TokenID: tok, Outcome: "YES", FeeKnown: true, FeeRate: 0.01, FeeExponent: 1,
			Asks: books[tok]})
		_ = i
	}
	q, err := SolveSets(legs, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if q.Feasible {
		t.Fatalf("tail depth 20 cannot clear the $1 minimum on a 3c rung: %+v", q)
	}
	// 40 shares on the tail: $1 minimum forces ceil(1/.03)=34 sets, depth caps at 40.
	asks = []float64{0.15, 0.15, 0.15, 0.15, 0.15, 0.03}
	_, books = testRungs(now, asks, nil, 40, 0.01, 1)
	for i, tok := range []string{"y1", "y2", "y3", "y4", "y5", "y6"} {
		legs[i].Asks = books[tok]
	}
	q, err = SolveSets(legs, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if !q.Feasible || q.MinSets != 34 || q.Sets != 40 {
		t.Fatalf("feasible sets=%v min=%v fillable=%v, want feasible min=34 sets=40: %+v", q.Feasible, q.MinSets, q.FillableSets, q)
	}
	if _, _, _, _, err := WalkBasket(legs, 10); err == nil {
		t.Fatal("target 10 below minSets 34 must be infeasible")
	}
	// The tail rung's min $1 cost really is 34 sets at 3c.
	if !approx(34*0.03, 1.02, 1e-9) || 33*0.03 >= 1 {
		t.Fatal("arithmetic sanity")
	}
}

func TestScanYESBasketAndFeeMath(t *testing.T) {
	now := time.Now().UTC()
	asks := []float64{0.05, 0.08, 0.12, 0.16, 0.22, 0.25}
	for _, rate := range []float64{0.01, 0} {
		ev, books := testRungs(now, asks, nil, 500, rate, 1)
		res := ScanEvents(t.Context(), []polymarket.Event{ev}, MapBook(books), ScanOptions{Now: now, UnitUSD: 50})
		if len(res.Opportunities) != 1 {
			t.Fatalf("rate=%g: opportunities=%d, want 1 (rej=%+v)", rate, len(res.Opportunities), res.Rejections)
		}
		o := res.Opportunities[0]
		if o.Kind != KindSumToOneYes || len(o.Legs) != 6 || o.FeeSource != "market" {
			t.Fatalf("rate=%g: opp=%+v", rate, o)
		}
		if o.Sets <= 0 || o.NetEVUSD <= 0 || o.APR < 15 || o.PayoutPerSet != 1 {
			t.Fatalf("rate=%g: bad economics %+v", rate, o)
		}
		if !approx(o.CostUSD, o.VWAPCostUSD+o.TotalFeeUSD, 1e-6) {
			t.Fatalf("rate=%g: cost=%g vwap=%g fee=%g", rate, o.CostUSD, o.VWAPCostUSD, o.TotalFeeUSD)
		}
		wantFee := 0.0
		for _, l := range o.Legs {
			p := l.VWAP
			wantFee += l.Shares * (rate*p*(1-p) + 0.001*p)
			if l.Qty != o.Sets || l.Shares != o.Sets {
				t.Fatalf("leg qty/shares mismatch: %+v sets=%g", l, o.Sets)
			}
		}
		if !approx(o.TotalFeeUSD, wantFee, 1e-5) {
			t.Fatalf("rate=%g: total fee=%g, want %g", rate, o.TotalFeeUSD, wantFee)
		}
		if rate == 0 && o.TotalFeeUSD >= 0.45 {
			t.Fatalf("fee-free market still charged market fee: %g", o.TotalFeeUSD)
		}
	}
}

func TestAugmentedEventRejectsYESButAllowsNO(t *testing.T) {
	now := time.Now().UTC()
	ev, books := testRungs(now, []float64{0.05, 0.08, 0.12, 0.16, 0.22, 0.25}, []float64{0.10, 0.10, 0.10, 0.10, 0.10, 0.10}, 500, 0.01, 1)
	ev.Augmented = true
	res := ScanEvents(t.Context(), []polymarket.Event{ev}, MapBook(books), ScanOptions{Now: now})
	for _, o := range res.Opportunities {
		if o.Kind == KindSumToOneYes {
			t.Fatalf("augmented event must not emit YES buy-all: %+v", o)
		}
	}
	foundRej := false
	for _, r := range res.Rejections {
		if r.Kind == KindSumToOneYes && r.Reason == "augmented" {
			foundRej = true
		}
	}
	if !foundRej {
		t.Fatalf("augmented YES rejection missing: %+v", res.Rejections)
	}
	// At most one listed rung wins even augmented: cheap NO buy-all is valid.
	foundNO := false
	for _, o := range res.Opportunities {
		if o.Kind == KindSumToOneNo {
			foundNO = true
			if o.PayoutPerSet != 5 || !approx(o.GrossPayoutUSD, 5*o.Sets, 1e-6) {
				t.Fatalf("NO buy-all payout=%g gross=%g sets=%g, want n-1=5", o.PayoutPerSet, o.GrossPayoutUSD, o.Sets)
			}
		}
	}
	if !foundNO {
		t.Fatalf("augmented NO buy-all should be allowed: rej=%+v", res.Rejections)
	}
}

func TestNOBasketPaysNMinusOne(t *testing.T) {
	now := time.Now().UTC()
	ev, books := testRungs(now, []float64{0.90, 0.90, 0.90, 0.90, 0.90, 0.90}, []float64{0.10, 0.10, 0.10, 0.10, 0.10, 0.10}, 500, 0.01, 1)
	opts := ScanOptions{Now: now, UnitUSD: 50}
	res := ScanEvents(t.Context(), []polymarket.Event{ev}, MapBook(books), opts)
	if len(res.Opportunities) != 1 {
		t.Fatalf("opportunities=%d want 1: %+v / %+v", len(res.Opportunities), res.Opportunities, res.Rejections)
	}
	o := res.Opportunities[0]
	if o.Kind != KindSumToOneNo || o.PayoutPerSet != 5 || len(o.Legs) != 6 {
		t.Fatalf("NO basket = %+v", o)
	}
	if !approx(o.GrossPayoutUSD, 5*o.Sets, 1e-6) {
		t.Fatalf("gross payout=%g want 5*sets=%g", o.GrossPayoutUSD, 5*o.Sets)
	}
	for _, l := range o.Legs {
		if l.Outcome != "NO" || !strings.HasPrefix(l.TokenID, "n") {
			t.Fatalf("NO leg bought wrong token/outcome: %+v", l)
		}
	}
	if o.NetEVUSD <= 0 || o.APR < 15 {
		t.Fatalf("NO basket economics = %+v", o)
	}
}

func TestLadderPairMonotonicOnlyWhenEVPositive(t *testing.T) {
	now := time.Now().UTC()
	end := now.Add(30 * 24 * time.Hour)
	mk := func(bYes, aNo float64) (polymarket.Event, map[string][]polymarket.Level) {
		// [3.0%, +inf) ⊂ [2.5%, +inf): A = 3.0% (narrow), B = 2.5% (wide).
		rungs := []FixtureMarket{
			{ID: "2001", Label: "2.5% or more", YesToken: "by", NoToken: "bn", YesAsk: bYes, NoAsk: 0.90, Depth: 500, FeeRate: 0.01, FeeExponent: 1},
			{ID: "2002", Label: "3.0% or more", YesToken: "ay", NoToken: "an", YesAsk: 0.90, NoAsk: aNo, Depth: 500, FeeRate: 0.01, FeeExponent: 1},
		}
		ev := FixtureEvent("900002", "US CPI cumulative thresholds", false, false, end, rungs)
		return ev, FixtureBooks(rungs)
	}
	ev, books := mk(0.60, 0.30) // cost .90, guaranteed $1
	res := ScanEvents(t.Context(), []polymarket.Event{ev}, MapBook(books), ScanOptions{Now: now})
	var pair *Opportunity
	for i := range res.Opportunities {
		if res.Opportunities[i].Kind == KindLadderPair {
			pair = &res.Opportunities[i]
		}
	}
	if pair == nil {
		t.Fatalf("expected profitable ladder_pair: opps=%+v rej=%+v", res.Opportunities, res.Rejections)
	}
	if len(pair.Legs) != 2 || pair.Legs[0].Outcome != "YES" || pair.Legs[0].MarketID != "2001" ||
		pair.Legs[1].Outcome != "NO" || pair.Legs[1].MarketID != "2002" {
		t.Fatalf("ladder pair legs wrong: %+v", pair.Legs)
	}
	if pair.PayoutPerSet != 1 || pair.NetEVUSD <= 0 || pair.APR < 15 {
		t.Fatalf("ladder pair economics wrong: %+v", pair)
	}

	// Priced over $1 -> no opportunity, rejected as monotonic.
	ev2, books2 := mk(0.70, 0.35)
	res2 := ScanEvents(t.Context(), []polymarket.Event{ev2}, MapBook(books2), ScanOptions{Now: now})
	for _, o := range res2.Opportunities {
		if o.Kind == KindLadderPair {
			t.Fatalf("overpriced pair must not emit: %+v", o)
		}
	}
	found := false
	for _, r := range res2.Rejections {
		if r.Kind == KindLadderPair && r.Action == "rejected_monotonic" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected rejected_monotonic rejection: %+v", res2.Rejections)
	}
}

func TestEventValidationRejectsUMAAndBadBooks(t *testing.T) {
	now := time.Now().UTC()
	asks := []float64{0.05, 0.08, 0.12, 0.16, 0.22, 0.25}
	opts := ScanOptions{Now: now}

	t.Run("uma proposed", func(t *testing.T) {
		ev, books := testRungs(now, asks, nil, 500, 0.01, 1)
		ev.Markets[2].UMAStatus = "proposed"
		res := ScanEvents(t.Context(), []polymarket.Event{ev}, MapBook(books), opts)
		if len(res.Opportunities) != 0 || len(res.Rejections) == 0 || res.Rejections[0].Reason != "uma_status" {
			t.Fatalf("UMA proposed must be rejected: opps=%+v rej=%+v", res.Opportunities, res.Rejections)
		}
	})
	t.Run("closed market", func(t *testing.T) {
		ev, books := testRungs(now, asks, nil, 500, 0.01, 1)
		ev.Markets[0].Closed = true
		res := ScanEvents(t.Context(), []polymarket.Event{ev}, MapBook(books), opts)
		if len(res.Opportunities) != 0 || res.Rejections[0].Reason != "closed_market" {
			t.Fatalf("closed market must be rejected: opps=%+v rej=%+v", res.Opportunities, res.Rejections)
		}
	})
	t.Run("missing fee data", func(t *testing.T) {
		ev, books := testRungs(now, asks, nil, 500, 0.01, 1)
		ev.Markets[1].FeeKnown = false
		res := ScanEvents(t.Context(), []polymarket.Event{ev}, MapBook(books), opts)
		if len(res.Opportunities) != 0 || res.Rejections[0].Reason != "fee_unknown" {
			t.Fatalf("missing fee schedule must be rejected: opps=%+v rej=%+v", res.Opportunities, res.Rejections)
		}
	})
	t.Run("empty books", func(t *testing.T) {
		ev, _ := testRungs(now, asks, nil, 500, 0.01, 1)
		empty := map[string][]polymarket.Level{}
		for _, m := range ev.Markets {
			for _, tok := range m.TokenIDs {
				empty[tok] = nil
			}
		}
		res := ScanEvents(t.Context(), []polymarket.Event{ev}, MapBook(empty), opts)
		if len(res.Opportunities) != 0 {
			t.Fatalf("empty books must emit nothing: %+v", res.Opportunities)
		}
	})
	t.Run("thin books", func(t *testing.T) {
		ev, books := testRungs(now, asks, nil, 2, 0.01, 1)
		res := ScanEvents(t.Context(), []polymarket.Event{ev}, MapBook(books), opts)
		if len(res.Opportunities) != 0 {
			t.Fatalf("thin books must emit nothing: %+v", res.Opportunities)
		}
	})
	t.Run("incomplete partition", func(t *testing.T) {
		ev, books := testRungs(now, asks, nil, 500, 0.01, 1)
		ev.Markets[0].GroupItem = "≤1.0%" // gap to 2.8%
		res := ScanEvents(t.Context(), []polymarket.Event{ev}, MapBook(books), opts)
		for _, o := range res.Opportunities {
			if o.Kind == KindSumToOneYes {
				t.Fatalf("incomplete partition must reject YES: %+v", o)
			}
		}
	})
}

func TestParseIntervalLiveLabels(t *testing.T) {
	cases := []struct {
		label string
		lo    float64
		hi    float64
		point bool
	}{
		{"≤3.2%", math.Inf(-1), 3.2, false},
		{"3.3%", 3.3, 3.3, true},
		{"≥4.3%", 4.3, math.Inf(1), false},
		{"1.0–1.4%", 1.0, 1.4, false},
		{"4.0-4.4%", 4.0, 4.4, false},
		{"6.2%+", 6.2, math.Inf(1), false},
		{"<1.0%", math.Inf(-1), 1.0, false},
		{"between 2.0% and 2.4%", 2.0, 2.4, false},
		{"-0.9 – -0.5%", -0.9, -0.5, false},
		{"-0.4%", -0.4, -0.4, true},
	}
	for _, c := range cases {
		iv, ok := parseInterval(c.label)
		if !ok {
			t.Fatalf("parse %q failed", c.label)
		}
		if iv.Lo != c.lo || iv.Hi != c.hi || iv.Point != c.point {
			t.Fatalf("parse %q = [%g,%g] point=%v, want [%g,%g] point=%v", c.label, iv.Lo, iv.Hi, iv.Point, c.lo, c.hi, c.point)
		}
	}
	// A real PPI-style discrete ladder is complete and exclusive.
	labels := []string{"≤5.2%", "5.3%", "5.4%", "5.5%", "5.6%", "5.7%", "5.8%", "5.9%", "6.0%", "6.1%", "6.2%+"}
	var rungs []rung
	for _, lab := range labels {
		iv, ok := parseInterval(lab)
		if !ok {
			t.Fatalf("parse %q failed", lab)
		}
		rungs = append(rungs, rung{iv: iv, label: lab})
	}
	ex, comp := partitionFlags(rungs)
	if !ex || !comp {
		t.Fatalf("PPI discrete ladder exclusive=%v complete=%v, want both true", ex, comp)
	}
	// UK style ranges with rounded gaps of 0.1 between bins.
	uk := []string{"<1.0%", "1.0–1.4%", "1.5–1.9%", "2.0–2.4%", "2.5–2.9%", "3.0–3.4%", "3.5–3.9%", "4.5%+"}
	rungs = nil
	for _, lab := range uk {
		iv, ok := parseInterval(lab)
		if !ok {
			t.Fatalf("parse %q failed", lab)
		}
		rungs = append(rungs, rung{iv: iv, label: lab})
	}
	ex, comp = partitionFlags(rungs)
	// Missing 4.0-4.4 is a real gap (4.5 - 3.9 = .6 > .1 tolerance).
	if !ex || comp {
		t.Fatalf("gapped UK ladder exclusive=%v complete=%v, want exclusive but incomplete", ex, comp)
	}
}

func TestCompileOpportunityShapeAndMaker(t *testing.T) {
	now := time.Now().UTC()
	ev, books := testRungs(now, []float64{0.05, 0.08, 0.12, 0.16, 0.22, 0.25}, nil, 500, 0.01, 1)
	res := ScanEvents(t.Context(), []polymarket.Event{ev}, MapBook(books), ScanOptions{Now: now, UnitUSD: 50})
	if len(res.Opportunities) == 0 {
		t.Fatal("no fixture opportunity")
	}
	opp := res.Opportunities[0]

	spec, err := BuildSpec(opp, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.Legs) != 6 {
		t.Fatalf("spec legs=%d", len(spec.Legs))
	}
	sum := 0.0
	for i, l := range spec.Legs {
		if !l.HoldToResolution || l.AllocationPct <= 0 {
			t.Fatalf("leg %d = %+v", i, l)
		}
		sum += l.AllocationPct
	}
	if !approx(sum, 100, 1e-6) {
		t.Fatalf("allocation sum=%g", sum)
	}
	// Allocation is proportional to cost including fees.
	total := 0.0
	for _, l := range opp.Legs {
		total += l.CostUSD + l.FeeUSD
	}
	for i, l := range opp.Legs {
		want := (l.CostUSD + l.FeeUSD) / total * 100
		if !approx(spec.Legs[i].AllocationPct, want, 0.01) {
			t.Fatalf("leg %d alloc=%g want ~%g", i, spec.Legs[i].AllocationPct, want)
		}
	}
	comp, err := CompileOpportunity(t.Context(), opp, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if comp.Shape.Class != strategy.ShapeArbBasket || !comp.Validation.Valid {
		t.Fatalf("shape=%q valid=%v warnings=%v", comp.Shape.Class, comp.Validation.Valid, comp.Validation.Errors)
	}

	// Maker request sets LimitPrice in the spec; the strategy compiler cannot
	// currently nest per-leg LIMIT_PRICE in SPLIT_100, so compile falls back
	// with a warning rather than returning an invalid graph.
	mspec, err := BuildSpec(opp, true)
	if err != nil {
		t.Fatal(err)
	}
	for i, l := range mspec.Legs {
		if l.LimitPrice <= 0 || l.LimitPrice >= 1 {
			t.Fatalf("maker leg %d limit_price=%g", i, l.LimitPrice)
		}
	}
	mcomp, err := CompileOpportunity(t.Context(), opp, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if !mcomp.Validation.Valid || len(mcomp.Warnings) == 0 || mcomp.Shape.Class != strategy.ShapeArbBasket {
		t.Fatalf("maker compile = shape %q valid=%v warnings=%v", mcomp.Shape.Class, mcomp.Validation.Valid, mcomp.Warnings)
	}
}

func TestLedgerRoundTripAndIdempotentMigrations(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	l, err := OpenLedger(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	// Both tables exist and a second open/migrate is a no-op.
	for _, tbl := range []string{"edge_opportunities", "edge_paper_trades"} {
		var n int
		if err := st.DB().QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, tbl).Scan(&n); err != nil || n != 1 {
			t.Fatalf("table %s missing: n=%d err=%v", tbl, n, err)
		}
	}
	if _, err := OpenLedger(st); err != nil {
		t.Fatalf("second OpenLedger must be idempotent: %v", err)
	}

	now := time.Now().UTC()
	ev, books := testRungs(now, []float64{0.05, 0.08, 0.12, 0.16, 0.22, 0.25}, nil, 500, 0.01, 1)
	res := ScanEvents(ctx, []polymarket.Event{ev}, MapBook(books), ScanOptions{Now: now, UnitUSD: 50})
	opp := res.Opportunities[0]
	rec := RecordFromOpportunity(opp, now, ActionShadow, "edge-test-strategy", "run-1", "open")
	oppID, err := l.LogOpportunity(ctx, rec)
	if err != nil || oppID <= 0 {
		t.Fatalf("log opportunity id=%d err=%v", oppID, err)
	}
	legs, _ := json.Marshal(opp.Legs)
	tradeID, err := l.LogTrade(ctx, TradeRecord{OpportunityID: oppID, TS: now.Unix(), Kind: opp.Kind, EventID: opp.EventID,
		LegsJSON: legs, Sets: opp.Sets, CostUSD: opp.CostUSD, FeeUSD: opp.TotalFeeUSD, FeeSource: opp.FeeSource,
		ExpectedPayoutUSD: opp.GrossPayoutUSD, NetEVUSD: opp.NetEVUSD, APR: opp.APR, Action: ActionShadow,
		StrategyID: "edge-test-strategy", Status: "open", OpenedAt: now.Unix()})
	if err != nil || tradeID <= 0 {
		t.Fatalf("log trade id=%d err=%v", tradeID, err)
	}
	rep, err := l.Report(ctx, true, 10)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Opportunities != 1 || rep.PaperTrades != 1 || rep.ByKind[KindSumToOneYes] == nil || math.Abs(rep.TotalNetEVUSD-opp.NetEVUSD) > 1e-4 {
		t.Fatalf("report = %+v", rep)
	}
	if err := l.SettleTrade(ctx, tradeID, "settled", opp.GrossPayoutUSD-opp.CostUSD, "test settle"); err != nil {
		t.Fatal(err)
	}
	trades, err := l.ListTrades(ctx, 5)
	if err != nil || len(trades) != 1 || trades[0].Status != "settled" || trades[0].RealizedPnLUSD <= 0 {
		t.Fatalf("trades = %+v err=%v", trades, err)
	}
	// Independent path opens its own sqlite file with the same tables.
	path := t.TempDir() + "/edge.db"
	l2, err := OpenLedgerPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()
	if err := l2.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
}
