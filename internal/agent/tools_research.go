package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/protocol"
	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/venues"
)

func researchTools() []*Tool {
	return []*Tool{
		{
			Name: "news_search", Label: "Searching news",
			Description: "Recent news from Google News plus crypto outlets (CoinDesk, Cointelegraph, Decrypt, The Block), Finnhub company news (stocks, if key set) and CryptoPanic (if key set). Shows a news table; returns headlines with sources, times and URLs.",
			Schema: schema([]string{"query"}, map[string]string{"query": "string|Topic / entity, e.g. 'Hyperliquid', 'Tesla deliveries', 'Fed December'",
				"days": "integer|Lookback days (default 7)", "crypto": "boolean|Include crypto-native outlets", "ticker": "string|Equity ticker for Finnhub, e.g. TSLA",
				"crypto_code": "string|Coin code for CryptoPanic, e.g. BTC", "limit": "integer|Max items (default 30)"}),
			Handler: newsSearch, Timeout: 45 * time.Second,
		},
		{
			Name: "social_search", Label: "Searching social media",
			Description: "Recent social posts from Reddit, Bluesky, Hacker News, StockTwits (needs symbol: 'TSLA' or crypto 'BTC.X') and X/Twitter (if token set). Shows a table.",
			Schema: schema([]string{"query"}, map[string]string{"query": "string|Search text", "symbol": "string|StockTwits symbol, e.g. TSLA or ETH.X",
				"sources": "string[]|Subset of reddit, bluesky, hn, stocktwits, x", "days": "integer|Lookback days (default 7)", "limit": "integer|Max posts (default 50)"}),
			Handler: socialSearch, Timeout: 45 * time.Second,
		},
		{
			Name: "sentiment_analysis", Label: "Scoring news & social sentiment",
			Description: "End-to-end sentiment for a subject: gathers news + social posts (+ Polymarket comments when a market is given), scores each item toward the subject with an LLM (lexicon fallback), aggregates weighted by relevance & engagement, splits news vs social and by source, builds a timeline, saves a snapshot to sentiment history and shows charts/tables. Use subject phrasing that defines bullish, e.g. 'ETH price going up' or 'Yes on: Will the Fed cut in December?'.",
			Schema: schema([]string{"subject"}, map[string]string{"subject": "string|What bullish means, e.g. 'Bitcoin price rising'",
				"query": "string|Search query (default = subject)", "days": "integer|Lookback (default 3)", "symbol": "string|StockTwits symbol (TSLA, BTC.X)",
				"crypto": "boolean|Include crypto outlets", "ticker": "string|Equity ticker for Finnhub", "polymarket_market": "string|Also score this market's event comments",
				"include_gdelt_tone": "boolean|Add GDELT global news tone timeline (slow, rate-limited)"}),
			Handler: sentimentAnalysis, Timeout: 150 * time.Second, MaxChars: 16000,
		},
		{
			Name: "sentiment_history", Label: "Loading sentiment history",
			Description: "Stored sentiment snapshots for a subject (from earlier analyses and the watchlist scanner). Shows a timeline chart.",
			Schema:      schema([]string{"subject"}, map[string]string{"subject": "string|Same subject text used before", "days": "integer|Lookback (default 30)"}),
			Handler:     sentimentHistory,
		},
		{
			Name: "web_search", Label: "Searching the web",
			Description: "General web search (Tavily/Exa/Brave when configured, DuckDuckGo fallback). Use topic=news for fresh articles. Follow up with read_url for primary sources.",
			Schema: schema([]string{"query"}, map[string]string{"query": "string|Search query", "topic": "string(general,news)|Default general",
				"days": "integer|Recency filter in days", "limit": "integer|Max results (default 8)"}),
			Handler: webSearch, Timeout: 40 * time.Second,
		},
		{
			Name: "read_url", Label: "Reading web page",
			Description: "Fetch a public web page and return its readable text (resolution rules, filings, announcements, blog posts, docs).",
			Schema:      schema([]string{"url"}, map[string]string{"url": "string|http(s) URL", "max_chars": "integer|Default 12000"}),
			Handler:     readURL, Timeout: 40 * time.Second,
		},
		{
			Name: "crypto_fear_greed", Label: "Loading Fear & Greed index",
			Description: "Crypto Fear & Greed index (alternative.me), current value and history. Shows a chart.",
			Schema:      schema(nil, map[string]string{"days": "integer|History length (default 30)"}),
			Handler:     fearGreed,
		},
	}
}

func itemRows(items []research.Item, withSentiment bool) []map[string]any {
	var rows []map[string]any
	for _, it := range items {
		row := map[string]any{"Time": it.Time.Format("2006-01-02 15:04"), "Source": it.Source, "Title / Text": short(it.Body(), 220), "URL": it.URL}
		if it.Author != "" {
			row["Author"] = it.Author
		}
		if withSentiment && it.Sentiment != nil {
			row["Sentiment"] = r(*it.Sentiment, 2)
			row["Label"] = it.Label
		}
		if it.Engagement > 0 {
			row["Engagement"] = it.Engagement
		}
		rows = append(rows, row)
	}
	return rows
}

func llmItems(items []research.Item, n int) []map[string]any {
	var out []map[string]any
	for i, it := range items {
		if i >= n {
			break
		}
		m := map[string]any{"t": it.Time.Format("01-02 15:04"), "src": it.Source, "text": short(it.Body(), 260)}
		if it.URL != "" {
			m["url"] = it.URL
		}
		if it.Sentiment != nil {
			m["score"] = r(*it.Sentiment, 2)
		}
		if it.NativeLabel != "" {
			m["tag"] = it.NativeLabel
		}
		out = append(out, m)
	}
	return out
}

func newsSearch(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Query      string `json:"query"`
		Days       int    `json:"days"`
		Crypto     bool   `json:"crypto"`
		Ticker     string `json:"ticker"`
		CryptoCode string `json:"crypto_code"`
		Limit      int    `json:"limit"`
	}](args)
	if err != nil {
		return nil, err
	}
	if a.Limit <= 0 {
		a.Limit = 30
	}
	items, warns := c.A.d.Research.News(c.Ctx, a.Query, research.NewsOptions{Days: a.Days, Limit: a.Limit, Crypto: a.Crypto, Ticker: a.Ticker, CryptoCode: a.CryptoCode})
	for _, w := range warns {
		c.Warn("news: " + w)
	}
	if len(items) == 0 {
		return map[string]any{"items": []any{}, "warnings": warns}, nil
	}
	_ = c.Out.Table(c.Name("News: "+short(a.Query, 40)), "Recent news", itemRows(items, false))
	for i, it := range items {
		if i < 8 {
			c.CiteWeb(it.Title, it.URL)
		}
	}
	return map[string]any{"count": len(items), "items": llmItems(items, 30), "warnings": warns, "shown_to_user": "table"}, nil
}

func socialSearch(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Query   string   `json:"query"`
		Symbol  string   `json:"symbol"`
		Sources []string `json:"sources"`
		Days    int      `json:"days"`
		Limit   int      `json:"limit"`
	}](args)
	if err != nil {
		return nil, err
	}
	items, warns := c.A.d.Research.Social(c.Ctx, a.Query, research.SocialOptions{Limit: a.Limit, Symbol: a.Symbol, Sources: a.Sources, Days: a.Days})
	if len(items) > 0 {
		_ = c.Out.Table(c.Name("Social: "+short(a.Query, 40)), "Recent social posts", itemRows(items, false))
	}
	return map[string]any{"count": len(items), "items": llmItems(items, 40), "warnings": warns, "shown_to_user": "table"}, nil
}

func sentimentAnalysis(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Subject          string `json:"subject"`
		Query            string `json:"query"`
		Days             int    `json:"days"`
		Symbol           string `json:"symbol"`
		Crypto           bool   `json:"crypto"`
		Ticker           string `json:"ticker"`
		PolymarketMarket string `json:"polymarket_market"`
		IncludeGDELT     bool   `json:"include_gdelt_tone"`
	}](args)
	if err != nil {
		return nil, err
	}
	if a.Query == "" {
		a.Query = a.Subject
	}
	if a.Days <= 0 {
		a.Days = 3
	}
	rh := c.A.d.Research
	var mu sync.Mutex
	var all []research.Item
	var warns []string
	var tone []research.TonePoint
	var wg sync.WaitGroup
	add := func(items []research.Item, w []string) {
		mu.Lock()
		all = append(all, items...)
		warns = append(warns, w...)
		mu.Unlock()
	}
	wg.Add(2)
	go func() {
		defer wg.Done()
		add(rh.News(c.Ctx, a.Query, research.NewsOptions{Days: a.Days, Limit: 60, Crypto: a.Crypto, Ticker: a.Ticker}))
	}()
	go func() {
		defer wg.Done()
		add(rh.Social(c.Ctx, a.Query, research.SocialOptions{Days: a.Days, Limit: 90, Symbol: a.Symbol}))
	}()
	if a.PolymarketMarket != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, _, err := resolvePMToken(c, a.PolymarketMarket, "")
			if err != nil || m.EventID == "" {
				add(nil, []string{"polymarket comments: market not found"})
				return
			}
			cs, err := c.A.d.Markets.PM.Comments(c.Ctx, m.EventID, 60)
			if err != nil {
				add(nil, []string{"polymarket comments: " + err.Error()})
				return
			}
			var items []research.Item
			for _, cm := range cs {
				t, _ := time.Parse(time.RFC3339, cm.Time)
				items = append(items, research.Item{Source: "polymarket_comments", Kind: "social", Text: cm.Body, Author: cm.Author, Time: t, Engagement: float64(cm.Likes)})
			}
			add(items, nil)
		}()
	}
	if a.IncludeGDELT {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tp, err := rh.GDELTTone(c.Ctx, a.Query, a.Days)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				warns = append(warns, "gdelt: "+err.Error())
				return
			}
			tone = tp
		}()
	}
	wg.Wait()
	all = research.Dedupe(all)
	if len(all) == 0 {
		return map[string]any{"error": "no news or social items found", "warnings": warns}, nil
	}
	if len(all) > 150 {
		research.SortNewest(all)
		all = all[:150]
	}
	c.Status(fmt.Sprintf("Scoring %d items", len(all)))
	method, warn := c.A.d.Scorer.Score(c.Ctx, a.Subject, all)
	if warn != "" {
		warns = append(warns, warn)
	}
	bucket := 6 * time.Hour
	if a.Days > 7 {
		bucket = 24 * time.Hour
	}
	sum := research.Summarize(a.Subject, method, all, bucket)
	sum.Warnings = warns

	// Artifacts: timeline chart, source breakdown, scored items.
	var tl []map[string]any
	for _, b := range sum.Timeline {
		tl = append(tl, map[string]any{"time": b.Time, "avg_sentiment": b.Score, "bullish": b.Bullish, "bearish": b.Bearish})
	}
	if len(tl) > 1 {
		_ = c.Out.Chart(c.Name("Sentiment timeline: "+short(a.Subject, 40)), "Average item sentiment per bucket (-1..1)", tl,
			protocol.ChartParams{ChartType: "line", XKey: "time", YKey: []string{"avg_sentiment"}})
	}
	var src []map[string]any
	for _, s := range sum.BySource {
		src = append(src, map[string]any{"source": s.Source, "items": s.Count, "avg_sentiment": s.Score})
	}
	_ = c.Out.Chart(c.Name("Sentiment by source: "+short(a.Subject, 30)), "Average sentiment per source", src,
		protocol.ChartParams{ChartType: "bar", XKey: "source", YKey: []string{"avg_sentiment"}})
	research.SortNewest(all)
	var relevant []research.Item
	for _, it := range all {
		if it.Relevance >= 0.3 {
			relevant = append(relevant, it)
		}
	}
	_ = c.Out.Table(c.Name("Scored items: "+short(a.Subject, 40)), "Relevant news & posts with sentiment", itemRows(relevant, true))
	if len(tone) > 1 {
		var rows []map[string]any
		for _, t := range tone {
			rows = append(rows, map[string]any{"time": t.Time, "gdelt_tone": t.Tone})
		}
		_ = c.Out.Chart(c.Name("GDELT news tone: "+short(a.Query, 30)), "Global news tone (GDELT)", rows, protocol.ChartParams{ChartType: "line", XKey: "time", YKey: []string{"gdelt_tone"}})
	}
	for _, it := range append(sum.MostBullish, sum.MostBearish...) {
		c.CiteWeb(short(it.Body(), 90), it.URL)
	}
	_ = c.A.d.Store.SaveSentiment(c.Ctx, store.SentimentPoint{Subject: a.Subject, Time: time.Now(), Score: sum.Score, NewsScore: sum.NewsScore,
		SocialScore: sum.SocialScore, N: sum.Relevant, Bullish: sum.Bullish, Bearish: sum.Bearish, Method: method}, sum)

	compact := func(items []research.Item) []map[string]any { return llmItems(items, 4) }
	out := map[string]any{
		"subject": sum.Subject, "method": sum.Method, "items_scored": sum.Items, "relevant": sum.Relevant,
		"weighted_score": sum.Score, "news_score": sum.NewsScore, "social_score": sum.SocialScore,
		"bullish": sum.Bullish, "bearish": sum.Bearish, "neutral": sum.Neutral, "bull_bear_ratio": sum.BullBearRatio,
		"by_source": sum.BySource, "timeline": sum.Timeline, "most_bullish": compact(sum.MostBullish), "most_bearish": compact(sum.MostBearish),
		"warnings": warns, "shown_to_user": "timeline chart, source bar chart, scored items table",
		"interpretation": "weighted_score in [-1,1]; |score|<0.1 ≈ neutral, >0.3 strong. Small samples (<20 relevant) are noisy.",
	}
	if len(tone) > 0 {
		out["gdelt_tone_last"] = tone[len(tone)-1].Tone
	}
	return out, nil
}

func sentimentHistory(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Subject string `json:"subject"`
		Days    int    `json:"days"`
	}](args)
	if err != nil {
		return nil, err
	}
	if a.Days <= 0 {
		a.Days = 30
	}
	pts, err := c.A.d.Store.SentimentHistory(c.Ctx, a.Subject, time.Now().AddDate(0, 0, -a.Days))
	if err != nil {
		return nil, err
	}
	if len(pts) == 0 {
		return map[string]any{"points": 0, "note": "No stored snapshots for this subject. Run sentiment_analysis or add it to the watchlist."}, nil
	}
	var rows []map[string]any
	for _, p := range pts {
		row := map[string]any{"time": p.Time.Format("2006-01-02 15:04"), "score": r(p.Score, 3), "items": p.N}
		if p.NewsScore != nil {
			row["news"] = r(*p.NewsScore, 3)
		}
		if p.SocialScore != nil {
			row["social"] = r(*p.SocialScore, 3)
		}
		rows = append(rows, row)
	}
	if len(rows) > 1 {
		_ = c.Out.Chart(c.Name("Sentiment history: "+short(a.Subject, 40)), "Stored sentiment snapshots", rows,
			protocol.ChartParams{ChartType: "line", XKey: "time", YKey: []string{"score", "news", "social"}})
	}
	return map[string]any{"points": len(rows), "history": rows}, nil
}

func webSearch(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Query string `json:"query"`
		Topic string `json:"topic"`
		Days  int    `json:"days"`
		Limit int    `json:"limit"`
	}](args)
	if err != nil {
		return nil, err
	}
	res, provider, err := c.A.d.Research.WebSearch(c.Ctx, a.Query, a.Limit, a.Topic, a.Days)
	if err != nil {
		return nil, err
	}
	for _, x := range res {
		c.CiteWeb(x.Title, x.URL)
	}
	return map[string]any{"provider": provider, "results": res}, nil
}

func readURL(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		URL      string `json:"url"`
		MaxChars int    `json:"max_chars"`
	}](args)
	if err != nil {
		return nil, err
	}
	p, err := c.A.d.Research.Fetch(c.Ctx, a.URL, a.MaxChars)
	if err != nil {
		return nil, err
	}
	c.CiteWeb(p.Title, p.URL)
	return p, nil
}

func fearGreed(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct{ Days int }](args)
	if err != nil {
		return nil, err
	}
	if a.Days <= 0 {
		a.Days = 30
	}
	var raw struct {
		Data []struct {
			Value     venues.Num `json:"value"`
			Class     string     `json:"value_classification"`
			Timestamp venues.Num `json:"timestamp"`
		} `json:"data"`
	}
	if err := c.A.d.Research.H.JSON(c.Ctx, httpx.Req{URL: fmt.Sprintf("https://api.alternative.me/fng/?limit=%d", a.Days), TTL: 30 * time.Minute}, &raw); err != nil {
		return nil, err
	}
	if len(raw.Data) == 0 {
		return nil, fmt.Errorf("no data")
	}
	var rows []map[string]any
	for i := len(raw.Data) - 1; i >= 0; i-- {
		d := raw.Data[i]
		rows = append(rows, map[string]any{"date": time.Unix(int64(d.Timestamp.F()), 0).UTC().Format("2006-01-02"), "index": d.Value.F(), "class": d.Class})
	}
	_ = c.Out.Chart(c.Name("Crypto Fear & Greed"), "0 = extreme fear, 100 = extreme greed", rows, protocol.ChartParams{ChartType: "line", XKey: "date", YKey: []string{"index"}})
	cur := raw.Data[0]
	week := raw.Data[min(7, len(raw.Data)-1)]
	return map[string]any{"current": cur.Value.F(), "classification": cur.Class, "seven_days_ago": week.Value.F(),
		"history": rows[max(0, len(rows)-14):], "shown_to_user": "line chart"}, nil
}

var _ = strings.TrimSpace
