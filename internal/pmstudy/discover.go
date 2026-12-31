package pmstudy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// HTTPClient is a small timeout-bounded client for public read-only endpoints.
type HTTPClient struct {
	c *http.Client
}

func NewHTTPClient() *HTTPClient {
	return &HTTPClient{c: &http.Client{Timeout: 15 * time.Second}}
}

func (h *HTTPClient) Get(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "miradesk-pmstudy/phase1 (paper research)")
	resp, err := h.c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: HTTP %d: %s", u, resp.StatusCode, truncate(string(body), 200))
	}
	return body, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

type gammaMarket struct {
	ID           string          `json:"id"`
	Question     string          `json:"question"`
	ConditionID  string          `json:"conditionId"`
	Outcomes     json.RawMessage `json:"outcomes"`
	ClobTokenIDs json.RawMessage `json:"clobTokenIds"`
	TickSize     json.RawMessage `json:"orderPriceMinTickSize"`
	MinOrderSize json.RawMessage `json:"orderMinSize"`
	FeesEnabled  *bool           `json:"feesEnabled"`
	FeeSchedule  *struct {
		Rate       json.RawMessage `json:"rate"`
		Exponent   json.RawMessage `json:"exponent"`
		TakerOnly  *bool           `json:"takerOnly"`
		RebateRate json.RawMessage `json:"rebateRate"`
	} `json:"feeSchedule"`
	SecondsDelay     *int            `json:"secondsDelay"`
	NegRisk          bool            `json:"negRisk"`
	AcceptingOrders  bool            `json:"acceptingOrders"`
	Active           bool            `json:"active"`
	Closed           bool            `json:"closed"`
	RewardsMinSize   json.RawMessage `json:"rewardsMinSize"`
	RewardsMaxSpread json.RawMessage `json:"rewardsMaxSpread"`
	Volume24h        json.RawMessage `json:"volume24hr"`
	Liquidity        json.RawMessage `json:"liquidityNum"`
}

type gammaEvent struct {
	ID      string        `json:"id"`
	Slug    string        `json:"slug"`
	Title   string        `json:"title"`
	EndDate string        `json:"endDate"`
	Markets []gammaMarket `json:"markets"`
}

// FetchMarket looks up one Up/Down window by its deterministic slug.
func FetchMarket(ctx context.Context, h *HTTPClient, s Series, startUnix int64) (*Market, error) {
	slug := s.SlugAt(startUnix)
	u := GammaURL + "/events?slug=" + url.QueryEscape(slug)
	body, err := h.Get(ctx, u)
	if err != nil {
		return nil, err
	}
	var evs []gammaEvent
	if err := json.Unmarshal(body, &evs); err != nil {
		return nil, fmt.Errorf("gamma events %s: %w", slug, err)
	}
	if len(evs) == 0 || len(evs[0].Markets) == 0 {
		return nil, fmt.Errorf("gamma event %s: no market", slug)
	}
	ev := evs[0]
	gm := ev.Markets[0]
	m := &Market{
		Series: s, Slug: slug, EventID: ev.ID, MarketID: gm.ID, ConditionID: gm.ConditionID,
		Question: gm.Question, StartUnix: startUnix, EndUnix: startUnix + int64(s.DurationSec),
		EndDate: ev.EndDate, Outcomes: flexStrings(gm.Outcomes), Tokens: flexStrings(gm.ClobTokenIDs),
		TickSize: flexFloat(gm.TickSize), MinOrder: flexFloat(gm.MinOrderSize),
		NegRisk:    gm.NegRisk,
		RewardsMin: flexFloat(gm.RewardsMinSize), RewardsMaxSpread: flexFloat(gm.RewardsMaxSpread),
		DiscoveredAt: time.Now().UTC(),
	}
	if gm.FeesEnabled != nil {
		m.FeesEnabled = *gm.FeesEnabled
	}
	if gm.FeeSchedule != nil {
		fs := gm.FeeSchedule
		m.Fee = FeeSchedule{Rate: flexFloat(fs.Rate), Exponent: flexFloat(fs.Exponent), RebateRate: flexFloat(fs.RebateRate)}
		if fs.TakerOnly != nil {
			m.Fee.TakerOnly = *fs.TakerOnly
		}
	}
	if gm.SecondsDelay != nil {
		m.SecondsDelay = *gm.SecondsDelay
	}
	if len(m.Tokens) < 2 {
		return nil, fmt.Errorf("gamma event %s: expected 2 tokens, got %d", slug, len(m.Tokens))
	}
	return m, nil
}

// FetchResolution asks Gamma for final outcome prices once a market has
// closed. It returns "" when the market has not resolved yet.
func FetchResolution(ctx context.Context, h *HTTPClient, slug string) (outcome string, closedAt string, ok bool, err error) {
	u := GammaURL + "/events?slug=" + url.QueryEscape(slug)
	body, err := h.Get(ctx, u)
	if err != nil {
		return "", "", false, err
	}
	var evs []struct {
		Markets []struct {
			Closed     bool            `json:"closed"`
			ClosedTime string          `json:"closedTime"`
			Prices     json.RawMessage `json:"outcomePrices"`
			Outcomes   json.RawMessage `json:"outcomes"`
			EndDate    string          `json:"endDate"`
		} `json:"markets"`
	}
	if err := json.Unmarshal(body, &evs); err != nil || len(evs) == 0 || len(evs[0].Markets) == 0 {
		return "", "", false, fmt.Errorf("gamma resolution %s: %w", slug, err)
	}
	gm := evs[0].Markets[0]
	if !gm.Closed {
		return "", gm.ClosedTime, false, nil
	}
	outcomes := flexStrings(gm.Outcomes)
	prices := flexStrings(gm.Prices)
	var best float64
	for i, p := range prices {
		f, _ := parseFloat(p)
		if f > best {
			best = f
			if i < len(outcomes) {
				outcome = outcomes[i]
			}
		}
	}
	return outcome, gm.ClosedTime, outcome != "", nil
}

func parseFloat(s string) (float64, error) {
	var f float64
	_, err := fmt.Sscanf(s, "%g", &f)
	return f, err
}

// RecentResolved lists the most recent closed markets of a series (newest
// first) for settlement-timing and calibration studies.
func RecentResolved(ctx context.Context, h *HTTPClient, seriesID string, limit int) ([]ResolvedMarket, error) {
	if limit <= 0 {
		limit = 10
	}
	u := fmt.Sprintf("%s/events?series_id=%s&closed=true&limit=%d&order=endDate&ascending=false", GammaURL, url.QueryEscape(seriesID), limit)
	body, err := h.Get(ctx, u)
	if err != nil {
		return nil, err
	}
	var evs []struct {
		ID      string `json:"id"`
		Slug    string `json:"slug"`
		Title   string `json:"title"`
		EndDate string `json:"endDate"`
		Markets []struct {
			ID          string          `json:"id"`
			ConditionID string          `json:"conditionId"`
			Closed      bool            `json:"closed"`
			ClosedTime  string          `json:"closedTime"`
			Outcomes    json.RawMessage `json:"outcomes"`
			Prices      json.RawMessage `json:"outcomePrices"`
			Volume      json.RawMessage `json:"volume"`
		} `json:"markets"`
	}
	if err := json.Unmarshal(body, &evs); err != nil {
		return nil, err
	}
	var out []ResolvedMarket
	for _, ev := range evs {
		for _, gm := range ev.Markets {
			outcomes := flexStrings(gm.Outcomes)
			prices := flexStrings(gm.Prices)
			rm := ResolvedMarket{EventID: ev.ID, Slug: ev.Slug, Title: ev.Title, EndDate: ev.EndDate,
				MarketID: gm.ID, ConditionID: gm.ConditionID, Closed: gm.Closed, ClosedTime: gm.ClosedTime,
				Outcomes: outcomes, Prices: prices, Volume: flexFloat(gm.Volume)}
			best := -1.0
			for i, p := range prices {
				f, _ := parseFloat(p)
				if f > best {
					best = f
					if i < len(outcomes) {
						rm.Winner = outcomes[i]
					}
				}
			}
			out = append(out, rm)
		}
	}
	return out, nil
}

type ResolvedMarket struct {
	EventID     string   `json:"event_id"`
	Slug        string   `json:"slug"`
	Title       string   `json:"title"`
	EndDate     string   `json:"end_date"`
	MarketID    string   `json:"market_id"`
	ConditionID string   `json:"condition_id"`
	Closed      bool     `json:"closed"`
	ClosedTime  string   `json:"closed_time"`
	Outcomes    []string `json:"outcomes"`
	Prices      []string `json:"prices"`
	Winner      string   `json:"winner"`
	Volume      float64  `json:"volume"`
}
