package agent

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Yanuk-K/miradesk/internal/protocol"
	"github.com/Yanuk-K/miradesk/internal/viz"
)

const chartSchema = `{
  "type": "object",
  "properties": {
    "title": {"type": "string"},
    "type": {"type": "string", "enum": ["line","step","area","bar","stacked_bar","scatter","histogram","box","candlestick","heatmap","correlation","pie","donut","waterfall","treemap"]},
    "source": {"type": "string", "description": "Dataset id (e.g. d3) from a tool result's datasets list or <datasets>; feeds every series without its own source"},
    "data": {"type": "array", "items": {"type": "object"}, "description": "Inline rows, only for small figures you computed yourself (≤200 rows); otherwise use source"},
    "x": {"type": "string", "description": "x field (time, label or number); guessed when omitted"},
    "y": {"type": "array", "items": {"type": "string"}, "description": "y fields (left axis). pie/waterfall: [value field]; heatmap long form: [row field]"},
    "y2": {"type": "array", "items": {"type": "string"}, "description": "y fields on a right-hand axis (different units)"},
    "group": {"type": "string", "description": "Split long-form rows into one series per value of this field; treemap: parent tile"},
    "series": {"type": "array", "description": "Series from other datasets on the same chart (overlays, cross-venue comparisons, correlation inputs)", "items": {"type": "object", "properties": {
      "source": {"type": "string"}, "x": {"type": "string"}, "y": {"type": "string"}, "name": {"type": "string"},
      "type": {"type": "string", "enum": ["line","area","bar","markers","step"]}, "axis": {"type": "string", "enum": ["left","right"]},
      "transform": {"type": "string", "enum": ["rebase","pct_change","cumsum","drawdown"]}}, "required": ["y"]}},
    "open": {"type": "string"}, "high": {"type": "string"}, "low": {"type": "string"}, "close": {"type": "string"}, "volume": {"type": "string"},
    "z": {"type": "string", "description": "Heatmap value field (long form x, y[0], z); treemap colour field"},
    "text": {"type": "string", "description": "treemap: hover-text field"},
    "transform": {"type": "string", "enum": ["rebase","pct_change","cumsum","drawdown"], "description": "Applied to every y (rebase = 100 at start). correlation defaults to pct_change (returns)"},
    "markers": {"type": "array", "description": "Labelled points: fills (buy/sell), notes; kind event without y = vertical line", "items": {"type": "object", "properties": {
      "x": {}, "y": {"type": "number"}, "label": {"type": "string"}, "kind": {"type": "string", "enum": ["buy","sell","event","note"]}, "series": {"type": "string", "description": "Series to snap to when y is omitted"}}, "required": ["x"]}},
    "hlines": {"type": "array", "description": "Horizontal reference lines (thresholds, TP/SL, entry)", "items": {"type": "object", "properties": {"value": {"type": "number"}, "label": {"type": "string"}, "axis": {"type": "string", "enum": ["left","right"]}}, "required": ["value"]}},
    "vlines": {"type": "array", "description": "Vertical lines at x values (events, resolution dates)", "items": {"type": "object", "properties": {"value": {}, "label": {"type": "string"}}, "required": ["value"]}},
    "y_title": {"type": "string"}, "y2_title": {"type": "string"}, "log_y": {"type": "boolean"},
    "bins": {"type": "integer"}, "trendline": {"type": "boolean", "description": "scatter: add an OLS fit with slope and R²"},
    "sort": {"type": "string", "enum": ["asc","desc"]}, "limit": {"type": "integer", "description": "Top-N rows after sort (bars, pies)"},
    "horizontal": {"type": "boolean"},
    "description": {"type": "string"}
  },
  "required": ["title", "type"]
}`

func chartTools() []*Tool {
	return []*Tool{{
		Name: "chart", Label: "Drawing chart", ClientOnly: true, MaxChars: 6000,
		Description: "Draw a chart in the chat from datasets earlier tools returned (by id, e.g. d3) or small inline rows. Combine sources (BTC price vs a Polymarket probability on a right axis), mark fills/events, add threshold lines, show candlesticks with volume, correlation heatmaps of returns, distributions, PnL waterfalls, cumulative or rebased lines. The user can pin it to the dashboard. Returns per-series summaries (first/last/min/max/change) so you can describe it; on an error it lists the dataset's columns, so fix the call and retry.",
		Schema:      json.RawMessage(chartSchema),
		Handler:     drawChart,
	}}
}

// parseSpec accepts the usual near-misses (y as a string, mark/dataset
// aliases, numbers as strings) before decoding.
func parseSpec(args json.RawMessage) (viz.Spec, string, error) {
	var m map[string]any
	if err := json.Unmarshal(args, &m); err != nil {
		return viz.Spec{}, "", fmt.Errorf("invalid arguments: %w", err)
	}
	alias := func(to string, from ...string) {
		for _, f := range from {
			if v, ok := m[f]; ok && m[to] == nil {
				m[to] = v
				delete(m, f)
			}
		}
	}
	alias("type", "mark", "chart_type", "kind")
	alias("source", "dataset", "data_id", "dataset_id")
	alias("y", "y_fields", "fields")
	for _, k := range []string{"y", "y2"} {
		if s, ok := m[k].(string); ok {
			m[k] = strings.Split(s, ",")
			for i, f := range m[k].([]string) {
				m[k].([]string)[i] = strings.TrimSpace(f)
			}
		}
	}
	if s, ok := m["data"].(string); ok { // a dataset id passed as data
		if m["source"] == nil {
			m["source"] = s
		}
		delete(m, "data")
	}
	for _, list := range []string{"hlines", "vlines"} {
		if arr, ok := m[list].([]any); ok {
			for i, v := range arr {
				if _, isObj := v.(map[string]any); !isObj {
					arr[i] = map[string]any{"value": v}
				}
			}
		}
	}
	for _, it := range asList(m["markers"]) {
		if o, ok := it.(map[string]any); ok {
			if y, ok := o["y"].(string); ok {
				if f, ok := viz.Num(y); ok {
					o["y"] = f
				}
			}
		}
	}
	desc, _ := m["description"].(string)
	delete(m, "description")
	b, _ := json.Marshal(m)
	var s viz.Spec
	if err := json.Unmarshal(b, &s); err != nil {
		return s, "", fmt.Errorf("invalid chart spec: %w", err)
	}
	if len(s.Data) > 500 {
		return s, "", fmt.Errorf("inline data is limited to 500 rows; chart a dataset by id instead (source)")
	}
	return s, desc, nil
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func drawChart(c *Call, args json.RawMessage) (any, error) {
	spec, desc, err := parseSpec(args)
	if err != nil {
		return nil, err
	}
	res, err := viz.Compile(spec, c.data.lookup)
	if err != nil {
		return nil, err
	}
	title := spec.Title
	if title == "" {
		title = "Chart"
	}
	name := c.Name(title)
	if desc == "" {
		desc = title
	}
	rows := res.Rows
	if len(rows) > 1000 {
		rows = rows[len(rows)-1000:]
	}
	if rows == nil {
		rows = []map[string]any{}
	}
	art := protocol.Artifact{Type: "chart", Name: name, Description: desc, Content: rows, Figure: res.Figure, ChartParams: &protocol.ChartParams{ChartType: spec.Type}}
	c.data.setSpec(name, spec, desc)
	if len(spec.Data) > 0 {
		err = c.Out.Artifact(art) // inline rows become a dataset too
	} else {
		c.data.addChart(art) // rows already are datasets
		err = c.Run.Out.Artifact(art)
	}
	if err != nil {
		return nil, err
	}
	out := map[string]any{"shown_to_user": true, "chart": name, "series": res.Summary}
	if len(res.Warnings) > 0 {
		out["warnings"] = res.Warnings
	}
	return out, nil
}

const chartPrompt = `

## Charts
Every table or chart a tool shows is kept as a dataset (ids like d3 in each result's "datasets" and in <datasets>). Use the chart tool whenever a picture answers better than prose: overlay series from different tools (e.g. a perp price vs a Polymarket probability on a right axis), mark entries/exits or news events, draw thresholds (hlines), candlesticks with volume, correlation heatmaps of returns, distributions, PnL waterfalls, cumulative PnL, rebased comparisons. Reference data by source id; pass inline data only for small figures you computed. To filter, join, resample or compute before charting, use data_query (SQL over datasets; the result is a new dataset). To change a chart you made, use update_chart with a merge patch instead of redrawing from scratch. Don't redraw a chart a tool already showed unless you add something (overlays, markers, transforms). After charting, say what the chart shows in a sentence or two. When the user's message carries <chart_focus>, they zoomed or selected part of a chart: answer about that range.`

// ChartSchema is the chart tool's input schema (shared with MCP).
func ChartSchema() json.RawMessage { return json.RawMessage(chartSchema) }

// ParseChartSpec reads a chart tool call (shared with MCP).
func ParseChartSpec(args json.RawMessage) (viz.Spec, string, error) { return parseSpec(args) }
