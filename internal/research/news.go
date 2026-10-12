package research

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/venues"
)

var cryptoFeeds = map[string]string{
	"coindesk":      "https://www.coindesk.com/arc/outboundfeeds/rss/",
	"cointelegraph": "https://cointelegraph.com/rss",
	"decrypt":       "https://decrypt.co/feed",
	"theblock":      "https://www.theblock.co/rss.xml",
}

type NewsOptions struct {
	Days       int
	Limit      int
	Crypto     bool   // also scan crypto-native RSS feeds
	Ticker     string // equity ticker for Finnhub company news
	CryptoCode string // e.g. BTC for CryptoPanic
}

// News fans out to every configured news source concurrently.
func (h *Hub) News(ctx context.Context, query string, o NewsOptions) ([]Item, []string) {
	if o.Days <= 0 {
		o.Days = 7
	}
	if o.Limit <= 0 {
		o.Limit = 40
	}
	type job struct {
		name string
		fn   func() ([]Item, error)
	}
	jobs := []job{
		{"google_news", func() ([]Item, error) { return h.GoogleNews(ctx, query, o.Days) }},
	}
	if o.Crypto {
		jobs = append(jobs, job{"crypto_rss", func() ([]Item, error) { return h.CryptoRSS(ctx, query) }})
		if h.CryptoPanicKey != "" {
			jobs = append(jobs, job{"cryptopanic", func() ([]Item, error) { return h.CryptoPanic(ctx, o.CryptoCode) }})
		}
	}
	if o.Ticker != "" && h.FinnhubKey != "" {
		jobs = append(jobs, job{"finnhub", func() ([]Item, error) { return h.FinnhubNews(ctx, o.Ticker, o.Days) }})
	}
	var mu sync.Mutex
	var all []Item
	var warns []string
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func(j job) {
			defer wg.Done()
			items, err := j.fn()
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				warns = append(warns, fmt.Sprintf("%s: %v", j.name, err))
				return
			}
			all = append(all, items...)
		}(j)
	}
	wg.Wait()
	cut := time.Now().AddDate(0, 0, -o.Days)
	filtered := all[:0]
	for _, it := range all {
		if it.Time.IsZero() || it.Time.After(cut) {
			filtered = append(filtered, it)
		}
	}
	filtered = Dedupe(filtered)
	SortNewest(filtered)
	if len(filtered) > o.Limit {
		filtered = filtered[:o.Limit]
	}
	return filtered, warns
}

func (h *Hub) GoogleNews(ctx context.Context, query string, days int) ([]Item, error) {
	q := url.Values{"q": {fmt.Sprintf("%s when:%dd", query, max(days, 1))}, "hl": {"en-US"}, "gl": {"US"}, "ceid": {"US:en"}}
	data, err := h.H.Do(ctx, httpx.Req{URL: "https://news.google.com/rss/search", Query: q, TTL: 5 * time.Minute})
	if err != nil {
		return nil, err
	}
	items := parseRSS(data, "google_news", "news")
	for i := range items {
		// Google titles end with " - Publisher"; descriptions are link soup.
		if j := strings.LastIndex(items[i].Title, " - "); j > 0 {
			items[i].Author = items[i].Title[j+3:]
			items[i].Title = items[i].Title[:j]
		}
		items[i].Text = ""
	}
	return items, nil
}

func (h *Hub) CryptoRSS(ctx context.Context, query string) ([]Item, error) {
	terms := keyTerms(query)
	var mu sync.Mutex
	var out []Item
	var wg sync.WaitGroup
	for name, u := range cryptoFeeds {
		wg.Add(1)
		go func(name, u string) {
			defer wg.Done()
			data, err := h.H.Do(ctx, httpx.Req{URL: u, TTL: 10 * time.Minute, Retries: 1})
			if err != nil {
				return
			}
			for _, it := range parseRSS(data, "rss:"+name, "news") {
				if len(terms) == 0 || matchesAny(it.Title+" "+it.Text, terms) {
					mu.Lock()
					out = append(out, it)
					mu.Unlock()
				}
			}
		}(name, u)
	}
	wg.Wait()
	return out, nil
}

func (h *Hub) FinnhubNews(ctx context.Context, ticker string, days int) ([]Item, error) {
	if h.FinnhubKey == "" {
		return nil, httpx.ErrNotConfigured
	}
	now := time.Now().UTC()
	q := url.Values{"symbol": {strings.ToUpper(ticker)}, "from": {now.AddDate(0, 0, -days).Format("2006-01-02")}, "to": {now.Format("2006-01-02")}, "token": {h.FinnhubKey}}
	var raw []struct {
		Headline string `json:"headline"`
		Summary  string `json:"summary"`
		URL      string `json:"url"`
		Source   string `json:"source"`
		Datetime int64  `json:"datetime"`
	}
	if err := h.H.JSON(ctx, httpx.Req{URL: "https://finnhub.io/api/v1/company-news", Query: q, TTL: 10 * time.Minute}, &raw); err != nil {
		return nil, err
	}
	out := make([]Item, 0, len(raw))
	for _, r := range raw {
		out = append(out, Item{Source: "finnhub:" + r.Source, Kind: "news", Title: r.Headline, Text: truncate(r.Summary, 400), URL: r.URL, Time: time.Unix(r.Datetime, 0).UTC()})
	}
	return out, nil
}

func (h *Hub) CryptoPanic(ctx context.Context, code string) ([]Item, error) {
	if h.CryptoPanicKey == "" {
		return nil, httpx.ErrNotConfigured
	}
	q := url.Values{"auth_token": {h.CryptoPanicKey}, "public": {"true"}, "kind": {"news"}}
	if code != "" {
		q.Set("currencies", strings.ToUpper(code))
	}
	var raw struct {
		Results []struct {
			Title       string `json:"title"`
			URL         string `json:"url"`
			PublishedAt string `json:"published_at"`
			Source      struct {
				Title string `json:"title"`
			} `json:"source"`
			Votes struct {
				Positive  int `json:"positive"`
				Negative  int `json:"negative"`
				Important int `json:"important"`
			} `json:"votes"`
		} `json:"results"`
	}
	if err := h.H.JSON(ctx, httpx.Req{URL: "https://cryptopanic.com/api/developer/v2/posts/", Query: q, TTL: 5 * time.Minute}, &raw); err != nil {
		return nil, err
	}
	out := make([]Item, 0, len(raw.Results))
	for _, r := range raw.Results {
		it := Item{Source: "cryptopanic:" + r.Source.Title, Kind: "news", Title: r.Title, URL: r.URL, Time: parseTime(r.PublishedAt),
			Engagement: float64(r.Votes.Positive + r.Votes.Negative + r.Votes.Important)}
		if r.Votes.Positive > r.Votes.Negative*2 && r.Votes.Positive >= 3 {
			it.NativeLabel = "bullish"
		} else if r.Votes.Negative > r.Votes.Positive*2 && r.Votes.Negative >= 3 {
			it.NativeLabel = "bearish"
		}
		out = append(out, it)
	}
	return out, nil
}

// TonePoint is GDELT's average article tone for a time bucket (roughly -10..+10).
type TonePoint struct {
	Time string  `json:"time"`
	Tone float64 `json:"tone"`
}

// GDELTTone returns the global news tone timeline for a query (free, no key,
// paced to GDELT's 1 req / 5 s policy).
func (h *Hub) GDELTTone(ctx context.Context, query string, days int) ([]TonePoint, error) {
	q := url.Values{"query": {query + " sourcelang:english"}, "mode": {"timelinetone"}, "format": {"json"}, "timespan": {fmt.Sprintf("%dd", max(days, 1))}}
	var raw struct {
		Timeline []struct {
			Data []struct {
				Date  string     `json:"date"`
				Value venues.Num `json:"value"`
			} `json:"data"`
		} `json:"timeline"`
	}
	if err := h.H.JSON(ctx, httpx.Req{URL: "https://api.gdeltproject.org/api/v2/doc/doc", Query: q, TTL: 30 * time.Minute, Retries: 1}, &raw); err != nil {
		return nil, err
	}
	var out []TonePoint
	for _, tl := range raw.Timeline {
		for _, d := range tl.Data {
			t := parseTime(d.Date)
			out = append(out, TonePoint{Time: t.Format(time.RFC3339), Tone: venues.Round(d.Value.F(), 3)})
		}
	}
	return out, nil
}

// GDELTArticles lists recent articles from GDELT's global news index.
func (h *Hub) GDELTArticles(ctx context.Context, query string, days, limit int) ([]Item, error) {
	q := url.Values{"query": {query + " sourcelang:english"}, "mode": {"artlist"}, "format": {"json"}, "sort": {"datedesc"},
		"timespan": {fmt.Sprintf("%dd", max(days, 1))}, "maxrecords": {fmt.Sprint(min(max(limit, 10), 250))}}
	var raw struct {
		Articles []struct {
			URL      string `json:"url"`
			Title    string `json:"title"`
			SeenDate string `json:"seendate"`
			Domain   string `json:"domain"`
		} `json:"articles"`
	}
	if err := h.H.JSON(ctx, httpx.Req{URL: "https://api.gdeltproject.org/api/v2/doc/doc", Query: q, TTL: 15 * time.Minute, Retries: 1}, &raw); err != nil {
		return nil, err
	}
	out := make([]Item, 0, len(raw.Articles))
	for _, a := range raw.Articles {
		out = append(out, Item{Source: "gdelt:" + a.Domain, Kind: "news", Title: a.Title, URL: a.URL, Author: a.Domain, Time: parseTime(a.SeenDate)})
	}
	return out, nil
}
