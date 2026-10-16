// Package widgets is MiraDesk's data backend: widgets.json (the catalog),
// apps.json (the default dashboards) and one HTTP endpoint per widget.
package widgets

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/account"
	"github.com/Yanuk-K/miradesk/internal/backtest"
	"github.com/Yanuk-K/miradesk/internal/calendar"
	"github.com/Yanuk-K/miradesk/internal/fred"
	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/links"
	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/opps"
	"github.com/Yanuk-K/miradesk/internal/quant"
	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/runs"
	"github.com/Yanuk-K/miradesk/internal/sec"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/thesis"
	"github.com/Yanuk-K/miradesk/internal/venues/basestocks"
	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
	"github.com/Yanuk-K/miradesk/internal/venues/kalshi"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

type Server struct {
	M          *markets.Hub
	R          *research.Hub
	Store      *store.Store
	FRED       *fred.Client
	SEC        *sec.Client
	Runs       *runs.Book    // Miramarket run history (nil without the CLI)
	Theses     *thesis.Repo  // tracked theses
	Opps       *opps.Repo    // opportunity inbox
	OppScanner *opps.Scanner // for the scanner's status
	Calendar   *calendar.Calendar
	Account    *account.Book // holdings across the proxy and owner wallets
	Kalshi     *kalshi.Client
	Links      *links.Labeler
}

type Param struct {
	Name         string   `json:"paramName"`
	Value        any      `json:"value"`
	Label        string   `json:"label"`
	Type         string   `json:"type"`
	Description  string   `json:"description,omitempty"`
	Options      []Option `json:"options,omitempty"`
	OptionsEndpt string   `json:"optionsEndpoint,omitempty"`
	Show         *bool    `json:"show,omitempty"`
	MultiSelect  bool     `json:"multiSelect,omitempty"`
}

type Option struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type Def struct {
	ID          string         `json:"-"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Category    string         `json:"category"`
	SubCategory string         `json:"subCategory,omitempty"`
	Type        string         `json:"type"`
	Endpoint    string         `json:"endpoint"`
	GridData    map[string]int `json:"gridData"`
	Params      []Param        `json:"params,omitempty"`
	Data        map[string]any `json:"data,omitempty"`
	Source      []string       `json:"source,omitempty"`
	Refetch     int            `json:"refetchInterval,omitempty"`
	StaleTime   int            `json:"staleTime,omitempty"`
	RunButton   bool           `json:"runButton,omitempty"`
	Raw         bool           `json:"raw,omitempty"`

	handler func(ctx context.Context, q query) (any, error)
}

type query struct {
	v     map[string]string
	theme string
}

func (q query) s(k, def string) string {
	if x := strings.TrimSpace(q.v[k]); x != "" {
		return x
	}
	return def
}

func (q query) i(k string, def int) int {
	if n, err := strconv.Atoi(q.v[k]); err == nil {
		return n
	}
	return def
}

func (q query) f(k string, def float64) float64 {
	if n, err := strconv.ParseFloat(q.v[k], 64); err == nil {
		return n
	}
	return def
}

func (q query) b(k string, def bool) bool {
	if x, err := strconv.ParseBool(q.v[k]); err == nil {
		return x
	}
	return def
}

func opts(vals ...string) []Option {
	var out []Option
	for _, v := range vals {
		label, value, ok := strings.Cut(v, "=")
		if !ok {
			value = label
		}
		out = append(out, Option{Label: label, Value: value})
	}
	return out
}

func grid(w, h int) map[string]int { return map[string]int{"w": w, "h": h} }

func cols(defs ...map[string]any) map[string]any {
	return map[string]any{"table": map[string]any{"showAll": true, "columnsDefs": defs}}
}

func col(field, header, typ string, extra ...any) map[string]any {
	m := map[string]any{"field": field, "headerName": header, "cellDataType": typ}
	for i := 0; i+1 < len(extra); i += 2 {
		m[extra[i].(string)] = extra[i+1]
	}
	return m
}

var hidden = func() *bool { f := false; return &f }()

// groupParam is a hidden parameter a source table carries so its cell clicks
// can drive a linked-parameter group (the endpoint ignores it).
func groupParam(name, value string) Param {
	return Param{Name: name, Value: value, Label: name, Type: "text", Show: hidden}
}

// groupBy makes a cell click set a shared (grouped) parameter, e.g. clicking
// a market row points the chart/book widgets at that market.
func groupBy(param, valueField string) []any {
	return []any{"renderFn", "cellOnClick", "renderFnParams", map[string]any{"actionType": "groupBy",
		"groupBy": map[string]any{"paramName": param, "valueField": valueField}}}
}

// sendToAgent makes a cell click send a templated prompt to the agent.
func sendToAgent(markdown string) []any {
	return []any{"renderFn", "cellOnClick", "renderFnParams", map[string]any{"actionType": "sendToAgent",
		"sendToAgent": map[string]any{"markdown": markdown}}}
}

// Defs is the widget catalog. Endpoints are relative to the backend URL.
func (s *Server) Defs() []*Def {
	cat := map[string]string{"politics": "politics", "crypto": "crypto", "finance": "finance", "economy": "economy", "geopolitics": "geopolitics", "tech": "tech", "sports": "sports", "elections": "elections"}
	var categories []Option
	categories = append(categories, Option{"All", ""})
	keys := make([]string, 0, len(cat))
	for k := range cat {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		categories = append(categories, Option{strings.ToUpper(k[:1]) + k[1:], k})
	}
	return append([]*Def{
		{ID: "mm_pm_top", Name: "Polymarket — Top Markets", Description: "Open Polymarket markets ranked by 24h volume, liquidity or end date, with implied probability and 1-day change.",
			Category: "Miramarket", SubCategory: "Polymarket", Type: "table", Endpoint: "widgets/pm/top", GridData: grid(40, 14), Source: []string{"Polymarket"},
			Params: []Param{{Name: "category", Value: "", Label: "Category", Type: "text", Options: categories},
				{Name: "order", Value: "volume24hr", Label: "Sort", Type: "text", Options: opts("24h volume=volume24hr", "Liquidity=liquidity", "Ending soon=endDate", "Total volume=volume")},
				{Name: "limit", Value: 50, Label: "Rows", Type: "number"}, groupParam("market", "")},
			Data: cols(col("question", "Market", "text", append([]any{"pinned", "left", "width", 380}, sendToAgent("Research the Polymarket market **{question}** (id {id}): current odds, recent news and social sentiment, and whether there is an edge worth a Miramarket strategy.")...)...),
				col("yes_pct", "Yes %", "number"), col("change_1d_pts", "1d Δ pts", "number", "renderFn", "greenRed"),
				col("volume_24h", "Vol 24h $", "number", "formatterFn", "int"), col("liquidity", "Liquidity $", "number", "formatterFn", "int"), col("end", "Ends", "dateString"), col("uma", "Resolution", "text"),
				col("id", "Market ID", "text", groupBy("market", "id")...)),
			Refetch: 60000, handler: s.pmTop},
		{ID: "mm_pm_search", Name: "Polymarket — Search", Description: "Search open Polymarket markets by keyword.", Category: "Miramarket", SubCategory: "Polymarket",
			Type: "table", Endpoint: "widgets/pm/search", GridData: grid(40, 12), Source: []string{"Polymarket"},
			Params: []Param{{Name: "query", Value: "bitcoin", Label: "Query", Type: "text"}, groupParam("market", "")},
			Data: cols(col("question", "Market", "text", append([]any{"pinned", "left", "width", 380}, sendToAgent("Research the Polymarket market **{question}** (id {id}): current odds, recent news and social sentiment, and whether there is an edge worth a Miramarket strategy.")...)...),
				col("yes_pct", "Yes %", "number"), col("change_1d_pts", "1d Δ pts", "number", "renderFn", "greenRed"),
				col("volume_24h", "Vol 24h $", "number", "formatterFn", "int"), col("liquidity", "Liquidity $", "number", "formatterFn", "int"), col("end", "Ends", "dateString"), col("uma", "Resolution", "text"),
				col("id", "Market ID", "text", groupBy("market", "id")...)),
			handler: s.pmSearch},
		{ID: "mm_pm_chart", Name: "Polymarket — Probability Chart", Description: "Implied probability history for a Polymarket outcome (market id, slug or URL).",
			Category: "Miramarket", SubCategory: "Polymarket", Type: "lwc", Endpoint: "widgets/pm/chart", GridData: grid(20, 12), Source: []string{"Polymarket"},
			Params: []Param{{Name: "market", Value: "", Label: "Market (id / slug / URL)", Type: "text"}, {Name: "outcome", Value: "", Label: "Outcome", Type: "text"},
				{Name: "interval", Value: "1w", Label: "Window", Type: "text", Options: opts("1 hour=1h", "6 hours=6h", "1 day=1d", "1 week=1w", "1 month=1m", "All=max")}},
			Refetch: 60000, handler: s.pmChart},
		{ID: "mm_pm_book", Name: "Polymarket — Order Book", Description: "Order book of a Polymarket outcome token.", Category: "Miramarket", SubCategory: "Polymarket",
			Type: "table", Endpoint: "widgets/pm/book", GridData: grid(14, 12), Source: []string{"Polymarket"},
			Params: []Param{{Name: "market", Value: "", Label: "Market", Type: "text"}, {Name: "outcome", Value: "", Label: "Outcome", Type: "text"}}, Refetch: 15000, handler: s.pmBook},
		{ID: "mm_pm_comments", Name: "Polymarket — Comments", Description: "Latest comments on a market's event (crowd chatter).", Category: "Miramarket", SubCategory: "Polymarket",
			Type: "newsfeed", Endpoint: "widgets/pm/comments", GridData: grid(14, 14), Source: []string{"Polymarket"},
			Params: []Param{{Name: "market", Value: "", Label: "Market", Type: "text"}}, handler: s.pmComments},
		{ID: "mm_hl_perps", Name: "Hyperliquid — Perps Screener", Description: "Hyperliquid perps on the main dex and the HIP-3 builder dexes (xyz stocks, indices, commodities, FX, rates, pre-IPO): mark, 24h change, funding APR, open interest, volume, max leverage, taker fee.",
			Category: "Miramarket", SubCategory: "Hyperliquid", Type: "table", Endpoint: "widgets/hl/perps", GridData: grid(40, 14), Source: []string{"Hyperliquid"},
			Params: []Param{{Name: "sort", Value: "volume", Label: "Sort", Type: "text", Options: opts("Volume=volume", "Open interest=oi", "Funding APR=funding", "|Funding|=abs_funding", "24h change=change", "|24h change|=abs_change")},
				dexParam(), {Name: "category", Value: "all", Label: "Category", Type: "text", Options: opts("All=all", "Crypto=crypto", "Stocks=stocks", "Indices=indices", "Commodities=commodities", "FX=fx", "Rates=rates", "Pre-IPO=preipo")},
				groupParam("coin", "BTC")},
			Data: cols(col("coin", "Coin", "text", append([]any{"pinned", "left"}, groupBy("coin", "coin")...)...), col("dex", "Dex", "text"), col("category", "Category", "text"),
				col("mark", "Mark", "number"), col("change_24h_pct", "24h %", "number", "renderFn", "greenRed"),
				col("funding_apr_pct", "Funding APR %", "number", "renderFn", "greenRed"), col("oi_usd_m", "OI $M", "number"), col("volume_24h_usd_m", "Vol 24h $M", "number"), col("max_leverage", "Max lev", "number"),
				col("taker_fee_bps", "Taker bps", "number"), col("margin", "Margin", "text")),
			Refetch: 30000, handler: s.hlPerps},
		{ID: "mm_hl_chart", Name: "Hyperliquid — Candles", Description: "Candlestick chart with volume and SMA20/50 for a Hyperliquid perp.", Category: "Miramarket", SubCategory: "Hyperliquid",
			Type: "lwc", Endpoint: "widgets/hl/chart", GridData: grid(24, 14), Source: []string{"Hyperliquid"},
			Params: []Param{{Name: "coin", Value: "BTC", Label: "Coin", Type: "text"}, {Name: "interval", Value: "1h", Label: "Interval", Type: "text", Options: opts("5m", "15m", "1h", "4h", "1d")},
				{Name: "days", Value: 7, Label: "Days", Type: "number"}}, Refetch: 60000, handler: s.hlChart},
		{ID: "mm_hl_funding", Name: "Hyperliquid — Funding", Description: "Hourly funding (annualized) history for a perp.", Category: "Miramarket", SubCategory: "Hyperliquid",
			Type: "chart", Endpoint: "widgets/hl/funding", GridData: grid(16, 12), Source: []string{"Hyperliquid"},
			Params: []Param{{Name: "coin", Value: "BTC", Label: "Coin", Type: "text"}, {Name: "days", Value: 7, Label: "Days", Type: "number"}}, handler: s.hlFunding},
		{ID: "mm_stocks", Name: "Tokenized Stocks — Overview", Description: "Miramarket's B20 stock tokens on Base: token price, Chainlink oracle, pool premium, oracle age.",
			Category: "Miramarket", SubCategory: "Stocks", Type: "table", Endpoint: "widgets/stocks/overview", GridData: grid(40, 12), Source: []string{"Miramarket", "Chainlink", "Aerodrome"},
			Params: []Param{groupParam("symbol", "TSLA")},
			Data: cols(col("token", "Token", "text", append([]any{"pinned", "left"}, groupBy("symbol", "token")...)...), col("name", "Name", "text"), col("token_price", "Token $", "number"), col("oracle_price", "Oracle $", "number"),
				col("premium_bps", "Premium bps", "number", "renderFn", "greenRed"), col("oracle_age_h", "Oracle age h", "number"), col("source", "Condition price", "text"), col("tradable", "Tradable", "boolean")),
			Refetch: 30000, handler: s.stocks},
		{ID: "mm_stock_chart", Name: "Tokenized Stocks — Chart", Description: "Token (on-chain pool) vs underlying equity price, with the HIP-3 perp that trades through nights and weekends.", Category: "Miramarket", SubCategory: "Stocks",
			Type: "chart", Endpoint: "widgets/stocks/chart", GridData: grid(20, 12), Source: []string{"GeckoTerminal", "Yahoo Finance", "Hyperliquid"},
			Params: []Param{{Name: "symbol", Value: "TSLA", Label: "Stock", Type: "text", Options: stockOptions()}, {Name: "days", Value: 7, Label: "Days", Type: "number"}}, handler: s.stockChart},
		{ID: "mm_news", Name: "News Feed", Description: "Google News + crypto outlets for a topic.", Category: "Miramarket", SubCategory: "Research",
			Type: "newsfeed", Endpoint: "widgets/research/news", GridData: grid(14, 18), Source: []string{"Google News", "CoinDesk", "Cointelegraph", "Decrypt", "The Block"},
			Params:  []Param{{Name: "query", Value: "bitcoin", Label: "Topic", Type: "text"}, {Name: "days", Value: 3, Label: "Days", Type: "number"}, {Name: "crypto", Value: true, Label: "Crypto outlets", Type: "boolean"}},
			Refetch: 300000, handler: s.news},
		{ID: "mm_social", Name: "Social Feed", Description: "Reddit, Bluesky, Hacker News and StockTwits posts for a topic (lexicon sentiment tags).", Category: "Miramarket", SubCategory: "Research",
			Type: "table", Endpoint: "widgets/research/social", GridData: grid(26, 16), Source: []string{"Reddit", "Bluesky", "Hacker News", "StockTwits"},
			Params: []Param{{Name: "query", Value: "bitcoin", Label: "Topic", Type: "text"}, {Name: "symbol", Value: "BTC.X", Label: "StockTwits symbol", Type: "text"}, {Name: "days", Value: 3, Label: "Days", Type: "number"}},
			Data: cols(col("time", "Time", "dateString"), col("source", "Source", "text"), col("text", "Post", "text", "width", 460), col("sentiment", "Sentiment", "number", "renderFn", "greenRed"),
				col("engagement", "Engagement", "number"), col("url", "URL", "text")),
			Refetch: 300000, handler: s.social},
		{ID: "mm_sentiment_history", Name: "Sentiment History", Description: "Stored LLM sentiment snapshots for a subject (from the agent and watchlist scanner).",
			Category: "Miramarket", SubCategory: "Research", Type: "chart", Endpoint: "widgets/research/sentiment_history", GridData: grid(20, 12),
			Params:  []Param{{Name: "subject", Value: "", Label: "Subject", Type: "endpoint", OptionsEndpt: "widgets/options/subjects"}, {Name: "days", Value: 30, Label: "Days", Type: "number"}},
			handler: s.sentimentHistory},
		{ID: "mm_watchlist", Name: "Sentiment Watchlist", Description: "Latest sentiment per watchlist subject with change since the previous snapshot.",
			Category: "Miramarket", SubCategory: "Research", Type: "table", Endpoint: "widgets/research/watchlist", GridData: grid(20, 10),
			Data: cols(col("subject", "Subject", "text", "pinned", "left"), col("score", "Score", "number", "renderFn", "greenRed"), col("change", "Δ", "number", "renderFn", "greenRed"),
				col("news", "News", "number"), col("social", "Social", "number"), col("items", "Items", "number"), col("updated", "Updated", "dateString")),
			Refetch: 120000, handler: s.watchlist},
		{ID: "mm_fear_greed", Name: "Crypto Fear & Greed", Description: "Crypto Fear & Greed index (alternative.me).", Category: "Miramarket", SubCategory: "Research",
			Type: "metric", Endpoint: "widgets/research/fear_greed", GridData: grid(8, 5), Source: []string{"alternative.me"}, Refetch: 900000, handler: s.fearGreed},
		{ID: "mm_strategies", Name: "Strategy Drafts", Description: "Strategies created by the agent (local drafts) and their Miramarket sync status.",
			Category: "Miramarket", SubCategory: "Strategies", Type: "table", Endpoint: "widgets/strategies", GridData: grid(40, 10),
			Params: []Param{groupParam("strategy_id", "")},
			Data: cols(col("id", "ID", "text", append([]any{"pinned", "left"}, groupBy("strategy_id", "id")...)...),
				col("name", "Name", "text", append([]any{"width", 220}, sendToAgent("Backtest strategy {id} ({name}) over the last 30 days, compare it with buy & hold, and suggest improvements.")...)...),
				col("summary", "Flow", "text", "width", 520), col("miramarket", "Miramarket", "text"),
				col("last_return_pct", "Last backtest %", "number", "renderFn", "greenRed"), col("updated", "Updated", "dateString")),
			Refetch: 30000, handler: s.strategies},
		{ID: "mm_strategy", Name: "Strategy Detail", Description: "Flow, graph JSON and latest backtest of a strategy draft.", Category: "Miramarket", SubCategory: "Strategies",
			Type: "markdown", Endpoint: "widgets/strategy", GridData: grid(20, 18),
			Params: []Param{{Name: "strategy_id", Value: "", Label: "Strategy", Type: "endpoint", OptionsEndpt: "widgets/options/strategies"}}, Refetch: 30000, handler: s.strategyDetail},
		{ID: "mm_backtests", Name: "Backtests", Description: "Backtest runs with key metrics.", Category: "Miramarket", SubCategory: "Strategies",
			Type: "table", Endpoint: "widgets/backtests", GridData: grid(40, 10),
			Params: []Param{groupParam("backtest_id", "")},
			Data: cols(col("id", "Backtest", "text", append([]any{"pinned", "left"}, groupBy("backtest_id", "id")...)...), col("strategy", "Strategy", "text"), col("return_pct", "Return %", "number", "renderFn", "greenRed"),
				col("buy_hold_pct", "Buy & hold %", "number", "renderFn", "greenRed"), col("max_dd_pct", "Max DD %", "number"), col("sharpe", "Sharpe", "number"),
				col("trades", "Closed trades", "number"), col("window", "Window", "text"), col("at", "Run at", "dateString")),
			Refetch: 30000, handler: s.backtests},
		{ID: "mm_backtest_chart", Name: "Backtest Equity", Description: "Equity curve and drawdown of a backtest.", Category: "Miramarket", SubCategory: "Strategies",
			Type: "chart", Endpoint: "widgets/backtest/chart", GridData: grid(20, 12),
			Params: []Param{{Name: "backtest_id", Value: "", Label: "Backtest", Type: "endpoint", OptionsEndpt: "widgets/options/backtests"}}, handler: s.backtestChart},
		{ID: "mm_reports", Name: "Research Reports", Description: "Reports written by the Miramarket Research agent.", Category: "Miramarket", SubCategory: "Reports",
			Type: "markdown", Endpoint: "widgets/report", GridData: grid(20, 24),
			Params: []Param{{Name: "report_id", Value: "", Label: "Report", Type: "endpoint", OptionsEndpt: "widgets/options/reports"}}, Refetch: 60000, handler: s.report},
		{ID: "mm_macro", Name: "Macro — Key Indicators", Description: "US macro dashboard from FRED: rates, inflation, jobs, growth, dollar, oil, VIX, liquidity. Latest value, change and year-over-year. Click a row to chart it.",
			Category: "Macro", SubCategory: "FRED", Type: "table", Endpoint: "widgets/macro/indicators", GridData: grid(18, 22), Source: []string{"FRED"},
			Params: []Param{{Name: "group", Value: "key", Label: "Set", Type: "text", Options: macroGroups()}, groupParam("series", "DGS2,DGS10,DFF")},
			Data: cols(col("indicator", "Indicator", "text", append([]any{"pinned", "left", "width", 220}, groupBy("series", "id")...)...), col("latest", "Latest", "number"),
				col("change", "Δ prev", "number", "renderFn", "greenRed"), col("yoy_pct", "YoY %", "number", "renderFn", "greenRed"),
				col("change_1y", "1y Δ pts", "number", "renderFn", "greenRed"), col("date", "As of", "text"),
				col("units", "Units", "text"), col("id", "FRED id", "text")),
			Refetch: 3600000, handler: s.macro},
		{ID: "mm_fred_chart", Name: "Macro — FRED Chart", Description: "Chart up to 6 FRED series (comma-separated ids) as levels, changes or year-over-year %.",
			Category: "Macro", SubCategory: "FRED", Type: "chart", Endpoint: "widgets/macro/chart", GridData: grid(22, 12), Source: []string{"FRED"},
			Params: []Param{{Name: "series", Value: "DGS2,DGS10,DFF", Label: "Series", Type: "text"},
				{Name: "transform", Value: "level", Label: "Show", Type: "text", Options: opts("Level=level", "Change=change", "% change=pct", "YoY %=yoy")},
				{Name: "years", Value: 3, Label: "Years", Type: "number"}}, Refetch: 3600000, handler: s.fredChart},
		{ID: "mm_sec_filings", Name: "SEC — Filings", Description: "Recent SEC EDGAR filings (10-K, 10-Q, 8-K events, Form 4 insider trades) for a company or the stock behind a token.",
			Category: "Macro", SubCategory: "SEC", Type: "table", Endpoint: "widgets/sec/filings", GridData: grid(16, 12), Source: []string{"SEC EDGAR"},
			Params: []Param{{Name: "symbol", Value: "TSLA", Label: "Company", Type: "text"}, {Name: "forms", Value: "", Label: "Forms", Type: "text",
				Options: opts("All=", "Reports (10-K, 10-Q)=10-K,10-Q", "Events (8-K)=8-K", "Insider (Form 4)=4", "Offerings=S-1,S-3,424B4,424B5")}},
			Data: cols(col("filed", "Filed", "text"), col("form", "Form", "text"), col("items", "8-K items", "text"), col("description", "Description", "text", "width", 200),
				col("period", "Period", "text"), col("url", "Document", "text")),
			Refetch: 1800000, handler: s.secFilings},
		{ID: "mm_sec_financials", Name: "SEC — Financials", Description: "Reported revenue, margins, EPS, cash flow, cash and debt from a company's XBRL filings (USD millions).",
			Category: "Macro", SubCategory: "SEC", Type: "table", Endpoint: "widgets/sec/financials", GridData: grid(24, 12), Source: []string{"SEC EDGAR"},
			Params: []Param{{Name: "symbol", Value: "TSLA", Label: "Company", Type: "text"}, {Name: "period", Value: "annual", Label: "Period", Type: "text", Options: opts("Annual=annual", "Quarterly=quarterly")}},
			Data: cols(col("period", "Period", "text", "pinned", "left"), col("end", "Ends", "text"), col("revenue_m", "Revenue $M", "number"),
				col("gross_margin_pct", "Gross %", "number"), col("operating_margin_pct", "Op. %", "number"), col("net_income_m", "Net income $M", "number", "renderFn", "greenRed"),
				col("eps_diluted", "EPS (dil.)", "number", "renderFn", "greenRed"), col("free_cash_flow_m", "FCF $M", "number", "renderFn", "greenRed"),
				col("cash_m", "Cash $M", "number"), col("long_term_debt_m", "LT debt $M", "number")),
			Refetch: 21600000, handler: s.secFinancials},
	}, s.extraDefs()...)
}

// extraDefs are the widget families kept in their own files.
func (s *Server) extraDefs() []*Def {
	var out []*Def
	for _, f := range []func() []*Def{s.runDefs, s.thesisDefs, s.oppDefs, s.flowDefs, s.calendarDefs, s.mapDefs, s.liveDefs, s.accountDefs, s.preflightDefs, s.replayDefs, s.qualityDefs, s.kalshiDefs, s.basisDefs} {
		out = append(out, f()...)
	}
	return out
}

func stockOptions() []Option {
	var out []Option
	for _, t := range basestocks.Catalog {
		if t.Pool != "" {
			out = append(out, Option{Label: t.Symbol + " — " + t.Name, Value: t.Underlying})
		}
	}
	return out
}

// Register mounts widgets.json, apps.json, option endpoints and every widget.
func (s *Server) Register(mux *http.ServeMux, wrap func(http.HandlerFunc) http.HandlerFunc) {
	defs := s.Defs()
	catalog := map[string]*Def{}
	for _, d := range defs {
		catalog[d.ID] = d
		d := d
		mux.HandleFunc("GET /"+d.Endpoint, wrap(func(w http.ResponseWriter, r *http.Request) {
			q := query{v: map[string]string{}, theme: r.URL.Query().Get("theme")}
			for k, vs := range r.URL.Query() {
				if len(vs) > 0 {
					q.v[k] = vs[0]
				}
			}
			ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
			defer cancel()
			ctx, asOf := httpx.WithAsOf(ctx)
			v, err := d.handler(ctx, q)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"detail": err.Error()})
				return
			}
			// Freshness for the widget badge: when the oldest upstream data
			// behind this response was fetched, and where it came from.
			at, ok := asOf.Time()
			if !ok {
				at = time.Now()
			}
			w.Header().Set("X-As-Of", at.UTC().Format(time.RFC3339))
			if len(d.Source) > 0 {
				w.Header().Set("X-Source", strings.Join(d.Source, ", "))
			}
			writeJSON(w, http.StatusOK, v)
		}))
	}
	mux.HandleFunc("GET /widgets.json", wrap(func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, catalog) }))
	mux.HandleFunc("GET /apps.json", wrap(func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, apps()) }))
	mux.HandleFunc("GET /widgets/options/{kind}", wrap(s.options))
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) options(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var out []Option
	switch r.PathValue("kind") {
	case "strategies":
		rows, _ := s.Store.ListStrategies(ctx, 100)
		for _, x := range rows {
			out = append(out, Option{Label: x.Name + " (" + x.ID + ")", Value: x.ID})
		}
	case "backtests":
		rows, _ := s.Store.ListBacktests(ctx, "", 100)
		names := map[string]string{}
		for _, b := range rows {
			if _, ok := names[b.StrategyID]; !ok {
				if st, err := s.Store.GetStrategy(ctx, b.StrategyID); err == nil {
					names[b.StrategyID] = st.Name
				}
			}
			var m backtest.Metrics
			_ = json.Unmarshal(b.Metrics, &m)
			out = append(out, Option{Label: fmt.Sprintf("%s · %+.1f%% · %s", short(names[b.StrategyID], 30), m.TotalReturnPct, b.CreatedAt.Format("01-02 15:04")), Value: b.ID})
		}
	case "reports":
		rows, _ := s.Store.ListReports(ctx, 100)
		for _, x := range rows {
			out = append(out, Option{Label: x.Title + " · " + x.CreatedAt.Format("2006-01-02"), Value: x.ID})
		}
	case "runs":
		out = s.runOptions(ctx)
	case "theses":
		out = s.thesisOptions(ctx)
	case "opps":
		out = s.oppOptions(ctx)
	case "subjects":
		ws, _ := s.Store.Watchlist(ctx)
		for _, x := range ws {
			out = append(out, Option{Label: x.Subject, Value: x.Subject})
		}
	}
	if out == nil {
		out = []Option{}
	}
	writeJSON(w, 200, out)
}

func short(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

func r2(f float64) float64 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return math.Round(f*100) / 100
}

// ---------- Polymarket ----------

func pmRows(ms []polymarket.Market) []map[string]any {
	rows := make([]map[string]any, 0, len(ms))
	for _, m := range ms {
		end := m.EndDate
		if len(end) >= 10 {
			end = end[:10]
		}
		rows = append(rows, map[string]any{"question": m.Question, "yes_pct": r2(m.YesPrice * 100), "change_1d_pts": r2(m.Change1d * 100),
			"volume_24h": math.Round(m.Volume24h), "liquidity": math.Round(m.Liquidity), "end": end, "uma": m.UMAStatus, "id": m.ID, "url": m.URL})
	}
	return rows
}

func (s *Server) pmTop(ctx context.Context, q query) (any, error) {
	ms, err := s.M.PM.Top(ctx, q.s("category", ""), q.s("order", "volume24hr"), q.i("limit", 50))
	if err != nil {
		return nil, err
	}
	return pmRows(ms), nil
}

func (s *Server) pmSearch(ctx context.Context, q query) (any, error) {
	ms, err := s.M.PM.Search(ctx, q.s("query", "bitcoin"), 30, false)
	if err != nil {
		return nil, err
	}
	return pmRows(ms), nil
}

func (s *Server) resolvePM(ctx context.Context, ref string) (*polymarket.Market, error) {
	if ref == "" {
		top, err := s.M.PM.Top(ctx, "", "volume24hr", 1)
		if err != nil || len(top) == 0 {
			return nil, fmt.Errorf("enter a market id, slug or URL")
		}
		return &top[0], nil
	}
	m, err := s.M.PM.Resolve(ctx, ref)
	if err != nil {
		found, serr := s.M.PM.Search(ctx, ref, 1, true)
		if serr != nil || len(found) == 0 {
			return nil, err
		}
		return &found[0], nil
	}
	return m, nil
}

func outcomeIndex(m *polymarket.Market, outcome string) int {
	for i, o := range m.Outcomes {
		if strings.EqualFold(o, outcome) {
			return i
		}
	}
	return 0
}

func (s *Server) pmBook(ctx context.Context, q query) (any, error) {
	m, err := s.resolvePM(ctx, q.s("market", ""))
	if err != nil {
		return nil, err
	}
	idx := outcomeIndex(m, q.s("outcome", ""))
	b, err := s.M.PM.Book(ctx, m.TokenIDs[idx])
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	for i := 0; i < 15; i++ {
		row := map[string]any{"level": i + 1}
		if i < len(b.Bids) {
			row["bid"], row["bid_size"] = b.Bids[i].Price, math.Round(b.Bids[i].Size)
		}
		if i < len(b.Asks) {
			row["ask"], row["ask_size"] = b.Asks[i].Price, math.Round(b.Asks[i].Size)
		}
		rows = append(rows, row)
	}
	return map[string]any{"rows": rows, "_live": map[string]any{"topics": []string{"pm:book:" + m.TokenIDs[idx]}, "mode": "book", "level": true}}, nil
}

func (s *Server) pmComments(ctx context.Context, q query) (any, error) {
	m, err := s.resolvePM(ctx, q.s("market", ""))
	if err != nil {
		return nil, err
	}
	cs, err := s.M.PM.Comments(ctx, m.EventID, 40)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, c := range cs {
		out = append(out, map[string]any{"title": short(c.Body, 90), "date": c.Time, "author": c.Author, "excerpt": short(c.Body, 280), "body": c.Body})
	}
	return out, nil
}

// ---------- Hyperliquid ----------

// dexParam picks the perp dexes a widget lists.
func dexParam() Param {
	return Param{Name: "dex", Value: "all", Label: "Dex", Type: "text", Options: opts("All dexes=all", "Main (crypto)=main", "HIP-3 only=hip3", "xyz", "para", "mkts", "io")}
}

func (s *Server) hlPerps(ctx context.Context, q query) (any, error) {
	ps, err := s.M.HL.Perps(ctx)
	if err != nil {
		return nil, err
	}
	ps = hyperliquid.FilterCategory(hyperliquid.FilterDex(ps, q.s("dex", "all")), q.s("category", "all"))
	key := map[string]func(p hyperliquid.Perp) float64{
		"oi": func(p hyperliquid.Perp) float64 { return p.OIUSD }, "funding": func(p hyperliquid.Perp) float64 { return p.FundingAPR },
		"abs_funding": func(p hyperliquid.Perp) float64 { return math.Abs(p.FundingAPR) }, "change": func(p hyperliquid.Perp) float64 { return p.Change24hPct },
		"abs_change": func(p hyperliquid.Perp) float64 { return math.Abs(p.Change24hPct) },
	}[q.s("sort", "volume")]
	if key != nil {
		sort.SliceStable(ps, func(i, j int) bool { return key(ps[i]) > key(ps[j]) })
	}
	rows := make([]map[string]any, 0, len(ps))
	for _, p := range ps {
		dex, margin := p.Dex, "cross"
		if dex == "" {
			dex = "main"
		}
		if p.Isolated() {
			margin = "isolated"
		}
		rows = append(rows, map[string]any{"coin": p.Coin, "dex": dex, "category": p.Category, "mark": p.MarkPx, "change_24h_pct": p.Change24hPct, "funding_apr_pct": p.FundingAPR,
			"oi_usd_m": r2(p.OIUSD / 1e6), "volume_24h_usd_m": r2(p.Volume24hUSD / 1e6), "max_leverage": p.MaxLeverage, "taker_fee_bps": p.TakerFeeBps, "margin": margin})
	}
	return rows, nil
}

func (s *Server) hlFunding(ctx context.Context, q query) (any, error) {
	coin, _, err := s.M.HL.NormalizeCoin(ctx, q.s("coin", "BTC"))
	if err != nil {
		return nil, err
	}
	fs, err := s.M.HL.FundingHistory(ctx, coin, time.Now().Add(-time.Duration(q.f("days", 7)*24*float64(time.Hour))))
	if err != nil {
		return nil, err
	}
	x, y := make([]string, len(fs)), make([]float64, len(fs))
	for i, f := range fs {
		x[i], y[i] = time.UnixMilli(f.Time).UTC().Format(time.RFC3339), f.APR
	}
	f := newFig(q.theme, coin+" funding (APR %)")
	f.bar(q.theme, "Funding APR %", x, y, signColors(y), nil)
	return f, nil
}

// ---------- Macro & filings ----------

// keyMacro is the default "Key indicators" set of the macro table.
var keyMacro = []string{"DFF", "DGS2", "DGS10", "T10Y2Y", "T5YIE", "CPIAUCSL", "CPILFESL", "PCEPILFE", "UNRATE", "PAYEMS", "ICSA",
	"A191RL1Q225SBEA", "VIXCLS", "BAMLH0A0HYM2", "DTWEXBGS", "DCOILWTICO", "WALCL"}

func macroGroups() []Option {
	out := []Option{{"Key indicators", "key"}, {"All", "all"}}
	for _, g := range fred.Groups() {
		out = append(out, Option{g, g})
	}
	return out
}

func (s *Server) macro(ctx context.Context, q query) (any, error) {
	set := q.s("group", "key")
	var infos []fred.Info
	for _, p := range fred.Popular {
		if set == "all" || p.Group == set || (set == "key" && slices.Contains(keyMacro, p.ID)) {
			infos = append(infos, p)
		}
	}
	if len(infos) == 0 {
		return nil, fmt.Errorf("unknown set %q", set)
	}
	rows := make([]map[string]any, len(infos))
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	from := time.Now().AddDate(-2, 0, 0)
	for i, p := range infos {
		wg.Add(1)
		go func(i int, p fred.Info) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			row := map[string]any{"id": p.ID, "indicator": p.Title, "group": p.Group, "units": p.Units}
			rows[i] = row
			sr, err := s.FRED.Get(ctx, p.ID, from)
			if err != nil {
				row["date"] = "unavailable"
				return
			}
			l := fred.Summarize(sr)
			row["latest"], row["date"] = round(l.Value, 3), l.Date
			if l.Prev != nil {
				row["change"] = round(l.Value-*l.Prev, 3)
			}
			switch {
			case fred.RateLike(p.Units) && l.YearAgo != nil:
				row["change_1y"] = round(l.Value-*l.YearAgo, 2)
			case l.YoYPct != nil:
				row["yoy_pct"] = round(*l.YoYPct, 2)
			}
		}(i, p)
	}
	wg.Wait()
	return rows, nil
}

func (s *Server) fredChart(ctx context.Context, q query) (any, error) {
	var ids []string
	for _, id := range strings.Split(q.s("series", "DGS2,DGS10,DFF"), ",") {
		if id = strings.TrimSpace(id); id != "" && len(ids) < 6 {
			ids = append(ids, id)
		}
	}
	mode := q.s("transform", "level")
	years := q.f("years", 3)
	from := time.Now().AddDate(0, 0, -int(years*365))
	suffix := map[string]string{fred.Change: " (change)", fred.Pct: " (% change)", fred.YoY: " (YoY %)"}[mode]
	f := newFig(q.theme, strings.Join(ids, ", ")+suffix)
	var errs []string
	for i, id := range ids {
		sr, err := s.FRED.Get(ctx, id, from.AddDate(-1, 0, 0))
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		obs, err := fred.Apply(sr.Obs, mode)
		if err != nil {
			return nil, err
		}
		var x []string
		var y []float64
		for _, o := range obs {
			if !o.Date.Before(from) {
				x, y = append(x, o.Date.Format("2006-01-02")), append(y, o.Value)
			}
		}
		name := sr.ID
		if sr.Title != sr.ID {
			name += " · " + sr.Title
		}
		f.line(q.theme, name, x, y, i, nil)
	}
	if len(f.Data) == 0 {
		return nil, fmt.Errorf("no FRED data: %s", strings.Join(errs, "; "))
	}
	return f, nil
}

// secCompany resolves a widget's symbol, mapping Miramarket stock tokens
// (TSLAc, MUc, …) to their underlying ticker first.
func (s *Server) secCompany(ctx context.Context, q query) (sec.Company, error) {
	if !s.SEC.Configured() {
		return sec.Company{}, sec.ErrNotConfigured
	}
	sym := q.s("symbol", "TSLA")
	if t, ok := basestocks.Lookup(sym); ok {
		sym = t.Underlying
	}
	return s.SEC.Lookup(ctx, sym)
}

func (s *Server) secFilings(ctx context.Context, q query) (any, error) {
	co, err := s.secCompany(ctx, q)
	if err != nil {
		return nil, err
	}
	var forms []string
	for _, f := range strings.Split(q.s("forms", ""), ",") {
		if f = strings.TrimSpace(f); f != "" {
			forms = append(forms, f)
		}
	}
	_, fs, err := s.SEC.Filings(ctx, co, forms, 40)
	if err != nil {
		return nil, err
	}
	rows := make([]map[string]any, 0, len(fs))
	for _, f := range fs {
		rows = append(rows, map[string]any{"filed": f.FiledAt, "form": f.Form, "items": f.Items, "description": f.Description, "period": f.ReportDate, "url": f.URL})
	}
	return rows, nil
}

func (s *Server) secFinancials(ctx context.Context, q query) (any, error) {
	co, err := s.secCompany(ctx, q)
	if err != nil {
		return nil, err
	}
	_, ps, err := s.SEC.Financials(ctx, co, q.s("period", "annual") == "quarterly", 8)
	if err != nil {
		return nil, err
	}
	rows := make([]map[string]any, 0, len(ps))
	for _, p := range ps {
		row := map[string]any{"period": p.Period, "end": p.End}
		for k, v := range p.Values {
			if strings.HasSuffix(k, "_pct") || k == "eps_diluted" {
				row[k] = round(v, 2)
			} else {
				row[k+"_m"] = round(v/1e6, 1)
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func round(f float64, p int) float64 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	m := math.Pow(10, float64(p))
	return math.Round(f*m) / m
}

// ---------- Stocks ----------

func (s *Server) stocks(ctx context.Context, q query) (any, error) {
	qs, err := s.M.BS.Quotes(ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]map[string]any, 0, len(qs))
	for _, x := range qs {
		rows = append(rows, map[string]any{"token": x.Symbol, "name": x.Name, "token_price": r2(x.TokenPrice), "oracle_price": r2(x.OraclePrice),
			"premium_bps": x.PoolPremiumBps, "oracle_age_h": r2(float64(x.OracleAgeSeconds) / 3600), "source": x.PriceSource, "tradable": x.Tradable, "address": x.Address})
	}
	return rows, nil
}

func (s *Server) stockChart(ctx context.Context, q query) (any, error) {
	t, ok := basestocks.Lookup(q.s("symbol", "TSLA"))
	if !ok {
		return nil, fmt.Errorf("unknown stock; supported: %s", markets.StockList())
	}
	days := q.f("days", 7)
	f := newFig(q.theme, t.Symbol+" token vs "+t.Underlying)
	if bars, err := s.M.BS.TokenHistory(ctx, t, "hour", 1, int(days*24)); err == nil {
		x, y := make([]string, len(bars)), make([]float64, len(bars))
		for i, b := range bars {
			x[i], y[i] = time.Unix(b.T, 0).UTC().Format(time.RFC3339), b.Close
		}
		f.line(q.theme, t.Symbol+" (on-chain)", x, y, 0, nil)
	}
	if _, bars, err := s.M.BS.Equity(ctx, t.Underlying, "1mo", "1h"); err == nil {
		cut := time.Now().Add(-time.Duration(days * 24 * float64(time.Hour))).Unix()
		var x []string
		var y []float64
		for _, b := range bars {
			if b.T >= cut {
				x, y = append(x, time.Unix(b.T, 0).UTC().Format(time.RFC3339)), append(y, b.Close)
			}
		}
		f.line(q.theme, t.Underlying+" (Nasdaq/NYSE)", x, y, 1, map[string]any{"mode": "lines+markers", "marker": map[string]any{"size": 3}})
	}
	// The HIP-3 perp trades through nights and weekends.
	if p, ok := s.M.StockPerp(ctx, t.Underlying); ok {
		end := time.Now()
		if cs, err := s.M.HL.Candles(ctx, p.Coin, "1h", end.Add(-time.Duration(days*24*float64(time.Hour))), end); err == nil && len(cs) > 0 {
			x, y := make([]string, len(cs)), make([]float64, len(cs))
			for i, c := range cs {
				x[i], y[i] = time.UnixMilli(c.T).UTC().Format(time.RFC3339), c.Close // bar open, like the other series
			}
			_, _, pal := palette(q.theme)
			f.line(q.theme, p.Coin+" perp (24/7)", x, y, 2, map[string]any{"line": map[string]any{"color": pal[2%len(pal)], "width": 1.4, "dash": "dot"}})
		}
	}
	if len(f.Data) == 0 {
		return nil, fmt.Errorf("no data for %s", t.Symbol)
	}
	return f, nil
}

// ---------- Research ----------

func (s *Server) news(ctx context.Context, q query) (any, error) {
	items, _ := s.R.News(ctx, q.s("query", "bitcoin"), research.NewsOptions{Days: q.i("days", 3), Limit: 50, Crypto: q.b("crypto", true)})
	out := []map[string]any{}
	for _, it := range items {
		body := it.Text
		if body == "" {
			body = it.Title
		}
		if it.URL != "" {
			body += "\n\n[" + it.Source + "](" + it.URL + ")"
		}
		out = append(out, map[string]any{"title": it.Title, "date": it.Time.Format(time.RFC3339), "author": it.Author, "excerpt": short(it.Text, 240), "body": body})
	}
	return out, nil
}

func (s *Server) social(ctx context.Context, q query) (any, error) {
	items, _ := s.R.Social(ctx, q.s("query", "bitcoin"), research.SocialOptions{Symbol: q.s("symbol", ""), Days: q.i("days", 3), Limit: 80})
	research.LexiconScore(q.s("query", ""), items)
	rows := make([]map[string]any, 0, len(items))
	for _, it := range items {
		sc := 0.0
		if it.Sentiment != nil {
			sc = r2(*it.Sentiment)
		}
		rows = append(rows, map[string]any{"time": it.Time.Format("2006-01-02 15:04"), "source": it.Source, "text": short(it.Body(), 300), "sentiment": sc, "engagement": it.Engagement, "url": it.URL})
	}
	return rows, nil
}

func (s *Server) sentimentHistory(ctx context.Context, q query) (any, error) {
	subject := q.s("subject", "")
	if subject == "" {
		ws, _ := s.Store.Watchlist(ctx)
		if len(ws) == 0 {
			return nil, fmt.Errorf("pick a subject (add one to the watchlist via the agent)")
		}
		subject = ws[0].Subject
	}
	pts, err := s.Store.SentimentHistory(ctx, subject, time.Now().AddDate(0, 0, -q.i("days", 30)))
	if err != nil {
		return nil, err
	}
	f := newFig(q.theme, "Sentiment: "+subject)
	var x []string
	var y, ny, sy []float64
	for _, p := range pts {
		x = append(x, p.Time.Format(time.RFC3339))
		y = append(y, r2(p.Score))
		ny = append(ny, ptrF(p.NewsScore))
		sy = append(sy, ptrF(p.SocialScore))
	}
	f.line(q.theme, "Overall", x, y, 0, map[string]any{"mode": "lines+markers"})
	f.line(q.theme, "News", x, ny, 1, map[string]any{"line": map[string]any{"dash": "dot"}})
	f.line(q.theme, "Social", x, sy, 2, map[string]any{"line": map[string]any{"dash": "dot"}})
	f.Layout["yaxis"].(map[string]any)["range"] = []float64{-1, 1}
	return f, nil
}

func ptrF(p *float64) float64 {
	if p == nil {
		return math.NaN()
	}
	return r2(*p)
}

func ptr(p *float64) any {
	if p == nil {
		return nil
	}
	return r2(*p)
}

func httpxReq(u string) httpx.Req { return httpx.Req{URL: u, TTL: 30 * time.Minute} }

func (s *Server) watchlist(ctx context.Context, q query) (any, error) {
	ws, err := s.Store.Watchlist(ctx)
	if err != nil {
		return nil, err
	}
	rows := []map[string]any{}
	for _, w := range ws {
		pts, _ := s.Store.SentimentHistory(ctx, w.Subject, time.Now().AddDate(0, 0, -30))
		row := map[string]any{"subject": w.Subject}
		if n := len(pts); n > 0 {
			last := pts[n-1]
			row["score"], row["items"], row["updated"] = r2(last.Score), last.N, last.Time.Format("2006-01-02 15:04")
			row["news"], row["social"] = ptr(last.NewsScore), ptr(last.SocialScore)
			if n > 1 {
				row["change"] = r2(last.Score - pts[n-2].Score)
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func (s *Server) fearGreed(ctx context.Context, q query) (any, error) {
	var raw struct {
		Data []struct {
			Value string `json:"value"`
			Class string `json:"value_classification"`
		} `json:"data"`
	}
	if err := s.R.H.JSON(ctx, httpxReq("https://api.alternative.me/fng/?limit=2"), &raw); err != nil {
		return nil, err
	}
	if len(raw.Data) == 0 {
		return nil, fmt.Errorf("no data")
	}
	cur, _ := strconv.Atoi(raw.Data[0].Value)
	m := map[string]any{"label": "Fear & Greed — " + raw.Data[0].Class, "value": strconv.Itoa(cur)}
	if len(raw.Data) > 1 {
		prev, _ := strconv.Atoi(raw.Data[1].Value)
		m["delta"] = strconv.Itoa(cur - prev)
	}
	return []map[string]any{m}, nil
}

// ---------- Strategies, backtests, reports ----------

func (s *Server) strategies(ctx context.Context, q query) (any, error) {
	rows, err := s.Store.ListStrategies(ctx, 100)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, r := range rows {
		mm := "local draft"
		if r.MiramarketID != "" {
			mm = r.MiramarketStatus + " · " + r.MiramarketID
		}
		row := map[string]any{"id": r.ID, "name": r.Name, "summary": oneLine(r.Summary), "miramarket": mm, "updated": r.UpdatedAt.Format("2006-01-02 15:04")}
		if bts, _ := s.Store.ListBacktests(ctx, r.ID, 1); len(bts) > 0 {
			var m backtest.Metrics
			_ = json.Unmarshal(bts[0].Metrics, &m)
			row["last_return_pct"] = m.TotalReturnPct
		}
		out = append(out, row)
	}
	return out, nil
}

func oneLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	if len(lines) > 1 {
		lines = lines[1:]
	}
	return short(strings.Join(lines, " → "), 400)
}

func (s *Server) strategyDetail(ctx context.Context, q query) (any, error) {
	id := q.s("strategy_id", "")
	if id == "" {
		rows, _ := s.Store.ListStrategies(ctx, 1)
		if len(rows) == 0 {
			return "No strategies yet. Ask the Miramarket Research agent to build one.", nil
		}
		id = rows[0].ID
	}
	r, err := s.Store.GetStrategy(ctx, id)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## %s\n`%s` · updated %s", r.Name, r.ID, r.UpdatedAt.Format("2006-01-02 15:04 UTC"))
	if r.MiramarketID != "" {
		fmt.Fprintf(&b, " · Miramarket **%s** `%s`", r.MiramarketStatus, r.MiramarketID)
	}
	b.WriteString("\n\n### Flow\n```\n" + r.Summary + "```\n")
	var val struct {
		Warnings []string `json:"warnings"`
	}
	if json.Unmarshal(r.Validation, &val) == nil && len(val.Warnings) > 0 {
		b.WriteString("\n### Warnings\n")
		for _, w := range val.Warnings {
			b.WriteString("- " + w + "\n")
		}
	}
	if bts, _ := s.Store.ListBacktests(ctx, r.ID, 5); len(bts) > 0 {
		b.WriteString("\n### Backtests\n| Run | Return % | Buy&hold % | Max DD % | Sharpe | Closed trades | Window |\n|---|---|---|---|---|---|---|\n")
		for _, bt := range bts {
			var m backtest.Metrics
			_ = json.Unmarshal(bt.Metrics, &m)
			fmt.Fprintf(&b, "| `%s` | %.2f | %.2f | %.2f | %.2f | %d | %s → %s |\n", bt.ID, m.TotalReturnPct, m.BenchmarkPct, m.MaxDrawdownPct, m.Sharpe, m.ClosedTrades, m.StartTime, m.EndTime)
		}
	}
	pretty, _ := json.MarshalIndent(json.RawMessage(r.Graph), "", "  ")
	b.WriteString("\n### Miramarket strategy JSON\n```json\n" + string(pretty) + "\n```\n")
	return b.String(), nil
}

func (s *Server) backtests(ctx context.Context, q query) (any, error) {
	rows, err := s.Store.ListBacktests(ctx, "", 100)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	out := []map[string]any{}
	for _, b := range rows {
		if _, ok := names[b.StrategyID]; !ok {
			if st, err := s.Store.GetStrategy(ctx, b.StrategyID); err == nil {
				names[b.StrategyID] = st.Name
			}
		}
		var m backtest.Metrics
		_ = json.Unmarshal(b.Metrics, &m)
		out = append(out, map[string]any{"id": b.ID, "strategy": names[b.StrategyID], "return_pct": m.TotalReturnPct, "buy_hold_pct": m.BenchmarkPct,
			"max_dd_pct": m.MaxDrawdownPct, "sharpe": m.Sharpe, "trades": m.ClosedTrades, "window": m.StartTime + " → " + m.EndTime, "at": b.CreatedAt.Format("2006-01-02 15:04")})
	}
	return out, nil
}

func (s *Server) backtestChart(ctx context.Context, q query) (any, error) {
	id := q.s("backtest_id", "")
	if id == "" {
		rows, _ := s.Store.ListBacktests(ctx, "", 1)
		if len(rows) == 0 {
			return emptyFig(q.theme, "No backtests yet. Ask the agent to backtest a strategy."), nil
		}
		id = rows[0].ID
	}
	bt, err := s.Store.GetBacktest(ctx, id)
	if err != nil {
		return nil, err
	}
	var res backtest.Result
	if err := json.Unmarshal(bt.Result, &res); err != nil {
		return nil, err
	}
	idx := quant.Downsample(len(res.Equity), 1500)
	x, eq, dd := make([]string, len(idx)), make([]float64, len(idx)), make([]float64, len(idx))
	for k, i := range idx {
		p := res.Equity[i]
		x[k], eq[k], dd[k] = time.Unix(p.T, 0).UTC().Format(time.RFC3339), p.Equity, p.Drawdown
	}
	f := newFig(q.theme, fmt.Sprintf("Equity — %+.2f%% (buy & hold %+.2f%%)", res.Metrics.TotalReturnPct, res.Metrics.BenchmarkPct))
	f.line(q.theme, "Equity $", x, eq, 0, nil)
	f.line(q.theme, "Drawdown %", x, dd, 3, map[string]any{"yaxis": "y2", "fill": "tozeroy", "fillcolor": "rgba(248,113,113,0.12)"})
	f.Layout["yaxis"].(map[string]any)["domain"] = []float64{0.3, 1}
	y2 := copyMap(f.Layout["yaxis"].(map[string]any))
	y2["domain"] = []float64{0, 0.25}
	y2["ticksuffix"] = "%"
	f.Layout["yaxis2"] = y2
	return f, nil
}

func (s *Server) report(ctx context.Context, q query) (any, error) {
	id := q.s("report_id", "")
	if id == "" {
		rows, _ := s.Store.ListReports(ctx, 1)
		if len(rows) == 0 {
			return "No reports yet. Ask the agent for a deep-research report.", nil
		}
		id = rows[0].ID
	}
	r, err := s.Store.GetReport(ctx, id)
	if err != nil {
		return nil, err
	}
	return fmt.Sprintf("# %s\n_%s · `%s`_\n\n%s", r.Title, r.CreatedAt.Format("2006-01-02 15:04 UTC"), r.ID, r.Markdown), nil
}

// CatalogEntry summarizes a widget for the agent (dashboard app building).
type CatalogEntry struct {
	ID, Name, Description string
	W, H                  int
	Params                []string
}

func (s *Server) Catalog() []CatalogEntry {
	var out []CatalogEntry
	for _, d := range s.Defs() {
		e := CatalogEntry{ID: d.ID, Name: d.Name, Description: d.Description, W: d.GridData["w"], H: d.GridData["h"]}
		for _, p := range d.Params {
			if p.Show == nil || *p.Show {
				e.Params = append(e.Params, p.Name)
			}
		}
		out = append(out, e)
	}
	return out
}
