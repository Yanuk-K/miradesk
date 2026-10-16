package mcp

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Yanuk-K/miradesk/internal/agent"
	"github.com/Yanuk-K/miradesk/internal/viz"
)

// MCP Apps (io.modelcontextprotocol/ui): render_chart returns a Plotly
// figure in structuredContent and links the ui:// view that draws it, so
// hosts that support MCP Apps show the chart inline; others get the text.

const (
	chartURI  = "ui://miradesk/chart.html"
	appMIME   = "text/html;profile=mcp-app"
	plotlyCDN = "https://cdn.jsdelivr.net"
)

//go:embed ui/chart.html
var chartHTML string

func uiMeta() map[string]any {
	return map[string]any{"ui": map[string]any{"csp": map[string]any{"resourceDomains": []string{plotlyCDN}}, "prefersBorder": true}}
}

func chartToolDef() map[string]any {
	var schema map[string]any
	_ = json.Unmarshal(agent.ChartSchema(), &schema)
	if props, ok := schema["properties"].(map[string]any); ok {
		delete(props, "source")
		if d, ok := props["data"].(map[string]any); ok {
			d["description"] = "The rows to chart (array of flat objects, ≤ 500); pass the numbers from earlier tool results"
		}
		if s, ok := props["series"].(map[string]any); ok {
			s["description"] = "Extra series from the same rows (y field, name, type, axis)"
		}
	}
	schema["required"] = []string{"title", "type", "data"}
	return map[string]any{
		"name": "render_chart",
		"description": "Draw a chart from rows you already have: line, step, area, bar, stacked bar, scatter with trendline, histogram, box, candlestick with volume, heatmap, return correlation, pie, donut, waterfall or treemap, with buy/sell/event markers, threshold lines and a right-hand axis. " +
			"Hosts that support MCP Apps show it inline; the text result summarises each series.",
		"inputSchema": schema,
		"_meta":       map[string]any{"ui": map[string]any{"resourceUri": chartURI}},
	}
}

func callChart(args json.RawMessage) map[string]any {
	spec, desc, err := agent.ParseChartSpec(args)
	if err != nil {
		return textResult(err.Error(), true)
	}
	if spec.Source != "" {
		return textResult("render_chart takes inline data (rows); dataset ids only exist inside MiraDesk's chat", true)
	}
	res, err := viz.Compile(spec, nil)
	if err != nil {
		return textResult(err.Error(), true)
	}
	sum, _ := json.Marshal(map[string]any{"chart": spec.Title, "series": res.Summary, "warnings": res.Warnings})
	var b strings.Builder
	fmt.Fprintf(&b, "%s (%s chart). ", spec.Title, spec.Type)
	if desc != "" {
		b.WriteString(desc + " ")
	}
	b.Write(sum)
	return map[string]any{
		"content":           []map[string]any{{"type": "text", "text": b.String()}},
		"structuredContent": map[string]any{"title": spec.Title, "figure": res.Figure, "summary": res.Summary},
		"isError":           false,
	}
}

func resourcesList() map[string]any {
	return map[string]any{"resources": []map[string]any{{
		"uri": chartURI, "name": "MiraDesk chart", "description": "Renders render_chart results with Plotly", "mimeType": appMIME, "_meta": uiMeta(),
	}}}
}

func resourcesRead(params json.RawMessage) (map[string]any, *rpcError) {
	var p struct {
		URI string `json:"uri"`
	}
	_ = json.Unmarshal(params, &p)
	if p.URI != chartURI {
		return nil, &rpcError{Code: -32002, Message: "resource not found: " + p.URI}
	}
	return map[string]any{"contents": []map[string]any{{"uri": chartURI, "mimeType": appMIME, "text": chartHTML, "_meta": uiMeta()}}}, nil
}
