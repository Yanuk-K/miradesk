// Package hyperliquid reads Hyperliquid perp market data from the public
// /info endpoint: universe + live contexts, candles, funding, books.
package hyperliquid

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/venues"
)

const InfoURL = "https://api.hyperliquid.xyz/info"

// Common aliases users type (mirrors Miramarket's COIN_ALIASES).
var aliases = map[string]string{
	"BITCOIN": "BTC", "XBT": "BTC", "ETHEREUM": "ETH", "SOLANA": "SOL", "PEPE": "kPEPE",
	"SHIB": "kSHIB", "BONK": "kBONK", "FLOKI": "kFLOKI", "LUNC": "kLUNC", "DOGECOIN": "DOGE",
	"HYPERLIQUID": "HYPE", "RIPPLE": "XRP",
}

type Client struct{ h *httpx.Client }

func New(h *httpx.Client) *Client { return &Client{h: h} }

func (c *Client) info(ctx context.Context, body any, ttl time.Duration, out any) error {
	return c.h.JSON(ctx, httpx.Req{Method: "POST", URL: InfoURL, Body: body, TTL: ttl}, out)
}

type Perp struct {
	Coin          string  `json:"coin"`
	AssetIndex    int     `json:"asset_index"`
	MarkPx        float64 `json:"mark_px"`
	MidPx         float64 `json:"mid_px"`
	OraclePx      float64 `json:"oracle_px"`
	PrevDayPx     float64 `json:"prev_day_px"`
	Change24hPct  float64 `json:"change_24h_pct"`
	FundingHourly float64 `json:"funding_hourly"`
	FundingAPR    float64 `json:"funding_apr_pct"`
	Premium       float64 `json:"premium"`
	OpenInterest  float64 `json:"open_interest"`
	OIUSD         float64 `json:"open_interest_usd"`
	Volume24hUSD  float64 `json:"volume_24h_usd"`
	MaxLeverage   int     `json:"max_leverage"`
	SzDecimals    int     `json:"sz_decimals"`
	OnlyIsolated  bool    `json:"only_isolated,omitempty"`
}

// Perps returns every listed (non-delisted) main-dex perp with live context.
func (c *Client) Perps(ctx context.Context) ([]Perp, error) {
	var raw []jsonAny
	if err := c.info(ctx, map[string]string{"type": "metaAndAssetCtxs"}, 10*time.Second, &raw); err != nil {
		return nil, err
	}
	if len(raw) < 2 {
		return nil, fmt.Errorf("hyperliquid: unexpected metaAndAssetCtxs shape")
	}
	var meta struct {
		Universe []struct {
			Name         string `json:"name"`
			SzDecimals   int    `json:"szDecimals"`
			MaxLeverage  int    `json:"maxLeverage"`
			OnlyIsolated bool   `json:"onlyIsolated"`
			IsDelisted   bool   `json:"isDelisted"`
		} `json:"universe"`
	}
	var ctxs []struct {
		Funding      venues.Num `json:"funding"`
		OpenInterest venues.Num `json:"openInterest"`
		PrevDayPx    venues.Num `json:"prevDayPx"`
		DayNtlVlm    venues.Num `json:"dayNtlVlm"`
		Premium      venues.Num `json:"premium"`
		OraclePx     venues.Num `json:"oraclePx"`
		MarkPx       venues.Num `json:"markPx"`
		MidPx        venues.Num `json:"midPx"`
	}
	if err := raw[0].decode(&meta); err != nil {
		return nil, err
	}
	if err := raw[1].decode(&ctxs); err != nil {
		return nil, err
	}
	out := make([]Perp, 0, len(meta.Universe))
	for i, u := range meta.Universe {
		if u.IsDelisted || i >= len(ctxs) {
			continue
		}
		x := ctxs[i]
		p := Perp{
			Coin: u.Name, AssetIndex: i, MarkPx: x.MarkPx.F(), MidPx: x.MidPx.F(), OraclePx: x.OraclePx.F(),
			PrevDayPx: x.PrevDayPx.F(), FundingHourly: x.Funding.F(), Premium: x.Premium.F(),
			OpenInterest: x.OpenInterest.F(), Volume24hUSD: x.DayNtlVlm.F(), MaxLeverage: u.MaxLeverage,
			SzDecimals: u.SzDecimals, OnlyIsolated: u.OnlyIsolated,
		}
		p.OIUSD = p.OpenInterest * p.MarkPx
		p.FundingAPR = venues.Round(p.FundingHourly*24*365*100, 2)
		if p.PrevDayPx > 0 {
			p.Change24hPct = venues.Round((p.MarkPx/p.PrevDayPx-1)*100, 2)
		}
		out = append(out, p)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Volume24hUSD > out[j].Volume24hUSD })
	return out, nil
}

// NormalizeCoin maps user input ("bitcoin", "hl:BTC", "pepe") to a universe
// symbol, verifying it exists.
func (c *Client) NormalizeCoin(ctx context.Context, in string) (string, *Perp, error) {
	s := strings.TrimSpace(in)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "hl:"), "HL:")
	s = strings.TrimSuffix(strings.ToUpper(s), "-PERP")
	s = strings.TrimSuffix(s, "USDT")
	if a, ok := aliases[s]; ok {
		s = a
	}
	perps, err := c.Perps(ctx)
	if err != nil {
		return "", nil, err
	}
	for i := range perps {
		if strings.EqualFold(perps[i].Coin, s) {
			return perps[i].Coin, &perps[i], nil
		}
	}
	return "", nil, fmt.Errorf("hyperliquid perp %q not found", in)
}

type Candle struct {
	T      int64   `json:"t"`
	Open   float64 `json:"open"`
	High   float64 `json:"high"`
	Low    float64 `json:"low"`
	Close  float64 `json:"close"`
	Volume float64 `json:"volume"`
	Trades int     `json:"trades"`
}

var intervalDur = map[string]time.Duration{
	"1m": time.Minute, "5m": 5 * time.Minute, "15m": 15 * time.Minute, "30m": 30 * time.Minute,
	"1h": time.Hour, "2h": 2 * time.Hour, "4h": 4 * time.Hour, "8h": 8 * time.Hour, "12h": 12 * time.Hour,
	"1d": 24 * time.Hour, "3d": 72 * time.Hour, "1w": 7 * 24 * time.Hour,
}

func ValidInterval(iv string) bool { _, ok := intervalDur[iv]; return ok }

// Candles fetches OHLCV. Hyperliquid caps a snapshot at 5000 bars.
func (c *Client) Candles(ctx context.Context, coin, interval string, start, end time.Time) ([]Candle, error) {
	if !ValidInterval(interval) {
		return nil, fmt.Errorf("invalid interval %q", interval)
	}
	if end.IsZero() {
		end = time.Now()
	}
	if start.IsZero() {
		start = end.Add(-300 * intervalDur[interval])
	}
	var raw []struct {
		T int64      `json:"t"`
		O venues.Num `json:"o"`
		H venues.Num `json:"h"`
		L venues.Num `json:"l"`
		C venues.Num `json:"c"`
		V venues.Num `json:"v"`
		N int        `json:"n"`
	}
	ttl := min(intervalDur[interval]/4, 5*time.Minute)
	body := map[string]any{"type": "candleSnapshot", "req": map[string]any{
		"coin": coin, "interval": interval,
		"startTime": start.UnixMilli(), "endTime": end.Truncate(ttl).UnixMilli(),
	}}
	if err := c.info(ctx, body, ttl, &raw); err != nil {
		return nil, err
	}
	out := make([]Candle, 0, len(raw))
	for _, r := range raw {
		out = append(out, Candle{T: r.T, Open: r.O.F(), High: r.H.F(), Low: r.L.F(), Close: r.C.F(), Volume: r.V.F(), Trades: r.N})
	}
	return out, nil
}

type Funding struct {
	Time    int64   `json:"time"`
	Rate    float64 `json:"rate_hourly"`
	APR     float64 `json:"apr_pct"`
	Premium float64 `json:"premium"`
}

// FundingHistory returns hourly funding from start to now. The API caps a
// response at 500 rows, so it pages forward until it reaches the present.
func (c *Client) FundingHistory(ctx context.Context, coin string, start time.Time) ([]Funding, error) {
	if start.IsZero() {
		start = time.Now().Add(-7 * 24 * time.Hour)
	}
	type row struct {
		FundingRate venues.Num `json:"fundingRate"`
		Premium     venues.Num `json:"premium"`
		Time        int64      `json:"time"`
	}
	var out []Funding
	from := start.Truncate(time.Hour).UnixMilli()
	for page := 0; page < 40; page++ {
		var raw []row
		body := map[string]any{"type": "fundingHistory", "coin": coin, "startTime": from}
		if err := c.info(ctx, body, 5*time.Minute, &raw); err != nil {
			if len(out) > 0 {
				return out, nil
			}
			return nil, err
		}
		for _, r := range raw {
			out = append(out, Funding{Time: r.Time, Rate: r.FundingRate.F(), APR: venues.Round(r.FundingRate.F()*24*365*100, 2), Premium: r.Premium.F()})
		}
		if len(raw) < 500 {
			break
		}
		from = raw[len(raw)-1].Time + 1
	}
	return out, nil
}

type BookLevel struct {
	Px  float64 `json:"px"`
	Sz  float64 `json:"sz"`
	N   int     `json:"n"`
	USD float64 `json:"usd"`
}

type Book struct {
	Coin      string      `json:"coin"`
	Bids      []BookLevel `json:"bids"`
	Asks      []BookLevel `json:"asks"`
	Mid       float64     `json:"mid"`
	SpreadBps float64     `json:"spread_bps"`
	BidUSD    float64     `json:"bid_depth_usd"`
	AskUSD    float64     `json:"ask_depth_usd"`
	Imbalance float64     `json:"imbalance"` // (bid-ask)/(bid+ask) depth within the snapshot
}

func (c *Client) L2Book(ctx context.Context, coin string) (*Book, error) {
	var raw struct {
		Levels [][]struct {
			Px venues.Num `json:"px"`
			Sz venues.Num `json:"sz"`
			N  int        `json:"n"`
		} `json:"levels"`
	}
	if err := c.info(ctx, map[string]string{"type": "l2Book", "coin": coin}, 2*time.Second, &raw); err != nil {
		return nil, err
	}
	b := &Book{Coin: coin}
	if len(raw.Levels) == 2 {
		for _, l := range raw.Levels[0] {
			b.Bids = append(b.Bids, BookLevel{l.Px.F(), l.Sz.F(), l.N, l.Px.F() * l.Sz.F()})
			b.BidUSD += l.Px.F() * l.Sz.F()
		}
		for _, l := range raw.Levels[1] {
			b.Asks = append(b.Asks, BookLevel{l.Px.F(), l.Sz.F(), l.N, l.Px.F() * l.Sz.F()})
			b.AskUSD += l.Px.F() * l.Sz.F()
		}
	}
	if len(b.Bids) > 0 && len(b.Asks) > 0 {
		b.Mid = (b.Bids[0].Px + b.Asks[0].Px) / 2
		b.SpreadBps = venues.Round((b.Asks[0].Px-b.Bids[0].Px)/b.Mid*1e4, 2)
	}
	if t := b.BidUSD + b.AskUSD; t > 0 {
		b.Imbalance = venues.Round((b.BidUSD-b.AskUSD)/t, 4)
	}
	return b, nil
}

// PredictedFunding compares Hyperliquid's next funding against CEX venues.
type PredictedFunding struct {
	Coin  string             `json:"coin"`
	Rates map[string]float64 `json:"rates"` // venue -> rate per its own interval
	Hours map[string]float64 `json:"interval_hours"`
}

func (c *Client) PredictedFundings(ctx context.Context) ([]PredictedFunding, error) {
	// Shape: [[coin, [[venue, {fundingRate, nextFundingTime, fundingIntervalHours}], ...]], ...]
	var raw [][]jsonAny
	if err := c.info(ctx, map[string]string{"type": "predictedFundings"}, time.Minute, &raw); err != nil {
		return nil, err
	}
	var out []PredictedFunding
	for _, row := range raw {
		if len(row) != 2 {
			continue
		}
		var coin string
		if row[0].decode(&coin) != nil {
			continue
		}
		var venuesRaw [][]jsonAny
		if row[1].decode(&venuesRaw) != nil {
			continue
		}
		pf := PredictedFunding{Coin: coin, Rates: map[string]float64{}, Hours: map[string]float64{}}
		for _, v := range venuesRaw {
			if len(v) != 2 {
				continue
			}
			var name string
			var d struct {
				FundingRate venues.Num `json:"fundingRate"`
				IntervalHrs venues.Num `json:"fundingIntervalHours"`
			}
			if v[0].decode(&name) != nil || v[1].decode(&d) != nil {
				continue
			}
			pf.Rates[name], pf.Hours[name] = d.FundingRate.F(), d.IntervalHrs.F()
		}
		out = append(out, pf)
	}
	return out, nil
}
