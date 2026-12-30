package pmstudy

import (
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// AnalyzeOptions configures the SQLite analytics pass.
type AnalyzeOptions struct {
	DBPath string
	Wallet string
	Logf   func(string, ...any)
}

type MarketRow struct {
	Slug, Asset, DurLabel string
	StartUnix, EndUnix    int64
	FeeRate, FeeExponent  float64
	Tick                  float64
	RawFirst, RawLast     int64
	Frames                int64
	Winner                string
	ClosedTime            string
	SeqGaps, MirrorMis    int
	FeeTakerOnly          bool
	RebateRate            float64
}

type SampleRow struct {
	Slug             string
	TS               int64
	Bid, BidSz       float64
	Ask, AskSz       float64
	Mid, Spread      float64
	Imbalance        float64
	BidD1, AskD1     float64
	BidD2, AskD2     float64
	BidD5, AskD5     float64
	BidUSD5, AskUSD5 float64
	BidLevels        int
	AskLevels        int
}

type APITradeRow struct {
	Slug, Outcome, Side, Wallet string
	Price, Size, USD            float64
	TS                          int64
}

// WSTradeRow is one exchange-tape fill from the market WebSocket
// (last_trade_price). It is the primary fill tape for analytics and replay:
// millisecond timestamps on the same local receive clock as book_samples.
type WSTradeRow struct {
	Slug, Outcome, Side string
	Price, Size         float64
	TS, TSExch          int64
}

type GroupStats struct {
	Asset                        string  `json:"asset"`
	DurLabel                     string  `json:"dur_label"`
	Markets                      int     `json:"markets"`
	CompleteWindows              int     `json:"complete_windows"`
	InWindowSamples              int     `json:"in_window_samples"`
	PreWindowSamples             int     `json:"pre_window_samples"`
	InWindowSeconds              float64 `json:"in_window_seconds"`
	PreWindowSeconds             float64 `json:"pre_window_seconds"`
	Trades                       int     `json:"ws_tape_trades"`
	APITrades                    int     `json:"api_trades"`
	WSTrades                     int     `json:"ws_trades"`
	TradeShares                  float64 `json:"trade_shares"`
	TradeUSD                     float64 `json:"trade_usd"`
	FeeRate                      float64 `json:"fee_rate"`
	Tick                         float64 `json:"tick_size"`
	SpreadMedianCents            float64 `json:"spread_median_cents"`
	SpreadMeanCents              float64 `json:"spread_mean_cents"`
	SpreadP10Cents               float64 `json:"spread_p10_cents"`
	SpreadP90Cents               float64 `json:"spread_p90_cents"`
	SpreadMedianBps              float64 `json:"spread_median_bps"`
	FracSpread1c                 float64 `json:"frac_spread_le_1c"`
	FracSpread2c                 float64 `json:"frac_spread_le_2c"`
	FracSpreadGe5c               float64 `json:"frac_spread_ge_5c"`
	FracOneSided                 float64 `json:"frac_one_sided_book"`
	ExecEffHalfSpreadMedCents    float64 `json:"exec_effective_half_spread_median_cents"`
	ExecQuotedHalfSpreadMedCents float64 `json:"exec_quoted_half_spread_median_cents"`
	ExecAtOrWorseThanQuoteFrac   float64 `json:"exec_at_or_worse_than_quote_frac"`
	ExecPriceImprovementFrac     float64 `json:"exec_price_improvement_frac"`
	BidDepthTouchMed             float64 `json:"bid_depth_touch_median_sh"`
	AskDepthTouchMed             float64 `json:"ask_depth_touch_median_sh"`
	BidDepth1cMed                float64 `json:"bid_depth_1c_median_sh"`
	AskDepth1cMed                float64 `json:"ask_depth_1c_median_sh"`
	BidDepth5cMed                float64 `json:"bid_depth_5c_median_sh"`
	AskDepth5cMed                float64 `json:"ask_depth_5c_median_sh"`
	BidLevelsMedian              float64 `json:"bid_levels_median"`
	AskLevelsMedian              float64 `json:"ask_levels_median"`
	TradeSizeMedShares           float64 `json:"trade_size_median_shares"`
	TradeSizeMeanShares          float64 `json:"trade_size_mean_shares"`
	TradeSizeMedUSD              float64 `json:"trade_size_median_usd"`
	TradeSizeP90USD              float64 `json:"trade_size_p90_usd"`
	TradesPerMin                 float64 `json:"trades_per_min"`
	TakerBuyFrac                 float64 `json:"taker_buy_frac"`
	FeePerShareMean              float64 `json:"taker_fee_per_share_mean_usd"`
	FeePerDollarMean             float64 `json:"taker_fee_per_dollar_mean"`
	FeePerTradeMean              float64 `json:"taker_fee_per_trade_mean_usd"`
	EffHalfSpreadCents           float64 `json:"effective_half_spread_median_cents"`
	QuoteHalfSpreadCents         float64 `json:"quoted_half_spread_median_cents"`
}

type BucketStat struct {
	Bucket              string  `json:"bucket"`
	N                   int     `json:"n"`
	SpreadMedianCents   float64 `json:"spread_median_cents"`
	MidMean             float64 `json:"mid_mean"`
	FracBothAbove50     float64 `json:"frac_bid_and_ask_above_50c"`
	FracBothBelow50     float64 `json:"frac_bid_and_ask_below_50c"`
	FracStraddle50      float64 `json:"frac_straddles_50c"`
	FracOneSided        float64 `json:"frac_one_sided"`
	MeanAbsMidOutcome   float64 `json:"mean_abs_mid_minus_outcome,omitempty"`
	MidMeanVsOutcomeAt0 float64 `json:"mid_mean_0_1,omitempty"`
	Trades              int     `json:"trades,omitempty"`
	TradeMedUSD         float64 `json:"trade_median_usd,omitempty"`
	TradesPerMin        float64 `json:"trades_per_min,omitempty"`
	VolumeShares        float64 `json:"volume_shares,omitempty"`
}

type ImbalanceBucket struct {
	Bucket           string  `json:"bucket"`
	N                int     `json:"n"`
	Next5sMean       float64 `json:"next_5s_mid_change_mean_cents"`
	Next5sUpFrac     float64 `json:"next_5s_up_frac"`
	Next15sMean      float64 `json:"next_15s_mid_change_mean_cents"`
	DirectionHitRate float64 `json:"direction_hit_rate"`
}

type QueueStats struct {
	Side                string  `json:"side"`
	Samples             int     `json:"samples"`
	QueueAheadMedian    float64 `json:"queue_ahead_median_shares"`
	Volume30sMedian     float64 `json:"aggressive_volume_30s_median_shares"`
	QueueCleared5sFrac  float64 `json:"queue_cleared_5s_frac"`
	QueueCleared15sFrac float64 `json:"queue_cleared_15s_frac"`
	QueueCleared30sFrac float64 `json:"queue_cleared_30s_frac"`
	Fill10Any30sFrac    float64 `json:"fill_10sh_any_30s_frac"`
	Fill10MeanShares30s float64 `json:"fill_10sh_mean_shares_30s"`
}

type FeeBucket struct {
	PriceBucket              string  `json:"price_bucket"`
	Trades                   int     `json:"trades"`
	Shares                   float64 `json:"shares"`
	USD                      float64 `json:"usd"`
	TakerFeeUSD              float64 `json:"taker_fee_usd"`
	FeePerShare              float64 `json:"fee_per_share_usd"`
	FeePerDollar             float64 `json:"fee_per_dollar"`
	MakerRebate3pctPerShare  float64 `json:"maker_rebate_tier1_3pct_per_share"`
	MakerRebate15pctPerShare float64 `json:"maker_rebate_tier4_15pct_per_share"`
}

type ConvergenceStat struct {
	Bucket            string  `json:"tte_bucket"`
	Samples           int     `json:"samples"`
	TwoSidedSamples   int     `json:"two_sided_samples"`
	Markets           int     `json:"markets"`
	MidMean           float64 `json:"mid_mean"`
	MeanAbsMidOutcome float64 `json:"mean_abs_mid_minus_outcome"`
	MeanAbsMidMinus50 float64 `json:"mean_abs_mid_minus_0_5"`
	FracDecisive      float64 `json:"frac_mid_gt_0_9_or_lt_0_1"`
	FracExtreme       float64 `json:"frac_mid_gt_0_99_or_lt_0_01"`
	FracBothAbove50   float64 `json:"frac_bid_ask_above_50c"`
	FracBothBelow50   float64 `json:"frac_bid_ask_below_50c"`
	FracStraddle50    float64 `json:"frac_straddles_50c"`
	FracOneSided      float64 `json:"frac_one_sided"`
}

type WalletSummary struct {
	Wallet              string         `json:"wallet"`
	ActivityCounts      map[string]int `json:"activity_counts"`
	TradeCount          int            `json:"trade_count"`
	TradeShares         float64        `json:"trade_shares"`
	TradeUSD            float64        `json:"trade_usd"`
	TradeMedShares      float64        `json:"trade_median_shares"`
	TradeMedUSD         float64        `json:"trade_median_usd"`
	TradeSides          map[string]int `json:"trade_sides"`
	TradeOutcomes       map[string]int `json:"trade_outcomes"`
	TradePriceMedian    float64        `json:"trade_price_median"`
	TradePriceMean      float64        `json:"trade_price_mean"`
	TradePriceP10       float64        `json:"trade_price_p10"`
	TradePriceP90       float64        `json:"trade_price_p90"`
	TradeExtremeFrac    float64        `json:"trade_extreme_price_frac"`
	SplitCount          int            `json:"split_count"`
	SplitUSD            float64        `json:"split_usd"`
	SplitMedUSD         float64        `json:"split_median_usd"`
	RedeemCount         int            `json:"redeem_count"`
	RedeemShares        float64        `json:"redeem_shares"`
	FeeEstimateUSD      float64        `json:"fee_estimate_usd_window"`
	ShareOfMarketTrades float64        `json:"share_of_captured_market_trade_count"`
	ShareOfMarketVolume float64        `json:"share_of_captured_market_volume"`
	MarketsTraded       int            `json:"distinct_markets_traded"`
}

type LatencySummary struct {
	Asset    string  `json:"asset"`
	DurLabel string  `json:"dur_label"`
	MinMs    float64 `json:"min_ms"`
	P50Ms    float64 `json:"p50_ms"`
	P90Ms    float64 `json:"p90_ms"`
	P99Ms    float64 `json:"p99_ms"`
	MaxMs    float64 `json:"max_ms"`
}

// TouchFillStats measures markouts of observed trades that printed at the
// current best bid or ask in Up space — fills a maker resting at the touch
// would have received — independent of the simulator.
type TouchFillStats struct {
	Fills                  int     `json:"fills_at_touch"`
	ImmediateEdgeMeanCents float64 `json:"immediate_edge_vs_mid_mean_cents"`
	Markout1sMeanCents     float64 `json:"markout_1s_mean_cents"`
	Markout5sMeanCents     float64 `json:"markout_5s_mean_cents"`
	Markout5sMedianCents   float64 `json:"markout_5s_median_cents"`
	Markout30sMeanCents    float64 `json:"markout_30s_mean_cents"`
	Markout30sMedianCents  float64 `json:"markout_30s_median_cents"`
	MarkoutEndMeanCents    float64 `json:"markout_to_resolution_mean_cents"`
}

type AnalysisReport struct {
	GeneratedAt   string                  `json:"generated_at"`
	Overall       *GroupStats             `json:"overall"`
	Coverage      []GroupStats            `json:"groups"`
	SpreadByPhase map[string][]BucketStat `json:"spread_by_phase"`
	SpreadByTTE   []BucketStat            `json:"spread_by_tte"`
	SpreadByPrice []BucketStat            `json:"spread_by_price_bucket"`
	Imbalance     []ImbalanceBucket       `json:"imbalance_predictive"`
	Convergence   []ConvergenceStat       `json:"convergence_by_tte"`
	Queue         []QueueStats            `json:"queue_fill_model"`
	Fees          []FeeBucket             `json:"fee_by_price_bucket"`
	FeeTotals     map[string]any          `json:"fee_totals"`
	Wallet        *WalletSummary          `json:"wallet"`
	Latency       []LatencySummary        `json:"raw_one_way_latency"`
	TouchFills    TouchFillStats          `json:"observed_touch_fill_markouts"`
	Notes         []string                `json:"notes"`
}

func Analyze(opt AnalyzeOptions) (*AnalysisReport, error) {
	if opt.Logf == nil {
		opt.Logf = func(string, ...any) {}
	}
	db, err := OpenDB(opt.DBPath)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rep := &AnalysisReport{GeneratedAt: time.Now().UTC().Format(time.RFC3339), SpreadByPhase: map[string][]BucketStat{}}

	markets, err := loadMarketsRows(db)
	if err != nil {
		return nil, err
	}
	if len(markets) == 0 {
		return nil, fmt.Errorf("no normalized markets in %s (run normalize first)", opt.DBPath)
	}
	mk := map[string]MarketRow{}
	for _, m := range markets {
		mk[m.Slug] = m
	}
	resMap := map[string]string{}
	if rows, err := db.Query(`SELECT slug,winner FROM resolutions WHERE winner<>''`); err == nil {
		for rows.Next() {
			var s, w string
			if rows.Scan(&s, &w) == nil {
				resMap[s] = w
			}
		}
		rows.Close()
	}
	// Also use winner stored on markets (WS market_resolved / earlier enrich).
	for _, m := range markets {
		if m.Winner != "" {
			resMap[m.Slug] = m.Winner
		}
	}
	samples, err := loadSamples(db)
	if err != nil {
		return nil, err
	}
	apiTrades, err := loadAPITrades(db)
	if err != nil {
		return nil, err
	}
	wsTrades, err := loadWSTrades(db)
	if err != nil {
		return nil, err
	}
	opt.Logf("analyze: %d markets, %d samples, %d api trades, %d ws tape trades", len(markets), len(samples), len(apiTrades), len(wsTrades))

	// Index samples and trades by slug.
	samplesBySlug := map[string][]SampleRow{}
	for _, s := range samples {
		samplesBySlug[s.Slug] = append(samplesBySlug[s.Slug], s)
	}
	tradesBySlug := map[string][]WSTradeRow{}
	for _, t := range wsTrades {
		tradesBySlug[t.Slug] = append(tradesBySlug[t.Slug], t)
	}
	apiBySlug := map[string][]APITradeRow{}
	for _, t := range apiTrades {
		apiBySlug[t.Slug] = append(apiBySlug[t.Slug], t)
	}
	wsCount := map[string]int{}
	if rows, err := db.Query(`SELECT slug,COUNT(*) FROM trades_ws GROUP BY slug`); err == nil {
		for rows.Next() {
			var s string
			var n int
			if rows.Scan(&s, &n) == nil {
				wsCount[s] = n
			}
		}
		rows.Close()
	}

	// Per-group aggregation.
	groupKey := func(m MarketRow) string { return m.Asset + "-" + m.DurLabel }
	type acc struct {
		st        GroupStats
		samples   []SampleRow
		inWindow  []SampleRow
		preWin    []SampleRow
		trades    []WSTradeRow
		apiTrades []APITradeRow
		markets   []MarketRow
	}
	groups := map[string]*acc{}
	order := []string{}
	for _, m := range markets {
		k := groupKey(m)
		a, ok := groups[k]
		if !ok {
			a = &acc{st: GroupStats{Asset: m.Asset, DurLabel: m.DurLabel, FeeRate: m.FeeRate, Tick: m.Tick}}
			groups[k] = a
			order = append(order, k)
		}
		a.st.Markets++
		a.markets = append(a.markets, m)
		if m.RawLast >= m.EndUnix*1000-1500 && m.RawFirst <= m.StartUnix*1000+3000 {
			a.st.CompleteWindows++
		}
		a.st.WSTrades += wsCount[m.Slug]
	}
	sort.Strings(order)
	overall := &acc{st: GroupStats{Asset: "ALL"}}

	for _, m := range markets {
		k := groupKey(m)
		a := groups[k]
		for _, s := range samplesBySlug[m.Slug] {
			_ = s
		}
		complete := m.RawLast >= m.EndUnix*1000-1500 && m.RawFirst <= m.StartUnix*1000+3000
		ms := samplesBySlug[m.Slug]
		var mt []WSTradeRow
		for _, t := range tradesBySlug[m.Slug] {
			if complete && t.TS >= m.StartUnix*1000 && t.TS <= m.EndUnix*1000 {
				mt = append(mt, t)
			}
		}
		var mat []APITradeRow
		for _, t := range apiBySlug[m.Slug] {
			if complete && t.TS >= m.StartUnix && t.TS <= m.EndUnix {
				mat = append(mat, t)
			}
		}
		a.samples = append(a.samples, ms...)
		overall.samples = append(overall.samples, ms...)
		a.trades = append(a.trades, mt...)
		overall.trades = append(overall.trades, mt...)
		a.apiTrades = append(a.apiTrades, mat...)
		overall.apiTrades = append(overall.apiTrades, mat...)
		startMs, endMs := m.StartUnix*1000, m.EndUnix*1000
		for _, s := range ms {
			if s.TS < startMs {
				a.preWin = append(a.preWin, s)
				overall.preWin = append(overall.preWin, s)
			} else if complete && s.TS < endMs {
				a.inWindow = append(a.inWindow, s)
				overall.inWindow = append(overall.inWindow, s)
			}
		}
	}
	overall.st.Markets = len(markets)
	overall.st.WSTrades = sumIntMap(wsCount)
	for _, m := range markets {
		if m.RawLast >= m.EndUnix*1000-1500 && m.RawFirst <= m.StartUnix*1000+3000 {
			overall.st.CompleteWindows++
		}
	}
	for _, k := range order {
		a := groups[k]
		fillGroupStats(&a.st, a.inWindow, a.preWin, a.trades, a.apiTrades, a.markets, samplesBySlug)
		rep.Coverage = append(rep.Coverage, a.st)
	}
	// Overall in-window stats.
	allMarkets := markets
	fillGroupStats(&overall.st, overall.inWindow, overall.preWin, overall.trades, overall.apiTrades, allMarkets, samplesBySlug)
	rep.Overall = &overall.st

	// Spread by phase / TTE / price bucket.
	rep.SpreadByPhase["all"] = phaseBuckets(overall.samples, allMarkets, resMap)
	for _, k := range order {
		a := groups[k]
		rep.SpreadByPhase[k] = phaseBuckets(a.samples, a.markets, resMap)
	}
	rep.SpreadByTTE = tteBuckets(overall.inWindow, allMarkets, resMap)
	rep.SpreadByPrice = priceBuckets(overall.inWindow)

	// Imbalance predictive power (in-window samples).
	rep.Imbalance = imbalancePredictive(samplesBySlug, mk)
	rep.TouchFills = touchFillMarkouts(samplesBySlug, overall.trades, mk, resMap)
	// Convergence only on windows with a known winner and samples through expiry.
	rep.Convergence = convergence(overall.inWindow, allMarkets, resMap)
	// Queue/fill empirical model.
	rep.Queue = queueModel(overall.inWindow, tradesBySlug, mk)
	// Fees + rebates.
	rep.Fees, rep.FeeTotals = feeEconomics(overall.trades, mk)
	// Wallet activity.
	if opt.Wallet != "" {
		rep.Wallet = walletSummary(db, opt.Wallet, mk, wsTrades)
	}
	// Raw one-way latency stats per group.
	if rows, err := db.Query(`SELECT asset,dur_label,MIN(min_ms),AVG(p50_ms),AVG(p90_ms),AVG(p99_ms),MAX(max_ms) FROM raw_latency GROUP BY asset,dur_label ORDER BY asset,dur_label`); err == nil {
		for rows.Next() {
			var ls LatencySummary
			if rows.Scan(&ls.Asset, &ls.DurLabel, &ls.MinMs, &ls.P50Ms, &ls.P90Ms, &ls.P99Ms, &ls.MaxMs) == nil {
				rep.Latency = append(rep.Latency, ls)
			}
		}
		rows.Close()
	}
	rep.Notes = []string{
		"Spreads are computed on the canonical Up token book at 1s receive-time grid; bps = spread/mid*1e4, which is large near 0/1.",
		"Taker trades come from data-api /v2/trades for captured markets; WS last_trade_price fills are stored separately in trades_ws.",
		"Up-space aggressor conversion: BUY Down at p == SELL Up at 1-p; SELL Down at p == BUY Up at 1-p.",
		"Complete window = capture includes the pre-window lead and runs through the market's end.",
	}
	return rep, nil
}

func touchFillMarkouts(samplesBySlug map[string][]SampleRow, trades []WSTradeRow, mk map[string]MarketRow, res map[string]string) TouchFillStats {
	var out TouchFillStats
	var imm, m1, m5, m30, me []float64
	for _, t := range trades {
		s := mk[t.Slug]
		ss := samplesBySlug[t.Slug]
		i := sort.Search(len(ss), func(k int) bool { return ss[k].TS > t.TS }) - 1
		if i < 0 || t.TS-ss[i].TS > 1500 || ss[i].Bid <= 0 || ss[i].Ask <= 0 || ss[i].Mid <= 0 {
			continue
		}
		smp := ss[i]
		upP := t.Price
		agg := strings.ToUpper(t.Side)
		if t.Outcome == "Down" {
			upP = 1 - upP
			if agg == "BUY" {
				agg = "SELL"
			} else {
				agg = "BUY"
			}
		}
		tol := s.Tick*0.51 + 1e-9
		sign := 0.0
		if agg == "SELL" && math.Abs(upP-smp.Bid) <= tol {
			sign = 1 // maker bought Up at bid: favorable if future mid rises
			imm = append(imm, (smp.Mid-upP)*100)
		} else if agg == "BUY" && math.Abs(upP-smp.Ask) <= tol {
			sign = -1 // maker sold Up at ask: favorable if future mid falls
			imm = append(imm, (upP-smp.Mid)*100)
		} else {
			continue
		}
		out.Fills++
		fut := func(dt int64) (float64, bool) {
			ts := t.TS + dt
			j := sort.Search(len(ss), func(k int) bool { return ss[k].TS > ts }) - 1
			if j < 0 || ss[j].Mid <= 0 || ss[j].Bid <= 0 || ss[j].Ask <= 0 {
				return 0, false
			}
			return ss[j].Mid, true
		}
		if f, ok := fut(1000); ok {
			m1 = append(m1, sign*(f-upP)*100)
		}
		if f, ok := fut(5000); ok {
			m5 = append(m5, sign*(f-upP)*100)
		}
		if f, ok := fut(30000); ok {
			m30 = append(m30, sign*(f-upP)*100)
		}
		if w, ok := res[t.Slug]; ok {
			endVal := 0.0
			if w == "Up" {
				endVal = 1
			}
			me = append(me, sign*(endVal-upP)*100)
		}
	}
	out.ImmediateEdgeMeanCents = mean(imm)
	out.Markout1sMeanCents = mean(m1)
	out.Markout5sMeanCents = mean(m5)
	out.Markout5sMedianCents = median(m5)
	out.Markout30sMeanCents = mean(m30)
	out.Markout30sMedianCents = median(m30)
	out.MarkoutEndMeanCents = mean(me)
	return out
}

func loadMarketsRows(db *sql.DB) ([]MarketRow, error) {
	rows, err := db.Query(`SELECT slug,asset,dur_label,start_unix,end_unix,COALESCE(fee_rate,0),COALESCE(fee_exponent,1),COALESCE(tick_size,0.01),
		COALESCE(raw_first_ms,0),COALESCE(raw_last_ms,0),COALESCE(frames,0),COALESCE(winner,''),COALESCE(closed_time,''),
		COALESCE(seq_gaps,0),COALESCE(mirror_mismatch,0),COALESCE(taker_only,1),COALESCE(rebate_rate,0)
		FROM markets WHERE COALESCE(raw_first_ms,0)>0 ORDER BY start_unix`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MarketRow
	for rows.Next() {
		var m MarketRow
		var to int
		if err := rows.Scan(&m.Slug, &m.Asset, &m.DurLabel, &m.StartUnix, &m.EndUnix, &m.FeeRate, &m.FeeExponent, &m.Tick,
			&m.RawFirst, &m.RawLast, &m.Frames, &m.Winner, &m.ClosedTime, &m.SeqGaps, &m.MirrorMis, &to, &m.RebateRate); err != nil {
			return nil, err
		}
		m.FeeTakerOnly = to != 0
		out = append(out, m)
	}
	return out, rows.Err()
}

func loadSamples(db *sql.DB) ([]SampleRow, error) {
	rows, err := db.Query(`SELECT slug,ts_ms,bid,bid_size,ask,ask_size,mid,spread,imbalance,
		bid_depth_1c,ask_depth_1c,bid_depth_2c,ask_depth_2c,bid_depth_5c,ask_depth_5c,bid_usd_5c,ask_usd_5c,bid_levels,ask_levels
		FROM book_samples ORDER BY slug,ts_ms`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SampleRow
	for rows.Next() {
		var s SampleRow
		if err := rows.Scan(&s.Slug, &s.TS, &s.Bid, &s.BidSz, &s.Ask, &s.AskSz, &s.Mid, &s.Spread, &s.Imbalance,
			&s.BidD1, &s.AskD1, &s.BidD2, &s.AskD2, &s.BidD5, &s.AskD5, &s.BidUSD5, &s.AskUSD5, &s.BidLevels, &s.AskLevels); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func loadAPITrades(db *sql.DB) ([]APITradeRow, error) {
	rows, err := db.Query(`SELECT slug,COALESCE(outcome,''),COALESCE(side,''),COALESCE(proxy_wallet,''),price,size,usd,ts FROM trades_api ORDER BY slug,ts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APITradeRow
	for rows.Next() {
		var t APITradeRow
		if err := rows.Scan(&t.Slug, &t.Outcome, &t.Side, &t.Wallet, &t.Price, &t.Size, &t.USD, &t.TS); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func loadWSTrades(db *sql.DB) ([]WSTradeRow, error) {
	rows, err := db.Query(`SELECT slug,COALESCE(outcome,''),COALESCE(side,''),price,size,COALESCE(ts_recv_ms,0),COALESCE(ts_exchange_ms,0)
		FROM trades_ws ORDER BY slug,ts_recv_ms,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WSTradeRow
	for rows.Next() {
		var t WSTradeRow
		if err := rows.Scan(&t.Slug, &t.Outcome, &t.Side, &t.Price, &t.Size, &t.TS, &t.TSExch); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func sumIntMap(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

func fillGroupStats(st *GroupStats, inWindow, preWin []SampleRow, trades []WSTradeRow, apiTrades []APITradeRow, markets []MarketRow, samplesBySlug map[string][]SampleRow) {
	st.APITrades = len(apiTrades)
	st.InWindowSamples = len(inWindow)
	st.PreWindowSamples = len(preWin)
	if len(inWindow) > 0 {
		st.InWindowSeconds = float64(len(inWindow)) // 1 Hz grid, close enough
	}
	st.PreWindowSeconds = float64(len(preWin))
	if len(inWindow) > 0 {
		var spreads, bps, bd, ad, bd1, ad1, bd5, ad5, blv, alv, mids []float64
		c1, c2, c5, twoSided, oneSided := 0, 0, 0, 0, 0
		for _, s := range inWindow {
			if s.Bid <= 0 || s.Ask <= 0 {
				oneSided++
				continue
			}
			twoSided++
			sp := s.Spread * 100
			spreads = append(spreads, sp)
			if s.Mid > 1e-6 {
				bps = append(bps, s.Spread/s.Mid*1e4)
			}
			mids = append(mids, s.Mid)
			bd = append(bd, s.BidSz)
			ad = append(ad, s.AskSz)
			bd1 = append(bd1, s.BidD1)
			ad1 = append(ad1, s.AskD1)
			bd5 = append(bd5, s.BidD5)
			ad5 = append(ad5, s.AskD5)
			blv = append(blv, float64(s.BidLevels))
			alv = append(alv, float64(s.AskLevels))
			if s.Spread <= 0.0101 {
				c1++
			}
			if s.Spread <= 0.0201 {
				c2++
			}
			if s.Spread >= 0.0499 {
				c5++
			}
		}
		if twoSided > 0 {
			st.SpreadMedianCents = median(spreads)
			st.SpreadMeanCents = mean(spreads)
			st.SpreadP10Cents = percentile(spreads, 0.10)
			st.SpreadP90Cents = percentile(spreads, 0.90)
			st.SpreadMedianBps = median(bps)
			st.FracSpread1c = float64(c1) / float64(twoSided)
			st.FracSpread2c = float64(c2) / float64(twoSided)
			st.FracSpreadGe5c = float64(c5) / float64(twoSided)
		}
		st.FracOneSided = float64(oneSided) / float64(len(inWindow))
		st.BidDepthTouchMed = median(bd)
		st.AskDepthTouchMed = median(ad)
		st.BidDepth1cMed = median(bd1)
		st.AskDepth1cMed = median(ad1)
		st.BidDepth5cMed = median(bd5)
		st.AskDepth5cMed = median(ad5)
		st.BidLevelsMedian = median(blv)
		st.AskLevelsMedian = median(alv)
	}
	// trades: restrict to markets in this group's capture window? trades are already from captured markets; in-window filter via market end.
	var sizes, usd, fees, feePerShareArr []float64
	buy := 0
	totalFee := 0.0
	// market lookup for fee rate
	rateBySlug := map[string]float64{}
	for _, m := range markets {
		rateBySlug[m.Slug] = m.FeeRate
	}
	for _, t := range trades {
		if t.Size <= 0 {
			continue
		}
		sizes = append(sizes, t.Size)
		u := t.Price * t.Size
		usd = append(usd, u)
		st.TradeShares += t.Size
		st.TradeUSD += u
		up := t.Price
		agg := strings.ToUpper(t.Side)
		if t.Outcome == "Down" {
			up = 1 - up
			if agg == "BUY" {
				agg = "SELL"
			} else {
				agg = "BUY"
			}
		}
		if agg == "BUY" {
			buy++
		}
		rate := rateBySlug[t.Slug]
		fee := t.Size * rate * t.Price * (1 - t.Price)
		totalFee += fee
		fees = append(fees, fee)
		if t.Size > 0 {
			feePerShareArr = append(feePerShareArr, fee/t.Size)
		}
	}
	st.Trades = len(trades)
	if len(sizes) > 0 {
		st.TradeSizeMedShares = median(sizes)
		st.TradeSizeMeanShares = mean(sizes)
		st.TradeSizeMedUSD = median(usd)
		st.TradeSizeP90USD = percentile(usd, 0.90)
		st.TakerBuyFrac = float64(buy) / float64(len(sizes))
		st.FeePerShareMean = mean(feePerShareArr)
		st.FeePerTradeMean = mean(fees)
		if st.TradeUSD > 0 {
			st.FeePerDollarMean = totalFee / st.TradeUSD
		}
	}
	if st.InWindowSeconds > 0 {
		st.TradesPerMin = float64(st.Trades) / (st.InWindowSeconds / 60)
	}
	// Effective vs quoted half-spread paid by takers (Up-space aggressor).
	var effs, quotes []float64
	atOrWorse, improved := 0, 0
	for _, t := range trades {
		if _, ok := rateBySlug[t.Slug]; !ok {
			continue
		}
		ss := samplesBySlug[t.Slug]
		i := sort.Search(len(ss), func(k int) bool { return ss[k].TS > t.TS }) - 1
		if i < 0 || ss[i].Bid <= 0 || ss[i].Ask <= 0 || ss[i].Mid <= 0 {
			continue
		}
		s := ss[i]
		upP := t.Price
		agg := strings.ToUpper(t.Side)
		if t.Outcome == "Down" {
			upP = 1 - upP
			if agg == "BUY" {
				agg = "SELL"
			} else {
				agg = "BUY"
			}
		}
		eff := 0.0
		if agg == "BUY" {
			eff = (upP - s.Mid) * 100
		} else {
			eff = (s.Mid - upP) * 100
		}
		q := (s.Ask - s.Bid) / 2 * 100
		effs = append(effs, eff)
		quotes = append(quotes, q)
		tol := 0.05 // cents; allows for discrete tick rounding
		if eff >= q-tol-1e-9 {
			atOrWorse++
		}
		if eff < q-tol-1e-9 {
			improved++
		}
	}
	if len(effs) > 0 {
		st.ExecEffHalfSpreadMedCents = median(effs)
		st.ExecQuotedHalfSpreadMedCents = median(quotes)
		st.ExecAtOrWorseThanQuoteFrac = float64(atOrWorse) / float64(len(effs))
		st.ExecPriceImprovementFrac = float64(improved) / float64(len(effs))
	}
}

func percentile(xs []float64, p float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	cp := append([]float64(nil), xs...)
	sort.Float64s(cp)
	i := int(p * float64(len(cp)-1))
	if i < 0 {
		i = 0
	}
	if i >= len(cp) {
		i = len(cp) - 1
	}
	return cp[i]
}

func median(xs []float64) float64 { return percentile(xs, 0.5) }
func mean(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := 0.0
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}

func phaseBuckets(samples []SampleRow, markets []MarketRow, res map[string]string) []BucketStat {
	bySlug := map[string]MarketRow{}
	for _, m := range markets {
		bySlug[m.Slug] = m
	}
	type bacc struct {
		spreads, mids                      []float64
		above, below, strad, oneSided, two int
	}
	buckets := map[string]*bacc{"pre": {}, "in_window": {}, "post": {}}
	for _, s := range samples {
		m, ok := bySlug[s.Slug]
		if !ok {
			continue
		}
		ph := "in_window"
		if s.TS < m.StartUnix*1000 {
			ph = "pre"
		} else if s.TS >= m.EndUnix*1000 {
			ph = "post"
		}
		b := buckets[ph]
		if s.Bid <= 0 || s.Ask <= 0 {
			b.oneSided++
			continue
		}
		b.two++
		b.spreads = append(b.spreads, s.Spread*100)
		b.mids = append(b.mids, s.Mid)
		if s.Bid > 0.5 && s.Ask > 0.5 {
			b.above++
		} else if s.Bid < 0.5 && s.Ask < 0.5 {
			b.below++
		} else {
			b.strad++
		}
	}
	var out []BucketStat
	for _, name := range []string{"pre", "in_window", "post"} {
		b := buckets[name]
		n := b.two
		if n == 0 {
			out = append(out, BucketStat{Bucket: name, N: b.oneSided, FracOneSided: 1})
			continue
		}
		out = append(out, BucketStat{Bucket: name, N: n + b.oneSided, SpreadMedianCents: median(b.spreads), MidMean: mean(b.mids),
			FracBothAbove50: float64(b.above) / float64(n), FracBothBelow50: float64(b.below) / float64(n), FracStraddle50: float64(b.strad) / float64(n),
			FracOneSided: float64(b.oneSided) / float64(n+b.oneSided)})
	}
	return out
}

func tteBuckets(samples []SampleRow, markets []MarketRow, res map[string]string) []BucketStat {
	bySlug := map[string]MarketRow{}
	for _, m := range markets {
		bySlug[m.Slug] = m
	}
	type bacc struct {
		spreads, mids, absErr                 []float64
		n, above, below, strad, oneSided, two int
	}
	names := []string{"0-15s", "15-30s", "30-60s", "60-120s", "120-300s", "300s+"}
	bks := map[string]*bacc{}
	for _, n := range names {
		bks[n] = &bacc{}
	}
	for _, s := range samples {
		m, ok := bySlug[s.Slug]
		if !ok {
			continue
		}
		tte := float64(m.EndUnix*1000-s.TS) / 1000
		if tte < 0 {
			continue
		}
		name := "300s+"
		switch {
		case tte < 15:
			name = "0-15s"
		case tte < 30:
			name = "15-30s"
		case tte < 60:
			name = "30-60s"
		case tte < 120:
			name = "60-120s"
		case tte < 300:
			name = "120-300s"
		}
		b := bks[name]
		b.n++
		if s.Bid <= 0 || s.Ask <= 0 {
			b.oneSided++
			continue
		}
		b.two++
		b.spreads = append(b.spreads, s.Spread*100)
		b.mids = append(b.mids, s.Mid)
		if w, ok := res[s.Slug]; ok {
			outc := 0.0
			if w == "Up" {
				outc = 1
			}
			b.absErr = append(b.absErr, math.Abs(s.Mid-outc))
		}
		if s.Bid > 0.5 && s.Ask > 0.5 {
			b.above++
		} else if s.Bid < 0.5 && s.Ask < 0.5 {
			b.below++
		} else {
			b.strad++
		}
	}
	var out []BucketStat
	for _, name := range names {
		b := bks[name]
		if b.two == 0 {
			out = append(out, BucketStat{Bucket: name})
			continue
		}
		out = append(out, BucketStat{Bucket: name, N: b.n, SpreadMedianCents: median(b.spreads), MidMean: mean(b.mids),
			FracBothAbove50: float64(b.above) / float64(b.two), FracBothBelow50: float64(b.below) / float64(b.two), FracStraddle50: float64(b.strad) / float64(b.two),
			MeanAbsMidOutcome: mean(b.absErr), FracOneSided: float64(b.oneSided) / float64(b.n)})
	}
	return out
}

func priceBuckets(samples []SampleRow) []BucketStat {
	names := []string{"0.00-0.10", "0.10-0.25", "0.25-0.50", "0.50-0.75", "0.75-0.90", "0.90-1.00"}
	type bacc struct {
		spreads, mids                      []float64
		above, below, strad, oneSided, two int
	}
	bks := make([]*bacc, len(names))
	for i := range bks {
		bks[i] = &bacc{}
	}
	idx := func(mid float64) int {
		switch {
		case mid < 0.10:
			return 0
		case mid < 0.25:
			return 1
		case mid < 0.50:
			return 2
		case mid < 0.75:
			return 3
		case mid < 0.90:
			return 4
		default:
			return 5
		}
	}
	for _, s := range samples {
		if s.Bid <= 0 || s.Ask <= 0 {
			continue
		}
		i := idx(s.Mid)
		b := bks[i]
		b.two++
		b.spreads = append(b.spreads, s.Spread*100)
		b.mids = append(b.mids, s.Mid)
		if s.Bid > 0.5 && s.Ask > 0.5 {
			b.above++
		} else if s.Bid < 0.5 && s.Ask < 0.5 {
			b.below++
		} else {
			b.strad++
		}
	}
	var out []BucketStat
	for i, name := range names {
		b := bks[i]
		n := b.two
		if n == 0 {
			continue
		}
		out = append(out, BucketStat{Bucket: name, N: n + b.oneSided, SpreadMedianCents: median(b.spreads), MidMean: mean(b.mids),
			FracBothAbove50: float64(b.above) / float64(n), FracBothBelow50: float64(b.below) / float64(n), FracStraddle50: float64(b.strad) / float64(n),
			FracOneSided: 0})
	}
	return out
}

func imbalancePredictive(samplesBySlug map[string][]SampleRow, mk map[string]MarketRow) []ImbalanceBucket {
	type bacc struct {
		n           int
		sum5, sum15 float64
		up5         int
	}
	names := []string{"<-0.7", "-0.7..-0.3", "-0.3..0.3", "0.3..0.7", ">0.7"}
	bks := make([]bacc, len(names))
	idx := func(im float64) int {
		switch {
		case im < -0.7:
			return 0
		case im < -0.3:
			return 1
		case im <= 0.3:
			return 2
		case im <= 0.7:
			return 3
		default:
			return 4
		}
	}
	for slug, ss := range samplesBySlug {
		m := mk[slug]
		for i, s := range ss {
			// in-window only
			if s.TS < m.StartUnix*1000 || s.TS >= m.EndUnix*1000 {
				continue
			}
			if s.Bid <= 0 || s.Ask <= 0 || s.Mid <= 0 {
				continue
			}
			j5 := -1
			j15 := -1
			for j := i + 1; j < len(ss); j++ {
				dt := ss[j].TS - s.TS
				if j5 == -1 && dt >= 4800 && dt <= 7000 {
					j5 = j
				}
				if j15 == -1 && dt >= 14500 && dt <= 17500 {
					j15 = j
				}
				if j5 != -1 && j15 != -1 {
					break
				}
				if dt > 20000 {
					break
				}
			}
			if j5 == -1 || ss[j5].Mid <= 0 || ss[j5].Bid <= 0 || ss[j5].Ask <= 0 {
				continue
			}
			b := &bks[idx(s.Imbalance)]
			b.n++
			d5 := (ss[j5].Mid - s.Mid) * 100
			b.sum5 += d5
			if d5 > 0 {
				b.up5++
			}
			if j15 != -1 && ss[j15].Mid > 0 && ss[j15].Bid > 0 && ss[j15].Ask > 0 {
				b.sum15 += (ss[j15].Mid - s.Mid) * 100
			}
		}
	}
	var out []ImbalanceBucket
	for i, name := range names {
		b := bks[i]
		if b.n == 0 {
			continue
		}
		upFrac := float64(b.up5) / float64(b.n)
		hit := upFrac
		if i < 2 {
			hit = 1 - upFrac
		}
		out = append(out, ImbalanceBucket{Bucket: name, N: b.n, Next5sMean: b.sum5 / float64(b.n), Next5sUpFrac: upFrac, Next15sMean: b.sum15 / float64(b.n), DirectionHitRate: hit})
	}
	return out
}

func convergence(inWindow []SampleRow, markets []MarketRow, res map[string]string) []ConvergenceStat {
	bySlug := map[string]MarketRow{}
	for _, m := range markets {
		bySlug[m.Slug] = m
	}
	type bacc struct {
		n, above, below, strad, oneSided, two int
		mid, absErr, absMid50                 float64
		decisive, extreme                     int
		slugs                                 map[string]bool
	}
	names := []string{"0-10s", "10-30s", "30-60s", "60-120s", "120-300s", "300s+"}
	bks := map[string]*bacc{}
	for _, n := range names {
		bks[n] = &bacc{slugs: map[string]bool{}}
	}
	for _, s := range inWindow {
		m := bySlug[s.Slug]
		w, ok := res[s.Slug]
		if !ok {
			continue
		}
		outc := 0.0
		if w == "Up" {
			outc = 1
		}
		tte := float64(m.EndUnix*1000-s.TS) / 1000
		if tte < 0 {
			continue
		}
		name := "300s+"
		switch {
		case tte < 10:
			name = "0-10s"
		case tte < 30:
			name = "10-30s"
		case tte < 60:
			name = "30-60s"
		case tte < 120:
			name = "60-120s"
		case tte < 300:
			name = "120-300s"
		}
		b := bks[name]
		b.n++
		b.slugs[s.Slug] = true
		// Indicative price: mid when two-sided; the remaining touch when the
		// book is one-sided (common in the final seconds). This captures the
		// actual convergence rather than dropping the decisive samples.
		price := 0.0
		if s.Bid > 0 && s.Ask > 0 {
			price = s.Mid
		} else if s.Bid > 0 {
			price = s.Bid
		} else if s.Ask > 0 {
			price = s.Ask
		} else {
			continue
		}
		if s.Bid <= 0 || s.Ask <= 0 {
			b.oneSided++
		} else {
			b.two++
			if s.Bid > 0.5 && s.Ask > 0.5 {
				b.above++
			} else if s.Bid < 0.5 && s.Ask < 0.5 {
				b.below++
			} else {
				b.strad++
			}
		}
		b.mid += price
		b.absErr += math.Abs(price - outc)
		b.absMid50 += math.Abs(price - 0.5)
		if price > 0.9 || price < 0.1 {
			b.decisive++
		}
		if price > 0.99 || price < 0.01 {
			b.extreme++
		}
	}
	var out []ConvergenceStat
	for _, name := range names {
		b := bks[name]
		if b.n == 0 {
			continue
		}
		two := b.two
		if two == 0 {
			two = 1 // avoid division by zero; two-sided fracs then 0
		}
		out = append(out, ConvergenceStat{Bucket: name, Samples: b.n, TwoSidedSamples: b.two, Markets: len(b.slugs),
			MidMean: b.mid / float64(b.n), MeanAbsMidOutcome: b.absErr / float64(b.n), MeanAbsMidMinus50: b.absMid50 / float64(b.n),
			FracDecisive: float64(b.decisive) / float64(b.n), FracExtreme: float64(b.extreme) / float64(b.n),
			FracBothAbove50: float64(b.above) / float64(two), FracBothBelow50: float64(b.below) / float64(two), FracStraddle50: float64(b.strad) / float64(two),
			FracOneSided: float64(b.oneSided) / float64(b.n)})
	}
	return out
}

func upSpace(t WSTradeRow) (price float64, aggressor string) {
	if t.Outcome == "Up" {
		return t.Price, strings.ToUpper(t.Side)
	}
	return 1 - t.Price, flipSide(t.Side)
}

func flipSide(side string) string {
	if strings.EqualFold(side, "BUY") {
		return "SELL"
	}
	return "BUY"
}

func queueModel(inWindow []SampleRow, tradesBySlug map[string][]WSTradeRow, mk map[string]MarketRow) []QueueStats {
	// Convert trades to Up-space once per slug.
	type tr struct {
		tsMs    int64
		price   float64
		size    float64
		aggress string
	}
	trBySlug := map[string][]tr{}
	for slug, ts := range tradesBySlug {
		arr := make([]tr, 0, len(ts))
		for _, t := range ts {
			p, a := upSpace(t)
			arr = append(arr, tr{tsMs: t.TS, price: p, size: t.Size, aggress: a})
		}
		sort.Slice(arr, func(i, j int) bool { return arr[i].tsMs < arr[j].tsMs })
		trBySlug[slug] = arr
	}
	type sideAcc struct {
		n                              int
		queueAhead, vol30              []float64
		cleared5, cleared15, cleared30 int
		fill10Any30                    int
		fill10Sum30                    float64
	}
	bid := &sideAcc{}
	ask := &sideAcc{}
	// sample every 5th second (sample index step 5) to bound work
	for slug, ss := range groupSamples(inWindow) {
		m := mk[slug]
		ts := trBySlug[slug]
		for i := 0; i < len(ss); i += 5 {
			s := ss[i]
			if s.TS < m.StartUnix*1000 || s.TS >= m.EndUnix*1000 {
				continue
			}
			processSide := func(a *sideAcc, side string, q float64) {
				if q <= 0 {
					return
				}
				var cum5, cum15, cum30 float64
				// find first trade >= s.TS
				j := sort.Search(len(ts), func(k int) bool { return ts[k].tsMs >= s.TS })
				for k := j; k < len(ts); k++ {
					d := ts[k].tsMs - s.TS
					if d > 30000 {
						break
					}
					if ts[k].aggress != side {
						continue
					}
					// count only prints at or through our quote
					if side == "SELL" && ts[k].price > s.Bid+0.0011 {
						continue
					}
					if side == "BUY" && ts[k].price < s.Ask-0.0011 {
						continue
					}
					if d <= 5000 {
						cum5 += ts[k].size
					}
					if d <= 15000 {
						cum15 += ts[k].size
					}
					cum30 += ts[k].size
				}
				a.n++
				a.queueAhead = append(a.queueAhead, q)
				a.vol30 = append(a.vol30, cum30)
				if cum5 > q {
					a.cleared5++
				}
				if cum15 > q {
					a.cleared15++
				}
				if cum30 > q {
					a.cleared30++
				}
				fill := math.Min(10, math.Max(0, cum30-q))
				if fill > 0 {
					a.fill10Any30++
				}
				a.fill10Sum30 += fill
			}
			processSide(bid, "SELL", s.BidSz)
			processSide(ask, "BUY", s.AskSz)
		}
	}
	mkStat := func(side string, a *sideAcc) QueueStats {
		if a.n == 0 {
			return QueueStats{Side: side}
		}
		n := float64(a.n)
		return QueueStats{Side: side, Samples: a.n, QueueAheadMedian: median(a.queueAhead), Volume30sMedian: median(a.vol30),
			QueueCleared5sFrac: float64(a.cleared5) / n, QueueCleared15sFrac: float64(a.cleared15) / n, QueueCleared30sFrac: float64(a.cleared30) / n,
			Fill10Any30sFrac: float64(a.fill10Any30) / n, Fill10MeanShares30s: a.fill10Sum30 / n}
	}
	return []QueueStats{mkStat("bid", bid), mkStat("ask", ask)}
}

func groupSamples(in []SampleRow) map[string][]SampleRow {
	out := map[string][]SampleRow{}
	for _, s := range in {
		out[s.Slug] = append(out[s.Slug], s)
	}
	for k := range out {
		sort.Slice(out[k], func(i, j int) bool { return out[k][i].TS < out[k][j].TS })
	}
	return out
}

func feeEconomics(trades []WSTradeRow, mk map[string]MarketRow) ([]FeeBucket, map[string]any) {
	names := []string{"0.00-0.10", "0.10-0.25", "0.25-0.40", "0.40-0.60", "0.60-0.75", "0.75-0.90", "0.90-1.00"}
	type acc struct {
		trades      int
		shares, usd float64
		fee         float64
		reb3, reb15 float64
	}
	bks := make([]acc, len(names))
	idx := func(p float64) int {
		switch {
		case p < 0.10:
			return 0
		case p < 0.25:
			return 1
		case p < 0.40:
			return 2
		case p <= 0.60:
			return 3
		case p < 0.75:
			return 4
		case p < 0.90:
			return 5
		default:
			return 6
		}
	}
	totalFee, totalShares, totalUSD := 0.0, 0.0, 0.0
	for _, t := range trades {
		m := mk[t.Slug]
		fee := t.Size * m.FeeRate * t.Price * (1 - t.Price)
		usd := t.Price * t.Size
		i := idx(t.Price)
		bks[i].trades++
		bks[i].shares += t.Size
		bks[i].usd += usd
		bks[i].fee += fee
		bks[i].reb3 += fee * 0.03
		bks[i].reb15 += fee * 0.15
		totalFee += fee
		totalShares += t.Size
		totalUSD += usd
	}
	var out []FeeBucket
	for i, name := range names {
		b := bks[i]
		if b.trades == 0 {
			continue
		}
		fb := FeeBucket{PriceBucket: name, Trades: b.trades, Shares: b.shares, USD: b.usd, TakerFeeUSD: b.fee}
		if b.shares > 0 {
			fb.FeePerShare = b.fee / b.shares
			fb.MakerRebate3pctPerShare = b.reb3 / b.shares
			fb.MakerRebate15pctPerShare = b.reb15 / b.shares
		}
		if b.usd > 0 {
			fb.FeePerDollar = b.fee / b.usd
		}
		out = append(out, fb)
	}
	totals := map[string]any{
		"trades": len(trades), "shares": totalShares, "usd": totalUSD, "taker_fee_usd": totalFee,
		"fee_per_share": safeDiv(totalFee, totalShares), "fee_per_dollar": safeDiv(totalFee, totalUSD),
		"maker_rebate_tier1_3pct_usd": totalFee * 0.03, "maker_rebate_tier4_15pct_usd": totalFee * 0.15,
	}
	return out, totals
}

func safeDiv(a, b float64) float64 {
	if b == 0 {
		return 0
	}
	return a / b
}

func walletSummary(db *sql.DB, wallet string, mk map[string]MarketRow, wsTrades []WSTradeRow) *WalletSummary {
	ws := &WalletSummary{Wallet: wallet, ActivityCounts: map[string]int{}, TradeSides: map[string]int{}, TradeOutcomes: map[string]int{}}
	rows, err := db.Query(`SELECT ts,type,COALESCE(slug,''),COALESCE(outcome,''),COALESCE(side,''),COALESCE(price,0),COALESCE(size,0),COALESCE(usdc_size,0) FROM wallet_activity WHERE wallet=? ORDER BY ts`, wallet)
	if err != nil {
		return ws
	}
	defer rows.Close()
	var tradeSizes, tradeUSD, tradePrices, splitUSD []float64
	tradedMarket := map[string]bool{}
	walletWindowTrades, walletWindowShares := 0, 0.0
	for rows.Next() {
		var ts int64
		var typ, slug, outcome, side string
		var price, size, usdc float64
		if rows.Scan(&ts, &typ, &slug, &outcome, &side, &price, &size, &usdc) != nil {
			continue
		}
		if _, ok := mk[slug]; !ok {
			continue
		}
		ws.ActivityCounts[typ]++
		switch typ {
		case "TRADE":
			m := mk[slug]
			if ts < m.StartUnix || ts > m.EndUnix {
				continue
			}
			ws.TradeCount++
			ws.TradeShares += size
			walletWindowTrades++
			walletWindowShares += size
			ws.TradeUSD += usdc
			tradeSizes = append(tradeSizes, size)
			tradeUSD = append(tradeUSD, usdc)
			tradePrices = append(tradePrices, price)
			ws.TradeSides[side]++
			ws.TradeOutcomes[outcome]++
			if slug != "" {
				tradedMarket[slug] = true
			}
			if m, ok := mk[slug]; ok {
				ws.FeeEstimateUSD += size * m.FeeRate * price * (1 - price)
			}
		case "SPLIT":
			ws.SplitCount++
			ws.SplitUSD += usdc
			splitUSD = append(splitUSD, usdc)
		case "REDEEM":
			ws.RedeemCount++
			ws.RedeemShares += size
		}
	}
	ws.TradeMedShares = median(tradeSizes)
	ws.TradeMedUSD = median(tradeUSD)
	ws.TradePriceMedian = median(tradePrices)
	ws.TradePriceMean = mean(tradePrices)
	ws.TradePriceP10 = percentile(tradePrices, 0.10)
	ws.TradePriceP90 = percentile(tradePrices, 0.90)
	if len(tradePrices) > 0 {
		n := 0
		for _, p := range tradePrices {
			if p <= 0.05 || p >= 0.95 {
				n++
			}
		}
		ws.TradeExtremeFrac = float64(n) / float64(len(tradePrices))
	}
	ws.SplitMedUSD = median(splitUSD)
	ws.MarketsTraded = len(tradedMarket)
	totalWS, totalShares := 0, 0.0
	for _, t := range wsTrades {
		m, ok := mk[t.Slug]
		if !ok || t.TS < m.StartUnix*1000 || t.TS > m.EndUnix*1000 {
			continue
		}
		totalWS++
		totalShares += t.Size
	}
	if totalWS > 0 {
		ws.ShareOfMarketTrades = float64(walletWindowTrades) / float64(totalWS)
		ws.ShareOfMarketVolume = safeDiv(walletWindowShares, totalShares)
	}
	return ws
}
