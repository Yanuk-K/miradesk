package widgets

import (
	"bytes"
	"encoding/json"
)

// apps.json: MiraDesk's default "Miramarket Research" dashboard. Layout
// items reference widget ids from widgets.json; grid is 40 columns wide.

type layoutItem struct {
	I      string         `json:"i"`
	X      int            `json:"x"`
	Y      int            `json:"y"`
	W      int            `json:"w"`
	H      int            `json:"h"`
	State  map[string]any `json:"state,omitempty"`
	Groups []string       `json:"groups,omitempty"`
}

// Linked-parameter groups: a table click (cellOnClick groupBy) or a param
// change in one member updates every widget in the group.
var appGroups = []map[string]any{
	{"name": "Group 1", "type": "param", "paramName": "market", "defaultValue": "", "widgetIds": []string{"mm_pm_search", "mm_pm_top", "mm_pm_chart", "mm_pm_book", "mm_pm_comments", "mm_pm_flow", "mm_pm_holders", "mm_pm_tape", "mm_pm_map", "mm_acct_positions", "mm_acct_activity", "mm_pm_kalshi"}},
	{"name": "Group 2", "type": "param", "paramName": "coin", "defaultValue": "BTC", "widgetIds": []string{"mm_hl_perps", "mm_hl_chart", "mm_hl_funding", "mm_hl_map", "mm_hl_book", "mm_hl_tape"}},
	{"name": "Group 3", "type": "param", "paramName": "symbol", "defaultValue": "TSLA", "widgetIds": []string{"mm_stocks", "mm_stock_chart", "mm_sec_filings", "mm_sec_financials", "mm_stock_basis"}},
	{"name": "Group 4", "type": "param", "paramName": "strategy_id", "defaultValue": "", "widgetIds": []string{"mm_strategies", "mm_strategy", "mm_preflight"}},
	{"name": "Group 5", "type": "param", "paramName": "backtest_id", "defaultValue": "", "widgetIds": []string{"mm_backtests", "mm_backtest_chart"}},
	{"name": "Group 6", "type": "param", "paramName": "series", "defaultValue": "DGS2,DGS10,DFF", "widgetIds": []string{"mm_macro", "mm_fred_chart"}},
	{"name": "Group 7", "type": "param", "paramName": "mm_strategy", "defaultValue": "", "widgetIds": []string{"mm_runs", "mm_run_detail", "mm_run_fills", "mm_run_replay", "mm_run_legs"}},
	{"name": "Group 8", "type": "param", "paramName": "thesis_id", "defaultValue": "", "widgetIds": []string{"mm_theses", "mm_thesis", "mm_thesis_chart"}},
	{"name": "Group 9", "type": "param", "paramName": "opp_id", "defaultValue": "", "widgetIds": []string{"mm_opps", "mm_opp"}},
	{"name": "Group 10", "type": "param", "paramName": "trader", "defaultValue": "", "widgetIds": []string{"mm_pm_flow", "mm_pm_leaders", "mm_pm_trader", "mm_pm_holders", "mm_pm_tape"}},
}

// additions are widgets added to existing tabs after the tab first
// shipped. Dashboards saved before get each one placed once (and keep it
// removed if the user deletes it).
var additions = []map[string]string{
	{"tab": "polymarket", "widget": "mm_pm_kalshi"},
	{"tab": "strategies", "widget": "mm_preflight"},
	{"tab": "runs", "widget": "mm_run_quality"},
	{"tab": "runs", "widget": "mm_run_replay"},
	{"tab": "runs", "widget": "mm_exec_calibration"},
	{"tab": "runs", "widget": "mm_run_reliability"},
	{"tab": "runs", "widget": "mm_run_legs"},
	{"tab": "stocks", "widget": "mm_stock_basis"},
}

func groupsFor(widgetID string) []string {
	var out []string
	for _, g := range appGroups {
		for _, id := range g["widgetIds"].([]string) {
			if id == widgetID {
				out = append(out, g["name"].(string))
			}
		}
	}
	return out
}

type tab struct {
	ID     string       `json:"id"`
	Name   string       `json:"name"`
	Layout []layoutItem `json:"layout"`
}

func params(kv ...any) map[string]any {
	p := map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		p[kv[i].(string)] = kv[i+1]
	}
	return map[string]any{"params": p}
}

// orderedTabs marshals as a JSON object whose keys keep definition order
// (Go maps would sort them alphabetically).
type orderedTabs []tab

func (o orderedTabs) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, t := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(t.ID)
		v, err := json.Marshal(t)
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

func apps() []map[string]any {
	tabMap := map[string]tab{
		"overview": {ID: "overview", Name: "Overview", Layout: []layoutItem{
			{I: "mm_pm_top", X: 0, Y: 0, W: 24, H: 14},
			{I: "mm_fear_greed", X: 24, Y: 0, W: 8, H: 5},
			{I: "mm_watchlist", X: 24, Y: 5, W: 16, H: 9},
			{I: "mm_hl_perps", X: 0, Y: 14, W: 24, H: 14},
			{I: "mm_news", X: 24, Y: 14, W: 16, H: 14, State: params("query", "crypto markets", "days", 2, "crypto", true)},
		}},
		"polymarket": {ID: "polymarket", Name: "Polymarket", Layout: []layoutItem{
			{I: "mm_pm_search", X: 0, Y: 0, W: 40, H: 11},
			{I: "mm_pm_chart", X: 0, Y: 11, W: 26, H: 13},
			{I: "mm_pm_book", X: 26, Y: 11, W: 14, H: 13},
			{I: "mm_pm_kalshi", X: 0, Y: 24, W: 40, H: 10},
			{I: "mm_pm_comments", X: 0, Y: 34, W: 40, H: 12},
		}},
		"hyperliquid": {ID: "hyperliquid", Name: "Hyperliquid", Layout: []layoutItem{
			{I: "mm_hl_chart", X: 0, Y: 0, W: 26, H: 15},
			{I: "mm_hl_funding", X: 26, Y: 0, W: 14, H: 15},
			{I: "mm_hl_perps", X: 0, Y: 15, W: 40, H: 14},
		}},
		"stocks": {ID: "stocks", Name: "Tokenized Stocks", Layout: []layoutItem{
			{I: "mm_stocks", X: 0, Y: 0, W: 40, H: 11},
			{I: "mm_stock_basis", X: 0, Y: 11, W: 40, H: 11},
			{I: "mm_stock_chart", X: 0, Y: 22, W: 24, H: 13},
			{I: "mm_social", X: 24, Y: 22, W: 16, H: 13, State: params("query", "Tesla stock", "symbol", "TSLA", "days", 3)},
			{I: "mm_sec_financials", X: 0, Y: 35, W: 24, H: 12},
			{I: "mm_sec_filings", X: 24, Y: 35, W: 16, H: 12},
		}},
		"macro": {ID: "macro", Name: "Macro", Layout: []layoutItem{
			{I: "mm_macro", X: 0, Y: 0, W: 18, H: 24},
			{I: "mm_fred_chart", X: 18, Y: 0, W: 22, H: 12},
			{I: "mm_news", X: 18, Y: 12, W: 22, H: 12, State: params("query", "Federal Reserve inflation jobs report", "days", 3, "crypto", false)},
		}},
		"research": {ID: "research", Name: "Sentiment & News", Layout: []layoutItem{
			{I: "mm_watchlist", X: 0, Y: 0, W: 18, H: 10},
			{I: "mm_sentiment_history", X: 18, Y: 0, W: 22, H: 10},
			{I: "mm_news", X: 0, Y: 10, W: 16, H: 18},
			{I: "mm_social", X: 16, Y: 10, W: 24, H: 18},
		}},
		"live": {ID: "live", Name: "Live", Layout: []layoutItem{
			{I: "mm_hl_chart", X: 0, Y: 0, W: 24, H: 16},
			{I: "mm_hl_book", X: 24, Y: 0, W: 8, H: 16},
			{I: "mm_hl_tape", X: 32, Y: 0, W: 8, H: 16},
			{I: "mm_pm_chart", X: 0, Y: 16, W: 24, H: 14},
			{I: "mm_pm_book", X: 24, Y: 16, W: 8, H: 14},
			{I: "mm_pm_tape", X: 32, Y: 16, W: 8, H: 14},
		}},
		"maps": {ID: "maps", Name: "Market Map", Layout: []layoutItem{
			{I: "mm_pm_map", X: 0, Y: 0, W: 24, H: 22},
			{I: "mm_hl_map", X: 24, Y: 0, W: 16, H: 22},
			{I: "mm_pm_chart", X: 0, Y: 22, W: 24, H: 12},
			{I: "mm_hl_chart", X: 24, Y: 22, W: 16, H: 12},
		}},
		"calendar": {ID: "calendar", Name: "Calendar", Layout: []layoutItem{
			{I: "mm_calendar", X: 0, Y: 0, W: 26, H: 30},
			{I: "mm_calendar_week", X: 26, Y: 0, W: 14, H: 30},
		}},
		"flow": {ID: "flow", Name: "Flow", Layout: []layoutItem{
			{I: "mm_pm_flow", X: 0, Y: 0, W: 26, H: 16},
			{I: "mm_pm_leaders", X: 26, Y: 0, W: 14, H: 16},
			{I: "mm_pm_trader", X: 0, Y: 16, W: 20, H: 22},
			{I: "mm_pm_holders", X: 20, Y: 16, W: 20, H: 11},
			{I: "mm_pm_tape", X: 20, Y: 27, W: 20, H: 11},
		}},
		"opportunities": {ID: "opportunities", Name: "Opportunities", Layout: []layoutItem{
			{I: "mm_opp_status", X: 0, Y: 0, W: 40, H: 5},
			{I: "mm_opps", X: 0, Y: 5, W: 24, H: 30},
			{I: "mm_opp", X: 24, Y: 5, W: 16, H: 30},
		}},
		"theses": {ID: "theses", Name: "Theses", Layout: []layoutItem{
			{I: "mm_thesis_record", X: 0, Y: 0, W: 40, H: 5},
			{I: "mm_theses", X: 0, Y: 5, W: 40, H: 12},
			{I: "mm_thesis", X: 0, Y: 17, W: 22, H: 26},
			{I: "mm_thesis_chart", X: 22, Y: 17, W: 18, H: 13},
			{I: "mm_calibration", X: 22, Y: 30, W: 18, H: 13},
		}},
		"runs": {ID: "runs", Name: "Runs", Layout: []layoutItem{
			{I: "mm_run_record", X: 0, Y: 0, W: 40, H: 5},
			{I: "mm_runs", X: 0, Y: 5, W: 40, H: 13},
			{I: "mm_run_detail", X: 0, Y: 18, W: 20, H: 24},
			{I: "mm_run_fills", X: 20, Y: 18, W: 20, H: 12},
			{I: "mm_run_pnl", X: 20, Y: 30, W: 20, H: 12},
			{I: "mm_run_quality", X: 0, Y: 42, W: 40, H: 5},
			{I: "mm_run_replay", X: 0, Y: 47, W: 24, H: 24},
			{I: "mm_exec_calibration", X: 24, Y: 47, W: 16, H: 8},
			{I: "mm_run_reliability", X: 24, Y: 55, W: 16, H: 16},
			{I: "mm_run_legs", X: 0, Y: 71, W: 40, H: 10},
		}},
		"account": {ID: "account", Name: "Account", Layout: []layoutItem{
			{I: "mm_acct_summary", X: 0, Y: 0, W: 40, H: 5},
			{I: "mm_acct_positions", X: 0, Y: 5, W: 40, H: 12},
			{I: "mm_acct_activity", X: 0, Y: 17, W: 22, H: 14},
			{I: "mm_acct_settled", X: 22, Y: 17, W: 18, H: 14},
			{I: "mm_pm_chart", X: 0, Y: 31, W: 40, H: 12},
		}},
		"strategies": {ID: "strategies", Name: "Strategies", Layout: []layoutItem{
			{I: "mm_strategies", X: 0, Y: 0, W: 40, H: 10},
			{I: "mm_strategy", X: 0, Y: 10, W: 20, H: 22},
			{I: "mm_preflight", X: 20, Y: 10, W: 20, H: 22},
			{I: "mm_backtest_chart", X: 0, Y: 32, W: 20, H: 12},
			{I: "mm_backtests", X: 20, Y: 32, W: 20, H: 12},
			{I: "mm_reports", X: 0, Y: 44, W: 40, H: 20},
		}},
	}
	var tabs orderedTabs
	for _, id := range []string{"overview", "polymarket", "hyperliquid", "stocks", "macro", "research", "live", "maps", "calendar", "flow", "opportunities", "theses", "strategies", "runs", "account"} {
		t := tabMap[id]
		for i := range t.Layout {
			t.Layout[i].Groups = groupsFor(t.Layout[i].I)
		}
		tabs = append(tabs, t)
	}
	return []map[string]any{{
		"additions":          additions,
		"name":               "Miramarket Research",
		"description":        "Prediction markets, Hyperliquid perps and tokenized stocks with news & social sentiment, strategy drafts and backtests from the Miramarket Research agent.",
		"allowCustomization": true,
		"tabs":               tabs,
		"groups":             appGroups,
		"prompts": []string{
			"Which Polymarket markets moved the most today, and what news is driving them?",
			"Where is Hyperliquid funding most extreme, and is the crowd leaning the wrong way?",
			"How bullish is social media on ETH right now versus a week ago?",
			"Build and backtest a strategy: long ETH 3x if the Fed-cut odds pass 70%, with a stop.",
			"Make me a dashboard for TSLAc with news and sentiment.",
		},
	}}
}
