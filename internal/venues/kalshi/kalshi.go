// Package kalshi reads Kalshi's public market data (no account needed):
// open events with their markets, and single markets for fresh quotes.
// MiraDesk can't trade Kalshi; its prices are a second opinion on the same
// questions Polymarket lists.
package kalshi

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
)

const BaseURL = "https://api.elections.kalshi.com/trade-api/v2"

type Market struct {
	Ticker       string    `json:"ticker"`
	EventTicker  string    `json:"event_ticker"`
	SeriesTicker string    `json:"series_ticker"`
	Title        string    `json:"title"`
	YesLabel     string    `json:"yes_label,omitempty"` // yes_sub_title: the outcome a YES is on
	EventTitle   string    `json:"event_title"`
	EventSub     string    `json:"event_subtitle,omitempty"`
	Category     string    `json:"category"`
	YesBid       float64   `json:"yes_bid"`
	YesAsk       float64   `json:"yes_ask"`
	Last         float64   `json:"last"`
	Volume       float64   `json:"volume"`
	Volume24h    float64   `json:"volume_24h"`
	OpenInterest float64   `json:"open_interest"`
	Close        time.Time `json:"close_time"`
	Expected     time.Time `json:"expected_expiration,omitempty"`
	Rules        string    `json:"rules,omitempty"`
	Status       string    `json:"status"`
	Exclusive    bool      `json:"mutually_exclusive,omitempty"` // the event's markets are exclusive outcomes
}

// Mid is the quote midpoint (last trade when one side is empty).
func (m Market) Mid() float64 {
	if m.YesBid > 0 && m.YesAsk > 0 && m.YesAsk >= m.YesBid {
		return (m.YesBid + m.YesAsk) / 2
	}
	return m.Last
}

// Resolves is the best estimate of when the question is settled.
func (m Market) Resolves() time.Time {
	if !m.Expected.IsZero() {
		return m.Expected
	}
	return m.Close
}

func (m Market) URL() string {
	return "https://kalshi.com/markets/" + strings.ToLower(m.SeriesTicker)
}

type rawMarket struct {
	Ticker       string `json:"ticker"`
	EventTicker  string `json:"event_ticker"`
	Title        string `json:"title"`
	YesSub       string `json:"yes_sub_title"`
	YesBid       string `json:"yes_bid_dollars"`
	YesAsk       string `json:"yes_ask_dollars"`
	Last         string `json:"last_price_dollars"`
	Volume       string `json:"volume_fp"`
	Volume24h    string `json:"volume_24h_fp"`
	OpenInterest string `json:"open_interest_fp"`
	Close        string `json:"close_time"`
	Expected     string `json:"expected_expiration_time"`
	Rules        string `json:"rules_primary"`
	Status       string `json:"status"`
	MarketType   string `json:"market_type"`
}

type rawEvent struct {
	EventTicker  string      `json:"event_ticker"`
	SeriesTicker string      `json:"series_ticker"`
	Title        string      `json:"title"`
	SubTitle     string      `json:"sub_title"`
	Category     string      `json:"category"`
	Exclusive    bool        `json:"mutually_exclusive"`
	Markets      []rawMarket `json:"markets"`
}

func num(s string) float64 {
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

func ts(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

func (r rawMarket) market(e *rawEvent) Market {
	m := Market{Ticker: r.Ticker, EventTicker: r.EventTicker, Title: r.Title, YesLabel: r.YesSub, YesBid: num(r.YesBid), YesAsk: num(r.YesAsk),
		Last: num(r.Last), Volume: num(r.Volume), Volume24h: num(r.Volume24h), OpenInterest: num(r.OpenInterest), Close: ts(r.Close),
		Expected: ts(r.Expected), Rules: r.Rules, Status: r.Status}
	if e != nil {
		m.SeriesTicker, m.EventTitle, m.EventSub, m.Category, m.Exclusive = e.SeriesTicker, e.Title, e.SubTitle, e.Category, e.Exclusive
	}
	return m
}

type Client struct {
	h *httpx.Client
	// Pages caps the open-events crawl (200 events per page; default 60).
	Pages int
	// Skip leaves out categories (default: Sports).
	Skip []string

	mu     sync.Mutex
	index  []Market
	at     time.Time
	flight chan struct{} // closed when the running crawl ends
	err    error
}

func New(h *httpx.Client) *Client { return &Client{h: h} }

func (c *Client) get(ctx context.Context, path string, q url.Values, ttl time.Duration, out any) error {
	return c.h.JSON(ctx, httpx.Req{URL: BaseURL + path, Query: q, TTL: ttl}, out)
}

// Open returns every open binary market (sports skipped), crawled from the
// events listing and cached for maxAge.
func (c *Client) Open(ctx context.Context, maxAge time.Duration) ([]Market, error) {
	c.mu.Lock()
	if c.index != nil && time.Since(c.at) < maxAge {
		idx, at := c.index, c.at
		c.mu.Unlock()
		httpx.Note(ctx, at)
		return idx, nil
	}
	// One crawl at a time, detached from the caller: it takes tens of
	// seconds, and a caller that gives up shouldn't waste it for the others.
	f := c.flight
	if f == nil {
		f = make(chan struct{})
		c.flight = f
		go func() {
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Minute)
			defer cancel()
			idx, err := c.crawl(cctx)
			c.mu.Lock()
			if err == nil {
				c.index, c.at = idx, time.Now()
			}
			c.err, c.flight = err, nil
			c.mu.Unlock()
			close(f)
		}()
	}
	c.mu.Unlock()
	select {
	case <-f:
	case <-ctx.Done():
		return nil, fmt.Errorf("kalshi markets are still loading: %w", ctx.Err())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.index == nil {
		return nil, c.err
	}
	httpx.Note(ctx, c.at)
	return c.index, nil
}

func (c *Client) crawl(ctx context.Context) ([]Market, error) {
	pages := c.Pages
	if pages <= 0 {
		pages = 60
	}
	skip := c.Skip
	if skip == nil {
		skip = []string{"Sports"}
	}
	var out []Market
	cursor := ""
	for i := 0; i < pages; i++ {
		q := url.Values{"status": {"open"}, "with_nested_markets": {"true"}, "limit": {"200"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var res struct {
			Cursor string     `json:"cursor"`
			Events []rawEvent `json:"events"`
		}
		if err := c.get(ctx, "/events", q, 30*time.Minute, &res); err != nil {
			if len(out) > 0 {
				break // keep what was crawled
			}
			return nil, fmt.Errorf("kalshi events: %w", err)
		}
		for j := range res.Events {
			e := &res.Events[j]
			if contains(skip, e.Category) {
				continue
			}
			for _, r := range e.Markets {
				if r.Status != "active" || (r.MarketType != "" && r.MarketType != "binary") {
					continue
				}
				out = append(out, r.market(e))
			}
		}
		if res.Cursor == "" {
			break
		}
		cursor = res.Cursor
	}
	return out, nil
}

// IndexedAt is when the cached open-market list was crawled.
func (c *Client) IndexedAt() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

// Market fetches one market with fresh quotes.
func (c *Client) Market(ctx context.Context, ticker string) (*Market, error) {
	var res struct {
		Market rawMarket `json:"market"`
	}
	if err := c.get(ctx, "/markets/"+url.PathEscape(ticker), nil, 15*time.Second, &res); err != nil {
		return nil, err
	}
	m := res.Market.market(nil)
	if m.Ticker == "" {
		return nil, fmt.Errorf("kalshi market %s not found", ticker)
	}
	return &m, nil
}

// Search filters the cached index by words in the title (all must match).
func (c *Client) Search(ctx context.Context, query string, limit int) ([]Market, error) {
	idx, err := c.Open(ctx, 3*time.Hour)
	if err != nil {
		return nil, err
	}
	words := strings.Fields(strings.ToLower(query))
	var out []Market
	for _, m := range idx {
		text := strings.ToLower(m.EventTitle + " " + m.Title + " " + m.YesLabel)
		ok := true
		for _, w := range words {
			if !strings.Contains(text, w) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, m)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if strings.EqualFold(v, x) {
			return true
		}
	}
	return false
}
