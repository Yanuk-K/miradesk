// Package basestocks covers Miramarket's tokenized stocks on Base (B20 "c"
// tokens such as TSLAc). Live token prices come from Miramarket's public
// API (Aerodrome pool spot + Chainlink oracle), token history from
// GeckoTerminal, and the underlying equity from Yahoo Finance.
package basestocks

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"
	_ "time/tzdata" // US session hours; containers may lack zoneinfo

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/venues"
)

const (
	ChainID      = 8453
	USDC         = "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913"
	geckoBaseURL = "https://api.geckoterminal.com/api/v2/networks/base/pools/"
	yahooChart   = "https://query1.finance.yahoo.com/v8/finance/chart/"
)

type Token struct {
	Symbol     string `json:"symbol"` // e.g. TSLAc
	Underlying string `json:"underlying"`
	Name       string `json:"name"`
	Address    string `json:"address"`
	Pool       string `json:"pool,omitempty"` // Aerodrome Slipstream USDC pool; empty = not tradable
	Feed       string `json:"chainlink_feed,omitempty"`
}

// Catalog is the tokenized-stock registry. The token addresses and Chainlink
// feeds mirror packages/shared/src/basestocks/tokens.ts in the Miramarket repo;
// Pool is the current Aerodrome Slipstream USDC pool from Miramarket's public
// /api/base-stocks (updated 2026-12-29; the older 0x853F/0x... catalog pools
// were superseded). Quotes() also overrides Pool with the live API's
// poolAddress so a pool migration does not require a code change.
var Catalog = []Token{
	{"AAPLc", "AAPL", "Apple Inc.", "0xb200000000000000000000C2e324d24d7eEcd1fb", "0xF5FCB9CDAFcE67d50AfEf298F88E709d2B946BA6", "0x787f13dEa48Db0897CbCDD985de77809D837F988"},
	{"AMZNc", "AMZN", "Amazon.com Inc.", "0xb200000000000000000000d9192b6B456483C2E8", "0x532e0F46d1e528507FC9454d5847C231f23bDDf6", "0x06A8E4b3aBB3B7543d8396FB2B763d22820cB295"},
	{"COINc", "COIN", "Coinbase Global Inc.", "0xb200000000000000000000c85a31389D71F3ecfb", "", "0x408e44f504A7371a345F03a73dDC96A4b48e8aa7"},
	{"CRCLc", "CRCL", "Circle Internet Group Inc.", "0xB20000000000000000000019f6E7C675b73C2e4D", "", "0x0231cF2635D1E17bB5c2462cc7504Ba1fBd61f33"},
	{"GOOGLc", "GOOGL", "Alphabet Inc.", "0xb2000000000000000000002D0BA3164cc74f58B7", "0x16c70F04C3080a127486Cdf5a4C33c066bBF47C3", "0x5bF49E0ffA937CE2FfF033c739aD7C634c4D34F2"},
	{"INTCc", "INTC", "Intel Corporation", "0xB2000000000000000000004AFF16039bA04bdFBc", "", "0xAB657C39bac0D5886250D70849e2E3E008F2EECB"},
	{"METAc", "META", "Meta Platforms Inc.", "0xb2000000000000000000008bC8786B856E61707C", "0xd072410fa13D242e1d53721Bcf7AF02e3455DC96", "0x6526aE6797A76123638b863AeE4dD27Ba4E4b27D"},
	{"MSFTc", "MSFT", "Microsoft Corporation", "0xB200000000000000000000Ab99cFa739E253872B", "0x2740C0faAb738F6e346e545fDE02aEF9B1A01ee7", "0xeB10A6c9aa7E537aEd766C08c35Dae35B321b18c"},
	{"MSTRc", "MSTR", "Strategy Inc.", "0xb2000000000000000000004884b426556b92883d", "0x66DCd42E6314B287110922AE36cB2a8bdEECc153", "0xB3cE282CD188b35DA0E38D8Bc7d58e33173D202a"},
	{"MUc", "MU", "Micron Technology Inc.", "0xb200000000000000000000Fd2f87532B90095211", "0x41e21950362B1014bC629252ecFFF8fcA5F1646C", ""},
	{"NVDAc", "NVDA", "NVIDIA Corporation", "0xb20000000000000000000078ee7ce2fE4908108C", "0xF668e21993f0ACd7ab00BB1cFbAeD0df28A3C8EC", "0x04689a41629776563E6822F76f2e57D148d28513"},
	{"PLTRc", "PLTR", "Palantir Technologies Inc.", "0xb2000000000000000000007d16372840dF4dAbbe", "0xA0473ceD0cd1bfB857e3E04B5FA4b6aF18C5e44d", ""},
	{"SNDKc", "SNDK", "Sandisk Corporation", "0xb200000000000000000000397293Cb8cda9a10c5", "0x2836e062a3fe75943a7F4A552E2365b98E414E75", "0x388b0dC46C0Fb05A74BeE0994fa5b02c6Fcca2eA"},
	{"SPCXc", "SPCX", "Space Exploration Technologies Corp.", "0xb2000000000000000000007b9fcbd005511aCBd5", "0x880dB7Dda4407D99508574E680d067D1164B3cFE", "0x6A634B235903C4ad6376892180d6fF8612e3Fa68"},
	{"TSLAc", "TSLA", "Tesla Inc.", "0xb2000000000000000000001e800a7f5189430cD0", "0x7A33000372f3F028f074182CCb9d16cBEEfBF920", "0xFaf869185383a24F8cb00e27BdA6b63B9905DCb4"},
}

// Lookup resolves "TSLA", "TSLAc", "tesla" or a token address.
func Lookup(s string) (Token, bool) {
	s = strings.TrimSpace(s)
	for _, t := range Catalog {
		if strings.EqualFold(s, t.Symbol) || strings.EqualFold(s, t.Underlying) || strings.EqualFold(s, t.Address) {
			return t, true
		}
	}
	ls := strings.ToLower(s)
	for _, t := range Catalog {
		if len(ls) >= 4 && strings.Contains(strings.ToLower(t.Name), ls) {
			return t, true
		}
	}
	return Token{}, false
}

type Client struct {
	h          *httpx.Client
	miramarket string // Miramarket public API base (https://api.miramarket.org)
}

func New(h *httpx.Client, miramarketAPI string) *Client {
	if miramarketAPI == "" {
		miramarketAPI = "https://api.miramarket.org"
	}
	h.SetHostInterval("api.geckoterminal.com", 2*time.Second) // ~30 req/min per IP
	return &Client{h: h, miramarket: strings.TrimRight(miramarketAPI, "/")}
}

type Quote struct {
	Token
	TokenPrice       float64 `json:"token_price_usd"`
	OraclePrice      float64 `json:"oracle_price_usd"`
	OracleAgeSeconds int64   `json:"oracle_age_seconds"`
	PoolPremiumBps   float64 `json:"pool_premium_bps"`
	PriceSource      string  `json:"condition_price_source"`
	Tradable         bool    `json:"tradable"`
	// TickSpacing and Liquidity are the live pool's Slipstream fields when the
	// Miramarket API reports them (Liquidity is the raw uint128 as a string).
	TickSpacing int    `json:"tick_spacing,omitempty"`
	Liquidity   string `json:"liquidity,omitempty"`
}

// Quotes returns live token prices for all tradable tokens.
func (c *Client) Quotes(ctx context.Context) ([]Quote, error) {
	var res struct {
		Stocks []struct {
			Symbol         string     `json:"symbol"`
			PriceUSD       venues.Num `json:"priceUsd"`
			OraclePriceUSD venues.Num `json:"oraclePriceUsd"`
			OracleAge      int64      `json:"oracleAgeSeconds"`
			PremiumBps     venues.Num `json:"poolPremiumBps"`
			Source         string     `json:"conditionPriceSource"`
			PoolAddress    string     `json:"poolAddress"`
			TickSpacing    int        `json:"tickSpacing"`
			Liquidity      string     `json:"liquidity"`
		} `json:"stocks"`
	}
	if err := c.h.JSON(ctx, httpx.Req{URL: c.miramarket + "/api/base-stocks", TTL: 15 * time.Second}, &res); err != nil {
		return nil, err
	}
	live := map[string]int{}
	for i, s := range res.Stocks {
		live[s.Symbol] = i
	}
	out := make([]Quote, 0, len(Catalog))
	for _, t := range Catalog {
		q := Quote{Token: t, Tradable: t.Pool != ""}
		if i, ok := live[t.Symbol]; ok {
			s := res.Stocks[i]
			q.TokenPrice, q.OraclePrice, q.OracleAgeSeconds = s.PriceUSD.F(), s.OraclePriceUSD.F(), s.OracleAge
			q.PoolPremiumBps, q.PriceSource = s.PremiumBps.F(), s.Source
			if strings.TrimSpace(s.PoolAddress) != "" {
				q.Pool = strings.TrimSpace(s.PoolAddress)
			}
			q.TickSpacing, q.Liquidity = s.TickSpacing, s.Liquidity
			q.Tradable = q.Pool != ""
		}
		out = append(out, q)
	}
	return out, nil
}

type Bar struct {
	T      int64   `json:"t"` // unix seconds
	Open   float64 `json:"open"`
	High   float64 `json:"high"`
	Low    float64 `json:"low"`
	Close  float64 `json:"close"`
	Volume float64 `json:"volume"`
}

// TokenHistory returns on-chain pool OHLCV (oldest first). timeframe is
// minute|hour|day, aggregate e.g. 1/4/15.
func (c *Client) TokenHistory(ctx context.Context, t Token, timeframe string, aggregate, limit int) ([]Bar, error) {
	if t.Pool == "" {
		return nil, fmt.Errorf("%s has no Aerodrome pool (not tradable on Miramarket)", t.Symbol)
	}
	if timeframe == "" {
		timeframe = "hour"
	}
	q := url.Values{"aggregate": {fmt.Sprint(max(aggregate, 1))}, "limit": {fmt.Sprint(min(max(limit, 1), 1000))}, "currency": {"usd"}}
	var res struct {
		Data struct {
			Attributes struct {
				OHLCV [][]float64 `json:"ohlcv_list"`
			} `json:"attributes"`
		} `json:"data"`
	}
	if err := c.h.JSON(ctx, httpx.Req{URL: geckoBaseURL + t.Pool + "/ohlcv/" + timeframe, Query: q, TTL: 2 * time.Minute}, &res); err != nil {
		return nil, err
	}
	rows := res.Data.Attributes.OHLCV
	out := make([]Bar, 0, len(rows))
	for i := len(rows) - 1; i >= 0; i-- { // newest-first upstream
		r := rows[i]
		if len(r) < 6 {
			continue
		}
		out = append(out, Bar{T: int64(r[0]), Open: r[1], High: r[2], Low: r[3], Close: r[4], Volume: r[5]})
	}
	return out, nil
}

type EquityMeta struct {
	Symbol        string  `json:"symbol"`
	Currency      string  `json:"currency"`
	Exchange      string  `json:"exchange"`
	Price         float64 `json:"regular_market_price"`
	PrevClose     float64 `json:"previous_close"`
	ChangePct     float64 `json:"change_pct"`
	DayHigh       float64 `json:"day_high"`
	DayLow        float64 `json:"day_low"`
	Volume        float64 `json:"volume"`
	FiftyTwoWkHi  float64 `json:"fifty_two_week_high"`
	FiftyTwoWkLo  float64 `json:"fifty_two_week_low"`
	MarketTimeUTC string  `json:"market_time_utc"`
}

// Equity returns daily/intraday bars for any listed ticker (the underlying of
// a tokenized stock, an index like ^GSPC, an ETF, ...). rng: 1d 5d 1mo 3mo
// 6mo 1y 2y 5y max; interval: 1m 5m 15m 1h 1d 1wk.
func (c *Client) Equity(ctx context.Context, symbol, rng, interval string) (*EquityMeta, []Bar, error) {
	if rng == "" {
		rng = "6mo"
	}
	if interval == "" {
		interval = "1d"
	}
	var res struct {
		Chart struct {
			Result []struct {
				Meta struct {
					Symbol     string     `json:"symbol"`
					Currency   string     `json:"currency"`
					Exchange   string     `json:"fullExchangeName"`
					Price      venues.Num `json:"regularMarketPrice"`
					PrevClose  venues.Num `json:"chartPreviousClose"`
					DayHigh    venues.Num `json:"regularMarketDayHigh"`
					DayLow     venues.Num `json:"regularMarketDayLow"`
					Volume     venues.Num `json:"regularMarketVolume"`
					Hi52       venues.Num `json:"fiftyTwoWeekHigh"`
					Lo52       venues.Num `json:"fiftyTwoWeekLow"`
					MarketTime int64      `json:"regularMarketTime"`
				} `json:"meta"`
				Timestamp  []int64 `json:"timestamp"`
				Indicators struct {
					Quote []struct {
						Open   []*float64 `json:"open"`
						High   []*float64 `json:"high"`
						Low    []*float64 `json:"low"`
						Close  []*float64 `json:"close"`
						Volume []*float64 `json:"volume"`
					} `json:"quote"`
				} `json:"indicators"`
			} `json:"result"`
			Error *struct {
				Description string `json:"description"`
			} `json:"error"`
		} `json:"chart"`
	}
	q := url.Values{"range": {rng}, "interval": {interval}, "includePrePost": {"false"}}
	if err := c.h.JSON(ctx, httpx.Req{URL: yahooChart + url.PathEscape(strings.ToUpper(symbol)), Query: q, TTL: time.Minute}, &res); err != nil {
		return nil, nil, err
	}
	if res.Chart.Error != nil {
		return nil, nil, fmt.Errorf("yahoo: %s", res.Chart.Error.Description)
	}
	if len(res.Chart.Result) == 0 {
		return nil, nil, fmt.Errorf("yahoo: no data for %s", symbol)
	}
	r := res.Chart.Result[0]
	m := r.Meta
	meta := &EquityMeta{
		Symbol: m.Symbol, Currency: m.Currency, Exchange: m.Exchange, Price: m.Price.F(), PrevClose: m.PrevClose.F(),
		DayHigh: m.DayHigh.F(), DayLow: m.DayLow.F(), Volume: m.Volume.F(), FiftyTwoWkHi: m.Hi52.F(), FiftyTwoWkLo: m.Lo52.F(),
		MarketTimeUTC: time.Unix(m.MarketTime, 0).UTC().Format(time.RFC3339),
	}
	var bars []Bar
	if len(r.Indicators.Quote) > 0 {
		qq := r.Indicators.Quote[0]
		for i, ts := range r.Timestamp {
			if i >= len(qq.Close) || qq.Close[i] == nil {
				continue
			}
			bars = append(bars, Bar{T: ts, Open: deref(qq.Open, i), High: deref(qq.High, i), Low: deref(qq.Low, i), Close: *qq.Close[i], Volume: deref(qq.Volume, i)})
		}
	}
	if n := len(bars); n >= 2 && interval == "1d" {
		meta.PrevClose = bars[n-2].Close
	}
	if meta.PrevClose > 0 {
		meta.ChangePct = venues.Round((meta.Price/meta.PrevClose-1)*100, 2)
	}
	return meta, bars, nil
}

func deref(xs []*float64, i int) float64 {
	if i < len(xs) && xs[i] != nil {
		return *xs[i]
	}
	return 0
}

var newYork = func() *time.Location {
	if l, err := time.LoadLocation("America/New_York"); err == nil {
		return l
	}
	return time.FixedZone("ET", -4*3600)
}()

// USMarketOpen reports whether t falls in the regular US equity session,
// 9:30–16:00 New York time on a weekday. Exchange holidays are not
// modelled; callers that have a quote's time should check it is fresh.
func USMarketOpen(t time.Time) bool {
	n := t.In(newYork)
	if wd := n.Weekday(); wd == time.Saturday || wd == time.Sunday {
		return false
	}
	m := n.Hour()*60 + n.Minute()
	return m >= 9*60+30 && m < 16*60
}
