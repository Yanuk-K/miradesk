package agent

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/protocol"
	"github.com/Yanuk-K/miradesk/internal/quant"
	"github.com/Yanuk-K/miradesk/internal/strategy"
	"github.com/Yanuk-K/miradesk/internal/venues/basestocks"
	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
	"github.com/Yanuk-K/miradesk/internal/viz"
)

func marketTools() []*Tool {
	return []*Tool{
		{
			Name: "polymarket_search", Label: "Searching Polymarket",
			Description: "Search open Polymarket prediction markets by text. Returns market ids (Gamma numeric id, used in strategies), outcomes, prices (= implied probability), volume, liquidity, end date. Shows a table to the user.",
			Schema:      schema([]string{"query"}, map[string]string{"query": "string|Search text, e.g. 'fed rate cut december'", "limit": "integer|Max markets (default 12)", "include_closed": "boolean|Include resolved/closed markets"}),
			Handler:     pmSearch,
		},
		{
			Name: "polymarket_top", Label: "Listing top Polymarket markets",
			Description: "List open Polymarket markets ranked by 24h volume, liquidity or soonest end, optionally within a category (politics, sports, crypto, finance, tech, pop-culture, geopolitics, economy, weather, elections).",
			Schema:      schema(nil, map[string]string{"category": "string|Category slug", "order": "string(volume24hr,liquidity,endDate,volume)|Sort key", "limit": "integer|Max markets (default 15)"}),
			Handler:     pmTop,
		},
		{
			Name: "polymarket_market", Label: "Loading Polymarket market",
			Description: "Full detail for one Polymarket market (id, slug, condition id, token id or polymarket.com URL): rules/description, outcomes with token ids, prices, order-book spread/depth, 1h/1d/1w change, recent large trades, top holders, the taker fee schedule and the resolution state (UMA: proposed outcome, expected settlement, disputes).",
			Schema:      schema([]string{"market"}, map[string]string{"market": "string|Gamma id, slug, condition id, CLOB token id or URL", "include_flow": "boolean|Include recent trades and top holders (default true)"}),
			Handler:     pmMarket,
		},
		{
			Name: "polymarket_history", Label: "Charting Polymarket probability",
			Description: "Implied-probability history of a Polymarket outcome. Shows a line chart and returns stats (change, range, volatility, recent points).",
			Schema:      schema([]string{"market"}, map[string]string{"market": "string|Market reference", "outcome": "string|Outcome label (default first, usually Yes)", "interval": "string(1h,6h,1d,1w,1m,max)|Lookback window (default 1w)"}),
			Handler:     pmHistory,
		},
		{
			Name: "polymarket_comments", Label: "Reading Polymarket comments",
			Description: "Latest comments on a Polymarket event (crowd chatter from people holding positions). Use with sentiment analysis for prediction-market crowd mood.",
			Schema:      schema([]string{"market"}, map[string]string{"market": "string|Market reference (its event's comments are returned)", "limit": "integer|Max comments (default 40)"}),
			Handler:     pmComments,
		},
		{
			Name: "hyperliquid_perps", Label: "Scanning Hyperliquid perps",
			Description: "Hyperliquid perp universe with mark price, 24h change, funding (hourly + APR), open interest, volume, max leverage and taker fee, on the main dex (crypto) and the HIP-3 builder dexes Miramarket trades (xyz, para, mkts, io: stocks, indices, commodities, FX, rates, pre-IPO; coins spelled xyz:NVDA, strategy ids hl:xyz:NVDA, isolated margin only). Sort and filter to find crowded trades, funding extremes or movers.",
			Schema: schema(nil, map[string]string{"sort_by": "string(volume,open_interest,funding_apr,abs_funding,change_24h,abs_change)|Sort key (default volume)",
				"coins": "string[]|Only these coins", "dex": "string|all (default), main, hip3, or a dex name (xyz, para, mkts, io)",
				"category": "string(all,crypto,stocks,indices,commodities,fx,rates,preipo)|Only this category", "limit": "integer|Rows (default 20)"}),
			Handler: hlPerps,
		},
		{
			Name: "hyperliquid_chart", Label: "Charting Hyperliquid perp",
			Description: "OHLCV candles for a Hyperliquid perp with technicals (SMA20/50, RSI14, ATR14, realized vol, drawdown, range). Shows a price chart.",
			Schema:      schema([]string{"coin"}, map[string]string{"coin": "string|e.g. BTC, ETH, HYPE, or a HIP-3 perp like xyz:NVDA", "interval": "string(5m,15m,1h,4h,1d)|Bar size (default 1h)", "lookback_days": "number|Days of history (default 7)"}),
			Handler:     hlChart,
		},
		{
			Name: "hyperliquid_funding", Label: "Analysing Hyperliquid funding",
			Description: "Funding-rate history for a perp (hourly rate and APR) plus the predicted next funding versus Binance/Bybit for basis/carry ideas. Shows a chart.",
			Schema:      schema([]string{"coin"}, map[string]string{"coin": "string|Perp symbol", "days": "number|Days of history (default 7)"}),
			Handler:     hlFunding,
		},
		{
			Name: "hyperliquid_orderbook", Label: "Reading Hyperliquid book",
			Description: "L2 order book snapshot: spread, depth in USD per side, imbalance and top levels.",
			Schema:      schema([]string{"coin"}, map[string]string{"coin": "string|Perp symbol"}),
			Handler:     hlBook,
		},
		{
			Name: "stocks_overview", Label: "Loading tokenized stocks",
			Description: "Stocks across Miramarket's venues: the tokenized stocks on Base (AAPLc, TSLAc, NVDAc …: token price, Chainlink oracle, pool premium, oracle age), the HIP-3 perp on the same ticker (xyz:NVDA, trades 24/7) and the listed equity's last price, with the gaps between them and whether the US session is open.",
			Schema: schema(nil, map[string]string{"symbols": "string[]|Subset, e.g. ['TSLA','NVDA'] (default all tradable tokens)",
				"universe": "string(miramarket,hip3)|miramarket = the Base tokens (default); hip3 = the busiest HIP-3 stock perps, token or not"}),
			Handler: stocksOverview,
		},
		{
			Name: "stock_chart", Label: "Charting stock",
			Description: "Price history for a tokenized stock (on-chain token, short history) or its underlying equity (Yahoo, long history). Also works for any listed ticker/index/ETF via source=underlying (e.g. SPY, ^VIX, COIN). Returns technicals and shows a chart.",
			Schema: schema([]string{"symbol"}, map[string]string{"symbol": "string|TSLA, TSLAc, NVDA, SPY, ^GSPC …", "source": "string(token,underlying)|Default underlying",
				"range": "string(5d,1mo,3mo,6mo,1y,2y,5y)|For underlying (default 3mo)", "interval": "string(1h,1d,1wk)|For underlying (default 1d)"}),
			Handler: stockChart,
		},
		{
			Name: "compare_assets", Label: "Comparing assets",
			Description: "Align 2-6 series across venues (Polymarket outcome probability, Hyperliquid perp, stock/underlying) on a common grid; returns correlation matrix of returns and normalized performance, and shows a normalized chart. Great for 'does this prediction market lead BTC?'",
			Schema: schema([]string{"assets"}, map[string]string{
				"assets":        `{"type":"array","minItems":2,"maxItems":6,"items":{"type":"object","properties":{"venue":{"type":"string","enum":["polymarket","hyperliquid","stock"]},"market":{"type":"string"},"outcome":{"type":"string"}},"required":["venue","market"]}}`,
				"lookback_days": "number|Default 14", "step": "string(15m,1h,4h,1d)|Grid step (default 1h)"}),
			Handler: compareAssets,
		},
	}
}

// ---------- Polymarket ----------

func pmRows(ms []polymarket.Market) ([]map[string]any, []map[string]any) {
	var rows, llmRows []map[string]any
	for _, m := range ms {
		outcomes := strings.Join(m.Outcomes, "/")
		rows = append(rows, map[string]any{
			"Market": short(m.Question, 90), "Yes %": r(m.YesPrice*100, 1), "1d Δ pts": r(m.Change1d*100, 1),
			"Vol 24h $": r(m.Volume24h, 0), "Liquidity $": r(m.Liquidity, 0), "Ends": dateOnly(m.EndDate), "ID": m.ID,
		})
		lr := map[string]any{"id": m.ID, "question": m.Question, "outcomes": outcomes, "prices": m.Prices,
			"change_1d": r(m.Change1d, 3), "volume_24h": r(m.Volume24h, 0), "liquidity": r(m.Liquidity, 0), "end": dateOnly(m.EndDate), "url": m.URL}
		if m.EventTitle != "" && m.EventTitle != m.Question {
			lr["event"] = m.EventTitle
		}
		llmRows = append(llmRows, lr)
	}
	return rows, llmRows
}

func dateOnly(s string) string {
	if len(s) >= 10 {
		return s[:10]
	}
	return s
}

func pmSearch(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Query         string `json:"query"`
		Limit         int    `json:"limit"`
		IncludeClosed bool   `json:"include_closed"`
	}](args)
	if err != nil {
		return nil, err
	}
	if a.Limit <= 0 {
		a.Limit = 12
	}
	ms, err := c.A.d.Markets.PM.Search(c.Ctx, a.Query, a.Limit, a.IncludeClosed)
	if err != nil {
		return nil, err
	}
	if len(ms) == 0 {
		return map[string]any{"markets": []any{}, "note": "No matching open markets. Try broader or different keywords."}, nil
	}
	rows, llmRows := pmRows(ms)
	_ = c.Out.Table(c.Name("Polymarket: "+short(a.Query, 40)), "Polymarket search results", rows)
	return map[string]any{"markets": llmRows, "shown_to_user": "table"}, nil
}

func pmTop(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Category, Order string
		Limit           int
	}](args)
	if err != nil {
		return nil, err
	}
	if a.Limit <= 0 {
		a.Limit = 15
	}
	ms, err := c.A.d.Markets.PM.Top(c.Ctx, a.Category, a.Order, a.Limit)
	if err != nil {
		return nil, err
	}
	rows, llmRows := pmRows(ms)
	title := "Top Polymarket markets"
	if a.Category != "" {
		title += " — " + a.Category
	}
	_ = c.Out.Table(c.Name(title), title, rows)
	return map[string]any{"markets": llmRows, "shown_to_user": "table"}, nil
}

func pmMarket(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Market      string `json:"market"`
		IncludeFlow *bool  `json:"include_flow"`
	}](args)
	if err != nil {
		return nil, err
	}
	pm := c.A.d.Markets.PM
	m, how, err := c.A.d.Markets.FindPolymarket(c.Ctx, a.Market)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"resolved_by": how,
		"id":          m.ID, "question": m.Question, "event": m.EventTitle, "slug": m.Slug, "condition_id": m.ConditionID, "url": m.URL,
		"end_date": m.EndDate, "closed": m.Closed, "neg_risk": m.NegRisk, "rules": short(m.Description, 1500),
		"volume_total": r(m.Volume, 0), "volume_24h": r(m.Volume24h, 0), "liquidity": r(m.Liquidity, 0),
		"change_1h": r(m.Change1h, 3), "change_1d": r(m.Change1d, 3), "change_1w": r(m.Change1w, 3),
		"min_order_shares": m.MinOrderSize, "tick_size": m.TickSize,
	}
	if m.FeeRate > 0 {
		out["taker_fee"] = fmt.Sprintf("Polymarket charges shares × %.3g × p(1−p) (%.2f%% of the spend at 0.5, %.2f%% at 0.95), plus Miramarket's 0.1%%", m.FeeRate, m.TakerFee(0.5)*100, m.TakerFee(0.95)*100)
	} else {
		out["taker_fee"] = "none on this market (Miramarket's 0.1% still applies)"
	}
	if v, err := pm.Review(c.Ctx, m, time.Now()); err == nil {
		out["resolution"] = v
	}
	var outcomes []map[string]any
	var rows []map[string]any
	for i, o := range m.Outcomes {
		row := map[string]any{"outcome": o}
		if i < len(m.Prices) {
			row["price"] = m.Prices[i]
		}
		if i < len(m.TokenIDs) {
			row["token_id"] = m.TokenIDs[i]
			if b, err := pm.Book(c.Ctx, m.TokenIDs[i]); err == nil {
				row["best_bid"], row["best_ask"], row["spread"] = b.BestBid, b.BestAsk, r(b.Spread, 4)
				row["bid_depth_usd"], row["ask_depth_usd"] = r(b.BidUSD, 0), r(b.AskUSD, 0)
			}
		}
		outcomes = append(outcomes, row)
		rows = append(rows, map[string]any{"Outcome": o, "Price": row["price"], "Bid": row["best_bid"], "Ask": row["best_ask"], "Bid depth $": row["bid_depth_usd"], "Ask depth $": row["ask_depth_usd"]})
	}
	out["outcomes"] = outcomes
	_ = c.Out.Table(c.Name("Polymarket: "+short(m.Question, 50)), m.Question, rows)
	if a.IncludeFlow == nil || *a.IncludeFlow {
		if trades, err := pm.Trades(c.Ctx, m.ConditionID, 200); err == nil {
			var buyUSD, sellUSD float64
			var big []map[string]any
			sort.SliceStable(trades, func(i, j int) bool { return trades[i].USD > trades[j].USD })
			for _, t := range trades {
				if t.Side == "BUY" {
					buyUSD += t.USD
				} else {
					sellUSD += t.USD
				}
			}
			for i := 0; i < len(trades) && i < 8; i++ {
				t := trades[i]
				big = append(big, map[string]any{"time": tsec(t.Time), "side": t.Side, "outcome": t.Outcome, "price": t.Price, "usd": r(t.USD, 0), "trader": short(t.Trader, 20)})
			}
			out["recent_flow"] = map[string]any{"trades_sampled": len(trades), "taker_buy_usd": r(buyUSD, 0), "taker_sell_usd": r(sellUSD, 0), "largest": big}
		}
		if hs, err := pm.Holders(c.Ctx, m.ConditionID, 8); err == nil && len(hs) > 0 {
			var top []map[string]any
			for _, h := range hs {
				name := h.Name
				if name == "" {
					name = short(h.Wallet, 12)
				}
				outcome := h.Outcome
				if i := atoi(h.Outcome); i >= 0 && i < len(m.Outcomes) {
					outcome = m.Outcomes[i]
				}
				top = append(top, map[string]any{"holder": name, "outcome": outcome, "shares": r(h.Amount, 0)})
			}
			out["top_holders"] = top
		}
	}
	c.CiteWeb("Polymarket — "+m.Question, m.URL)
	return out, nil
}

func atoi(s string) int {
	n := 0
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return -1
		}
		n = n*10 + int(ch-'0')
	}
	return n
}

func resolvePMToken(c *Call, ref, outcome string) (*polymarket.Market, int, error) {
	m, _, err := c.A.d.Markets.FindPolymarket(c.Ctx, ref)
	if err != nil {
		return nil, 0, err
	}
	idx := 0
	if outcome != "" {
		idx = -1
		for i, o := range m.Outcomes {
			if strings.EqualFold(o, outcome) {
				idx = i
			}
		}
		if idx < 0 {
			return nil, 0, fmt.Errorf("outcome %q not in %v", outcome, m.Outcomes)
		}
	}
	if idx >= len(m.TokenIDs) {
		return nil, 0, fmt.Errorf("market %s has no CLOB token for outcome %d", m.ID, idx)
	}
	return m, idx, nil
}

func pmHistory(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct{ Market, Outcome, Interval string }](args)
	if err != nil {
		return nil, err
	}
	if a.Interval == "" {
		a.Interval = "1w"
	}
	m, idx, err := resolvePMToken(c, a.Market, a.Outcome)
	if err != nil {
		return nil, err
	}
	pts, err := c.A.d.Markets.PM.History(c.Ctx, m.TokenIDs[idx], a.Interval, 0)
	if err != nil {
		return nil, err
	}
	if len(pts) == 0 {
		return map[string]any{"note": "no price history yet"}, nil
	}
	var rows []map[string]any
	var ps []float64
	for _, i := range quant.Downsample(len(pts), 400) {
		p := pts[i]
		rows = append(rows, map[string]any{"time": tsec(p.T), "probability_pct": r(p.P*100, 2)})
	}
	for _, p := range pts {
		ps = append(ps, p.P)
	}
	lo, hi := ps[0], ps[0]
	for _, p := range ps {
		lo, hi = math.Min(lo, p), math.Max(hi, p)
	}
	label := m.Outcomes[idx]
	_ = c.Out.Chart(c.Name(fmt.Sprintf("%s — P(%s) %s", short(m.Question, 50), label, a.Interval)), m.Question, rows,
		protocol.ChartParams{ChartType: "line", XKey: "time", YKey: []string{"probability_pct"}})
	var recent []map[string]any
	for _, i := range quant.Downsample(len(pts), 12) {
		recent = append(recent, map[string]any{"t": tsec(pts[i].T), "p": r(pts[i].P, 3)})
	}
	diffs := make([]float64, 0, len(ps))
	for i := 1; i < len(ps); i++ {
		diffs = append(diffs, ps[i]-ps[i-1])
	}
	_, sd := quant.MeanStd(diffs)
	return map[string]any{
		"market": m.Question, "market_id": m.ID, "outcome": label, "token_id": m.TokenIDs[idx], "interval": a.Interval, "points": len(pts),
		"first": r(ps[0], 4), "last": r(ps[len(ps)-1], 4), "change_pts": r((ps[len(ps)-1]-ps[0])*100, 2), "low": r(lo, 4), "high": r(hi, 4),
		"step_stdev_pts": r(sd*100, 3), "sampled": recent, "shown_to_user": "line chart",
	}, nil
}

func pmComments(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Market string `json:"market"`
		Limit  int    `json:"limit"`
	}](args)
	if err != nil {
		return nil, err
	}
	if a.Limit <= 0 {
		a.Limit = 40
	}
	m, _, err := resolvePMToken(c, a.Market, "")
	if err != nil {
		return nil, err
	}
	if m.EventID == "" {
		return nil, fmt.Errorf("market has no parent event")
	}
	cs, err := c.A.d.Markets.PM.Comments(c.Ctx, m.EventID, a.Limit)
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	for _, cm := range cs {
		rows = append(rows, map[string]any{"time": dateTime(cm.Time), "author": cm.Author, "likes": cm.Likes, "comment": short(cm.Body, 300)})
	}
	if len(rows) > 0 {
		_ = c.Out.Table(c.Name("Comments: "+short(m.EventTitle, 50)), "Latest Polymarket comments", rows)
	}
	return map[string]any{"event": m.EventTitle, "count": len(rows), "comments": rows}, nil
}

func dateTime(s string) string {
	if len(s) >= 16 {
		return strings.Replace(s[:16], "T", " ", 1)
	}
	return s
}

// ---------- Hyperliquid ----------

func hlPerps(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		SortBy   string   `json:"sort_by"`
		Coins    []string `json:"coins"`
		Dex      string   `json:"dex"`
		Category string   `json:"category"`
		Limit    int      `json:"limit"`
	}](args)
	if err != nil {
		return nil, err
	}
	if a.Limit <= 0 {
		a.Limit = 20
	}
	perps, err := c.A.d.Markets.HL.Perps(c.Ctx)
	if err != nil {
		return nil, err
	}
	perps = hyperliquid.FilterCategory(hyperliquid.FilterDex(perps, a.Dex), a.Category)
	if len(a.Coins) > 0 {
		want := map[string]bool{}
		for _, x := range a.Coins {
			want[strings.ToUpper(strings.TrimPrefix(x, "hl:"))] = true
		}
		var f []hyperliquid.Perp
		for _, p := range perps {
			if want[strings.ToUpper(p.Coin)] {
				f = append(f, p)
			}
		}
		perps = f
	}
	key := map[string]func(p hyperliquid.Perp) float64{
		"volume": func(p hyperliquid.Perp) float64 { return p.Volume24hUSD }, "open_interest": func(p hyperliquid.Perp) float64 { return p.OIUSD },
		"funding_apr": func(p hyperliquid.Perp) float64 { return p.FundingAPR }, "abs_funding": func(p hyperliquid.Perp) float64 { return math.Abs(p.FundingAPR) },
		"change_24h": func(p hyperliquid.Perp) float64 { return p.Change24hPct }, "abs_change": func(p hyperliquid.Perp) float64 { return math.Abs(p.Change24hPct) },
	}[a.SortBy]
	if key != nil {
		sort.SliceStable(perps, func(i, j int) bool { return key(perps[i]) > key(perps[j]) })
	}
	if len(perps) > a.Limit {
		perps = perps[:a.Limit]
	}
	var rows []map[string]any
	for _, p := range perps {
		row := map[string]any{"Coin": p.Coin, "Mark": p.MarkPx, "24h %": p.Change24hPct, "Funding APR %": p.FundingAPR,
			"OI $M": r(p.OIUSD/1e6, 2), "Vol 24h $M": r(p.Volume24hUSD/1e6, 2), "Max lev": p.MaxLeverage, "Taker bps": p.TakerFeeBps}
		if p.Dex != "" {
			row["Dex"], row["Category"] = p.Dex, p.Category
		}
		rows = append(rows, row)
	}
	_ = c.Out.Table(c.Name("Hyperliquid perps"), "Hyperliquid perp universe snapshot", rows)
	return map[string]any{"perps": rows, "shown_to_user": "table", "note": "Funding APR = hourly rate × 24 × 365; positive means longs pay shorts. HIP-3 perps (Dex set) are isolated margin; their strategy id is hl:<dex>:<TICKER>."}, nil
}

func hlChart(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Coin         string  `json:"coin"`
		Interval     string  `json:"interval"`
		LookbackDays float64 `json:"lookback_days"`
	}](args)
	if err != nil {
		return nil, err
	}
	if a.Interval == "" {
		a.Interval = "1h"
	}
	if a.LookbackDays <= 0 {
		a.LookbackDays = 7
	}
	coin, perp, err := c.A.d.Markets.HL.NormalizeCoin(c.Ctx, a.Coin)
	if err != nil {
		return nil, err
	}
	end := time.Now()
	cs, err := c.A.d.Markets.HL.Candles(c.Ctx, coin, a.Interval, end.Add(-time.Duration(a.LookbackDays*24*float64(time.Hour))), end)
	if err != nil {
		return nil, err
	}
	if len(cs) < 5 {
		return nil, fmt.Errorf("not enough candles for %s", coin)
	}
	var cl, hi, lo []float64
	for _, k := range cs {
		cl, hi, lo = append(cl, k.Close), append(hi, k.High), append(lo, k.Low)
	}
	sma20, sma50 := quant.SMA(cl, 20), quant.SMA(cl, 50)
	rsi, atr := quant.RSI(cl, 14), quant.ATR(hi, lo, cl, 14)
	var rows []map[string]any
	first := 0
	if len(cs) > 500 { // whole candles: keep the most recent 500
		first = len(cs) - 500
	}
	for i := first; i < len(cs); i++ {
		row := map[string]any{"time": ts(cs[i].T), "open": cs[i].Open, "high": cs[i].High, "low": cs[i].Low, "close": cs[i].Close, "volume": r(cs[i].Volume, 2)}
		if !math.IsNaN(sma20[i]) {
			row["sma20"] = r(sma20[i], 6)
		}
		if !math.IsNaN(sma50[i]) {
			row["sma50"] = r(sma50[i], 6)
		}
		rows = append(rows, row)
	}
	name := c.Name(fmt.Sprintf("%s-PERP %s (%gd)", coin, a.Interval, a.LookbackDays))
	if res, err := viz.Compile(viz.Spec{Type: "candlestick", Data: rows, Y: []string{"sma20", "sma50"}}, nil); err == nil {
		_ = c.Out.Artifact(protocol.Artifact{Type: "chart", Name: name, Description: coin + " candles with SMA20/SMA50", Content: rows, Figure: res.Figure,
			ChartParams: &protocol.ChartParams{ChartType: "candlestick"}})
	} else {
		_ = c.Out.Chart(name, coin+" close with SMA20/SMA50", rows, protocol.ChartParams{ChartType: "line", XKey: "time", YKey: []string{"close", "sma20", "sma50"}})
	}
	barSec := float64(cs[1].T-cs[0].T) / 1000
	maxH, minL := hi[0], lo[0]
	for i := range hi {
		maxH, minL = math.Max(maxH, hi[i]), math.Min(minL, lo[i])
	}
	last := cl[len(cl)-1]
	return map[string]any{
		"coin": coin, "interval": a.Interval, "bars": len(cs), "last": last, "change_pct": pctChange(cl[0], last),
		"high": maxH, "low": minL, "sma20": r(quant.Last(sma20), 6), "sma50": r(quant.Last(sma50), 6), "rsi14": r(quant.Last(rsi), 1),
		"atr14": r(quant.Last(atr), 6), "atr_pct": r(quant.Last(atr)/last*100, 2), "realized_vol_annual_pct": r(quant.AnnualizedVol(cl, barSec)*100, 1),
		"max_drawdown_pct": r(quant.MaxDrawdown(cl)*100, 2), "funding_apr_pct": perp.FundingAPR, "open_interest_usd": r(perp.OIUSD, 0),
		"max_leverage": perp.MaxLeverage, "shown_to_user": "line chart",
	}, nil
}

func hlFunding(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Coin string  `json:"coin"`
		Days float64 `json:"days"`
	}](args)
	if err != nil {
		return nil, err
	}
	if a.Days <= 0 {
		a.Days = 7
	}
	hl := c.A.d.Markets.HL
	coin, perp, err := hl.NormalizeCoin(c.Ctx, a.Coin)
	if err != nil {
		return nil, err
	}
	fs, err := hl.FundingHistory(c.Ctx, coin, time.Now().Add(-time.Duration(a.Days*24*float64(time.Hour))))
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	var aprs []float64
	for _, i := range quant.Downsample(len(fs), 400) {
		rows = append(rows, map[string]any{"time": ts(fs[i].Time), "funding_apr_pct": fs[i].APR})
	}
	for _, f := range fs {
		aprs = append(aprs, f.APR)
	}
	if len(rows) > 0 {
		_ = c.Out.Chart(c.Name(fmt.Sprintf("%s funding APR (%gd)", coin, a.Days)), "Hourly funding annualized", rows,
			protocol.ChartParams{ChartType: "bar", XKey: "time", YKey: []string{"funding_apr_pct"}})
	}
	mean, sd := quant.MeanStd(aprs)
	pos := 0
	for _, x := range aprs {
		if x > 0 {
			pos++
		}
	}
	out := map[string]any{"coin": coin, "points": len(fs), "current_apr_pct": perp.FundingAPR, "mean_apr_pct": r(mean, 2), "stdev_apr_pct": r(sd, 2),
		"pct_hours_positive": r(float64(pos)/math.Max(1, float64(len(aprs)))*100, 1), "mark": perp.MarkPx, "premium": perp.Premium, "shown_to_user": "bar chart"}
	if pf, err := hl.PredictedFundings(c.Ctx); err == nil {
		for _, p := range pf {
			if strings.EqualFold(p.Coin, coin) {
				cmp := map[string]any{}
				for venue, rate := range p.Rates {
					h := p.Hours[venue]
					if h <= 0 {
						h = 1
					}
					cmp[venue] = map[string]any{"rate_per_interval": rate, "interval_hours": h, "apr_pct": r(rate/h*24*365*100, 2)}
				}
				out["predicted_next_funding"] = cmp
			}
		}
	}
	return out, nil
}

func hlBook(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct{ Coin string }](args)
	if err != nil {
		return nil, err
	}
	coin, _, err := c.A.d.Markets.HL.NormalizeCoin(c.Ctx, a.Coin)
	if err != nil {
		return nil, err
	}
	b, err := c.A.d.Markets.HL.L2Book(c.Ctx, coin)
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	for i := 0; i < 10; i++ {
		row := map[string]any{"level": i + 1}
		if i < len(b.Bids) {
			row["bid_px"], row["bid_usd"] = b.Bids[i].Px, r(b.Bids[i].USD, 0)
		}
		if i < len(b.Asks) {
			row["ask_px"], row["ask_usd"] = b.Asks[i].Px, r(b.Asks[i].USD, 0)
		}
		rows = append(rows, row)
	}
	_ = c.Out.Table(c.Name(coin+" order book"), "Top 10 levels", rows)
	return map[string]any{"coin": coin, "mid": b.Mid, "spread_bps": b.SpreadBps, "bid_depth_usd": r(b.BidUSD, 0), "ask_depth_usd": r(b.AskUSD, 0),
		"imbalance": b.Imbalance, "levels_per_side": len(b.Bids), "top_levels": rows}, nil
}

// ---------- Stocks ----------

func stocksOverview(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Symbols  []string
		Universe string
	}](args)
	if err != nil {
		return nil, err
	}
	hub := c.A.d.Markets
	qs, err := hub.BS.Quotes(c.Ctx)
	if err != nil {
		return nil, err
	}
	byUnder := map[string]basestocks.Quote{}
	for _, q := range qs {
		byUnder[strings.ToUpper(q.Underlying)] = q
	}
	syms := a.Symbols
	if len(syms) == 0 && a.Universe != "hip3" {
		for _, q := range qs {
			if q.Tradable {
				syms = append(syms, q.Underlying)
			}
		}
	}
	basis, err := hub.StockBasis(c.Ctx, markets.BasisOptions{Universe: a.Universe, Symbols: syms}, time.Now())
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	for _, b := range basis {
		row := map[string]any{"Stock": b.Symbol, "Session": b.Session, "Last close $": r(b.Equity, 2)}
		if q, ok := byUnder[b.Symbol]; ok {
			row["Token"], row["Token $"], row["Oracle $"] = q.Symbol, r(q.TokenPrice, 2), r(q.OraclePrice, 2)
			row["Premium bps"], row["Oracle age h"], row["Tradable"], row["Address"] = q.PoolPremiumBps, r(float64(q.OracleAgeSeconds)/3600, 1), q.Tradable, q.Address
		}
		if b.Perp != "" {
			row["Perp"], row["Perp $"], row["Perp funding APR %"] = "hl:"+b.Perp, b.PerpMark, b.FundingAPR
		}
		if b.PerpVsEquity != nil {
			row["Perp vs close %"] = *b.PerpVsEquity
		}
		if b.TokenVsPerp != nil {
			row["Token vs perp bps"] = *b.TokenVsPerp
		}
		rows = append(rows, row)
	}
	_ = c.Out.Table(c.Name("Stocks: token vs perp vs close"), "Miramarket stock tokens on Base, HIP-3 perps and the listed equity", rows)
	return map[string]any{"stocks": rows, "shown_to_user": "table",
		"note": "Strategy conditions on stock tokens use the Chainlink oracle price (MUc/PLTRc: 15-min pool TWAP). Oracles freeze outside US market hours; token pools and HIP-3 perps trade 24/7, so while the session is closed 'Perp vs close %' is the move the perp implies at the open. Perp ids (hl:xyz:NVDA) are isolated-margin Hyperliquid legs."}, nil
}

func stockChart(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct{ Symbol, Source, Range, Interval string }](args)
	if err != nil {
		return nil, err
	}
	bs := c.A.d.Markets.BS
	tok, isToken := basestocks.Lookup(a.Symbol)
	var bars []basestocks.Bar
	label := strings.ToUpper(a.Symbol)
	src := "underlying"
	if a.Source == "token" {
		if !isToken {
			return nil, fmt.Errorf("%s is not a Miramarket tokenized stock; supported: %s", a.Symbol, markets.StockList())
		}
		bars, err = bs.TokenHistory(c.Ctx, tok, "hour", 1, 24*14)
		label, src = tok.Symbol+" (on-chain)", "token"
	} else {
		sym := a.Symbol
		if isToken {
			sym = tok.Underlying
		}
		if a.Range == "" {
			a.Range = "3mo"
		}
		if a.Interval == "" {
			a.Interval = "1d"
		}
		_, bars, err = bs.Equity(c.Ctx, sym, a.Range, a.Interval)
		label = strings.ToUpper(sym)
	}
	if err != nil {
		return nil, err
	}
	if len(bars) < 3 {
		return nil, fmt.Errorf("not enough history for %s", a.Symbol)
	}
	var cl, hi, lo []float64
	for _, b := range bars {
		cl, hi, lo = append(cl, b.Close), append(hi, b.High), append(lo, b.Low)
	}
	sma20, rsi, atr := quant.SMA(cl, 20), quant.RSI(cl, 14), quant.ATR(hi, lo, cl, 14)
	var rows []map[string]any
	for _, i := range quant.Downsample(len(bars), 500) {
		row := map[string]any{"time": tsec(bars[i].T), "close": r(bars[i].Close, 4)}
		if !math.IsNaN(sma20[i]) {
			row["sma20"] = r(sma20[i], 4)
		}
		rows = append(rows, row)
	}
	_ = c.Out.Chart(c.Name(label+" price"), label, rows, protocol.ChartParams{ChartType: "line", XKey: "time", YKey: []string{"close", "sma20"}})
	barSec := float64(bars[len(bars)-1].T-bars[0].T) / float64(len(bars)-1)
	last := cl[len(cl)-1]
	return map[string]any{"symbol": label, "source": src, "bars": len(bars), "last": r(last, 4), "change_pct": pctChange(cl[0], last),
		"rsi14": r(quant.Last(rsi), 1), "sma20": r(quant.Last(sma20), 4), "atr_pct": r(quant.Last(atr)/last*100, 2),
		"realized_vol_annual_pct": r(quant.AnnualizedVol(cl, barSec)*100, 1), "max_drawdown_pct": r(quant.MaxDrawdown(cl)*100, 2), "shown_to_user": "line chart"}, nil
}

// ---------- Cross-venue ----------

func compareAssets(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Assets []struct {
			Venue, Market, Outcome string
		} `json:"assets"`
		LookbackDays float64 `json:"lookback_days"`
		Step         string  `json:"step"`
	}](args)
	if err != nil {
		return nil, err
	}
	if len(a.Assets) < 2 {
		return nil, fmt.Errorf("need at least two assets")
	}
	if a.LookbackDays <= 0 {
		a.LookbackDays = 14
	}
	step := map[string]int64{"15m": 900, "1h": 3600, "4h": 14400, "1d": 86400}[a.Step]
	if step == 0 {
		step = 3600
	}
	end := time.Now()
	start := end.Add(-time.Duration(a.LookbackDays * 24 * float64(time.Hour)))
	var names []string
	var tss [][]int64
	var vss [][]float64
	for _, as := range a.Assets {
		t, v, name, err := loadSeries(c, as.Venue, as.Market, as.Outcome, start, end, step)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", as.Venue, as.Market, err)
		}
		names, tss, vss = append(names, name), append(tss, t), append(vss, v)
	}
	grid, al := quant.Align(tss, vss, step)
	if len(grid) < 5 {
		return nil, fmt.Errorf("series do not overlap enough in the window")
	}
	var rows []map[string]any
	for _, i := range quant.Downsample(len(grid), 400) {
		row := map[string]any{"time": tsec(grid[i])}
		for k, n := range names {
			if al[k][0] != 0 {
				row[n] = r(al[k][i]/al[k][0]*100, 2)
			}
		}
		rows = append(rows, row)
	}
	_ = c.Out.Chart(c.Name("Normalized comparison"), "Each series rebased to 100", rows, protocol.ChartParams{ChartType: "line", XKey: "time", YKey: names})
	rets := make([][]float64, len(al))
	for k := range al {
		for i := 1; i < len(al[k]); i++ {
			// probabilities: use differences; prices: log returns
			if strings.HasPrefix(names[k], "P(") {
				rets[k] = append(rets[k], al[k][i]-al[k][i-1])
			} else if al[k][i-1] > 0 {
				rets[k] = append(rets[k], math.Log(al[k][i]/al[k][i-1]))
			}
		}
	}
	corr := map[string]map[string]float64{}
	lead := []map[string]any{}
	for i := range names {
		corr[names[i]] = map[string]float64{}
		for j := range names {
			corr[names[i]][names[j]] = r(quant.Corr(rets[i], rets[j]), 3)
		}
	}
	// One-step lead/lag between the first asset and the others.
	for j := 1; j < len(names); j++ {
		if len(rets[0]) > 3 && len(rets[j]) > 3 {
			n := min(len(rets[0]), len(rets[j]))
			lead = append(lead, map[string]any{"pair": names[0] + " → " + names[j],
				"corr_first_leads": r(quant.Corr(rets[0][:n-1], rets[j][1:n]), 3), "corr_first_lags": r(quant.Corr(rets[0][1:n], rets[j][:n-1]), 3)})
		}
	}
	perf := map[string]float64{}
	for k, n := range names {
		perf[n] = pctChange(al[k][0], al[k][len(al[k])-1])
	}
	return map[string]any{"assets": names, "grid_points": len(grid), "step_seconds": step, "return_correlation": corr, "lead_lag": lead,
		"change_pct_over_window": perf, "note": "Probabilities use point changes, prices use log returns. Correlation is not causation; check sample size.", "shown_to_user": "line chart"}, nil
}

func loadSeries(c *Call, venue, market, outcome string, start, end time.Time, step int64) ([]int64, []float64, string, error) {
	switch strategy.NormalizeVenue(venue) {
	case strategy.VenuePolymarket:
		m, idx, err := resolvePMToken(c, market, outcome)
		if err != nil {
			return nil, nil, "", err
		}
		pts, err := c.A.d.Markets.PM.HistoryRange(c.Ctx, m.TokenIDs[idx], start.Unix(), end.Unix(), int(max(step/60, 1)))
		if err != nil {
			return nil, nil, "", err
		}
		var t []int64
		var v []float64
		for _, p := range pts {
			t, v = append(t, p.T), append(v, p.P)
		}
		return t, v, fmt.Sprintf("P(%s) %s", m.Outcomes[idx], short(m.Question, 30)), nil
	case strategy.VenueHyperliquid:
		coin, _, err := c.A.d.Markets.HL.NormalizeCoin(c.Ctx, market)
		if err != nil {
			return nil, nil, "", err
		}
		iv := map[int64]string{900: "15m", 3600: "1h", 14400: "4h", 86400: "1d"}[step]
		cs, err := c.A.d.Markets.HL.Candles(c.Ctx, coin, iv, start, end)
		if err != nil {
			return nil, nil, "", err
		}
		var t []int64
		var v []float64
		for _, k := range cs {
			t, v = append(t, k.T/1000), append(v, k.Close)
		}
		return t, v, coin + "-PERP", nil
	default:
		sym := market
		if tk, ok := basestocks.Lookup(market); ok {
			sym = tk.Underlying
		}
		iv, rng := "1h", "3mo"
		if step >= 86400 {
			iv, rng = "1d", "1y"
		}
		_, bars, err := c.A.d.Markets.BS.Equity(c.Ctx, sym, rng, iv)
		if err != nil {
			return nil, nil, "", err
		}
		var t []int64
		var v []float64
		for _, b := range bars {
			if b.T >= start.Unix() {
				t, v = append(t, b.T), append(v, b.Close)
			}
		}
		return t, v, strings.ToUpper(sym), nil
	}
}
