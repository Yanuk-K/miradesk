// Package polymarket reads Polymarket market data: Gamma (discovery and
// metadata), CLOB (books and price history) and the data API (trades,
// holders) plus event comments for crowd sentiment.
package polymarket

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/venues"
)

const (
	GammaURL = "https://gamma-api.polymarket.com"
	ClobURL  = "https://clob.polymarket.com"
	DataURL  = "https://data-api.polymarket.com"
)

// Category tag ids used by Gamma (mirrors Miramarket's categories.ts).
var Categories = map[string]int{
	"politics": 2, "sports": 1, "crypto": 21, "finance": 120, "tech": 1401,
	"pop-culture": 596, "geopolitics": 100265, "economy": 100328, "weather": 84, "elections": 144,
}

type Client struct {
	h        *httpx.Client
	gammaURL string // Gamma base URL; GammaURL unless a test overrides it
}

func New(h *httpx.Client) *Client { return &Client{h: h, gammaURL: GammaURL} }

type gammaEvent struct {
	ID       string     `json:"id"`
	Title    string     `json:"title"`
	Slug     string     `json:"slug"`
	EndDate  string     `json:"endDate"`
	Closed   bool       `json:"closed"`
	Volume24 venues.Num `json:"volume24hr"`
	Volume   venues.Num `json:"volume"`
	Liquid   venues.Num `json:"liquidity"`
	OI       venues.Num `json:"openInterest"`
	Comments int        `json:"commentCount"`
	NegRisk  bool       `json:"negRisk"`
	// NegRiskAugmented events list only some outcomes (placeholders cover
	// the rest), so their markets are exclusive but not exhaustive.
	Augmented bool          `json:"negRiskAugmented"`
	Markets   []gammaMarket `json:"markets"`
	Tags      []struct {
		Label string `json:"label"`
		Slug  string `json:"slug"`
	} `json:"tags"`
	Series []struct {
		Slug  string `json:"slug"`
		Title string `json:"title"`
	} `json:"series"`
}

type gammaMarket struct {
	ID          string `json:"id"`
	Question    string `json:"question"`
	ConditionID string `json:"conditionId"`
	Slug        string `json:"slug"`
	Description string `json:"description"`
	EndDate     string `json:"endDate"`
	// CreatedAt is when Gamma created the market; StartDate is its scheduled
	// start. Relations uses them to bound a measurement window at the market's
	// own beginning instead of an arbitrary lookback.
	CreatedAt      string         `json:"createdAt"`
	StartDate      string         `json:"startDate"`
	Outcomes       venues.StrList `json:"outcomes"`
	OutcomePrices  venues.StrList `json:"outcomePrices"`
	ClobTokenIDs   venues.StrList `json:"clobTokenIds"`
	Volume         venues.Num     `json:"volumeNum"`
	Volume24h      venues.Num     `json:"volume24hr"`
	Volume1wk      venues.Num     `json:"volume1wk"`
	Liquidity      venues.Num     `json:"liquidityNum"`
	BestBid        venues.Num     `json:"bestBid"`
	BestAsk        venues.Num     `json:"bestAsk"`
	Spread         venues.Num     `json:"spread"`
	LastTrade      venues.Num     `json:"lastTradePrice"`
	OneHourChange  venues.Num     `json:"oneHourPriceChange"`
	OneDayChange   venues.Num     `json:"oneDayPriceChange"`
	OneWeekChange  venues.Num     `json:"oneWeekPriceChange"`
	Active         bool           `json:"active"`
	Closed         bool           `json:"closed"`
	AcceptOrders   bool           `json:"acceptingOrders"`
	NegRisk        bool           `json:"negRisk"`
	GroupItemTitle string         `json:"groupItemTitle"`
	GameStart      string         `json:"gameStartTime"`
	SportsType     string         `json:"sportsMarketType"`
	OrderMinSize   venues.Num     `json:"orderMinSize"`
	TickSize       venues.Num     `json:"orderPriceMinTickSize"`
	Events         []gammaEvent   `json:"events"`
	// Resolution (UMA optimistic oracle) and fees.
	UMAStatus   string         `json:"umaResolutionStatus"`
	UMAStatuses venues.StrList `json:"umaResolutionStatuses"`
	UMABond     venues.Num     `json:"umaBond"`
	UMAReward   venues.Num     `json:"umaReward"`
	Liveness    venues.Num     `json:"customLiveness"`
	ClosedTime  string         `json:"closedTime"`
	UMAEndDate  string         `json:"umaEndDate"`
	FeesEnabled *bool          `json:"feesEnabled"`
	FeeSchedule *struct {
		Rate        float64 `json:"rate"`
		Exponent    float64 `json:"exponent"`
		TakerOnly   *bool   `json:"takerOnly"`
		RebateRate  float64 `json:"rebateRate"`
		MakerRebate float64 `json:"makerRebate"`
	} `json:"feeSchedule"`
}

// Market is the normalized view used by tools, widgets and backtests.
type Market struct {
	ID            string    `json:"id"`
	Question      string    `json:"question"`
	ConditionID   string    `json:"condition_id"`
	Slug          string    `json:"slug"`
	EventID       string    `json:"event_id,omitempty"`
	EventTitle    string    `json:"event_title,omitempty"`
	EventSlug     string    `json:"event_slug,omitempty"`
	GroupItem     string    `json:"group_item,omitempty"`
	Outcomes      []string  `json:"outcomes"`
	Prices        []float64 `json:"prices"`
	TokenIDs      []string  `json:"token_ids"`
	YesPrice      float64   `json:"yes_price"`
	BestBid       float64   `json:"best_bid"`
	BestAsk       float64   `json:"best_ask"`
	Spread        float64   `json:"spread"`
	LastTrade     float64   `json:"last_trade"`
	Change1h      float64   `json:"change_1h"`
	Change1d      float64   `json:"change_1d"`
	Change1w      float64   `json:"change_1w"`
	Volume        float64   `json:"volume"`
	Volume24h     float64   `json:"volume_24h"`
	Liquidity     float64   `json:"liquidity"`
	EndDate       string    `json:"end_date"`
	CreatedAt     string    `json:"created_at,omitempty"`
	StartDate     string    `json:"start_date,omitempty"`
	Active        bool      `json:"active"`
	Closed        bool      `json:"closed"`
	NegRisk       bool      `json:"neg_risk"`
	MinOrderSize  float64   `json:"min_order_size,omitempty"`
	TickSize      float64   `json:"tick_size,omitempty"`
	Description   string    `json:"description,omitempty"`
	URL           string    `json:"url"`
	EventComments int       `json:"event_comment_count,omitempty"`
	Sports        bool      `json:"sports,omitempty"` // a game market (has a start time)
	Tags          []string  `json:"tags,omitempty"`   // event tags, when the listing includes them
	// UMA resolution as Gamma reports it: "proposed", "disputed" or
	// "resolved" ("" before anyone proposes), each step so far, the
	// proposer's bond and reward, and a custom liveness (0 = UMA's 2 hours).
	UMAStatus   string   `json:"uma_status,omitempty"`
	UMAHistory  []string `json:"uma_history,omitempty"`
	UMABond     float64  `json:"uma_bond_usd,omitempty"`
	UMAReward   float64  `json:"uma_reward_usd,omitempty"`
	LivenessSec int      `json:"liveness_seconds,omitempty"`
	ResolvedAt  string   `json:"resolved_at,omitempty"` // when it closed (RFC 3339)
	// Polymarket's taker fee: shares × FeeRate × (p(1−p))^FeeExponent.
	FeeRate     float64 `json:"fee_rate,omitempty"`
	FeeExponent float64 `json:"fee_exponent,omitempty"`
	// FeeKnown separates "fee-free" from "we never fetched the schedule".
	FeeKnown bool `json:"fee_known,omitempty"`
	// Gamma's feeSchedule.takerOnly and its maker rebate (rebateRate or
	// makerRebate). Both are absent when the market row did not say.
	TakerOnly      bool    `json:"taker_only,omitempty"`
	TakerOnlyKnown bool    `json:"-"`
	MakerRebate    float64 `json:"maker_rebate,omitempty"`
	RebateKnown    bool    `json:"-"`
}

func normalize(m gammaMarket, ev *gammaEvent) Market {
	out := Market{
		ID: m.ID, Question: m.Question, ConditionID: m.ConditionID, Slug: m.Slug,
		GroupItem: m.GroupItemTitle, Outcomes: m.Outcomes, TokenIDs: m.ClobTokenIDs,
		BestBid: m.BestBid.F(), BestAsk: m.BestAsk.F(), Spread: m.Spread.F(), LastTrade: m.LastTrade.F(),
		Change1h: m.OneHourChange.F(), Change1d: m.OneDayChange.F(), Change1w: m.OneWeekChange.F(),
		Volume: m.Volume.F(), Volume24h: m.Volume24h.F(), Liquidity: m.Liquidity.F(),
		EndDate: m.EndDate, CreatedAt: m.CreatedAt, StartDate: m.StartDate,
		Active: m.Active, Closed: m.Closed, NegRisk: m.NegRisk,
		MinOrderSize: m.OrderMinSize.F(), TickSize: m.TickSize.F(), Description: m.Description,
		Sports:    m.GameStart != "" || m.SportsType != "",
		UMAStatus: m.UMAStatus, UMAHistory: m.UMAStatuses, UMABond: m.UMABond.F(), UMAReward: m.UMAReward.F(),
		LivenessSec: int(m.Liveness.F()),
	}
	for _, t := range []string{m.ClosedTime, m.UMAEndDate} {
		if ts, ok := ParseTime(t); ok {
			out.ResolvedAt = ts.UTC().Format(time.RFC3339)
			break
		}
	}
	switch {
	case m.FeesEnabled != nil && !*m.FeesEnabled:
		// Explicit false is the firm fee-free answer.
		out.FeeKnown = true
	case m.FeeSchedule != nil:
		// A schedule with rate 0 is also a real fee-free answer.
		out.FeeKnown = true
		if m.FeeSchedule.Rate > 0 {
			out.FeeRate, out.FeeExponent = m.FeeSchedule.Rate, m.FeeSchedule.Exponent
			if out.FeeExponent <= 0 {
				out.FeeExponent = 1
			}
			if m.FeeSchedule.TakerOnly != nil {
				out.TakerOnly, out.TakerOnlyKnown = *m.FeeSchedule.TakerOnly, true
			}
			rebate := m.FeeSchedule.RebateRate
			if rebate <= 0 {
				rebate = m.FeeSchedule.MakerRebate
			}
			if rebate > 0 {
				out.MakerRebate, out.RebateKnown = rebate, true
			}
		}
	}
	// feesEnabled true with no feeSchedule stays FeeKnown=false: fees exist,
	// but the schedule was not returned, so a 0 rate would be a lie.
	for _, p := range m.OutcomePrices {
		out.Prices = append(out.Prices, venues.ParseF(p))
	}
	if len(out.Prices) > 0 {
		out.YesPrice = out.Prices[0]
	}
	if ev == nil && len(m.Events) > 0 {
		ev = &m.Events[0]
	}
	if ev != nil {
		out.EventID, out.EventTitle, out.EventSlug, out.EventComments = ev.ID, ev.Title, ev.Slug, ev.Comments
		for _, t := range ev.Tags {
			out.Tags = append(out.Tags, t.Slug)
		}
		if ev.Closed {
			out.Closed = true
		}
	}
	slug := out.EventSlug
	if slug == "" {
		slug = out.Slug
	}
	out.URL = "https://polymarket.com/event/" + slug
	return out
}

func (c *Client) gamma(ctx context.Context, path string, q url.Values, ttl time.Duration, out any) error {
	base := c.gammaURL
	if base == "" {
		base = GammaURL
	}
	return c.h.JSON(ctx, httpx.Req{URL: base + path, Query: q, TTL: ttl}, out)
}

// Search runs Gamma's public search and returns open markets ranked by a
// relevance + liquidity score.
func (c *Client) Search(ctx context.Context, query string, limit int, includeClosed bool) ([]Market, error) {
	if limit <= 0 {
		limit = 20
	}
	q := url.Values{"q": {query}, "limit_per_type": {strconv.Itoa(max(limit, 10))}}
	if !includeClosed {
		q.Set("events_status", "active")
	}
	var res struct {
		Events []gammaEvent `json:"events"`
	}
	if err := c.gamma(ctx, "/public-search", q, 60*time.Second, &res); err != nil {
		return nil, err
	}
	now := time.Now()
	var out []Market
	seen := map[string]bool{}
	for i := range res.Events {
		ev := &res.Events[i]
		for _, m := range ev.Markets {
			mk := normalize(m, ev)
			if seen[mk.ID] {
				continue
			}
			seen[mk.ID] = true
			if !includeClosed && (mk.Closed || pastEnd(mk.EndDate, now)) {
				continue
			}
			out = append(out, mk)
		}
	}
	// Event payloads from public-search omit some market stats; hydrate.
	if len(out) > 0 {
		ids := make([]string, 0, len(out))
		for _, m := range out {
			ids = append(ids, m.ID)
		}
		if full, err := c.MarketsByID(ctx, ids); err == nil && len(full) > 0 {
			byID := map[string]Market{}
			for _, m := range full {
				byID[m.ID] = m
			}
			for i, m := range out {
				if f, ok := byID[m.ID]; ok {
					if f.EventTitle == "" {
						f.EventID, f.EventTitle, f.EventSlug, f.URL = m.EventID, m.EventTitle, m.EventSlug, m.URL
					}
					out[i] = f
				}
			}
		}
	}
	terms := strings.Fields(strings.ToLower(query))
	score := func(m Market) float64 {
		text := strings.ToLower(m.Question + " " + m.EventTitle + " " + m.GroupItem)
		s := 0.0
		for _, t := range terms {
			if strings.Contains(text, t) {
				s += 14
			}
		}
		return s + min(60, m.Liquidity/20000) + min(40, m.Volume24h/25000)
	}
	sort.SliceStable(out, func(i, j int) bool { return score(out[i]) > score(out[j]) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func pastEnd(end string, now time.Time) bool {
	if end == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, end)
	return err == nil && t.Before(now.Add(-time.Hour))
}

// Top lists open markets ordered by a Gamma field (volume24hr, liquidity,
// endDate, ...), optionally filtered to a category.
func (c *Client) Top(ctx context.Context, category, order string, limit int) ([]Market, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if order == "" {
		order = "volume24hr"
	}
	q := url.Values{
		"limit": {strconv.Itoa(limit)}, "active": {"true"}, "closed": {"false"},
		"order": {order}, "ascending": {strconv.FormatBool(order == "endDate")},
	}
	if order == "endDate" {
		q.Set("end_date_min", time.Now().UTC().Format(time.RFC3339))
	}
	if id, ok := Categories[strings.ToLower(category)]; ok {
		q.Set("tag_id", strconv.Itoa(id))
		q.Set("related_tags", "true")
	}
	var ms []gammaMarket
	if err := c.gamma(ctx, "/markets", q, 30*time.Second, &ms); err != nil {
		return nil, err
	}
	// Gamma's closed=false means "not yet settled", not "still open": markets
	// past their end date sit in that list for weeks at 0.995–1.000 while they
	// wait for UMA (one from 2026-06-03 was still listed). They read as a 100%
	// sure thing and cannot be entered, so drop them from an open-market list.
	now := time.Now()
	out := make([]Market, 0, len(ms))
	for _, m := range ms {
		if pastEnd(m.EndDate, now) {
			continue
		}
		out = append(out, normalize(m, nil))
	}
	return out, nil
}

func (c *Client) MarketsByID(ctx context.Context, ids []string) ([]Market, error) {
	q := url.Values{}
	for _, id := range ids {
		q.Add("id", id)
	}
	q.Set("limit", strconv.Itoa(len(ids)))
	var ms []gammaMarket
	if err := c.gamma(ctx, "/markets", q, 30*time.Second, &ms); err != nil {
		return nil, err
	}
	out := make([]Market, 0, len(ms))
	for _, m := range ms {
		out = append(out, normalize(m, nil))
	}
	return out, nil
}

// MarketsByIDAny is MarketsByID including closed (resolved) markets, which
// Gamma leaves out unless asked for with closed=true.
func (c *Client) MarketsByIDAny(ctx context.Context, ids []string) ([]Market, error) {
	out, err := c.MarketsByID(ctx, ids)
	if err != nil {
		return nil, err
	}
	got := map[string]bool{}
	for _, m := range out {
		got[m.ID] = true
	}
	q := url.Values{"closed": {"true"}}
	n := 0
	for _, id := range ids {
		if !got[id] {
			q.Add("id", id)
			n++
		}
	}
	if n == 0 {
		return out, nil
	}
	q.Set("limit", strconv.Itoa(n))
	var ms []gammaMarket
	if err := c.gamma(ctx, "/markets", q, 10*time.Minute, &ms); err != nil {
		return out, nil
	}
	for _, m := range ms {
		out = append(out, normalize(m, nil))
	}
	return out, nil
}

// MarketsByToken finds markets (open or closed) by CLOB token id.
func (c *Client) MarketsByToken(ctx context.Context, tokens []string) ([]Market, error) {
	var out []Market
	for _, closed := range []string{"false", "true"} {
		q := url.Values{"closed": {closed}, "limit": {strconv.Itoa(len(tokens))}}
		for _, t := range tokens {
			q.Add("clob_token_ids", t)
		}
		var ms []gammaMarket
		if err := c.gamma(ctx, "/markets", q, 10*time.Minute, &ms); err != nil {
			return out, err
		}
		for _, m := range ms {
			out = append(out, normalize(m, nil))
		}
	}
	return out, nil
}

// Event is an open event with its markets (scanners).
type Event struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Slug      string   `json:"slug"`
	EndDate   string   `json:"end_date"`
	NegRisk   bool     `json:"neg_risk"`  // markets are mutually exclusive
	Augmented bool     `json:"augmented"` // …but not exhaustive
	Tags      []string `json:"tags"`
	Series    []string `json:"series,omitempty"` // Gamma series slugs/titles (e.g. core-cpi-mom)
	Volume24h float64  `json:"volume_24h"`
	Liquidity float64  `json:"liquidity"`
	Markets   []Market `json:"markets"`
	URL       string   `json:"url"`
}

// Events lists open events by 24h volume (pages of 100). If any page fails it
// returns the error, not the partial list: a short universe reads as "no
// opportunities" to the scanners and hides the outage.
func (c *Client) Events(ctx context.Context, limit int) ([]Event, error) {
	if limit <= 0 {
		limit = 100
	}
	var out []Event
	for offset := 0; offset < limit; offset += 100 {
		q := url.Values{"active": {"true"}, "closed": {"false"}, "order": {"volume24hr"}, "ascending": {"false"},
			"limit": {strconv.Itoa(min(100, limit-offset))}, "offset": {strconv.Itoa(offset)}}
		var evs []gammaEvent
		if err := c.gamma(ctx, "/events", q, 2*time.Minute, &evs); err != nil {
			return nil, fmt.Errorf("events page offset %d after %d events: %w", offset, len(out), err)
		}
		for i := range evs {
			ev := &evs[i]
			e := Event{ID: ev.ID, Title: ev.Title, Slug: ev.Slug, EndDate: ev.EndDate, NegRisk: ev.NegRisk, Augmented: ev.Augmented,
				Volume24h: ev.Volume24.F(), Liquidity: ev.Liquid.F(), URL: "https://polymarket.com/event/" + ev.Slug}
			for _, t := range ev.Tags {
				e.Tags = append(e.Tags, t.Slug)
			}
			for _, sr := range ev.Series {
				if sr.Slug != "" {
					e.Series = append(e.Series, sr.Slug)
				}
				if sr.Title != "" {
					e.Series = append(e.Series, sr.Title)
				}
			}
			for _, m := range ev.Markets {
				e.Markets = append(e.Markets, normalize(m, ev))
			}
			out = append(out, e)
		}
		if len(evs) < 100 {
			break
		}
	}
	return out, nil
}

// EventQuery selects a bounded slice of Gamma events without scanning the
// whole universe: tag-scoped pages filtered by keywords over title, slug, tags
// and series. Empty TagIDs defaults to economy + finance.
type EventQuery struct {
	TagIDs   []int
	Keywords []string
	Exclude  []string
	Limit    int // per tag page, default 100
}

// TargetedEvents lists open events under the configured tags/series and keeps
// only those matching at least one keyword (all when Keywords is empty). It is
// the deterministic edge scanner's entry point: targeted macro ladders, not
// the whole top-volume board.
func (c *Client) TargetedEvents(ctx context.Context, q EventQuery) ([]Event, error) {
	if len(q.TagIDs) == 0 {
		q.TagIDs = []int{Categories["economy"], Categories["finance"]}
	}
	if q.Limit <= 0 || q.Limit > 100 {
		q.Limit = 100
	}
	matchAny := func(hay string, pats []string) bool {
		hay = strings.ToLower(hay)
		for _, p := range pats {
			if p = strings.ToLower(strings.TrimSpace(p)); p != "" && strings.Contains(hay, p) {
				return true
			}
		}
		return false
	}
	seen := map[string]bool{}
	out := []Event{}
	for _, tagID := range q.TagIDs {
		query := url.Values{"active": {"true"}, "closed": {"false"}, "order": {"volume24hr"}, "ascending": {"false"},
			"limit": {strconv.Itoa(q.Limit)}, "tag_id": {strconv.Itoa(tagID)}}
		var evs []gammaEvent
		if err := c.gamma(ctx, "/events", query, 2*time.Minute, &evs); err != nil {
			return nil, fmt.Errorf("targeted events tag %d: %w", tagID, err)
		}
		for i := range evs {
			ev := &evs[i]
			if seen[ev.ID] {
				continue
			}
			tags := make([]string, 0, len(ev.Tags))
			for _, t := range ev.Tags {
				tags = append(tags, t.Slug)
			}
			series := make([]string, 0, len(ev.Series)*2)
			for _, sr := range ev.Series {
				series = append(series, sr.Slug, sr.Title)
			}
			hay := ev.Title + " " + ev.Slug + " " + strings.Join(tags, " ") + " " + strings.Join(series, " ")
			if len(q.Keywords) > 0 && !matchAny(hay, q.Keywords) {
				continue
			}
			if len(q.Exclude) > 0 && matchAny(hay, q.Exclude) {
				continue
			}
			seen[ev.ID] = true
			e := Event{ID: ev.ID, Title: ev.Title, Slug: ev.Slug, EndDate: ev.EndDate, NegRisk: ev.NegRisk, Augmented: ev.Augmented,
				Volume24h: ev.Volume24.F(), Liquidity: ev.Liquid.F(), URL: "https://polymarket.com/event/" + ev.Slug,
				Tags: tags, Series: series}
			for _, m := range ev.Markets {
				e.Markets = append(e.Markets, normalize(m, ev))
			}
			out = append(out, e)
		}
	}
	return out, nil
}

// Resolve accepts a Gamma market id, a market or event slug, a condition id
// (0x…), a CLOB token id or a polymarket.com URL.
func (c *Client) Resolve(ctx context.Context, ref string) (*Market, error) {
	ref = strings.TrimSpace(ref)
	if strings.Contains(ref, "polymarket.com/") {
		u, err := url.Parse(ref)
		if err == nil {
			parts := strings.Split(strings.Trim(u.Path, "/"), "/")
			ref = parts[len(parts)-1]
		}
	}
	var ms []gammaMarket
	var q url.Values
	switch {
	case strings.HasPrefix(ref, "0x") && len(ref) == 66:
		q = url.Values{"condition_ids": {ref}}
	case isDigits(ref) && len(ref) > 20:
		q = url.Values{"clob_token_ids": {ref}}
	case isDigits(ref):
		q = url.Values{"id": {ref}}
	default:
		q = url.Values{"slug": {ref}}
	}
	if err := c.gamma(ctx, "/markets", q, 30*time.Second, &ms); err != nil {
		return nil, err
	}
	if len(ms) == 0 { // Gamma leaves closed markets out unless asked
		q.Set("closed", "true")
		if err := c.gamma(ctx, "/markets", q, 10*time.Minute, &ms); err != nil {
			ms = nil
		}
		q.Del("closed")
	}
	if len(ms) == 0 && q.Has("slug") {
		// Might be an event slug: return its highest-volume open market.
		var evs []gammaEvent
		if err := c.gamma(ctx, "/events", url.Values{"slug": {ref}}, 30*time.Second, &evs); err == nil && len(evs) > 0 {
			ev := &evs[0]
			sort.SliceStable(ev.Markets, func(i, j int) bool { return ev.Markets[i].Volume.F() > ev.Markets[j].Volume.F() })
			for _, m := range ev.Markets {
				if !m.Closed {
					mk := normalize(m, ev)
					return &mk, nil
				}
			}
			if len(ev.Markets) > 0 {
				mk := normalize(ev.Markets[0], ev)
				return &mk, nil
			}
		}
	}
	if len(ms) == 0 {
		return nil, fmt.Errorf("polymarket market %q not found", ref)
	}
	mk := normalize(ms[0], nil)
	return &mk, nil
}

// EventMarkets returns every market of an event (by id or slug).
func (c *Client) EventMarkets(ctx context.Context, ref string) ([]Market, error) {
	q := url.Values{"slug": {ref}}
	if isDigits(ref) {
		q = url.Values{"id": {ref}}
	}
	var evs []gammaEvent
	if err := c.gamma(ctx, "/events", q, 30*time.Second, &evs); err != nil {
		return nil, err
	}
	if len(evs) == 0 {
		return nil, fmt.Errorf("event %q not found", ref)
	}
	out := []Market{}
	for _, m := range evs[0].Markets {
		out = append(out, normalize(m, &evs[0]))
	}
	return out, nil
}

type PricePoint struct {
	T int64   `json:"t"`
	P float64 `json:"p"`
}

// History returns the price history of one outcome token. interval is one
// of 1h, 6h, 1d, 1w, 1m, max; fidelity is the bucket size in minutes.
func (c *Client) History(ctx context.Context, tokenID, interval string, fidelity int) ([]PricePoint, error) {
	if interval == "" {
		interval = "1w"
	}
	if fidelity <= 0 {
		fidelity = map[string]int{"1h": 1, "6h": 5, "1d": 15, "1w": 60, "1m": 180, "max": 720}[interval]
		if fidelity == 0 {
			fidelity = 60
		}
	}
	q := url.Values{"interval": {interval}, "bucketSeconds": {strconv.Itoa(bucketSeconds(interval, fidelity))}}
	return c.pricesHistory(ctx, tokenID, q, 60*time.Second)
}

// bucketSeconds is a fidelity in minutes as the data-api takes it, raised
// to the smallest bucket it allows for an interval (5 min for a week,
// 10 min for a month or more).
func bucketSeconds(interval string, fidelity int) int {
	b := max(fidelity, 1) * 60
	switch interval {
	case "1w":
		b = max(b, 300)
	case "1m", "max", "all":
		b = max(b, 600)
	}
	return b
}

// pricesHistory reads the data-api's prices-history (which replaced the
// CLOB's /prices-history, now retired), following its cursor to the end.
func (c *Client) pricesHistory(ctx context.Context, tokenID string, q url.Values, ttl time.Duration) ([]PricePoint, error) {
	q.Set("tokenId", tokenID)
	var out []PricePoint
	for page := 0; ; page++ {
		var res struct {
			Data []struct {
				Timestamp int64   `json:"timestamp"`
				Price     float64 `json:"price"`
			} `json:"data"`
			Pagination struct {
				HasMore    bool   `json:"has_more"`
				NextCursor string `json:"next_cursor"`
			} `json:"pagination"`
		}
		if err := c.h.JSON(ctx, httpx.Req{URL: DataV2 + "/prices-history", Query: q, TTL: ttl}, &res); err != nil {
			return nil, err
		}
		for _, p := range res.Data {
			out = append(out, PricePoint{T: p.Timestamp, P: p.Price})
		}
		if !res.Pagination.HasMore || res.Pagination.NextCursor == "" {
			return out, nil
		}
		if page == 20 {
			return nil, fmt.Errorf("polymarket prices-history for %s: more than %d pages", tokenID, page+1)
		}
		q.Set("cursor", res.Pagination.NextCursor)
	}
}

// HistoryRange fetches [start,end] (unix seconds) at fidelity minutes.
// The data-api rejects start/end ranges longer than 15 days, so longer
// ranges are fetched in 14-day chunks.
const historyChunk = 14 * 24 * 3600

func (c *Client) HistoryRange(ctx context.Context, tokenID string, start, end int64, fidelity int) ([]PricePoint, error) {
	var out []PricePoint
	for from := start; from < end; from += historyChunk {
		to := min(from+historyChunk, end)
		q := url.Values{"start": {strconv.FormatInt(from, 10)}, "end": {strconv.FormatInt(to, 10)}, "bucketSeconds": {strconv.Itoa(max(fidelity, 1) * 60)}}
		pts, err := c.pricesHistory(ctx, tokenID, q, 5*time.Minute)
		if err != nil {
			return nil, err
		}
		// A point outside the requested [from,to] window would advance the
		// old `last` watermark past every real point in the following
		// chunks, leaving one point for a month; it is dropped.
		out = append(out, historyWindow(pts, from, to)...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].T < out[j].T })
	if len(out) > 1 {
		n := 1
		for i := 1; i < len(out); i++ {
			if out[i].T == out[n-1].T {
				continue
			}
			out[n] = out[i]
			n++
		}
		out = out[:n]
	}
	return out, nil
}

// historyWindow keeps only points inside [from,to]. It is separate so the
// out-of-range-current-point regression is testable without a network.
func historyWindow(points []PricePoint, from, to int64) []PricePoint {
	out := make([]PricePoint, 0, len(points))
	for _, p := range points {
		if p.T >= from && p.T <= to {
			out = append(out, p)
		}
	}
	return out
}

type Level struct {
	Price float64 `json:"price"`
	Size  float64 `json:"size"`
}

type Book struct {
	TokenID string  `json:"token_id"`
	Bids    []Level `json:"bids"`
	Asks    []Level `json:"asks"`
	BestBid float64 `json:"best_bid"`
	BestAsk float64 `json:"best_ask"`
	Mid     float64 `json:"mid"`
	Spread  float64 `json:"spread"`
	BidUSD  float64 `json:"bid_depth_usd"`
	AskUSD  float64 `json:"ask_depth_usd"`
}

func (c *Client) Book(ctx context.Context, tokenID string) (*Book, error) {
	var raw struct {
		Bids []struct{ Price, Size venues.Num } `json:"bids"`
		Asks []struct{ Price, Size venues.Num } `json:"asks"`
	}
	if err := c.h.JSON(ctx, httpx.Req{URL: ClobURL + "/book", Query: url.Values{"token_id": {tokenID}}, TTL: 5 * time.Second}, &raw); err != nil {
		return nil, err
	}
	b := &Book{TokenID: tokenID}
	for _, l := range raw.Bids {
		b.Bids = append(b.Bids, Level{l.Price.F(), l.Size.F()})
		b.BidUSD += l.Price.F() * l.Size.F()
	}
	for _, l := range raw.Asks {
		b.Asks = append(b.Asks, Level{l.Price.F(), l.Size.F()})
		b.AskUSD += l.Price.F() * l.Size.F()
	}
	// Level order is not guaranteed: sort bids desc, asks asc.
	sort.Slice(b.Bids, func(i, j int) bool { return b.Bids[i].Price > b.Bids[j].Price })
	sort.Slice(b.Asks, func(i, j int) bool { return b.Asks[i].Price < b.Asks[j].Price })
	if len(b.Bids) > 0 {
		b.BestBid = b.Bids[0].Price
	}
	if len(b.Asks) > 0 {
		b.BestAsk = b.Asks[0].Price
	}
	if b.BestBid > 0 && b.BestAsk > 0 {
		b.Mid = (b.BestBid + b.BestAsk) / 2
		b.Spread = b.BestAsk - b.BestBid
	}
	return b, nil
}

type Trade struct {
	Time    int64   `json:"time"`
	Side    string  `json:"side"`
	Outcome string  `json:"outcome"`
	Price   float64 `json:"price"`
	Size    float64 `json:"size"`
	USD     float64 `json:"usd"`
	Trader  string  `json:"trader"`
}

func (c *Client) Trades(ctx context.Context, conditionID string, limit int) ([]Trade, error) {
	var env envelope[[]struct {
		Timestamp   int64      `json:"timestamp"`
		Side        string     `json:"side"`
		Outcome     string     `json:"outcome"`
		Price       venues.Num `json:"price"`
		Size        venues.Num `json:"size"`
		ProxyWallet string     `json:"proxy_wallet"`
		Pseudonym   string     `json:"pseudonym"`
	}]
	q := url.Values{"condition": {conditionID}, "limit": {strconv.Itoa(max(limit, 1))}, "takerOnly": {"true"}}
	if err := c.h.JSON(ctx, httpx.Req{URL: DataV2 + "/trades", Query: q, TTL: 15 * time.Second}, &env); err != nil {
		return nil, err
	}
	raw := env.Data
	out := make([]Trade, 0, len(raw))
	for _, t := range raw {
		who := t.Pseudonym
		if who == "" {
			who = t.ProxyWallet
		}
		out = append(out, Trade{Time: t.Timestamp, Side: t.Side, Outcome: t.Outcome, Price: t.Price.F(), Size: t.Size.F(), USD: t.Price.F() * t.Size.F(), Trader: who})
	}
	return out, nil
}

type Holder struct {
	Outcome string  `json:"outcome"`
	Name    string  `json:"name"`
	Wallet  string  `json:"wallet"`
	Amount  float64 `json:"amount"`
}

func (c *Client) Holders(ctx context.Context, conditionID string, limit int) ([]Holder, error) {
	var env envelope[[]struct {
		Token   string `json:"token_id"`
		Holders []struct {
			ProxyWallet  string     `json:"proxy_wallet"`
			Name         string     `json:"name"`
			Pseudonym    string     `json:"pseudonym"`
			Amount       venues.Num `json:"amount"`
			OutcomeIndex int        `json:"outcome_index"`
		} `json:"holders"`
	}]
	q := url.Values{"condition": {conditionID}, "limit": {strconv.Itoa(max(limit, 1))}}
	if err := c.h.JSON(ctx, httpx.Req{URL: DataV2 + "/holders", Query: q, TTL: 60 * time.Second}, &env); err != nil {
		return nil, err
	}
	var out []Holder
	for _, grp := range env.Data {
		for _, h := range grp.Holders {
			name := h.Name
			if name == "" {
				name = h.Pseudonym
			}
			out = append(out, Holder{Outcome: strconv.Itoa(h.OutcomeIndex), Name: name, Wallet: h.ProxyWallet, Amount: h.Amount.F()})
		}
	}
	return out, nil
}

type Comment struct {
	Time   string `json:"time"`
	Author string `json:"author"`
	Body   string `json:"body"`
	Likes  int    `json:"likes"`
	// Positions the commenter holds in this event, when Gamma reports them.
	Position string `json:"position,omitempty"`
}

// Comments returns recent comments on an event (Polymarket's crowd chatter).
func (c *Client) Comments(ctx context.Context, eventID string, limit int) ([]Comment, error) {
	var raw []struct {
		Body        string `json:"body"`
		CreatedAt   string `json:"createdAt"`
		ReactionCnt int    `json:"reactionCount"`
		UserAddress string `json:"userAddress"`
		Profile     struct {
			Name      string `json:"name"`
			Pseudonym string `json:"pseudonym"`
			Positions []struct {
				TokenID      string     `json:"tokenId"`
				PositionSize venues.Num `json:"positionSize"`
			} `json:"positions"`
		} `json:"profile"`
	}
	q := url.Values{
		"parent_entity_type": {"Event"}, "parent_entity_id": {eventID},
		"limit": {strconv.Itoa(max(limit, 1))}, "order": {"createdAt"}, "ascending": {"false"},
		"get_positions": {"true"},
	}
	if err := c.gamma(ctx, "/comments", q, 60*time.Second, &raw); err != nil {
		return nil, err
	}
	out := make([]Comment, 0, len(raw))
	for _, r := range raw {
		name := r.Profile.Name
		if name == "" {
			name = r.Profile.Pseudonym
		}
		if name == "" && len(r.UserAddress) > 10 {
			name = r.UserAddress[:10]
		}
		cm := Comment{Time: r.CreatedAt, Author: name, Body: r.Body, Likes: r.ReactionCnt}
		if n := len(r.Profile.Positions); n > 0 {
			cm.Position = fmt.Sprintf("%d position(s)", n)
		}
		out = append(out, cm)
		if len(out) == max(limit, 1) { // Gamma does not always honour limit
			break
		}
	}
	return out, nil
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
