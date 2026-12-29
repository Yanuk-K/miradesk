package carry

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// DailyBar is one daily OHLCV bar with T as the bar's open time in unix
// seconds (00:00 UTC for token/perps, Yahoo's daily timestamp for equities).
type DailyBar struct {
	T      int64   `json:"t"`
	Open   float64 `json:"open"`
	High   float64 `json:"high"`
	Low    float64 `json:"low"`
	Close  float64 `json:"close"`
	Volume float64 `json:"volume"`
}

// FundingPoint is one hourly Hyperliquid funding payment; Rate is the hourly
// rate as a fraction (0.00000625 = 0.625 bps/hour).
type FundingPoint struct {
	T    int64   `json:"t"` // unix seconds
	Rate float64 `json:"rate"`
}

// SymbolMarketData is all history + measured cost for one carry pair.
type SymbolMarketData struct {
	Symbol          string         `json:"symbol"`
	Token           string         `json:"token"`
	PerpCoin        string         `json:"perp_coin"`
	PriceSource     string         `json:"price_source"` // token_pool | underlying_equity_proxy
	TokenSource     string         `json:"token_source"`
	PerpSource      string         `json:"perp_source"`
	TokenBars       []DailyBar     `json:"token_bars,omitempty"`
	PerpBars        []DailyBar     `json:"perp_bars,omitempty"`
	Funding         []FundingPoint `json:"funding,omitempty"`
	TokenCostBps    float64        `json:"token_round_trip_bps"`
	TokenCostSource string         `json:"token_cost_source,omitempty"`
	TokenDepthUSD   *float64       `json:"token_depth_usd,omitempty"`
	PerpDepthUSD    *float64       `json:"perp_depth_usd,omitempty"`
}

// BenchmarkData is a benchmark price series (SPY / ^GSPC).
type BenchmarkData struct {
	Name   string     `json:"name"`
	Source string     `json:"source,omitempty"`
	Bars   []DailyBar `json:"-"`
}

// BacktestOptions configure a run.
type BacktestOptions struct {
	Rules       Rules
	Start       time.Time
	End         time.Time
	NotionalUSD float64
	PriceSource string
}

func (o BacktestOptions) withDefaults() BacktestOptions {
	if o.Rules.FundingShortDays == 0 && o.Rules.FundingLongDays == 0 && o.Rules.EntryFundingAPR == 0 {
		o.Rules = DefaultRules()
	}
	o.Rules = o.Rules.withDefaults()
	if o.NotionalUSD <= 0 {
		o.NotionalUSD = DefaultNotionalUSD
	}
	if o.PriceSource == "" {
		o.PriceSource = "token_pool"
	}
	return o
}

// Trade is one completed round trip.
type Trade struct {
	Symbol      string  `json:"symbol"`
	Token       string  `json:"token"`
	PerpCoin    string  `json:"perp_coin"`
	EntryDate   string  `json:"entry_date"`
	ExitDate    string  `json:"exit_date"`
	EntryTime   int64   `json:"entry_time"`
	ExitTime    int64   `json:"exit_time"`
	HoldingDays float64 `json:"holding_days"`
	ExitReason  string  `json:"exit_reason"`

	EntryTokenPrice float64 `json:"entry_token_price"`
	ExitTokenPrice  float64 `json:"exit_token_price"`
	EntryPerpPrice  float64 `json:"entry_perp_price"`
	ExitPerpPrice   float64 `json:"exit_perp_price"`

	EntryBasisBps   *float64 `json:"entry_basis_bps,omitempty"`
	ExitBasisBps    *float64 `json:"exit_basis_bps,omitempty"`
	EntryFunding7d  *float64 `json:"entry_funding_7d_apr_pct,omitempty"`
	EntryFunding30d *float64 `json:"entry_funding_30d_apr_pct,omitempty"`
	ExitFunding7d   *float64 `json:"exit_funding_7d_apr_pct,omitempty"`
	ExitFunding30d  *float64 `json:"exit_funding_30d_apr_pct,omitempty"`

	TokenLegReturnBps  float64 `json:"token_leg_return_bps"`
	PerpLegReturnBps   float64 `json:"perp_leg_return_bps"`  // short: -(exit/entry-1)
	FundingReceivedBps float64 `json:"funding_received_bps"` // on perp notional
	TokenCostBps       float64 `json:"token_round_trip_cost_bps"`
	PerpCostBps        float64 `json:"perp_round_trip_cost_bps"`
	TotalCostBps       float64 `json:"total_round_trip_cost_bps"`
	NetReturnBps       float64 `json:"net_return_bps"`
	NetReturnPct       float64 `json:"net_return_pct"`
}

// DailyReturn is one day's return (fraction of fixed leg notional) for one
// strategy stream.
type DailyReturn struct {
	Date   string  `json:"date"`
	T      int64   `json:"t"`
	Return float64 `json:"return"`
}

// Metrics are the strategy metrics. Return/vol/drawdown figures are on the
// fixed per-leg notional (gross exposure); see Result.CapitalModel for the
// cash-capital conversion.
type Metrics struct {
	Days           int      `json:"days"`
	Start          string   `json:"start,omitempty"`
	End            string   `json:"end,omitempty"`
	TotalReturnPct float64  `json:"total_return_pct"`
	NetCAGRpct     float64  `json:"net_cagr_pct"`
	NetAPRpct      float64  `json:"net_apr_pct"`
	AnnVolPct      float64  `json:"annualised_vol_pct"`
	Sharpe         *float64 `json:"sharpe,omitempty"`
	MaxDrawdownPct float64  `json:"max_drawdown_pct"`
	WorstMonthPct  *float64 `json:"worst_month_pct,omitempty"`
	HitRatePct     *float64 `json:"hit_rate_pct,omitempty"`
	Trades         int      `json:"trades"`
	AvgHoldingDays *float64 `json:"avg_holding_days,omitempty"`
	TurnoverX      *float64 `json:"turnover_x,omitempty"`
}

// MonthlyReturn is one calendar month's compounded return.
type MonthlyReturn struct {
	Month     string  `json:"month"`
	Days      int     `json:"days"`
	ReturnPct float64 `json:"return_pct"`
}

// Correlation is one benchmark correlation over overlapping dates.
type Correlation struct {
	Name        string   `json:"name"`
	Source      string   `json:"source,omitempty"`
	Points      int      `json:"points"`
	Correlation *float64 `json:"correlation,omitempty"`
}

// SymbolWindow honestly reports what history was available and used.
type SymbolWindow struct {
	Symbol          string   `json:"symbol"`
	Token           string   `json:"token"`
	PerpCoin        string   `json:"perp_coin"`
	PriceSource     string   `json:"price_source"`
	TokenSource     string   `json:"token_source,omitempty"`
	PerpSource      string   `json:"perp_source,omitempty"`
	TokenBars       int      `json:"token_bars"`
	TokenFirst      string   `json:"token_first,omitempty"`
	TokenLast       string   `json:"token_last,omitempty"`
	PerpBars        int      `json:"perp_bars"`
	PerpFirst       string   `json:"perp_first,omitempty"`
	PerpLast        string   `json:"perp_last,omitempty"`
	FundingRows     int      `json:"funding_rows"`
	FundingFirst    string   `json:"funding_first,omitempty"`
	FundingLast     string   `json:"funding_last,omitempty"`
	AlignedDays     int      `json:"aligned_days"`
	AlignedFirst    string   `json:"aligned_first,omitempty"`
	AlignedLast     string   `json:"aligned_last,omitempty"`
	TokenCostBps    float64  `json:"token_round_trip_bps"`
	TokenCostSource string   `json:"token_cost_source,omitempty"`
	TokenDepthUSD   *float64 `json:"token_depth_usd,omitempty"`
	PerpDepthUSD    *float64 `json:"perp_depth_usd,omitempty"`
	CapacityUSD     *float64 `json:"capacity_usd,omitempty"`
}

// WindowInfo is the run's data window and coverage.
type WindowInfo struct {
	Start         string         `json:"start,omitempty"`
	End           string         `json:"end,omitempty"`
	Days          int            `json:"days"`
	CommonDates   int            `json:"common_dates"`
	PerSymbol     []SymbolWindow `json:"per_symbol"`
	FundingRows   int            `json:"funding_rows_total"`
	TokenBars     int            `json:"token_bars_total"`
	PerpBars      int            `json:"perp_bars_total"`
	BenchmarkRows int            `json:"benchmark_rows_total"`
}

// Stability is the two-halves walk-forward check and per-name rank
// stability across the two halves.
type Stability struct {
	SplitDate        string             `json:"split_date,omitempty"`
	FirstHalf        Metrics            `json:"first_half"`
	SecondHalf       Metrics            `json:"second_half"`
	PerNameFirstPct  map[string]float64 `json:"per_name_first_half_pct"`
	PerNameSecondPct map[string]float64 `json:"per_name_second_half_pct"`
	FirstHalfRanks   map[string]int     `json:"first_half_ranks"`
	SecondHalfRanks  map[string]int     `json:"second_half_ranks"`
	RankSpearman     *float64           `json:"rank_spearman,omitempty"`
}

// CapacitySummary translates measured depth into capacity for this universe.
type CapacitySummary struct {
	TokenDepthUSD      *float64           `json:"token_depth_usd_total,omitempty"`
	PerpDepthUSD       *float64           `json:"perp_depth_usd_total,omitempty"`
	CapacityUSD        *float64           `json:"basket_capacity_usd,omitempty"`
	PerNameUSD         map[string]float64 `json:"per_name_capacity_usd,omitempty"`
	LimitedBy          string             `json:"limited_by,omitempty"`
	NotionalUSD        float64            `json:"notional_usd"`
	MaxNamesAtNotional *float64           `json:"max_names_at_notional,omitempty"`
	Note               string             `json:"note"`
}

// CostAssumption records the measured cost inputs and sources.
type CostAssumption struct {
	Symbol            string   `json:"symbol"`
	TokenRoundTripBps float64  `json:"token_round_trip_bps"`
	TokenCostSource   string   `json:"token_cost_source,omitempty"`
	PerpTakerBps      float64  `json:"perp_taker_bps_per_side"`
	PerpRoundTripBps  float64  `json:"perp_round_trip_bps"`
	TotalRoundTripBps float64  `json:"total_round_trip_bps"`
	TokenDepthUSD     *float64 `json:"token_depth_usd,omitempty"`
	PerpDepthUSD      *float64 `json:"perp_depth_usd,omitempty"`
	CapacityUSD       *float64 `json:"capacity_usd,omitempty"`
}

// SymbolResult is one name's standalone strategy result.
type SymbolResult struct {
	Symbol       string        `json:"symbol"`
	Token        string        `json:"token"`
	PerpCoin     string        `json:"perp_coin"`
	Metrics      Metrics       `json:"metrics"`
	Trades       []Trade       `json:"trades"`
	Daily        []DailyReturn `json:"daily_returns"`
	Correlations []Correlation `json:"correlations,omitempty"`
}

// BacktestResult is the complete machine-readable output.
type BacktestResult struct {
	GeneratedAt  string           `json:"generated_at"`
	PriceSource  string           `json:"price_source"`
	Rules        Rules            `json:"rules"`
	EntryRules   []string         `json:"entry_rules"`
	ExitRules    []string         `json:"exit_rules"`
	Assumptions  []string         `json:"assumptions"`
	CapitalModel string           `json:"capital_model"`
	Window       WindowInfo       `json:"window"`
	Costs        []CostAssumption `json:"costs"`
	Basket       Metrics          `json:"basket_equal_weight"`
	PerName      []SymbolResult   `json:"per_name"`
	Trades       []Trade          `json:"trades"`
	Monthly      []MonthlyReturn  `json:"basket_monthly"`
	Stability    Stability        `json:"stability"`
	Correlations []Correlation    `json:"basket_correlations"`
	Capacity     CapacitySummary  `json:"capacity"`
	MissingData  []string         `json:"missing_data,omitempty"`
}

type alignedDay struct {
	t        int64
	date     string
	tokenBar DailyBar
	perpBar  DailyBar
}

type simResult struct {
	symbol  SymbolMarketData
	days    []alignedDay
	daily   []DailyReturn
	trades  []Trade
	metrics Metrics
	window  SymbolWindow
	funding []FundingPoint
}

func isZeroDate(t time.Time) bool { return t.IsZero() }

// RunBacktest simulates the carry rules per name and as an equal-weight
// basket. It never fabricates a bar or a cost: missing data is reported and
// symbols with no overlapping token/perp days are excluded with a note.
func RunBacktest(markets []SymbolMarketData, benchmarks []BenchmarkData, opts BacktestOptions) (*BacktestResult, error) {
	opts = opts.withDefaults()
	if err := opts.Rules.Validate(); err != nil {
		return nil, err
	}
	if len(markets) == 0 {
		return nil, errors.New("backtest: no symbols")
	}
	sort.SliceStable(markets, func(i, j int) bool { return markets[i].Symbol < markets[j].Symbol })
	res := &BacktestResult{
		GeneratedAt:  time.Now().UTC().Format(time.RFC3339),
		PriceSource:  opts.PriceSource,
		Rules:        opts.Rules,
		EntryRules:   opts.Rules.EntryRulesText(),
		ExitRules:    opts.Rules.ExitRulesText(),
		CapitalModel: "returns are percent of fixed per-leg notional (long token $N + short perp $N at 1x). Cash capital at 1x is 2x leg notional, so return and drawdown percentages on cash capital are halved; annualised volatility, Sharpe and correlations are unchanged. No compounding/resizing.",
		Assumptions: []string{
			"Signal at each daily open uses the previous completed daily close for the token-vs-perp basis and Hyperliquid hourly funding up to that open for trailing 7d/30d mean APR (no look-ahead).",
			"Entry and exits execute at the daily open price; a signal that exits does not re-enter on the same open.",
			"A position open at the end of the window is closed at the final completed daily close (reason end_of_window).",
			"Funding is credited to the short perp leg hourly over (entry_open, exit_open]; negative funding is paid.",
			"Trailing 7d/30d funding means need at least half their hourly observations; no entry is signalled where a full trailing window is unavailable (each perp's first ~30 days after listing).",
			"Round-trip costs: measured token-side round trip (entry+exit combined) + perp taker fee per side on entry and exit. Historical perp spread, slippage, borrow and USDC yield are not included because they are not available historically.",
			"Spot/perp prices use the same venue bars: token = Aerodrome pool OHLCV (or explicitly labelled underlying proxy), perp = Hyperliquid xyz candleSnapshot.",
			"Equal-weight basket daily return is the arithmetic mean of the per-name daily returns; flat days are 0.",
			"The underlying-equity proxy run converts both Yahoo and perp bars to UTC-day close-to-close bars (open = previous close) so US-session and 24/7 timestamps are not mixed; it is supplementary and does not model the token premium.",
		},
	}
	var sims []simResult
	for _, m := range markets {
		s, note := simulateSymbol(m, opts)
		if note != "" {
			res.MissingData = append(res.MissingData, note)
			continue
		}
		sims = append(sims, s)
	}
	if len(sims) == 0 {
		return nil, fmt.Errorf("backtest: no symbol had overlapping token/perp history%s", strings.Join(res.MissingData, "; "))
	}
	// Common date grid and basket.
	dateSet := map[string]int64{}
	for _, s := range sims {
		for _, d := range s.days {
			dateSet[d.date] = d.t
		}
	}
	var commonDates []string
	for _, s := range sims {
		have := map[string]bool{}
		for _, d := range s.days {
			have[d.date] = true
		}
		for d := range dateSet {
			if !have[d] {
				delete(dateSet, d)
			}
		}
	}
	for d := range dateSet {
		commonDates = append(commonDates, d)
	}
	sort.Strings(commonDates)
	if len(commonDates) < 2 {
		return nil, errors.New("backtest: fewer than 2 common dates across symbols")
	}
	perNameByDate := make([]map[string]DailyReturn, len(sims))
	for i, s := range sims {
		mp := map[string]DailyReturn{}
		for _, d := range s.daily {
			mp[d.Date] = d
		}
		perNameByDate[i] = mp
	}
	basketDaily := make([]DailyReturn, 0, len(commonDates))
	for _, date := range commonDates {
		var sum float64
		for i := range sims {
			if d, ok := perNameByDate[i][date]; ok {
				sum += d.Return
			}
		}
		basketDaily = append(basketDaily, DailyReturn{Date: date, T: dateSet[date], Return: sum / float64(len(sims))})
	}
	// Assemble per-name + windows + trades + costs.
	allTrades := []Trade{}
	var aggregateTurnover float64
	for i := range sims {
		s := &sims[i]
		s.trades = filterTradesWindow(s.trades, s.days)
		bmCorr := correlationsFor(s.daily, benchmarks)
		sr := SymbolResult{
			Symbol: s.symbol.Symbol, Token: s.symbol.Token, PerpCoin: s.symbol.PerpCoin,
			Metrics: s.metrics, Trades: s.trades, Daily: s.daily, Correlations: bmCorr,
		}
		res.PerName = append(res.PerName, sr)
		res.Window.PerSymbol = append(res.Window.PerSymbol, s.window)
		res.Trades = append(res.Trades, s.trades...)
		allTrades = append(allTrades, s.trades...)
		if s.metrics.TurnoverX != nil {
			aggregateTurnover += *s.metrics.TurnoverX
		}
		res.Window.FundingRows += s.window.FundingRows
		res.Window.TokenBars += s.window.TokenBars
		res.Window.PerpBars += s.window.PerpBars
		res.Costs = append(res.Costs, CostAssumption{
			Symbol: s.symbol.Symbol, TokenRoundTripBps: s.symbol.TokenCostBps,
			TokenCostSource: s.symbol.TokenCostSource, PerpTakerBps: opts.Rules.PerpTakerBps,
			PerpRoundTripBps:  round(2*opts.Rules.PerpTakerBps, 4),
			TotalRoundTripBps: round(s.symbol.TokenCostBps+2*opts.Rules.PerpTakerBps, 4),
			TokenDepthUSD:     s.symbol.TokenDepthUSD, PerpDepthUSD: s.symbol.PerpDepthUSD,
			CapacityUSD: minOptional(s.symbol.TokenDepthUSD, s.symbol.PerpDepthUSD),
		})
	}
	res.Basket = computeMetrics(basketDaily, allTrades)
	if len(sims) > 0 {
		res.Basket.TurnoverX = fptr(round(aggregateTurnover/float64(len(sims)), 2))
	}
	// Window metadata.
	res.Window.CommonDates = len(commonDates)
	res.Window.Days = len(commonDates)
	res.Window.Start = commonDates[0]
	res.Window.End = commonDates[len(commonDates)-1]
	for _, b := range benchmarks {
		res.Window.BenchmarkRows += len(b.Bars)
	}
	// Monthly basket returns.
	res.Monthly = monthlyReturns(basketDaily)
	// Stability: two halves and per-name rank stability.
	res.Stability = computeStability(sims, basketDaily, allTrades, commonDates)
	// Benchmarks.
	res.Correlations = correlationsFor(basketDaily, benchmarks)
	// Capacity.
	res.Capacity = buildCapacity(sims, opts.NotionalUSD)
	// Missing data / history-depth honesty notes.
	res.MissingData = append(res.MissingData, historyNotes(sims, opts)...)
	return res, nil
}

func simulateSymbol(m SymbolMarketData, opts BacktestOptions) (simResult, string) {
	sr := simResult{symbol: m}
	if m.Symbol == "" || m.Token == "" || m.PerpCoin == "" {
		return sr, "symbol missing identity"
	}
	if len(m.TokenBars) == 0 || len(m.PerpBars) == 0 {
		return sr, fmt.Sprintf("%s skipped: token bars=%d perp bars=%d", m.Symbol, len(m.TokenBars), len(m.PerpBars))
	}
	// Align by UTC date; keep the latest bar for duplicates.
	tokMap := map[string]DailyBar{}
	for _, b := range m.TokenBars {
		if b.T > 0 && b.Open > 0 && b.Close > 0 {
			tokMap[dayKey(b.T)] = b
		}
	}
	perpMap := map[string]DailyBar{}
	for _, b := range m.PerpBars {
		if b.T > 0 && b.Open > 0 && b.Close > 0 {
			perpMap[dayKey(b.T)] = b
		}
	}
	var keys []string
	for k := range tokMap {
		if _, ok := perpMap[k]; ok {
			d, err := time.Parse("2006-01-02", k)
			if err != nil {
				continue
			}
			if !isZeroDate(opts.Start) && d.Before(utcDay(opts.Start)) {
				continue
			}
			if !isZeroDate(opts.End) && d.After(utcDay(opts.End)) {
				continue
			}
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	if len(keys) < 2 {
		return sr, fmt.Sprintf("%s skipped: %d overlapping token/perp days", m.Symbol, len(keys))
	}
	sr.days = make([]alignedDay, 0, len(keys))
	for _, k := range keys {
		tb, pb := tokMap[k], perpMap[k]
		sr.days = append(sr.days, alignedDay{t: tb.T, date: k, tokenBar: tb, perpBar: pb})
	}
	// Funding sorted ascending.
	fp := append([]FundingPoint(nil), m.Funding...)
	for i := range fp {
		if fp[i].T > 1e12 { // tolerate ms input
			fp[i].T /= 1000
		}
	}
	sr.funding = fp
	sort.Slice(fp, func(i, j int) bool { return fp[i].T < fp[j].T })
	// Window stats.
	tokFirst, tokLast := m.TokenBars[0], m.TokenBars[len(m.TokenBars)-1]
	perpFirst, perpLast := m.PerpBars[0], m.PerpBars[len(m.PerpBars)-1]
	for _, b := range m.TokenBars {
		if b.T < tokFirst.T {
			tokFirst = b
		}
		if b.T > tokLast.T {
			tokLast = b
		}
	}
	for _, b := range m.PerpBars {
		if b.T < perpFirst.T {
			perpFirst = b
		}
		if b.T > perpLast.T {
			perpLast = b
		}
	}
	sr.window = SymbolWindow{
		Symbol: m.Symbol, Token: m.Token, PerpCoin: m.PerpCoin, PriceSource: m.PriceSource,
		TokenSource: m.TokenSource, PerpSource: m.PerpSource,
		TokenBars: len(m.TokenBars), TokenFirst: dayKey(tokFirst.T), TokenLast: dayKey(tokLast.T),
		PerpBars: len(m.PerpBars), PerpFirst: dayKey(perpFirst.T), PerpLast: dayKey(perpLast.T),
		FundingRows: len(fp), AlignedDays: len(sr.days),
		AlignedFirst: sr.days[0].date, AlignedLast: sr.days[len(sr.days)-1].date,
		TokenCostBps: m.TokenCostBps, TokenCostSource: m.TokenCostSource,
		TokenDepthUSD: m.TokenDepthUSD, PerpDepthUSD: m.PerpDepthUSD,
		CapacityUSD: minOptional(m.TokenDepthUSD, m.PerpDepthUSD),
	}
	if len(fp) > 0 {
		sr.window.FundingFirst = time.Unix(fp[0].T, 0).UTC().Format(time.RFC3339)
		sr.window.FundingLast = time.Unix(fp[len(fp)-1].T, 0).UTC().Format(time.RFC3339)
	}
	// Simulate.
	rules := opts.Rules
	tokenCost := m.TokenCostBps
	perpCost := rules.PerpTakerBps
	entryCostFrac := (0.5*tokenCost + perpCost) / 1e4
	exitCostFrac := entryCostFrac
	daily := make([]DailyReturn, len(sr.days))
	var trades []Trade
	type openPos struct {
		entryIdx    int
		entryTime   int64
		entryDate   string
		entryToken  float64
		entryPerp   float64
		entryBasis  *float64
		entryFund7  *float64
		entryFund30 *float64
		fundingSum  float64 // hourly rate fraction accrued
	}
	var pos *openPos
	closeTrade := func(p *openPos, exitIdx int, exitTime int64, exitDate string, exitToken, exitPerp float64, reason string, exitBasis, exitF7, exitF30 *float64) Trade {
		tokRet := (exitToken/p.entryToken - 1) * 1e4
		perpRet := -(exitPerp/p.entryPerp - 1) * 1e4
		fundBps := p.fundingSum * 1e4
		totalCost := tokenCost + 2*perpCost
		netBps := tokRet + perpRet + fundBps - totalCost
		return Trade{
			Symbol: m.Symbol, Token: m.Token, PerpCoin: m.PerpCoin,
			EntryDate: p.entryDate, ExitDate: exitDate, EntryTime: p.entryTime, ExitTime: exitTime,
			HoldingDays: round(float64(exitTime-p.entryTime)/86400, 4), ExitReason: reason,
			EntryTokenPrice: round6(p.entryToken), ExitTokenPrice: round6(exitToken),
			EntryPerpPrice: round6(p.entryPerp), ExitPerpPrice: round6(exitPerp),
			EntryBasisBps: p.entryBasis, ExitBasisBps: exitBasis,
			EntryFunding7d: p.entryFund7, EntryFunding30d: p.entryFund30,
			ExitFunding7d: exitF7, ExitFunding30d: exitF30,
			TokenLegReturnBps: round4(tokRet), PerpLegReturnBps: round4(perpRet),
			FundingReceivedBps: round4(fundBps), TokenCostBps: round4(tokenCost),
			PerpCostBps: round4(2 * perpCost), TotalCostBps: round4(totalCost),
			NetReturnBps: round4(netBps), NetReturnPct: round4(netBps / 100),
		}
	}
	for i := range sr.days {
		d := sr.days[i]
		dayOpen := d.t
		dayRet := 0.0
		// Gap from previous close to today's open for a position carried overnight.
		if pos != nil && i > 0 {
			prev := sr.days[i-1]
			// Fixed-notional P&L: units were set at entry, so the dollar change
			// divided by the entry price is additive across days and sums to
			// the trade's token/perp leg return exactly.
			dayRet += (d.tokenBar.Open - prev.tokenBar.Close) / pos.entryToken
			dayRet -= (d.perpBar.Open - prev.perpBar.Close) / pos.entryPerp
		}
		// Signal inputs: prior close basis, funding as of today's open.
		var basisSig *float64
		if i > 0 {
			prev := sr.days[i-1]
			b := (prev.tokenBar.Close/prev.perpBar.Close - 1) * 1e4
			basisSig = &b
		}
		f7, _, ok7 := trailingFundingAPR(sr.funding, dayOpen, rules.FundingShortDays)
		f30, _, ok30 := trailingFundingAPR(sr.funding, dayOpen, rules.FundingLongDays)
		var p7, p30 *float64
		if ok7 {
			p7 = &f7
		}
		if ok30 {
			p30 = &f30
		}
		exitedToday := false
		if pos != nil {
			holdingDays := float64(dayOpen-pos.entryTime) / 86400
			reason := ""
			if basisSig != nil || ok7 || ok30 {
				reason = EvaluateExit(rules, p7, p30, basisSig, holdingDays)
			}
			if reason == "" && i == len(sr.days)-1 {
				reason = "end_of_window"
			}
			if reason != "" {
				// Exit at today's open (or today's close on final forced exit).
				if reason == "end_of_window" && i == len(sr.days)-1 {
					// The position also earned open->close and final-day funding first.
					dayRet += (d.tokenBar.Close - d.tokenBar.Open) / pos.entryToken
					dayRet -= (d.perpBar.Close - d.perpBar.Open) / pos.entryPerp
					acc := fundingBetween(sr.funding, dayOpen, dayOpen+86400)
					pos.fundingSum += acc
					dayRet += acc
					dayRet -= exitCostFrac
					tr := closeTrade(pos, i, dayOpen+86400, d.date, d.tokenBar.Close, d.perpBar.Close, reason, basisSig, p7, p30)
					trades = append(trades, tr)
					pos = nil
					exitedToday = true
				} else {
					dayRet -= exitCostFrac
					tr := closeTrade(pos, i, dayOpen, d.date, d.tokenBar.Open, d.perpBar.Open, reason, basisSig, p7, p30)
					trades = append(trades, tr)
					pos = nil
					exitedToday = true
				}
			}
		}
		// Entry only when flat, not on the last day, and not right after an exit.
		if pos == nil && !exitedToday && i > 0 && i < len(sr.days)-1 {
			if eligible, _ := EvaluateEntry(rules, p7, p30, basisSig); eligible {
				dayRet -= entryCostFrac
				pos = &openPos{
					entryIdx: i, entryTime: dayOpen, entryDate: d.date,
					entryToken: d.tokenBar.Open, entryPerp: d.perpBar.Open,
					entryBasis: basisSig, entryFund7: p7, entryFund30: p30,
				}
			}
		}
		// Open-to-close return and funding for any open position (entered or carried).
		if pos != nil {
			dayRet += (d.tokenBar.Close - d.tokenBar.Open) / pos.entryToken
			dayRet -= (d.perpBar.Close - d.perpBar.Open) / pos.entryPerp
			nextOpen := dayOpen + 86400
			if i+1 < len(sr.days) {
				nextOpen = sr.days[i+1].t
			}
			acc := fundingBetween(sr.funding, dayOpen, nextOpen)
			pos.fundingSum += acc
			dayRet += acc
		}
		daily[i] = DailyReturn{Date: d.date, T: d.t, Return: dayRet}
	}
	trades = filterTradesWindow(trades, sr.days)
	sr.daily = daily
	sr.trades = trades
	sr.metrics = computeMetrics(daily, trades)
	return sr, ""
}

func filterTradesWindow(trades []Trade, days []alignedDay) []Trade {
	if len(days) == 0 {
		return trades
	}
	first, last := days[0].date, days[len(days)-1].date
	out := make([]Trade, 0, len(trades))
	for _, tr := range trades {
		if tr.EntryDate < first || tr.EntryDate > last {
			continue
		}
		out = append(out, tr)
	}
	return out
}

func trailingFundingAPR(points []FundingPoint, asOfSec int64, days int) (float64, int, bool) {
	if days <= 0 || len(points) == 0 {
		return 0, 0, false
	}
	lo := asOfSec - int64(days)*86400
	start := sort.Search(len(points), func(i int) bool { return points[i].T > lo })
	end := sort.Search(len(points), func(i int) bool { return points[i].T > asOfSec })
	n := end - start
	if n <= 0 {
		return 0, 0, false
	}
	// Require at least half the expected hourly observations: a partial feed
	// should not be presented as the trailing mean.
	if n < days*12 {
		return 0, n, false
	}
	var sum float64
	for _, p := range points[start:end] {
		sum += p.Rate
	}
	return (sum / float64(n)) * 24 * 365 * 100, n, true
}

func fundingBetween(points []FundingPoint, afterSec, uptoSec int64) float64 {
	if len(points) == 0 || uptoSec <= afterSec {
		return 0
	}
	start := sort.Search(len(points), func(i int) bool { return points[i].T > afterSec })
	end := sort.Search(len(points), func(i int) bool { return points[i].T > uptoSec })
	if end <= start {
		return 0
	}
	var sum float64
	for _, p := range points[start:end] {
		sum += p.Rate
	}
	return sum
}

func computeMetrics(daily []DailyReturn, trades []Trade) Metrics {
	m := Metrics{Days: len(daily), Trades: len(trades)}
	if len(daily) == 0 {
		return m
	}
	m.Start = daily[0].Date
	m.End = daily[len(daily)-1].Date
	var sum, sum2 float64
	equity, peak, maxDD := 1.0, 1.0, 0.0
	byMonth := map[string]float64{}
	monthOrder := []string{}
	for _, d := range daily {
		r := d.Return
		sum += r
		equity += r
		if equity > peak {
			peak = equity
		}
		if peak > 0 {
			dd := (peak - equity) / peak
			if dd > maxDD {
				maxDD = dd
			}
		}
		mo := d.Date[:min(7, len(d.Date))]
		if _, ok := byMonth[mo]; !ok {
			byMonth[mo] = 0
			monthOrder = append(monthOrder, mo)
		}
		byMonth[mo] += r
	}
	mean := sum / float64(len(daily))
	for _, d := range daily {
		diff := d.Return - mean
		sum2 += diff * diff
	}
	var std float64
	if len(daily) > 1 {
		std = math.Sqrt(sum2 / float64(len(daily)-1))
	}
	years := float64(len(daily)) / 365.25
	if years > 0 {
		if equity > 0 {
			m.NetCAGRpct = round((math.Pow(equity, 1/years)-1)*100, 4)
		} else {
			m.NetCAGRpct = -100
		}
	}
	m.TotalReturnPct = round((equity-1)*100, 4)
	m.NetAPRpct = round(mean*365.25*100, 4)
	m.AnnVolPct = round(std*math.Sqrt(365.25)*100, 4)
	if std > 0 {
		m.Sharpe = fptr(round(mean/std*math.Sqrt(365.25), 4))
	}
	m.MaxDrawdownPct = round(maxDD*100, 4)
	worst := math.Inf(1)
	for _, mo := range monthOrder {
		r := byMonth[mo] * 100
		if r < worst {
			worst = r
		}
	}
	if len(monthOrder) > 0 && !math.IsInf(worst, 1) {
		m.WorstMonthPct = fptr(round(worst, 4))
	}
	if len(trades) > 0 {
		hits := 0
		var hold float64
		for _, tr := range trades {
			if tr.NetReturnPct > 0 {
				hits++
			}
			hold += tr.HoldingDays
		}
		hit := float64(hits) / float64(len(trades)) * 100
		m.HitRatePct = fptr(round(hit, 4))
		avg := hold / float64(len(trades))
		m.AvgHoldingDays = fptr(round(avg, 4))
	}
	// Turnover: each round trip trades both legs in and out = 4 * notional.
	avgEquity := 1 + sum/2
	if avgEquity <= 0 {
		avgEquity = 1
	}
	if years > 0 {
		m.TurnoverX = fptr(round((float64(len(trades))*4/avgEquity)/years, 4))
	}
	return m
}

func monthlyReturns(daily []DailyReturn) []MonthlyReturn {
	order := []string{}
	byMonth := map[string]*MonthlyReturn{}
	for _, d := range daily {
		mo := d.Date[:min(7, len(d.Date))]
		m := byMonth[mo]
		if m == nil {
			m = &MonthlyReturn{Month: mo}
			byMonth[mo] = m
			order = append(order, mo)
		}
		m.Days++
		// Daily returns are fixed-notional P&L fractions, so a month's return
		// is their sum (consistent with the additive equity curve).
		m.ReturnPct += d.Return * 100
	}
	sort.Strings(order)
	out := make([]MonthlyReturn, 0, len(order))
	for _, mo := range order {
		m := byMonth[mo]
		m.ReturnPct = round(m.ReturnPct, 4)
		out = append(out, *m)
	}
	return out
}

func computeStability(sims []simResult, basket []DailyReturn, allTrades []Trade, commonDates []string) Stability {
	st := Stability{}
	if len(commonDates) < 2 {
		return st
	}
	mid := len(commonDates) / 2
	st.SplitDate = commonDates[mid]
	firstSet := map[string]bool{}
	secondSet := map[string]bool{}
	for i, d := range commonDates {
		if i < mid {
			firstSet[d] = true
		} else {
			secondSet[d] = true
		}
	}
	var firstDaily, secondDaily []DailyReturn
	for _, d := range basket {
		if firstSet[d.Date] {
			firstDaily = append(firstDaily, d)
		} else if secondSet[d.Date] {
			secondDaily = append(secondDaily, d)
		}
	}
	var firstTrades, secondTrades []Trade
	for _, tr := range allTrades {
		if firstSet[tr.ExitDate] {
			firstTrades = append(firstTrades, tr)
		} else if secondSet[tr.ExitDate] {
			secondTrades = append(secondTrades, tr)
		}
	}
	st.FirstHalf = computeMetrics(firstDaily, firstTrades)
	st.SecondHalf = computeMetrics(secondDaily, secondTrades)
	st.PerNameFirstPct = map[string]float64{}
	st.PerNameSecondPct = map[string]float64{}
	for _, s := range sims {
		var f, sec float64
		for _, d := range s.daily {
			if firstSet[d.Date] {
				f += d.Return
			} else if secondSet[d.Date] {
				sec += d.Return
			}
		}
		st.PerNameFirstPct[s.symbol.Symbol] = round(f*100, 4)
		st.PerNameSecondPct[s.symbol.Symbol] = round(sec*100, 4)
	}
	st.FirstHalfRanks = rankDescending(st.PerNameFirstPct)
	st.SecondHalfRanks = rankDescending(st.PerNameSecondPct)
	st.RankSpearman = spearman(st.FirstHalfRanks, st.SecondHalfRanks)
	return st
}

func rankDescending(vals map[string]float64) map[string]int {
	type kv struct {
		k string
		v float64
	}
	var xs []kv
	for k, v := range vals {
		xs = append(xs, kv{k, v})
	}
	sort.SliceStable(xs, func(i, j int) bool {
		if xs[i].v == xs[j].v {
			return xs[i].k < xs[j].k
		}
		return xs[i].v > xs[j].v
	})
	out := map[string]int{}
	for i, x := range xs {
		out[x.k] = i + 1
	}
	return out
}

func spearman(a, b map[string]int) *float64 {
	if len(a) < 2 || len(a) != len(b) {
		return nil
	}
	n := float64(len(a))
	var sumD2 float64
	for k, ra := range a {
		rb, ok := b[k]
		if !ok {
			return nil
		}
		d := float64(ra - rb)
		sumD2 += d * d
	}
	den := n * (n*n - 1)
	if den == 0 {
		return nil
	}
	v := round(1-6*sumD2/den, 4)
	return &v
}

func benchmarkDailyReturns(b BenchmarkData) map[string]float64 {
	// Yahoo daily timestamps are at the session open; map by UTC date.
	type bar struct {
		date  string
		close float64
	}
	var bars []bar
	seen := map[string]bool{}
	for _, x := range b.Bars {
		if x.T <= 0 || x.Close <= 0 {
			continue
		}
		d := dayKey(x.T)
		if seen[d] {
			continue
		}
		seen[d] = true
		bars = append(bars, bar{d, x.Close})
	}
	sort.Slice(bars, func(i, j int) bool { return bars[i].date < bars[j].date })
	out := map[string]float64{}
	for i := 1; i < len(bars); i++ {
		out[bars[i].date] = bars[i].close/bars[i-1].close - 1
	}
	return out
}

func correlationsFor(daily []DailyReturn, benchmarks []BenchmarkData) []Correlation {
	if len(benchmarks) == 0 {
		return nil
	}
	out := make([]Correlation, 0, len(benchmarks))
	for _, b := range benchmarks {
		rs := benchmarkDailyReturns(b)
		var xs, ys []float64
		for _, d := range daily {
			if r, ok := rs[d.Date]; ok {
				xs = append(xs, d.Return)
				ys = append(ys, r)
			}
		}
		c := Correlation{Name: b.Name, Source: b.Source, Points: len(xs)}
		if len(xs) >= 3 {
			v := pearson(xs, ys)
			c.Correlation = &v
		}
		out = append(out, c)
	}
	return out
}

func pearson(xs, ys []float64) float64 {
	n := float64(len(xs))
	var sx, sy float64
	for i := range xs {
		sx += xs[i]
		sy += ys[i]
	}
	mx, my := sx/n, sy/n
	var num, dx2, dy2 float64
	for i := range xs {
		dx, dy := xs[i]-mx, ys[i]-my
		num += dx * dy
		dx2 += dx * dx
		dy2 += dy * dy
	}
	if dx2 <= 0 || dy2 <= 0 {
		return 0
	}
	return round(num/math.Sqrt(dx2*dy2), 4)
}

func buildCapacity(sims []simResult, notional float64) CapacitySummary {
	cs := CapacitySummary{
		PerNameUSD: map[string]float64{}, NotionalUSD: notional,
		Note: "Capacity uses the single live measured token depth (largest round-trip notional within the depth cap) and perp top-10 book depth; historical per-snapshot depth is not available. Basket capacity is the sum of per-name min(token, perp) depth.",
	}
	var tokSum, perpSum, capSum float64
	haveTok, havePerp, haveCap := false, false, false
	for _, s := range sims {
		if s.symbol.TokenDepthUSD != nil {
			tokSum += *s.symbol.TokenDepthUSD
			haveTok = true
		}
		if s.symbol.PerpDepthUSD != nil {
			perpSum += *s.symbol.PerpDepthUSD
			havePerp = true
		}
		if c := minOptional(s.symbol.TokenDepthUSD, s.symbol.PerpDepthUSD); c != nil {
			cs.PerNameUSD[s.symbol.Symbol] = round(*c, 2)
			capSum += *c
			haveCap = true
		}
	}
	if haveTok {
		cs.TokenDepthUSD = fptr(round(tokSum, 2))
	}
	if havePerp {
		cs.PerpDepthUSD = fptr(round(perpSum, 2))
	}
	if haveCap {
		cs.CapacityUSD = fptr(round(capSum, 2))
		if notional > 0 {
			cs.MaxNamesAtNotional = fptr(round(capSum/notional, 2))
		}
		if cs.TokenDepthUSD != nil && cs.PerpDepthUSD != nil {
			if *cs.TokenDepthUSD <= *cs.PerpDepthUSD {
				cs.LimitedBy = "token"
			} else {
				cs.LimitedBy = "perp"
			}
		}
	}
	return cs
}

func minOptional(a, b *float64) *float64 {
	if a == nil || b == nil {
		return nil
	}
	v := math.Min(*a, *b)
	return &v
}

// historyNotes states exactly what history was available and what 6-12 months
// would still need, without extrapolating.
func historyNotes(sims []simResult, opts BacktestOptions) []string {
	var notes []string
	if len(sims) == 0 {
		return notes
	}
	first, last := sims[0].days[0].date, sims[0].days[len(sims[0].days)-1].date
	days := len(sims[0].days)
	for _, s := range sims[1:] {
		if s.days[0].date < first {
			first = s.days[0].date
		}
		if s.days[len(s.days)-1].date > last {
			last = s.days[len(s.days)-1].date
		}
		if len(s.days) < days {
			days = len(s.days)
		}
	}
	if opts.PriceSource == "token_pool" {
		if days < 182 {
			notes = append(notes, fmt.Sprintf("Token-pool history is only %d aligned days (%s..%s): a 6-12 month backtest needs 182-365 days, so %d-%d more days of Base token pool OHLCV are required. Hyperliquid funding/candle history starts earlier, but the token pool is the binding limit.",
				days, first, last, 182-days, 365-days))
		}
	} else {
		notes = append(notes, fmt.Sprintf("These results use %s as a labelled proxy for the Base token price, not the token pool itself; the token-vs-perp basis and token premium are not modelled by the proxy, and bars are aligned close-to-close. It is supplementary, not a substitute for the token-pool backtest.", opts.PriceSource))
	}
	notes = append(notes, "Historical per-snapshot Aerodrome pool quotes are unavailable (GeckoTerminal OHLCV has price/volume only), so the token-side cost is a single documented per-name measured round-trip from the live on-chain quote at run time; no historical price walk or pool depth is reconstructed.")
	return notes
}
