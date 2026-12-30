package pmstudy

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
)

// SimSample is one order-book observation on the replay clock (local receive
// time of the 1s-grid snapshot). TopBids/TopAsks keep up to five levels.
type SimSample struct {
	TS               int64
	Bid, BidSz       float64
	Ask, AskSz       float64
	Mid              float64
	TopBids, TopAsks []Level
}

// SimTrade is one exchange trade print converted to Up-token space:
// Agg is the taker's side in Up space ("BUY" lifts Up asks, "SELL" hits Up
// bids), Price is the Up-space trade price, TS is exchange-local receive ms.
type SimTrade struct {
	TS    int64
	Agg   string
	Price float64
	Size  float64
}

// ReplayMarket is one captured window ready for simulation.
type ReplayMarket struct {
	Slug            string
	Asset, DurLabel string
	DurationSec     int
	StartUnix       int64
	EndUnix         int64
	StartMS, EndMS  int64
	Tick            float64
	MinOrder        float64
	FeeRate         float64
	FeeExponent     float64
	Winner          string // "Up" | "Down" | ""
	Samples         []SimSample
	Trades          []SimTrade
}

// LoadReplayMarkets builds replay streams from the normalized SQLite database.
// It only keeps windows that completed through expiry and have a recorded
// resolution (winner), so PnL includes real settlement.
func LoadReplayMarkets(dbPath string) ([]*ReplayMarket, error) {
	db, err := OpenDB(dbPath)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT m.slug,m.asset,m.dur_label,m.duration_s,m.start_unix,m.end_unix,m.tick_size,m.min_order,m.fee_rate,m.fee_exponent,
		COALESCE(r.winner,m.winner,'') FROM markets m LEFT JOIN resolutions r ON r.slug=m.slug
		WHERE COALESCE(m.raw_first_ms,0)>0 AND COALESCE(m.raw_first_ms,0)<=m.start_unix*1000+3000
		  AND COALESCE(m.raw_last_ms,0)>=m.end_unix*1000-1500
		ORDER BY m.start_unix`)
	if err != nil {
		return nil, err
	}
	var out []*ReplayMarket
	bySlug := map[string]*ReplayMarket{}
	for rows.Next() {
		var m ReplayMarket
		var tick, minOrder, fr, fe float64
		if err := rows.Scan(&m.Slug, &m.Asset, &m.DurLabel, &m.DurationSec, &m.StartUnix, &m.EndUnix, &tick, &minOrder, &fr, &fe, &m.Winner); err != nil {
			rows.Close()
			return nil, err
		}
		if m.Winner != "Up" && m.Winner != "Down" {
			continue // no resolution yet
		}
		if tick <= 0 {
			tick = 0.01
		}
		if minOrder <= 0 {
			minOrder = 5
		}
		if fe <= 0 {
			fe = 1
		}
		m.Tick, m.MinOrder, m.FeeRate, m.FeeExponent = tick, minOrder, fr, fe
		m.StartMS, m.EndMS = m.StartUnix*1000, m.EndUnix*1000
		out = append(out, &m)
		bySlug[m.Slug] = &m
	}
	rows.Close()
	if len(out) == 0 {
		return nil, nil
	}
	// Samples
	srows, err := db.Query(`SELECT slug,ts_ms,COALESCE(exch_ts_ms,ts_ms),bid,bid_size,ask,ask_size,COALESCE(top_bids,'[]'),COALESCE(top_asks,'[]')
		FROM book_samples ORDER BY slug,ts_ms`)
	if err != nil {
		return nil, err
	}
	for srows.Next() {
		var slug string
		var ts, exch int64
		var bid, bsz, ask, asz float64
		var tb, ta string
		if err := srows.Scan(&slug, &ts, &exch, &bid, &bsz, &ask, &asz, &tb, &ta); err != nil {
			srows.Close()
			return nil, err
		}
		m := bySlug[slug]
		if m == nil || ts < m.StartMS-2000 || ts > m.EndMS+3000 {
			continue
		}
		mid := 0.0
		if bid > 0 && ask > 0 {
			mid = (bid + ask) / 2
		}
		s := SimSample{TS: ts, Bid: bid, BidSz: bsz, Ask: ask, AskSz: asz, Mid: mid}
		s.TopBids = decodeLevels(tb)
		s.TopAsks = decodeLevels(ta)
		m.Samples = append(m.Samples, s)
	}
	srows.Close()
	for _, m := range out {
		sort.Slice(m.Samples, func(i, j int) bool { return m.Samples[i].TS < m.Samples[j].TS })
	}
	// Trades: raw WS fills in received-time order (ts_recv_ms); convert to
	// Up-space aggressor.
	trows, err := db.Query(`SELECT slug,COALESCE(outcome,''),COALESCE(side,''),price,size,COALESCE(ts_recv_ms,ts_exchange_ms)
		FROM trades_ws ORDER BY slug,ts_recv_ms,id`)
	if err != nil {
		return nil, err
	}
	for trows.Next() {
		var slug, outcome, side string
		var price, size float64
		var ts int64
		if err := trows.Scan(&slug, &outcome, &side, &price, &size, &ts); err != nil {
			trows.Close()
			return nil, err
		}
		m := bySlug[slug]
		if m == nil || ts < m.StartMS || ts > m.EndMS {
			continue
		}
		up := price
		agg := strings.ToUpper(side)
		if outcome == "Down" {
			up = 1 - price
			if agg == "BUY" {
				agg = "SELL"
			} else if agg == "SELL" {
				agg = "BUY"
			}
		}
		if up <= 0 || up >= 1 || size <= 0 {
			continue
		}
		m.Trades = append(m.Trades, SimTrade{TS: ts, Agg: agg, Price: up, Size: size})
	}
	trows.Close()
	for _, m := range out {
		sort.Slice(m.Trades, func(i, j int) bool { return m.Trades[i].TS < m.Trades[j].TS })
	}
	return out, nil
}

func decodeLevels(s string) []Level {
	if s == "" || s == "[]" || s == "null" {
		return nil
	}
	var lv []struct {
		P float64 `json:"p"`
		S float64 `json:"s"`
	}
	if json.Unmarshal([]byte(s), &lv) != nil {
		return nil
	}
	out := make([]Level, 0, len(lv))
	for _, l := range lv {
		out = append(out, Level{Price: l.P, Size: l.S})
	}
	return out
}

// SimConfig is one Hummingbot-PMM-style parameter set plus venue assumptions.
type SimConfig struct {
	CapitalUSD          float64 `json:"capital_usd"`
	OrderSizeShares     float64 `json:"order_size_shares"`
	OrderLevels         int     `json:"order_levels"`
	LevelSpacingCents   float64 `json:"level_spacing_cents"`
	BidSpreadCents      float64 `json:"bid_spread_cents"`
	AskSpreadCents      float64 `json:"ask_spread_cents"`
	RefreshSec          float64 `json:"order_refresh_time_sec"`
	InventorySkewCents  float64 `json:"inventory_skew_cents"`
	MaxInventoryShares  float64 `json:"max_inventory_shares"`
	MakerTierRate       float64 `json:"maker_tier_rebate_rate"`
	OrderLatencyMs      int64   `json:"order_latency_ms"`
	CancelLatencyMs     int64   `json:"cancel_latency_ms"`
	StopBeforeEndSec    float64 `json:"stop_before_end_sec"`
	SettlementLagSec    float64 `json:"settlement_lag_sec"`
	SplitMergeFeeUSD    float64 `json:"split_merge_fee_usd"`
	RedeemFeeUSD        float64 `json:"redeem_fee_usd"`
	MaxSpreadCentsQuote float64 `json:"max_spread_cents_to_quote"`
	MinPrice            float64 `json:"min_quote_price"`
	MaxPrice            float64 `json:"max_quote_price"`
	AutoMerge           bool    `json:"auto_merge"`
}

// DefaultSimConfig is a neutral, conservative starting parameter set.
func DefaultSimConfig() SimConfig {
	return SimConfig{
		CapitalUSD: 200, OrderSizeShares: 10, OrderLevels: 1, LevelSpacingCents: 1,
		BidSpreadCents: 0.5, AskSpreadCents: 0.5, RefreshSec: 5,
		InventorySkewCents: 0.5, MaxInventoryShares: 100, MakerTierRate: 0,
		OrderLatencyMs: 150, CancelLatencyMs: 150, StopBeforeEndSec: 0,
		SettlementLagSec: 60, SplitMergeFeeUSD: 0.002, RedeemFeeUSD: 0.001,
		MaxSpreadCentsQuote: 10, MinPrice: 0.01, MaxPrice: 0.99, AutoMerge: true,
	}
}

type simOrder struct {
	side        string // BID or ASK
	price       float64
	remaining   float64
	queueAhead  float64
	activeFrom  int64
	activeUntil int64
	placedAt    int64
	filled      float64
}

type SimFill struct {
	Slug          string
	TS            int64
	Side          string
	Price         float64
	Size          float64
	MidAtFill     float64
	ImmediateEdge float64
	Markout1s     float64
	Markout5s     float64
	Markout30s    float64
	MarkoutEnd    float64
}

type MarketSimResult struct {
	Slug                string    `json:"slug"`
	Asset               string    `json:"asset"`
	DurLabel            string    `json:"dur_label"`
	StartUnix           int64     `json:"start_unix"`
	Winner              string    `json:"winner"`
	CapitalUSD          float64   `json:"capital_usd"`
	NetPnL              float64   `json:"net_pnl_usd"`
	Return              float64   `json:"return_on_sleeve"`
	Fills               int       `json:"fills"`
	BidFills            int       `json:"bid_fills"`
	AskFills            int       `json:"ask_fills"`
	FillShares          float64   `json:"fill_shares"`
	RebatesUSD          float64   `json:"rebates_usd"`
	OpsCostUSD          float64   `json:"ops_cost_usd"`
	SplitOps            int       `json:"split_ops"`
	MergeOps            int       `json:"merge_ops"`
	MaxDrawdownUSD      float64   `json:"max_drawdown_usd"`
	MaxDrawdownPct      float64   `json:"max_drawdown_pct"`
	PeakDeployedUSD     float64   `json:"peak_deployed_usd"`
	MaxAbsNetShares     float64   `json:"max_abs_inventory_shares"`
	EndNetShares        float64   `json:"end_net_inventory_shares"`
	AvgAbsNetShares     float64   `json:"avg_abs_inventory_shares"`
	ObservedTakerShares float64   `json:"observed_taker_shares"`
	Participation       float64   `json:"fill_share_of_taker_volume"`
	Markout1sCents      float64   `json:"mean_markout_1s_cents"`
	Markout5sCents      float64   `json:"mean_markout_5s_cents"`
	Markout30sCents     float64   `json:"mean_markout_30s_cents"`
	MarkoutEndCents     float64   `json:"mean_markout_end_cents"`
	ImmediateEdgeCents  float64   `json:"mean_immediate_edge_vs_mid_cents"`
	Drift1sCents        float64   `json:"mean_post_fill_drift_1s_cents"`
	Drift5sCents        float64   `json:"mean_post_fill_drift_5s_cents"`
	Drift30sCents       float64   `json:"mean_post_fill_drift_30s_cents"`
	APRSleeve           float64   `json:"apr_on_sleeve_cash"`
	EquityCurve         []float64 `json:"-"`
	FillsDetail         []SimFill `json:"-"`
}

// SimulateMarket runs one deterministic replay over one market window.
func SimulateMarket(m *ReplayMarket, cfg SimConfig) MarketSimResult {
	res := MarketSimResult{Slug: m.Slug, Asset: m.Asset, DurLabel: m.DurLabel, StartUnix: m.StartUnix, Winner: m.Winner, CapitalUSD: cfg.CapitalUSD}
	for _, t := range m.Trades {
		res.ObservedTakerShares += t.Size
	}
	if cfg.OrderLevels <= 0 {
		cfg.OrderLevels = 1
	}
	if cfg.RefreshSec <= 0 {
		cfg.RefreshSec = 5
	}
	if cfg.OrderSizeShares <= 0 {
		cfg.OrderSizeShares = 10
	}
	if cfg.CapitalUSD <= 0 {
		cfg.CapitalUSD = 1000
	}
	cash := cfg.CapitalUSD
	upTokens, downTokens := 0.0, 0.0
	rebates := 0.0
	opsCost := 0.0
	var live []*simOrder
	equityPeak := cfg.CapitalUSD
	maxDD := 0.0
	var eqCurve []float64
	maxAbsInv := 0.0
	absInvSum := 0.0
	invSteps := 0
	peakDeployed := 0.0
	var fills []SimFill

	// sample cursor: latest sample with TS <= t
	sampleAt := func(t int64) *SimSample {
		i := sort.Search(len(m.Samples), func(k int) bool { return m.Samples[k].TS > t }) - 1
		if i < 0 {
			return nil
		}
		return &m.Samples[i]
	}
	equity := func(t int64) float64 {
		s := sampleAt(t)
		mid := 0.0
		if s != nil && s.Mid > 0 {
			mid = s.Mid
		} else {
			mid = 0.5
		}
		return cash + upTokens*mid + downTokens*(1-mid) + rebates - opsCost*0 // opsCost already paid from cash
	}
	markEquity := func(t int64) {
		e := equity(t)
		if e > equityPeak {
			equityPeak = e
		}
		dd := equityPeak - e
		if dd > maxDD {
			maxDD = dd
		}
		eqCurve = append(eqCurve, e)
		inv := upTokens - downTokens
		if math.Abs(inv) > maxAbsInv {
			maxAbsInv = math.Abs(inv)
		}
		absInvSum += math.Abs(inv)
		invSteps++
		deployed := (cfg.CapitalUSD - cash) + upTokens*midSafe(sampleAt(t)) + downTokens*(1-midSafe(sampleAt(t)))
		if deployed > peakDeployed {
			peakDeployed = deployed
		}
	}
	cancelAll := func(t int64) {
		until := t + cfg.CancelLatencyMs
		for _, o := range live {
			if o.activeUntil == 0 || o.activeUntil > until {
				o.activeUntil = until
			}
		}
	}
	// levelSize returns resting size at a price from a sample's top levels.
	levelSize := func(s *SimSample, bidSide bool, price float64) float64 {
		if s == nil {
			return 0
		}
		if bidSide {
			if math.Abs(price-s.Bid) < m.Tick/2 {
				return s.BidSz
			}
			for _, l := range s.TopBids {
				if math.Abs(price-l.Price) < m.Tick/2 {
					return l.Size
				}
			}
			return 0
		}
		if math.Abs(price-s.Ask) < m.Tick/2 {
			return s.AskSz
		}
		for _, l := range s.TopAsks {
			if math.Abs(price-l.Price) < m.Tick/2 {
				return l.Size
			}
		}
		return 0
	}
	tradeIdx := 0
	processTrades := func(from, to int64) {
		for tradeIdx < len(m.Trades) && m.Trades[tradeIdx].TS < from {
			tradeIdx++
		}
		for tradeIdx < len(m.Trades) && m.Trades[tradeIdx].TS <= to {
			tr := m.Trades[tradeIdx]
			tradeIdx++
			// Eligible live orders, price-priority.
			var eligible []*simOrder
			for _, o := range live {
				if o.remaining <= 1e-9 {
					continue
				}
				if tr.TS < o.activeFrom {
					continue
				}
				if o.activeUntil != 0 && tr.TS >= o.activeUntil {
					continue
				}
				if o.side == "BID" && tr.Agg == "SELL" && tr.Price <= o.price+m.Tick/2 {
					eligible = append(eligible, o)
				} else if o.side == "ASK" && tr.Agg == "BUY" && tr.Price >= o.price-m.Tick/2 {
					eligible = append(eligible, o)
				}
			}
			if len(eligible) == 0 {
				continue
			}
			sort.SliceStable(eligible, func(i, j int) bool {
				if eligible[i].side != eligible[j].side {
					return eligible[i].side == "BID"
				}
				if eligible[i].side == "BID" {
					if eligible[i].price != eligible[j].price {
						return eligible[i].price > eligible[j].price
					}
				} else {
					if eligible[i].price != eligible[j].price {
						return eligible[i].price < eligible[j].price
					}
				}
				return eligible[i].placedAt < eligible[j].placedAt
			})
			rem := tr.Size
			smp := sampleAt(tr.TS)
			mid := 0.0
			if smp != nil && smp.Mid > 0 {
				mid = smp.Mid
			}
			for _, o := range eligible {
				if rem <= 1e-9 || o.remaining <= 1e-9 {
					continue
				}
				if o.queueAhead > 0 {
					take := math.Min(rem, o.queueAhead)
					o.queueAhead -= take
					rem -= take
				}
				if o.queueAhead > 1e-9 || rem <= 1e-9 {
					continue
				}
				fill := math.Min(rem, o.remaining)
				if fill <= 1e-9 {
					continue
				}
				if o.side == "BID" {
					cost := fill * o.price
					if cost > cash+1e-9 {
						fill = cash / o.price
						if fill <= 1e-9 {
							continue
						}
						cost = fill * o.price
					}
					cash -= cost
					upTokens += fill
					rebates += fill * m.FeeRate * o.price * (1 - o.price) * cfg.MakerTierRate
					res.BidFills++
				} else {
					fill = math.Min(fill, upTokens)
					if fill <= 1e-9 {
						continue
					}
					upTokens -= fill
					cash += fill * o.price
					rebates += fill * m.FeeRate * o.price * (1 - o.price) * cfg.MakerTierRate
					res.AskFills++
				}
				o.remaining -= fill
				o.filled += fill
				rem -= fill
				res.Fills++
				res.FillShares += fill
				// markouts
				point := func(dt int64) float64 {
					s := sampleAt(tr.TS + dt)
					if s != nil && s.Mid > 0 {
						return s.Mid
					}
					return mid
				}
				endVal := 0.0
				if m.Winner == "Up" {
					endVal = 1
				}
				mk := func(future float64) float64 {
					if o.side == "BID" {
						return (future - o.price) * 100
					}
					return (o.price - future) * 100
				}
				imm := (mid - o.price) * 100
				if o.side == "ASK" {
					imm = (o.price - mid) * 100
				}
				fills = append(fills, SimFill{Slug: m.Slug, TS: tr.TS, Side: o.side, Price: o.price, Size: fill, MidAtFill: mid, ImmediateEdge: imm,
					Markout1s: mk(point(1000)), Markout5s: mk(point(5000)), Markout30s: mk(point(30000)), MarkoutEnd: mk(endVal)})
			}
		}
	}

	// Book sample cursor and decision loop.
	stopAt := m.EndMS - int64(cfg.StopBeforeEndSec*1000)
	if stopAt < m.StartMS {
		stopAt = m.StartMS
	}
	refreshMs := int64(cfg.RefreshSec * 1000)
	if refreshMs < 1000 {
		refreshMs = 1000
	}
	var decisions []int64
	for t := m.StartMS; t < stopAt; t += refreshMs {
		decisions = append(decisions, t)
	}
	for i, t := range decisions {
		smp := sampleAt(t)
		if smp == nil {
			continue
		}
		// Cancel previous quotes (effective after cancel latency).
		cancelAll(t)
		// Determine live inventory.
		inv := upTokens - downTokens
		// Desired quotes.
		var newOrders []*simOrder
		if smp.Bid > 0 && smp.Ask > 0 && smp.Mid > 0 {
			spreadC := (smp.Ask - smp.Bid) * 100
			if cfg.MaxSpreadCentsQuote <= 0 || spreadC <= cfg.MaxSpreadCentsQuote+1e-9 {
				fair := smp.Mid
				skew := 0.0
				if cfg.MaxInventoryShares > 0 {
					ratio := inv / cfg.MaxInventoryShares
					if ratio > 1 {
						ratio = 1
					} else if ratio < -1 {
						ratio = -1
					}
					skew = -ratio * cfg.InventorySkewCents / 100
				}
				baseBid := fair - cfg.BidSpreadCents/100 + skew
				baseAsk := fair + cfg.AskSpreadCents/100 + skew
				bidEnabled := !(cfg.MaxInventoryShares > 0 && inv >= cfg.MaxInventoryShares-1e-9)
				askEnabled := !(cfg.MaxInventoryShares > 0 && inv <= -cfg.MaxInventoryShares+1e-9)
				roomBid := math.Inf(1)
				roomAsk := math.Inf(1)
				if cfg.MaxInventoryShares > 0 {
					roomBid = math.Max(0, cfg.MaxInventoryShares-inv)
					roomAsk = math.Max(0, inv+cfg.MaxInventoryShares)
				}
				// Build per-level intents with tick rounding and post-only clamps.
				bidQty := map[int64]float64{}
				askQty := map[int64]float64{}
				for lvl := 0; lvl < cfg.OrderLevels; lvl++ {
					off := float64(lvl) * cfg.LevelSpacingCents / 100
					if bidEnabled {
						p := floorTick(baseBid-off, m.Tick)
						if p >= smp.Ask-m.Tick/2+1e-12 {
							p = floorTick(smp.Ask-m.Tick, m.Tick)
						}
						if p >= cfg.MinPrice-1e-9 && p < 1 {
							sz := cfg.OrderSizeShares
							if sz > roomBid {
								sz = roomBid
							}
							if sz >= m.MinOrder-1e-9 {
								bidQty[priceMicro(p)] += sz
								roomBid -= sz
							}
						}
					}
					if askEnabled {
						p := ceilTick(baseAsk+off, m.Tick)
						if p <= smp.Bid+m.Tick/2-1e-12 {
							p = ceilTick(smp.Bid+m.Tick, m.Tick)
						}
						if p <= cfg.MaxPrice+1e-9 && p > 0 {
							sz := cfg.OrderSizeShares
							if sz > roomAsk {
								sz = roomAsk
							}
							if sz >= m.MinOrder-1e-9 {
								askQty[priceMicro(p)] += sz
								roomAsk -= sz
							}
						}
					}
				}
				// Reservations for old quotes still cancellable after latency.
				reservedAskOld := 0.0
				reservedBidOld := 0.0
				for _, o := range live {
					if o.remaining <= 1e-9 {
						continue
					}
					if o.activeUntil == 0 || o.activeUntil > t {
						if o.side == "ASK" {
							reservedAskOld += o.remaining
						} else {
							reservedBidOld += o.remaining * o.price
						}
					}
				}
				// Inventory operations: merge excess complete sets, then split
				// to cover ask inventory.
				totalNewAsk := 0.0
				for _, q := range askQty {
					totalNewAsk += q
				}
				totalNewBidCost := 0.0
				for p, q := range bidQty {
					totalNewBidCost += microPrice(p) * q
				}
				needUp := totalNewAsk + reservedAskOld
				if cfg.AutoMerge {
					if upTokens > needUp && downTokens > 0 {
						m := math.Min(upTokens-needUp, downTokens)
						if m > 1e-9 {
							cash += m
							upTokens -= m
							downTokens -= m
							opsCost += cfg.SplitMergeFeeUSD
							cash -= cfg.SplitMergeFeeUSD
							res.MergeOps++
						}
					}
				}
				if upTokens < needUp {
					need := needUp - upTokens
					// Cash available after old bid reserve; keep a small buffer.
					avail := cash - reservedBidOld
					maxSplit := math.Floor(math.Max(0, avail))
					doSplit := math.Min(need, maxSplit)
					if doSplit > 1e-9 {
						cash -= doSplit
						upTokens += doSplit
						downTokens += doSplit
						opsCost += cfg.SplitMergeFeeUSD
						cash -= cfg.SplitMergeFeeUSD
						res.SplitOps++
					}
					// If we could not cover all asks, scale ask sizes down.
					short := needUp - upTokens
					if short > 1e-9 && totalNewAsk > 0 {
						// Remove ask intents from worst price upward until covered.
						keys := sortedKeysDesc(askQty)
						for _, p := range keys {
							if short <= 1e-9 {
								break
							}
							q := askQty[p]
							cut := math.Min(q, short)
							if cut >= q-1e-9 {
								delete(askQty, p)
								short -= q
							} else {
								askQty[p] = q - cut
								short -= cut
							}
						}
						totalNewAsk = 0
						for _, q := range askQty {
							totalNewAsk += q
						}
					}
				}
				// Recompute bid affordability after splits/merges.
				totalNewBidCost = 0
				for p, q := range bidQty {
					totalNewBidCost += microPrice(p) * q
				}
				availCash := cash - reservedBidOld
				if totalNewBidCost > availCash && totalNewBidCost > 0 {
					scale := math.Max(0, availCash) / totalNewBidCost
					for p, q := range bidQty {
						q = q * scale
						if q < m.MinOrder-1e-9 {
							delete(bidQty, p)
						} else {
							bidQty[p] = q
						}
					}
				}
				// Build order objects; queue ahead is observed size at level.
				activeFrom := t + cfg.OrderLatencyMs
				smpActive := sampleAt(activeFrom)
				for p, q := range bidQty {
					price := microPrice(p)
					if q <= 1e-9 {
						continue
					}
					newOrders = append(newOrders, &simOrder{side: "BID", price: price, remaining: q,
						queueAhead: levelSize(smpActive, true, price), activeFrom: activeFrom, placedAt: t})
				}
				for p, q := range askQty {
					price := microPrice(p)
					if q <= 1e-9 {
						continue
					}
					newOrders = append(newOrders, &simOrder{side: "ASK", price: price, remaining: q,
						queueAhead: levelSize(smpActive, false, price), activeFrom: activeFrom, placedAt: t})
				}
			}
		}
		// Drop fully filled old orders and keep live.
		kept := live[:0]
		for _, o := range live {
			if o.remaining > 1e-9 && (o.activeUntil == 0 || o.activeUntil > t) {
				kept = append(kept, o)
			}
		}
		live = append(kept, newOrders...)
		markEquity(t)
		nextT := m.EndMS
		if i+1 < len(decisions) {
			nextT = decisions[i+1]
		}
		processTrades(t, nextT)
	}
	// Final segment to end (orders live until cancel latency or end).
	if len(decisions) > 0 {
		processTrades(decisions[len(decisions)-1], m.EndMS)
	} else {
		processTrades(m.StartMS, m.EndMS)
	}
	// At resolution: redeem winning tokens.
	if m.Winner == "Up" {
		cash += upTokens
		upTokens = 0
		downTokens = 0
	} else if m.Winner == "Down" {
		cash += downTokens
		upTokens = 0
		downTokens = 0
	}
	cash -= cfg.RedeemFeeUSD
	opsCost += cfg.RedeemFeeUSD
	cash += rebates // rebates paid daily; credited to sleeve PnL
	rebates = 0
	_ = markEquity
	finalEquity := cash
	res.NetPnL = finalEquity - cfg.CapitalUSD
	res.Return = safeDiv(res.NetPnL, cfg.CapitalUSD)
	res.RebatesUSD = 0
	// recover rebate amount from fills for reporting
	rebateSum := 0.0
	for _, f := range fills {
		rebateSum += f.Size * m.FeeRate * f.Price * (1 - f.Price) * cfg.MakerTierRate
	}
	res.RebatesUSD = rebateSum
	res.OpsCostUSD = opsCost
	res.MaxDrawdownUSD = maxDD
	res.MaxDrawdownPct = safeDiv(maxDD, equityPeak)
	res.PeakDeployedUSD = peakDeployed
	res.MaxAbsNetShares = maxAbsInv
	res.AvgAbsNetShares = safeDiv(absInvSum, float64(invSteps))
	res.EndNetShares = upTokens - downTokens
	res.Participation = safeDiv(res.FillShares, res.ObservedTakerShares)
	res.EquityCurve = eqCurve
	res.FillsDetail = fills
	if len(fills) > 0 {
		var m1, m5, m30, me, imm float64
		for _, f := range fills {
			m1 += f.Markout1s
			m5 += f.Markout5s
			m30 += f.Markout30s
			me += f.MarkoutEnd
			imm += f.ImmediateEdge
		}
		n := float64(len(fills))
		res.Markout1sCents, res.Markout5sCents, res.Markout30sCents, res.MarkoutEndCents = m1/n, m5/n, m30/n, me/n
		res.ImmediateEdgeCents = imm / n
		res.Drift1sCents = res.Markout1sCents - res.ImmediateEdgeCents
		res.Drift5sCents = res.Markout5sCents - res.ImmediateEdgeCents
		res.Drift30sCents = res.Markout30sCents - res.ImmediateEdgeCents
	}
	lockSec := float64(m.EndMS-m.StartMS)/1000 + cfg.SettlementLagSec
	if lockSec > 0 {
		res.APRSleeve = res.Return * (365 * 86400 / lockSec)
	}
	return res
}

func midSafe(s *SimSample) float64 {
	if s == nil || s.Mid <= 0 {
		return 0.5
	}
	return s.Mid
}

func floorTick(p, tick float64) float64 {
	if tick <= 0 {
		tick = 0.01
	}
	return math.Floor((p+1e-9)/tick) * tick
}
func ceilTick(p, tick float64) float64 {
	if tick <= 0 {
		tick = 0.01
	}
	return math.Ceil((p-1e-9)/tick) * tick
}

func sortedKeysDesc(m map[int64]float64) []int64 {
	ks := make([]int64, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Slice(ks, func(i, j int) bool { return ks[i] > ks[j] })
	return ks
}

// AggregateSim aggregates per-market simulations.
type AggregateSim struct {
	Config             SimConfig           `json:"config"`
	Markets            int                 `json:"markets"`
	TotalNetPnL        float64             `json:"total_net_pnl_usd"`
	AvgNetPnL          float64             `json:"avg_net_pnl_per_market_usd"`
	MedianNetPnL       float64             `json:"median_net_pnl_per_market_usd"`
	StdDevNetPnL       float64             `json:"stdev_net_pnl_per_market_usd"`
	StdErrNetPnL       float64             `json:"stderr_net_pnl_per_market_usd"`
	WinRate            float64             `json:"win_rate"`
	TotalFills         int                 `json:"total_fills"`
	FillsPerMarket     float64             `json:"fills_per_market"`
	TotalFillShares    float64             `json:"total_fill_shares"`
	AvgReturnPerMarket float64             `json:"avg_return_per_market"`
	AvgAPRSleeve       float64             `json:"avg_apr_on_sleeve_cash"`
	TotalRebatesUSD    float64             `json:"total_rebates_usd"`
	TotalOpsCostUSD    float64             `json:"total_ops_cost_usd"`
	AvgMaxDDPct        float64             `json:"avg_max_drawdown_pct"`
	WorstMaxDDPct      float64             `json:"worst_max_drawdown_pct"`
	AvgPeakDeployedUSD float64             `json:"avg_peak_deployed_usd"`
	AvgMaxAbsInvShares float64             `json:"avg_max_abs_inventory_shares"`
	AvgParticipation   float64             `json:"avg_fill_participation"`
	Markout1sCents     float64             `json:"mean_markout_1s_cents"`
	Markout5sCents     float64             `json:"mean_markout_5s_cents"`
	Markout30sCents    float64             `json:"mean_markout_30s_cents"`
	MarkoutEndCents    float64             `json:"mean_markout_end_cents"`
	ImmediateEdgeCents float64             `json:"mean_immediate_edge_vs_mid_cents"`
	Drift1sCents       float64             `json:"mean_post_fill_drift_1s_cents"`
	Drift5sCents       float64             `json:"mean_post_fill_drift_5s_cents"`
	Drift30sCents      float64             `json:"mean_post_fill_drift_30s_cents"`
	ByGroup            map[string]GroupSim `json:"by_group,omitempty"`
}

type GroupSim struct {
	Markets       int     `json:"markets"`
	TotalNetPnL   float64 `json:"total_net_pnl_usd"`
	AvgNetPnL     float64 `json:"avg_net_pnl_per_market_usd"`
	AvgAPR        float64 `json:"avg_apr_on_sleeve_cash"`
	Fills         int     `json:"fills"`
	FillShares    float64 `json:"fill_shares"`
	Participation float64 `json:"participation"`
}

func AggregateMarketResults(cfg SimConfig, results []MarketSimResult) AggregateSim {
	a := AggregateSim{Config: cfg, Markets: len(results), ByGroup: map[string]GroupSim{}}
	if len(results) == 0 {
		return a
	}
	var pnls, dds, rets, aprs, parts []float64
	type gacc struct {
		n                int
		pnl, apr, shares float64
		fills            int
		parts            float64
	}
	gs := map[string]*gacc{}
	for _, r := range results {
		a.TotalNetPnL += r.NetPnL
		a.TotalFills += r.Fills
		a.TotalFillShares += r.FillShares
		a.TotalRebatesUSD += r.RebatesUSD
		a.TotalOpsCostUSD += r.OpsCostUSD
		a.AvgPeakDeployedUSD += r.PeakDeployedUSD
		a.AvgMaxAbsInvShares += r.MaxAbsNetShares
		pnls = append(pnls, r.NetPnL)
		dds = append(dds, r.MaxDrawdownPct)
		rets = append(rets, r.Return)
		aprs = append(aprs, r.APRSleeve)
		parts = append(parts, r.Participation)
		if r.MaxDrawdownPct > a.WorstMaxDDPct {
			a.WorstMaxDDPct = r.MaxDrawdownPct
		}
		if r.Fills > 0 {
			a.Markout1sCents += r.Markout1sCents * float64(r.Fills)
			a.Markout5sCents += r.Markout5sCents * float64(r.Fills)
			a.Markout30sCents += r.Markout30sCents * float64(r.Fills)
			a.MarkoutEndCents += r.MarkoutEndCents * float64(r.Fills)
			a.ImmediateEdgeCents += r.ImmediateEdgeCents * float64(r.Fills)
			a.Drift1sCents += r.Drift1sCents * float64(r.Fills)
			a.Drift5sCents += r.Drift5sCents * float64(r.Fills)
			a.Drift30sCents += r.Drift30sCents * float64(r.Fills)
		}
		k := r.Asset + "-" + r.DurLabel
		g := gs[k]
		if g == nil {
			g = &gacc{}
			gs[k] = g
		}
		g.n++
		g.pnl += r.NetPnL
		g.apr += r.APRSleeve
		g.shares += r.FillShares
		g.fills += r.Fills
		g.parts += r.Participation
	}
	n := float64(len(results))
	a.AvgNetPnL = a.TotalNetPnL / n
	a.MedianNetPnL = median(pnls)
	if len(pnls) > 1 {
		var ss float64
		for _, p := range pnls {
			ss += (p - a.AvgNetPnL) * (p - a.AvgNetPnL)
		}
		a.StdDevNetPnL = math.Sqrt(ss / float64(len(pnls)-1))
		a.StdErrNetPnL = a.StdDevNetPnL / math.Sqrt(n)
	}
	wins := 0
	for _, p := range pnls {
		if p > 0 {
			wins++
		}
	}
	a.WinRate = float64(wins) / n
	a.FillsPerMarket = float64(a.TotalFills) / n
	a.AvgReturnPerMarket = mean(rets)
	a.AvgAPRSleeve = mean(aprs)
	a.AvgMaxDDPct = mean(dds)
	a.AvgPeakDeployedUSD /= n
	a.AvgMaxAbsInvShares /= n
	a.AvgParticipation = mean(parts)
	if a.TotalFills > 0 {
		f := float64(a.TotalFills)
		a.Markout1sCents /= f
		a.Markout5sCents /= f
		a.Markout30sCents /= f
		a.MarkoutEndCents /= f
		a.ImmediateEdgeCents /= f
		a.Drift1sCents /= f
		a.Drift5sCents /= f
		a.Drift30sCents /= f
	}
	for k, g := range gs {
		a.ByGroup[k] = GroupSim{Markets: g.n, TotalNetPnL: g.pnl, AvgNetPnL: safeDiv(g.pnl, float64(g.n)),
			AvgAPR: safeDiv(g.apr, float64(g.n)), Fills: g.fills, FillShares: g.shares, Participation: safeDiv(g.parts, float64(g.n))}
	}
	return a
}

// GridPoint is one evaluated parameter combination on in-sample and holdout.
type GridPoint struct {
	Config   SimConfig    `json:"config"`
	All      AggregateSim `json:"all"`
	InSample AggregateSim `json:"in_sample"`
	Holdout  AggregateSim `json:"holdout"`
	Label    string       `json:"label"`
}

// SplitMarkets sorts by start time and splits into in-sample (first frac) and
// holdout (remaining), used to judge overfitting.
func SplitMarkets(ms []*ReplayMarket, frac float64) (in, out []*ReplayMarket) {
	cp := append([]*ReplayMarket(nil), ms...)
	sort.Slice(cp, func(i, j int) bool { return cp[i].StartUnix < cp[j].StartUnix })
	cut := int(float64(len(cp)) * frac)
	if cut < 1 {
		cut = 1
	}
	if cut >= len(cp) {
		cut = len(cp) - 1
	}
	return cp[:cut], cp[cut:]
}

// RunGrid evaluates configs over markets and reports in-sample/holdout/all.
func RunGrid(markets []*ReplayMarket, configs []SimConfig, holdoutFrac float64) []GridPoint {
	// Sort by start time once so in-sample/holdout slices align with results.
	sorted := append([]*ReplayMarket(nil), markets...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].StartUnix < sorted[j].StartUnix })
	cut := int(float64(len(sorted)) * (1 - holdoutFrac))
	if cut < 1 {
		cut = 1
	}
	if cut >= len(sorted) {
		cut = len(sorted) - 1
	}
	var out []GridPoint
	for _, cfg := range configs {
		rs := make([]MarketSimResult, 0, len(sorted))
		for _, m := range sorted {
			rs = append(rs, SimulateMarket(m, cfg))
		}
		all := AggregateMarketResults(cfg, rs)
		pt := GridPoint{Config: cfg, All: all,
			InSample: AggregateMarketResults(cfg, rs[:cut]),
			Holdout:  AggregateMarketResults(cfg, rs[cut:]),
			Label:    configLabel(cfg)}
		out = append(out, pt)
	}
	return out
}

func configLabel(c SimConfig) string {
	return fmt.Sprintf("bid%.1fc/ask%.1fc/r%.0fs/L%d/skew%.1fc/inv%.0f/lat%dms/reb%.0f%%/sz%.0f/stop%.0fs",
		c.BidSpreadCents, c.AskSpreadCents, c.RefreshSec, c.OrderLevels, c.InventorySkewCents, c.MaxInventoryShares,
		c.OrderLatencyMs, c.MakerTierRate*100, c.OrderSizeShares, c.StopBeforeEndSec)
}
