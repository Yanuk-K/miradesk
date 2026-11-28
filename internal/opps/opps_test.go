package opps

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/strategy"
	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

var now = time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)

func mkt(id, q, group string, bid, ask float64, end string) polymarket.Market {
	return polymarket.Market{ID: id, Question: q, GroupItem: group, Outcomes: []string{"Yes", "No"}, TokenIDs: []string{id + "y", id + "n"},
		Prices: []float64{(bid + ask) / 2, 1 - (bid+ask)/2}, BestBid: bid, BestAsk: ask, EndDate: end, Liquidity: 50000, Volume24h: 10000}
}

const end = "2026-11-15T00:00:00Z"

func TestSumToOne(t *testing.T) {
	// Exhaustive exclusive outcomes whose asks sum to 0.90: buy every YES.
	cheap := polymarket.Event{ID: "e1", Title: "Who wins?", NegRisk: true, Liquidity: 1e6, Markets: []polymarket.Market{
		mkt("a", "Will A win?", "A", 0.29, 0.30, end), mkt("b", "Will B win?", "B", 0.29, 0.30, end), mkt("c", "Will C win?", "C", 0.29, 0.30, end)}}
	// Bids sum to 1.2: buy every NO (pays 2, costs 3 - 1.2 = 1.8).
	rich := polymarket.Event{ID: "e2", Title: "Which party?", NegRisk: true, Augmented: true, Markets: []polymarket.Market{
		mkt("x", "X?", "X", 0.40, 0.41, end), mkt("y", "Y?", "Y", 0.40, 0.41, end), mkt("z", "Z?", "Z", 0.40, 0.41, end)}}
	// Augmented with asks < 1: not exhaustive, so no YES basket.
	aug := polymarket.Event{ID: "e3", Title: "Nominee?", NegRisk: true, Augmented: true, Markets: []polymarket.Market{
		mkt("p", "P?", "P", 0.30, 0.31, end), mkt("q", "Q?", "Q", 0.30, 0.31, end)}}
	// Fair pricing: nothing.
	fair := polymarket.Event{ID: "e4", Title: "Fair", NegRisk: true, Markets: []polymarket.Market{
		mkt("f1", "F1?", "F1", 0.49, 0.51, end), mkt("f2", "F2?", "F2", 0.49, 0.51, end)}}
	os := SumToOne([]polymarket.Event{cheap, rich, aug, fair}, 0.02, now)
	if len(os) != 2 {
		t.Fatalf("want the YES basket on e1 and the NO basket on e2, got %d: %+v", len(os), os)
	}
	yes, no := os[0], os[1]
	// YES: each 0.30 leg pays max(2%, 7%×0.70 + 0.1%) = 5.0% → 0.90 × 1.05 = 0.945, edge 0.055.
	if yes.EventID != "e1" || !near(yes.Edge, 0.055) || len(yes.Legs) != 3 || yes.Legs[0].Outcome != "Yes" {
		t.Fatalf("yes basket: %+v", yes)
	}
	// min sets: max(5, 1/0.30) = 5 → $4.73
	if yes.MinUSD != 4.73 || yes.Spec == nil || len(yes.Spec.Legs) != 3 {
		t.Fatalf("min principal / spec: %v %+v", yes.MinUSD, yes.Spec)
	}
	sumPct := 0.0
	for _, l := range yes.Spec.Legs {
		sumPct += l.AllocationPct
	}
	if math.Abs(sumPct-100) > 1e-9 {
		t.Fatalf("allocations must sum to 100, got %v", sumPct)
	}
	// NO: three 0.60 legs, each paying max(2%, 7%×0.40 + 0.1%) = 2.9% →
	// 1.8 × 1.029 = 1.8522, payout 2, edge 0.1478.
	if no.EventID != "e2" || !near(no.Edge, 0.1478) || no.Legs[0].Outcome != "No" || no.Details["payout_per_set"] != 2.0 {
		t.Fatalf("no basket: %+v", no)
	}
	// High fees kill the YES basket.
	if os := SumToOne([]polymarket.Event{cheap}, 0.12, now); len(os) != 0 {
		t.Fatalf("12%% fees should erase it: %+v", os)
	}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-3 }

func TestLadders(t *testing.T) {
	byDate := polymarket.Event{ID: "d", Title: "Agreement by...?", Markets: []polymarket.Market{
		mkt("d1", "Agreement by October 31?", "October 31", 0.35, 0.36, end),   // narrow but priced above…
		mkt("d2", "Agreement by December 31?", "December 31", 0.28, 0.30, end), // …the wider rung
		mkt("d3", "Agreement by March 31, 2027?", "March 31, 2027", 0.50, 0.52, end),
	}}
	through := polymarket.Event{ID: "t", Title: "Ceasefire continues through...?", Markets: []polymarket.Market{
		mkt("t1", "Ceasefire continues through October 31?", "October 31", 0.60, 0.62, end),
		mkt("t2", "Ceasefire continues through December 31?", "December 31", 0.70, 0.72, end), // narrower yet richer
	}}
	strikes := polymarket.Event{ID: "s", Title: "What price will Bitcoin hit in October?", Markets: []polymarket.Market{
		mkt("s1", "Will Bitcoin reach $100,000 in October?", "↑ 100,000", 0.20, 0.21, end),
		mkt("s2", "Will Bitcoin reach $110,000 in October?", "↑ 110,000", 0.25, 0.26, end), // higher strike priced higher
		mkt("s3", "Will Bitcoin dip to $70,000 in October?", "↓ 70,000", 0.10, 0.11, end),
	}}
	// "Sunderland" must not read as "under"; and mixed lines aren't a ladder.
	sports := polymarket.Event{ID: "x", Title: "Torreense vs. Sunderland AFC - More Markets", Markets: []polymarket.Market{
		mkt("x1", "O/U 2.5", "O/U 2.5", 0.6, 0.62, end), mkt("x2", "Sunderland (-4.5)", "Sunderland (-4.5)", 0.07, 0.08, end)}}
	os := Ladders([]polymarket.Event{byDate, through, strikes, sports}, 0.02, now)
	got := map[string]Opportunity{}
	for _, o := range os {
		got[o.EventID] = o
	}
	if len(os) != 3 || got["x"].ID != "" {
		t.Fatalf("want one hit per mispriced ladder (d, t, s), got %d: %v", len(os), keysOf(got))
	}
	d := got["d"]
	// Buy YES Dec (0.30) + NO Oct (1-0.35=0.65), each at its own fee
	// (5.0% and 2.55%): 0.315 + 0.6666 = 0.9816 → edge 0.0184.
	if d.Details["narrow"] != "October 31" || d.Details["wide"] != "December 31" || !near(d.Edge, 0.0184) {
		t.Fatalf("date ladder: %+v", d)
	}
	if tt := got["t"]; tt.Details["narrow"] != "December 31" || tt.Legs[0].MarketID != "t1" || tt.Legs[1].MarketID != "t2" || tt.Legs[1].Outcome != "No" {
		t.Fatalf("'through' ladder narrows with time: %+v", tt)
	}
	if s := got["s"]; s.Details["narrow"] != "↑ 110,000" || s.Legs[0].MarketID != "s1" {
		t.Fatalf("strike ladder: %+v", s)
	}
}

func keysOf(m map[string]Opportunity) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestParseDate(t *testing.T) {
	for in, want := range map[string]string{"October 31": "2026-10-31", "March 31": "2027-03-31", "December 31, 2028": "2028-12-31", "June": "2027-06-30"} {
		d, ok := parseDate(in, now)
		if !ok || d.Format("2006-01-02") != want {
			t.Errorf("parseDate(%q) = %v %v, want %s", in, d, ok, want)
		}
	}
	if _, ok := parseDate("72,000", now); ok {
		t.Error("numbers aren't dates")
	}
	if !hasWord("ceasefire continues through", "through") || hasWord("Sunderland AFC", "under") || !hasWord("agreement by...?", "by") {
		t.Error("word matching")
	}
}

func TestProbAndCrypto(t *testing.T) {
	// At the money, P(above) ≈ 0.5 minus a little drift; touch ≈ 2·P(above).
	if p := Prob("above", 100, 100, 0.5, 0.25); math.Abs(p-0.45) > 0.01 {
		t.Fatalf("above ATM %v", p)
	}
	if p := Prob("touch_up", 100, 120, 0.5, 0.25); math.Abs(p-2*(1-ncdf(math.Log(1.2)/(0.5*0.5)))) > 1e-9 {
		t.Fatalf("touch %v", p)
	}
	if Prob("touch_down", 100, 120, 0.5, 0.25) != 1 {
		t.Fatal("a down-strike above spot is already touched")
	}
	ev := polymarket.Event{ID: "c", Title: "Bitcoin above ___ on October 22?", Liquidity: 1e6, Markets: []polymarket.Market{
		// 7 days, spot 80k, vol 40%: P(>100k) is tiny; the market says 20%.
		mkt("c1", "Will the price of Bitcoin be above $100,000 on October 22?", "100,000", 0.19, 0.21, "2026-10-22T16:00:00Z"),
		mkt("c2", "Will the price of Bitcoin be above $80,000 on October 22?", "80,000", 0.47, 0.49, "2026-10-22T16:00:00Z"),
	}}
	if CoinOf(ev.Title) != "BTC" || len(CryptoEvents([]polymarket.Event{ev})) != 1 {
		t.Fatal("crypto event detection")
	}
	os := Crypto([]polymarket.Event{ev}, map[string]float64{"BTC": 80000}, map[string]float64{"BTC": 0.4}, 0.02, now)
	if len(os) != 1 || os[0].MarketID != "c1" || os[0].Details["side"] != "NO" || os[0].Note != "" {
		t.Fatalf("want a robust NO on the 100k strike only: %+v", os)
	}
	// An edge of 0.055 that more volatility (1.25σ) would erase is fragile.
	exp := "2026-12-31T00:00:00Z"
	years := 77.5 / 365
	p0, p1 := Prob("above", 80000, 100000, 0.4, years), Prob("above", 80000, 100000, 0.5, years)
	if p1-p0 < 0.04 {
		t.Fatalf("test setup: vol sensitivity %v", p1-p0)
	}
	bid := 1 - ((1 - p0) - 0.055) // NO costs 1-bid: edge 0.055 on NO
	fr := polymarket.Event{ID: "f", Title: "Bitcoin above ___ on December 31?", Markets: []polymarket.Market{
		mkt("f1", "Will the price of Bitcoin be above $100,000 on December 31?", "100,000", bid, bid+0.04, exp)}}
	os = Crypto([]polymarket.Event{fr}, map[string]float64{"BTC": 80000}, map[string]float64{"BTC": 0.4}, 0, time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC))
	if len(os) != 1 || !strings.HasPrefix(os[0].Note, "Fragile") {
		t.Fatalf("an edge 1.25σ erases should be flagged fragile: %+v", os)
	}
}

// TestCryptoSkipsDegenerateBooks is hardening, not a bug fix. tradable()
// already drops the obvious resolved [1,0] book; this covers a market that is
// resolving, resolved or empty by the time a scan reads it but still shows a
// two-sided quote. The book alone is not evidence that the market trades.
func TestCryptoSkipsDegenerateBooks(t *testing.T) {
	const endDate = "2026-11-15T00:00:00Z"
	spot := map[string]float64{"BTC": 80000}
	vol := map[string]float64{"BTC": 0.4}
	base := func() polymarket.Market {
		return mkt("d1", "Will the price of Bitcoin be above $100,000 on November 15?", "100,000", 0.19, 0.21, endDate)
	}
	scan := func(m polymarket.Market) []Opportunity {
		ev := polymarket.Event{ID: "d", Title: "Bitcoin above ___ on November 15?", Liquidity: 1e6, Markets: []polymarket.Market{m}}
		return Crypto([]polymarket.Event{ev}, spot, vol, 0.02, now)
	}
	// Control: the untouched market does produce a NO opportunity, so each
	// case below fails only because of the field it sets.
	if os := scan(base()); len(os) != 1 {
		t.Fatalf("control: want one opportunity, got %+v", os)
	}
	cases := []struct {
		name   string
		mutate func(*polymarket.Market)
	}{
		{"zero liquidity", func(m *polymarket.Market) { m.Liquidity = 0 }},
		{"zero liquidity and [1,0] prices", func(m *polymarket.Market) { m.Liquidity, m.Prices = 0, []float64{1, 0} }},
		{"resolved [1,0] prices behind a live quote", func(m *polymarket.Market) { m.Prices = []float64{1, 0} }},
		{"zero outcome price", func(m *polymarket.Market) { m.Prices = []float64{0, 1} }},
		{"touch at the boundary", func(m *polymarket.Market) { m.BestBid, m.BestAsk, m.Prices = 0.994, 0.995, []float64{0.994, 0.006} }},
	}
	for _, c := range cases {
		m := base()
		c.mutate(&m)
		if os := scan(m); len(os) != 0 {
			t.Errorf("%s: want no opportunities, got %+v", c.name, os)
		}
	}
}

func TestDetProbAgreesWithCrypto(t *testing.T) {
	spot, vol := 76430.0, 0.372
	tnow := time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 1, 5, 0, 0, 0, time.UTC)
	q := "Will Bitcoin dip to $65,000 in November?"
	p, kind, strike, ok := DetProb(q, spot, vol, end, tnow)
	if !ok || kind != "touch_down" || strike != 65000 {
		t.Fatalf("DetProb = %v %q %v %v", p, kind, strike, ok)
	}
	ev := polymarket.Event{ID: "6507384e", Title: "What price will Bitcoin hit in November?", Liquidity: 1e6, Markets: []polymarket.Market{{
		ID: "6507384", Question: q, GroupItem: "↓ 65,000", Outcomes: []string{"Yes", "No"}, TokenIDs: []string{"y", "n"},
		Prices: []float64{0.185, 0.815}, BestBid: 0.17, BestAsk: 0.20, EndDate: end.Format(time.RFC3339), Liquidity: 1e6,
	}}}
	os := Crypto([]polymarket.Event{ev}, map[string]float64{"BTC": spot}, map[string]float64{"BTC": vol}, polymarket.BuilderFeeRate, tnow)
	if len(os) != 1 {
		t.Fatalf("want one threshold hit, got %+v", os)
	}
	got, ok := os[0].Details["p_det"].(float64)
	if !ok || math.Abs(got-p) > 1e-9 {
		t.Fatalf("Crypto p_det %v != DetProb %v", os[0].Details["p_det"], p)
	}
}

func TestLongshotsFundingNews(t *testing.T) {
	politics := polymarket.Event{ID: "p", Title: "Peace deal by October 31?", Tags: []string{"politics"}, Markets: []polymarket.Market{
		mkt("l1", "Peace deal by October 31?", "", 0.06, 0.07, "2026-10-31T00:00:00Z"),
	}}
	rising := mkt("l2", "Rising?", "", 0.06, 0.07, "2026-10-31T00:00:00Z")
	rising.Change1w = 0.05
	politics.Markets = append(politics.Markets, rising)
	sport := polymarket.Event{ID: "s", Title: "Game", Tags: []string{"sports"}, Markets: []polymarket.Market{mkt("l3", "Underdog wins?", "", 0.06, 0.07, end)}}
	ls := Longshots([]polymarket.Event{politics, sport}, 0.02, now)
	if len(ls) != 1 || ls[0].MarketID != "l1" || ls[0].Legs[0].Outcome != "No" {
		t.Fatalf("longshots: %+v", ls)
	}
	// NO at 0.94 * 1.02 = 0.9588 → +4.3% in 15.5 days
	if !near(ls[0].ReturnPct/100, (1-0.9588)/0.9588) {
		t.Fatalf("return %v", ls[0].ReturnPct)
	}

	hist := make([]hyperliquid.Funding, 200)
	for i := range hist {
		hist[i] = hyperliquid.Funding{Rate: 0.0000125 + 0.000002*float64(i%5-2)}
	}
	perps := []hyperliquid.Perp{{Coin: "HOT", FundingHourly: 0.0001, FundingAPR: 87.6, OIUSD: 50e6}, {Coin: "CALM", FundingHourly: 0.0000125, FundingAPR: 11, OIUSD: 50e6}}
	fs := Funding(perps, map[string][]hyperliquid.Funding{"HOT": hist, "CALM": hist}, now)
	if len(fs) != 1 || fs[0].Coin != "HOT" || fs[0].Details["receiving_side"] != "SHORT" {
		t.Fatalf("funding: %+v", fs)
	}

	m := mkt("n1", "Will X resign?", "", 0.30, 0.31, end)
	m.Change1h, m.Change1d = 0.0, 0.01
	var items []research.Item
	for i := range 5 {
		items = append(items, research.Item{Title: fmt.Sprintf("story %d", i), Time: now.Add(-time.Duration(i) * time.Hour)})
	}
	if ns := NewsLag([]polymarket.Market{m}, map[string][]research.Item{"n1": items}, now); len(ns) != 1 || ns[0].Details["fresh_items"] != 5 {
		t.Fatalf("news lag: %+v", ns)
	}
	// A steady stream (12 stories over the prior 18 hours) isn't a burst.
	steady := append([]research.Item(nil), items...)
	for i := range 12 {
		steady = append(steady, research.Item{Title: "old", Time: now.Add(-time.Duration(7+i) * time.Hour)})
	}
	if ns := NewsLag([]polymarket.Market{m}, map[string][]research.Item{"n1": steady}, now); len(ns) != 0 {
		t.Fatalf("steady news isn't a burst: %+v", ns)
	}
	m.Change1h = 0.05 // already moving
	if ns := NewsLag([]polymarket.Market{m}, map[string][]research.Item{"n1": items}, now); len(ns) != 0 {
		t.Fatal("a moving market isn't lagging")
	}
	if NewsQuery("Will X resign?") != "X resign" {
		t.Fatal("news query")
	}
}

func TestRepoLifecycle(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &Repo{Store: st}
	a := Opportunity{ID: oppID(KindLongshot, "m1"), Kind: KindLongshot, Title: "a", Score: 30}
	b := Opportunity{ID: oppID(KindLongshot, "m2"), Kind: KindLongshot, Title: "b", Score: 50}
	for _, o := range []*Opportunity{&a, &b} {
		if err := r.Save(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.SetStatus(ctx, a.ID, StatusDismissed, "not interested"); err != nil {
		t.Fatal(err)
	}
	// Next scan finds only a: b expires, a stays dismissed.
	a.Score = 35
	_ = r.Save(ctx, &a)
	if n, _ := st.ExpireOpportunities(ctx, KindLongshot, []string{a.ID}); n != 1 {
		t.Fatalf("expired %d", n)
	}
	got, _ := r.Get(ctx, a.ID)
	if got.Status != StatusDismissed || got.Score != 35 || got.Note != "not interested" {
		t.Fatalf("a: %+v", got)
	}
	// b comes back: new again.
	_ = r.Save(ctx, &b)
	if got, _ := r.Get(ctx, b.ID); got.Status != StatusNew {
		t.Fatalf("b should be new again, is %s", got.Status)
	}
	if err := r.LinkThesis(ctx, b.ID, "th_1"); err != nil {
		t.Fatal(err)
	}
	list, _ := r.List(ctx, []string{StatusNew, StatusForecast}, nil, 10)
	if len(list) != 1 || list[0].ThesisID != "th_1" || list[0].Status != StatusForecast {
		t.Fatalf("list: %+v", list)
	}
	if _, err := KindsArg("ladder, nope"); err == nil {
		t.Fatal("unknown kind")
	}
	_ = strategy.Spec{}
}

// The scan runs scanners in parallel over the same events.
func TestScannersConcurrently(t *testing.T) {
	evs := []polymarket.Event{
		{ID: "d", Title: "Agreement by...?", Markets: []polymarket.Market{mkt("d1", "Agreement by October 31?", "October 31", 0.35, 0.36, end), mkt("d2", "Agreement by December 31?", "December 31", 0.28, 0.30, end)}},
		{ID: "c", Title: "Bitcoin above ___ on October 22?", Markets: []polymarket.Market{mkt("c1", "Will the price of Bitcoin be above $100,000 on October 22?", "100,000", 0.19, 0.21, "2026-10-22T16:00:00Z")}},
	}
	done := make(chan bool)
	for range 8 {
		go func() {
			Ladders(evs, 0.02, now)
			Longshots(evs, 0.02, now)
			Crypto(CryptoEvents(evs), map[string]float64{"BTC": 80000}, map[string]float64{"BTC": 0.4}, 0.02, now)
			done <- true
		}()
	}
	for range 8 {
		<-done
	}
}

func TestThresholdModelMarkets(t *testing.T) {
	tnow := time.Date(2026, 11, 4, 5, 0, 0, 0, time.UTC) // exactly 27 days to expiry
	end := time.Date(2026, 12, 1, 5, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name, q         string
		spot, vol, want float64
	}{
		{"BTC 6507384", "Will Bitcoin dip to $65,000 in November?", 76430, 0.372, 0.109},
		{"ETH 6507424", "Will Ethereum dip to $1,700 in November?", 2253.9, 0.459, 0.024},
	} {
		p, kind, strike, ok := DetProb(c.q, c.spot, c.vol, end, tnow)
		if !ok || kind != "touch_down" || strike <= 0 {
			t.Fatalf("%s: DetProb = %v %q %v %v", c.name, p, kind, strike, ok)
		}
		if math.Abs(p-c.want) > 0.003 {
			t.Fatalf("%s: p_det %.6f, want about %.3f", c.name, p, c.want)
		}
		t.Logf("%s: p_det=%.6f (barrier %s %.0f); 2x clamp=%.6f, 0.5x clamp=%.6f", c.name, p, kind, strike, math.Min(2*p, 0.995), p*0.5)
	}
}

// Only a multi-leg basket is held to settlement; a single-leg carry stays
// directional and keeps the compiler's default take-profit.
func TestBasketSpecHoldsOnlyMultiLegBaskets(t *testing.T) {
	one := basketSpec("Carry: one leg", []Leg{{MarketID: "1", Outcome: "Yes", Price: 0.6}}, 10)
	if one == nil || len(one.Legs) != 1 || one.Legs[0].HoldToResolution {
		t.Fatalf("a single-leg carry must not be held to resolution: %+v", one)
	}
	two := basketSpec("Arb: two legs", []Leg{{MarketID: "1", Outcome: "Yes", Price: 0.6}, {MarketID: "1", Outcome: "No", Price: 0.4}}, 10)
	if two == nil || len(two.Legs) != 2 || !two.Legs[0].HoldToResolution || !two.Legs[1].HoldToResolution {
		t.Fatalf("a multi-leg basket must be held to resolution: %+v", two)
	}
}
