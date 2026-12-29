package carry

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/venues/basestocks"
	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
)

// DefaultSymbols is the owner-named carry universe. Pass --symbols to extend
// it; the token pool history limit is the same 68-day window for the catalog.
func DefaultSymbols() []string { return []string{"NVDA", "GOOGL", "MU"} }

// HistoryOptions configures live history loading.
type HistoryOptions struct {
	Symbols        []string
	Now            time.Time
	FundingStart   time.Time // default 2025-01-01 (before the xyz perps listed)
	PerpStart      time.Time // default FundingStart
	NotionalUSD    float64
	MeasureDepth   bool
	TokenCosts     map[string]float64 // optional overrides, bps
	RPCQuoter      *basestocks.Quoter
	SkipProxy      bool
	SkipBenchmarks bool
}

func (o HistoryOptions) withDefaults() HistoryOptions {
	if len(o.Symbols) == 0 {
		o.Symbols = DefaultSymbols()
	}
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	if o.FundingStart.IsZero() {
		o.FundingStart = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	if o.PerpStart.IsZero() {
		o.PerpStart = o.FundingStart
	}
	if o.NotionalUSD <= 0 {
		o.NotionalUSD = DefaultNotionalUSD
	}
	return o
}

// CostMeasurement is the measured per-name token round trip used by the
// backtest, plus its depth and audit source.
type CostMeasurement struct {
	Symbol            string   `json:"symbol"`
	TokenRoundTripBps float64  `json:"token_round_trip_bps"`
	TokenCostSource   string   `json:"token_cost_source,omitempty"`
	PerpTakerBps      *float64 `json:"perp_taker_bps_per_side,omitempty"`
	TokenDepthUSD     *float64 `json:"token_depth_usd,omitempty"`
	PerpDepthUSD      *float64 `json:"perp_depth_usd,omitempty"`
	QuoteError        string   `json:"quote_error,omitempty"`
	QuotedAt          int64    `json:"quoted_at,omitempty"`
	TokenPool         string   `json:"token_pool,omitempty"`
	TokenPoolFeeBps   *float64 `json:"token_pool_fee_bps,omitempty"`
}

// HistoryData is the raw loaded history shared by the token-pool and proxy
// backtests.
type HistoryData struct {
	Now        time.Time                   `json:"now"`
	Symbols    []string                    `json:"symbols"`
	PerpCoin   map[string]string           `json:"perp_coin"`
	Token      map[string]basestocks.Token `json:"-"`
	TokenBars  map[string][]DailyBar       `json:"-"`
	PerpBars   map[string][]DailyBar       `json:"-"`
	Underlying map[string][]DailyBar       `json:"-"`
	Funding    map[string][]FundingPoint   `json:"-"`
	Sources    map[string]string           `json:"sources_by_symbol"`
	Costs      map[string]CostMeasurement  `json:"costs"`
	Benchmarks []BenchmarkData             `json:"benchmarks"`
	Notes      []string                    `json:"notes,omitempty"`
}

func roundTripBars(rows []basestocks.Bar, now int64, dropIncomplete bool) []DailyBar {
	out := make([]DailyBar, 0, len(rows))
	for _, b := range rows {
		if b.T <= 0 || b.Open <= 0 || b.Close <= 0 {
			continue
		}
		if dropIncomplete && b.T+86400 > now {
			continue
		}
		out = append(out, DailyBar{T: b.T, Open: b.Open, High: b.High, Low: b.Low, Close: b.Close, Volume: b.Volume})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].T < out[j].T })
	return out
}

func equityDaily(bars []basestocks.Bar, now time.Time, dropToday bool) []DailyBar {
	out := make([]DailyBar, 0, len(bars))
	today := now.UTC().Format("2006-01-02")
	for _, b := range bars {
		if b.T <= 0 || b.Open <= 0 || b.Close <= 0 {
			continue
		}
		if dropToday && dayKey(b.T) == today {
			continue
		}
		out = append(out, DailyBar{T: b.T, Open: b.Open, High: b.High, Low: b.Low, Close: b.Close, Volume: b.Volume})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].T < out[j].T })
	return out
}

// LoadHistory fetches daily token-pool OHLCV, Hyperliquid perp candles and
// hourly funding, the Yahoo underlying proxy and SPY/^GSPC benchmarks for the
// requested symbols. It also measures each name's live token round trip and
// depth (unless --token-costs overrides the cost).
func LoadHistory(ctx context.Context, hub *markets.Hub, opts HistoryOptions) (*HistoryData, error) {
	opts = opts.withDefaults()
	if hub == nil || hub.HL == nil || hub.BS == nil {
		return nil, fmt.Errorf("history loader needs markets.Hub with Hyperliquid and BaseStocks clients")
	}
	now := opts.Now
	hd := &HistoryData{
		Now: now, Symbols: opts.Symbols,
		PerpCoin: map[string]string{}, Token: map[string]basestocks.Token{},
		TokenBars: map[string][]DailyBar{}, PerpBars: map[string][]DailyBar{},
		Underlying: map[string][]DailyBar{}, Funding: map[string][]FundingPoint{},
		Sources: map[string]string{}, Costs: map[string]CostMeasurement{},
	}
	// Resolve perp listing and fee scale once.
	perps, perr := hub.HL.Perps(ctx)
	perpByTicker := map[string]hyperliquid.Perp{}
	perpByCoin := map[string]hyperliquid.Perp{}
	for _, p := range perps {
		perpByCoin[strings.ToLower(p.Coin)] = p
		k := strings.ToUpper(p.Ticker)
		if _, ok := perpByTicker[k]; !ok {
			perpByTicker[k] = p
		}
	}
	if perr != nil {
		hd.Notes = append(hd.Notes, "Hyperliquid perps metadata unavailable: "+perr.Error())
	}
	for _, rawSym := range opts.Symbols {
		tok, ok := basestocks.Lookup(rawSym)
		if !ok {
			return nil, fmt.Errorf("unknown tokenized stock %q", rawSym)
		}
		sym := strings.ToUpper(tok.Underlying)
		hd.Token[sym] = tok
		coin := "xyz:" + sym
		if _, ok := perpByCoin[strings.ToLower(coin)]; !ok {
			if p, ok2 := perpByTicker[sym]; ok2 {
				coin = p.Coin
			}
		}
		hd.PerpCoin[sym] = coin
		// 1. Token pool daily OHLCV.
		tokBars := []DailyBar{}
		if tok.Pool == "" {
			hd.Notes = append(hd.Notes, sym+" has no Aerodrome pool; token history unavailable")
		} else {
			raw, err := hub.BS.TokenHistory(ctx, tok, "day", 1, 1000)
			if err != nil {
				hd.Notes = append(hd.Notes, fmt.Sprintf("%s token history: %v", sym, err))
			} else {
				tokBars = roundTripBars(raw, now.Unix(), true)
			}
		}
		hd.TokenBars[sym] = tokBars
		// 2. Perp daily candles.
		perpBars := []DailyBar{}
		if raw, err := hub.HL.Candles(ctx, coin, "1d", opts.PerpStart, now); err != nil {
			hd.Notes = append(hd.Notes, fmt.Sprintf("%s perp candles: %v", sym, err))
		} else {
			for _, c := range raw {
				tsec := c.T / 1000
				if tsec <= 0 || c.Open <= 0 || c.Close <= 0 || tsec+86400 > now.Unix() {
					continue
				}
				perpBars = append(perpBars, DailyBar{T: tsec, Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume})
			}
		}
		hd.PerpBars[sym] = perpBars
		// 3. Hourly funding history, retried until it reaches the present:
		// Hyperliquid pages at 500 rows, and a single failed page used to leave
		// a short prefix that silently disabled every trade for the symbol.
		fps, ferr := fetchFundingComplete(ctx, hub.HL, coin, opts.FundingStart, now)
		if ferr != nil {
			return nil, fmt.Errorf("%s funding history: %w", sym, ferr)
		}
		hd.Funding[sym] = fps
		// 4. Underlying equity series as a clearly labelled proxy.
		if !opts.SkipProxy {
			if _, bars, err := hub.BS.Equity(ctx, tok.Underlying, "2y", "1d"); err == nil {
				hd.Underlying[sym] = equityDaily(bars, now, true)
			} else {
				hd.Notes = append(hd.Notes, fmt.Sprintf("%s underlying proxy history: %v", sym, err))
			}
		}
		// 5. Measured token cost (+ depth) / live perp depth.
		cm := CostMeasurement{Symbol: sym}
		if p, ok := perpByCoin[strings.ToLower(coin)]; ok {
			v := p.TakerFeeBps
			if v > 0 {
				cm.PerpTakerBps = &v
			}
		}
		book, berr := hub.HL.L2Book(ctx, coin)
		if berr != nil || book == nil || len(book.Bids) == 0 || len(book.Asks) == 0 {
			// One retry; a missing perp depth is recorded as a note, never faked.
			book, berr = hub.HL.L2Book(ctx, coin)
		}
		if berr == nil && book != nil && len(book.Bids) > 0 && len(book.Asks) > 0 {
			bd, ad := topDepth10(book.Bids), topDepth10(book.Asks)
			d := bd
			if ad < d {
				d = ad
			}
			cm.PerpDepthUSD = &d
		} else {
			msg := "empty book"
			if berr != nil {
				msg = berr.Error()
			}
			hd.Notes = append(hd.Notes, fmt.Sprintf("%s perp L2 depth unavailable (%s); capacity excludes it", sym, msg))
		}
		if override, ok := opts.TokenCosts[sym]; ok {
			cm.TokenRoundTripBps = override
			cm.TokenCostSource = "cli_override"
			cm.TokenPool = tok.Pool
		} else if opts.RPCQuoter != nil && tok.Pool != "" {
			q, err := opts.RPCQuoter.Quote(ctx, tok, basestocks.QuoteOptions{
				NotionalUSD: opts.NotionalUSD, DepthCapBps: DefaultDepthCapBps,
				DepthMaxUSD: DefaultDepthMaxUSD, DepthSteps: 7, SkipDepth: !opts.MeasureDepth,
			})
			if err != nil {
				cm.QuoteError = err.Error()
				cm.QuotedAt = now.Unix()
			} else {
				cm.TokenRoundTripBps = q.RoundTripBps
				cm.TokenCostSource = fmt.Sprintf("live on-chain quote notional=$%.0f pool=%s fee=%.2fbps block=%d source=%s", q.NotionalUSD, q.Pool, q.PoolFeeBps, q.Block, q.Source)
				cm.TokenDepthUSD = q.DepthUSD
				cm.TokenPool = q.Pool
				cm.TokenPoolFeeBps = &q.PoolFeeBps
				cm.QuotedAt = q.QuotedAt
			}
		} else {
			cm.QuoteError = "no token quoter configured"
		}
		hd.Costs[sym] = cm
		hd.Sources[sym] = fmt.Sprintf("token=GeckoTerminal Aerodrome pool OHLCV daily; perp=Hyperliquid candleSnapshot 1d (%s); funding=Hyperliquid fundingHistory hourly", coin)
	}
	if !opts.SkipBenchmarks {
		for _, sym := range []string{"SPY", "^GSPC"} {
			_, bars, err := hub.BS.Equity(ctx, sym, "2y", "1d")
			if err != nil {
				hd.Notes = append(hd.Notes, fmt.Sprintf("benchmark %s: %v", sym, err))
				continue
			}
			hd.Benchmarks = append(hd.Benchmarks, BenchmarkData{Name: sym, Source: "Yahoo Finance daily", Bars: equityDaily(bars, now, false)})
		}
	}
	return hd, nil
}

func topDepth10(levels []hyperliquid.BookLevel) float64 {
	n := min(len(levels), 10)
	var sum float64
	for i := 0; i < n; i++ {
		sum += levels[i].USD
	}
	return sum
}

// Markets builds the backtest input slice for either the token-pool series
// (proxy=false) or the labelled underlying-equity proxy (proxy=true). It
// applies a cost override and multiplier when provided.
func (h *HistoryData) Markets(symbols []string, proxy bool, costMultiplier float64, costOverride map[string]float64) []SymbolMarketData {
	if len(symbols) == 0 {
		symbols = h.Symbols
	}
	if costMultiplier <= 0 {
		costMultiplier = 1
	}
	var out []SymbolMarketData
	for _, raw := range symbols {
		sym := strings.ToUpper(strings.TrimSpace(raw))
		if tok, ok := basestocks.Lookup(raw); ok {
			sym = strings.ToUpper(tok.Underlying)
		}
		if _, ok := h.Token[sym]; !ok {
			continue
		}
		cost := h.Costs[sym].TokenRoundTripBps * costMultiplier
		src := h.Costs[sym].TokenCostSource
		if v, ok := costOverride[sym]; ok {
			cost = v * costMultiplier
			src = fmt.Sprintf("cli_override=%.4fbps x%.2f", v, costMultiplier)
		} else if costMultiplier != 1 {
			src = fmt.Sprintf("%s x%.2f", src, costMultiplier)
		}
		m := SymbolMarketData{
			Symbol: sym, Token: h.Token[sym].Symbol, PerpCoin: h.PerpCoin[sym],
			PriceSource: "token_pool", TokenSource: h.Sources[sym],
			PerpSource: "Hyperliquid candleSnapshot 1d " + h.PerpCoin[sym],
			TokenBars:  h.TokenBars[sym], PerpBars: h.PerpBars[sym], Funding: h.Funding[sym],
			TokenCostBps: cost, TokenCostSource: src,
			TokenDepthUSD: h.Costs[sym].TokenDepthUSD, PerpDepthUSD: h.Costs[sym].PerpDepthUSD,
		}
		if proxy {
			m.PriceSource = "underlying_equity_proxy"
			m.TokenSource = "Yahoo Finance " + h.Token[sym].Underlying + " daily close-to-close (underlying proxy, not token pool)"
			// Yahoo daily bars are stamped at the US open while perp daily bars
			// are UTC midnight. For the proxy only, both legs are converted to
			// coherent UTC-day close-to-close bars (open = previous close, close
			// = that day's close) so entry/exit timing does not mix sessions.
			m.TokenBars = closeToCloseBars(h.Underlying[sym])
			m.PerpBars = closeToCloseBars(h.PerpBars[sym])
		}
		out = append(out, m)
	}
	return out
}

// PerpTakerBps returns the live measured perp taker fee for a symbol if the
// loader captured it.
func (h *HistoryData) PerpTakerBps(sym string) (float64, bool) {
	if c, ok := h.Costs[strings.ToUpper(sym)]; ok && c.PerpTakerBps != nil {
		return *c.PerpTakerBps, true
	}
	return 0, false
}

// closeToCloseBars converts daily bars to UTC-midnight close-to-close bars:
// each bar opens at the previous bar's close and closes at its own close. It
// is used only for the labelled underlying-equity proxy so the US-session
// timestamps and the 24/7 perp timestamps are not mismatched intraday.
func closeToCloseBars(bars []DailyBar) []DailyBar {
	type row struct {
		t   int64
		bar DailyBar
	}
	byDay := map[string]row{}
	for _, b := range bars {
		if b.T <= 0 || b.Close <= 0 {
			continue
		}
		key := dayKey(b.T)
		if _, ok := byDay[key]; ok {
			continue
		}
		tm, err := time.Parse("2006-01-02", key)
		if err != nil {
			continue
		}
		byDay[key] = row{t: tm.Unix(), bar: b}
	}
	var rows []row
	for _, r := range byDay {
		rows = append(rows, r)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].t < rows[j].t })
	out := make([]DailyBar, 0, len(rows))
	var prevClose float64
	for i, r := range rows {
		open := r.bar.Open
		if i == 0 {
			open = r.bar.Close
		} else {
			open = prevClose
		}
		b := DailyBar{T: r.t, Open: open, Close: r.bar.Close, High: mathMax(open, r.bar.Close), Low: mathMin(open, r.bar.Close), Volume: r.bar.Volume}
		out = append(out, b)
		prevClose = r.bar.Close
	}
	return out
}

func mathMax(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
func mathMin(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

// fetchFundingComplete pages Hyperliquid fundingHistory and verifies the
// returned series reaches the present. Hyperliquid caps a response at 500
// rows; if a later page fails, the client returns the prefix, which would
// silently remove a name from the backtest. Retry the fetch a few times and
// fail loudly if the series is still incomplete (or empty for a new listing).
func fetchFundingComplete(ctx context.Context, hl *hyperliquid.Client, coin string, start, now time.Time) ([]FundingPoint, error) {
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt) * 2 * time.Second):
			}
		}
		raw, err := hl.FundingHistory(ctx, coin, start)
		if err != nil {
			lastErr = err
			continue
		}
		seen := map[int64]bool{}
		fps := make([]FundingPoint, 0, len(raw))
		for _, f := range raw {
			tsec := f.Time / 1000
			if tsec <= 0 || tsec > now.Unix() || seen[tsec] {
				continue
			}
			seen[tsec] = true
			r := f.Rate
			if r == 0 && f.APR != 0 {
				r = f.APR / (24 * 365 * 100)
			}
			fps = append(fps, FundingPoint{T: tsec, Rate: r})
		}
		sort.Slice(fps, func(i, j int) bool { return fps[i].T < fps[j].T })
		if len(fps) == 0 {
			lastErr = fmt.Errorf("fundingHistory returned no rows for %s from %s", coin, start.UTC().Format(time.RFC3339))
			continue
		}
		lastT := fps[len(fps)-1].T
		if lastT < now.Add(-3*time.Hour).Unix() {
			lastErr = fmt.Errorf("fundingHistory for %s is incomplete: %d rows ending %s (need through %s)",
				coin, len(fps), time.Unix(lastT, 0).UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))
			continue
		}
		return fps, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("fundingHistory for %s unavailable", coin)
	}
	return nil, lastErr
}
