//go:build live

// Live smoke tests against public upstream APIs: go test -tags live ./internal/ -v
package internal

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/backtest"
	"github.com/Yanuk-K/miradesk/internal/fred"
	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/sec"
	"github.com/Yanuk-K/miradesk/internal/strategy"
	"github.com/Yanuk-K/miradesk/internal/venues/basestocks"
	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

func hub() (*markets.Hub, *research.Hub) {
	h := httpx.New()
	return &markets.Hub{PM: polymarket.New(h), HL: hyperliquid.New(h), BS: basestocks.New(h, "")}, research.NewHub(h)
}

func TestLiveVenues(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	m, _ := hub()
	top, err := m.PM.Top(ctx, "crypto", "volume24hr", 5)
	if err != nil || len(top) == 0 {
		t.Fatalf("pm top: %v", err)
	}
	t.Logf("pm top: %s yes=%.3f vol24=%.0f id=%s", top[0].Question, top[0].YesPrice, top[0].Volume24h, top[0].ID)
	found, err := m.PM.Search(ctx, "bitcoin", 5, false)
	if err != nil || len(found) == 0 {
		t.Fatalf("pm search: %v", err)
	}
	t.Logf("pm search: %s (%s)", found[0].Question, found[0].ID)
	hist, err := m.PM.History(ctx, found[0].TokenIDs[0], "1w", 0)
	if err != nil || len(hist) == 0 {
		t.Fatalf("pm history: %v", err)
	}
	book, err := m.PM.Book(ctx, found[0].TokenIDs[0])
	if err != nil {
		t.Fatalf("pm book: %v", err)
	}
	t.Logf("pm book bid=%.3f ask=%.3f", book.BestBid, book.BestAsk)
	if top[0].EventID != "" {
		cs, err := m.PM.Comments(ctx, top[0].EventID, 5)
		t.Logf("pm comments: %d err=%v", len(cs), err)
	}
	perps, err := m.HL.Perps(ctx)
	if err != nil || len(perps) < 10 {
		t.Fatalf("hl perps: %v", err)
	}
	t.Logf("hl top: %s mark=%.2f apr=%.2f%% oi=$%.0f", perps[0].Coin, perps[0].MarkPx, perps[0].FundingAPR, perps[0].OIUSD)
	cs, err := m.HL.Candles(ctx, "BTC", "1h", time.Now().Add(-48*time.Hour), time.Time{})
	if err != nil || len(cs) < 10 {
		t.Fatalf("hl candles: %v", err)
	}
	fh, err := m.HL.FundingHistory(ctx, "BTC", time.Now().Add(-24*time.Hour))
	t.Logf("hl funding pts=%d err=%v", len(fh), err)
	pf, err := m.HL.PredictedFundings(ctx)
	t.Logf("hl predicted fundings=%d err=%v", len(pf), err)
	qs, err := m.BS.Quotes(ctx)
	if err != nil {
		t.Fatalf("stock quotes: %v", err)
	}
	t.Logf("stocks: %s token=%.2f oracle=%.2f", qs[0].Symbol, qs[0].TokenPrice, qs[0].OraclePrice)
	tk, _ := basestocks.Lookup("TSLA")
	bars, err := m.BS.TokenHistory(ctx, tk, "hour", 1, 48)
	t.Logf("TSLAc bars=%d err=%v", len(bars), err)
	meta, ebars, err := m.BS.Equity(ctx, "TSLA", "1mo", "1d")
	if err != nil || len(ebars) == 0 {
		t.Fatalf("yahoo: %v", err)
	}
	t.Logf("TSLA %.2f (%+.2f%%)", meta.Price, meta.ChangePct)
}

func TestLiveResearch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	_, r := hub()
	news, warns := r.News(ctx, "bitcoin ETF", research.NewsOptions{Days: 3, Crypto: true})
	t.Logf("news=%d warns=%v", len(news), warns)
	if len(news) == 0 {
		t.Fatal("no news")
	}
	t.Logf("  %s | %s | %s", news[0].Source, news[0].Title, news[0].Time)
	soc, warns := r.Social(ctx, "polymarket", research.SocialOptions{Symbol: "BTC.X", Days: 7})
	t.Logf("social=%d warns=%v", len(soc), warns)
	counts := map[string]int{}
	for _, it := range soc {
		counts[it.Source[:min(len(it.Source), 8)]]++
	}
	t.Logf("  by source %v", counts)
	web, prov, err := r.WebSearch(ctx, "Hyperliquid HIP-3 markets", 5, "", 0)
	t.Logf("web=%d provider=%s err=%v", len(web), prov, err)
	if len(web) > 0 {
		pg, err := r.Fetch(ctx, web[0].URL, 2000)
		if err == nil {
			t.Logf("fetched %q chars=%d", pg.Title, pg.Chars)
		} else {
			t.Logf("fetch err %v", err)
		}
	}
	research.LexiconScore("bitcoin", news)
	sum := research.Summarize("bitcoin", "lexicon", append(news, soc...), 24*time.Hour)
	t.Logf("sentiment score=%.3f bull=%d bear=%d", sum.Score, sum.Bullish, sum.Bearish)
	tone, err := r.GDELTTone(ctx, "bitcoin", 3)
	t.Logf("gdelt tone pts=%d err=%v", len(tone), err)
}

func TestLiveBacktest(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	m, _ := hub()
	s, _, err := strategy.Compile(ctx, strategy.Spec{Name: "eth long", PrincipalUSD: 100, Legs: []strategy.LegSpec{{
		Venue: "hyperliquid", Market: "ETH", Outcome: "LONG", Leverage: 3,
		TakeProfits: []strategy.ExitSpec{{Threshold: 1e9}}, StopLoss: &strategy.ExitSpec{Threshold: 1},
	}}}, m)
	if err != nil {
		t.Fatal(err)
	}
	if r := strategy.Validate(s); !r.Valid {
		t.Fatal(r.Errors)
	}
	end := time.Now()
	start := end.Add(-14 * 24 * time.Hour)
	d, notes, err := m.LoadBacktestData(ctx, s, markets.LoadOptions{Start: start, End: end})
	if err != nil {
		t.Fatal(err)
	}
	r, err := backtest.Run(s, d, backtest.Params{Start: start, End: end})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("notes=%v", notes)
	t.Logf("metrics=%+v", r.Metrics)
}

func TestLiveCrossVenueStrategy(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	m, _ := hub()
	top, err := m.PM.Top(ctx, "", "volume24hr", 60)
	if err != nil || len(top) == 0 {
		t.Fatal(err)
	}
	var pick string
	for _, x := range top {
		if x.YesPrice > 0.1 && x.YesPrice < 0.9 && x.Volume > 1e6 {
			pick = x.ID
			t.Logf("gate market: %s (%s) yes=%.3f", x.Question, x.ID, x.YesPrice)
			break
		}
	}
	if pick == "" {
		t.Skip("no mid-priced crypto market")
	}
	spec := strategy.Spec{Name: "pm gate eth", PrincipalUSD: 100,
		EntryConditions: []strategy.CondSpec{{Venue: "polymarket", Market: pick, Outcome: "Yes", Signal: "probability", Op: "above", Threshold: 0.05}},
		Legs: []strategy.LegSpec{{Venue: "hyperliquid", Market: "ETH", Outcome: "LONG", Leverage: 2,
			TakeProfits: []strategy.ExitSpec{{Threshold: 1e6, ClosePct: 50}}, StopLoss: &strategy.ExitSpec{Threshold: 100},
			ExitWhen: []strategy.CondSpec{{Venue: "polymarket", Market: pick, Outcome: "Yes", Signal: "probability", Op: "below", Threshold: 0.01}}}},
	}
	s, resolved, err := strategy.Compile(ctx, spec, m)
	if err != nil {
		t.Fatal(err)
	}
	if r := strategy.Validate(s); !r.Valid {
		t.Fatal(r.Errors)
	} else {
		t.Logf("warnings: %v", r.Warnings)
	}
	t.Log("\n" + strategy.Describe(s, strategy.MarketLabels(resolved)))
	end := time.Now()
	start := end.Add(-10 * 24 * time.Hour)
	d, notes, err := m.LoadBacktestData(ctx, s, markets.LoadOptions{Start: start, End: end})
	if err != nil {
		t.Fatal(err)
	}
	r, err := backtest.Run(s, d, backtest.Params{Start: start, End: end})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("notes=%v", notes)
	t.Logf("metrics=%+v", r.Metrics)
	for i, e := range r.Events {
		if i < 6 {
			t.Logf("event %s %s %s", e.Time, e.Node, e.Text)
		}
	}
}

func TestLiveFundingPagination(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	m, _ := hub()
	fs, err := m.HL.FundingHistory(ctx, "BTC", time.Now().Add(-30*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) < 700 {
		t.Fatalf("30 days of hourly funding should be ~720 rows, got %d", len(fs))
	}
	t.Logf("rows=%d first=%s last=%s", len(fs), time.UnixMilli(fs[0].Time).UTC(), time.UnixMilli(fs[len(fs)-1].Time).UTC())
}

func TestLiveFREDPopular(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	c := fred.New(httpx.New(), os.Getenv("FRED_API_KEY"))
	for _, p := range fred.Popular {
		s, err := c.Get(ctx, p.ID, time.Now().AddDate(-2, 0, 0))
		if err != nil {
			t.Errorf("%s: %v", p.ID, err)
			continue
		}
		l := fred.Summarize(s)
		if age := time.Since(s.Obs[len(s.Obs)-1].Date); age > 200*24*time.Hour {
			t.Errorf("%s looks discontinued: last observation %s", p.ID, l.Date)
		}
		t.Logf("%-16s %-40s %10.3f  %s", p.ID, p.Title, l.Value, l.Date)
	}
}

// Needs SEC_USER_AGENT ("Name email@example.com").
func TestLiveSEC(t *testing.T) {
	ua := os.Getenv("SEC_USER_AGENT")
	if ua == "" {
		t.Skip("SEC_USER_AGENT not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	c := sec.New(httpx.New(), ua)
	co, err := c.Lookup(ctx, "MUc")
	if err != nil || co.Ticker != "MU" {
		t.Fatalf("MUc -> %+v %v", co, err)
	}
	co, fs, err := c.Filings(ctx, co, []string{"10-K", "10-Q"}, 4)
	if err != nil || len(fs) == 0 {
		t.Fatalf("filings: %v", err)
	}
	t.Logf("%s latest %s %s %s", co.Name, fs[0].Form, fs[0].FiledAt, fs[0].URL)
	tsla, _ := c.Lookup(ctx, "TSLA")
	_, ps, err := c.Financials(ctx, tsla, false, 3)
	if err != nil || ps[0].Values["revenue"] < 1e10 {
		t.Fatalf("financials: %+v %v", ps, err)
	}
	t.Logf("TSLA %s revenue %.0f net %.0f", ps[0].Period, ps[0].Values["revenue"], ps[0].Values["net_income"])
	total, hits, err := c.Search(ctx, `"tokenized stock"`, []string{"8-K"}, "", 3)
	if err != nil || total == 0 || len(hits) == 0 {
		t.Fatalf("search: %d %v", total, err)
	}
	t.Logf("search: %d hits, first %s %s", total, hits[0].Company, hits[0].URL)
}
