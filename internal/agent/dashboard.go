package agent

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/Yanuk-K/miradesk/internal/protocol"
)

// Client features: follow-up suggestions and dashboard building (pinned
// widgets and dashboard-app artifacts) that MiraDesk renders and fulfils.

// WidgetInfo describes one of this backend's widgets for create_dashboard_app.
type WidgetInfo struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Desc   string   `json:"description"`
	W      int      `json:"w"`
	H      int      `json:"h"`
	Params []string `json:"params"`
}

// ---- follow-up suggestions ----

const sugOpen, sugClose = "<suggestions>", "</suggestions>"

var suggestionRe = regexp.MustCompile(`(?s)<suggestion>(.*?)</suggestion>`)

// suggestionFilter streams answer text through while holding back an inline
// <suggestions>…</suggestions> block, which becomes the client's follow-up
// prompt chips instead of chat text.
type suggestionFilter struct {
	buf     string
	capture strings.Builder
	in      bool
}

func (f *suggestionFilter) Feed(delta string) string {
	if f.in {
		f.capture.WriteString(delta)
		return ""
	}
	f.buf += delta
	if i := strings.Index(f.buf, sugOpen); i >= 0 {
		out := f.buf[:i]
		f.capture.WriteString(f.buf[i:])
		f.buf, f.in = "", true
		return out
	}
	// Hold back a trailing partial "<suggestions" so it never leaks.
	keep := 0
	for k := min(len(sugOpen)-1, len(f.buf)); k > 0; k-- {
		if strings.HasSuffix(f.buf, sugOpen[:k]) {
			keep = k
			break
		}
	}
	out := f.buf[:len(f.buf)-keep]
	f.buf = f.buf[len(f.buf)-keep:]
	return out
}

// Finish flushes held text and returns the parsed suggestions (if any).
func (f *suggestionFilter) Finish() (string, []string) {
	if !f.in {
		rest := f.buf
		f.buf = ""
		return rest, nil
	}
	var out []string
	for _, m := range suggestionRe.FindAllStringSubmatch(f.capture.String(), -1) {
		if s := strings.TrimSpace(m[1]); s != "" && len(out) < 4 {
			out = append(out, s)
		}
	}
	return "", out
}

func stripSuggestions(s string) string {
	if i := strings.Index(s, sugOpen); i >= 0 {
		end := strings.Index(s, sugClose)
		if end > i {
			return strings.TrimSpace(s[:i] + s[end+len(sugClose):])
		}
		return strings.TrimSpace(s[:i])
	}
	return s
}

const suggestionsRule = `

## Follow-up suggestions
When you give your final answer (not when calling tools), end it with exactly this block, which the app shows as clickable chips and never displays as text:
<suggestions><suggestion>…</suggestion><suggestion>…</suggestion><suggestion>…</suggestion></suggestions>
Each suggestion is a short next request in the user's voice (max ~12 words), specific to this conversation (e.g. "Backtest this with a tighter stop at 0.30", "Compare with HYPE funding"). Never refer to the block in your text.`

// ---- dashboard building ----

func dashboardTools() []*Tool {
	return []*Tool{
		{
			Name: "dashboard_add_widget", Label: "Adding widget to dashboard", ClientOnly: true,
			Description: "Pin a result to the user's open MiraDesk dashboard tab as a new widget: a chart already shown in this chat (chart_name), a table or chart (rows), or a note/html (string). Use when the user asks to add, pin or save something to the dashboard. Needs an open dashboard.",
			Schema: schema([]string{"widget_type", "name"}, map[string]string{
				"widget_type": "string(table,chart,note,html)|",
				"name":        "string|Widget title",
				"description": "string|",
				"chart_name":  "string|Title of a chart already shown in this chat (from the chart tool or any charting tool) to pin exactly as shown; data and chart are then not needed",
				"data":        `{"description":"Rows (array of flat objects) for table/chart; a markdown or HTML string for note/html","anyOf":[{"type":"array","items":{"type":"object"}},{"type":"string"}]}`,
				"chart":       `{"type":"object","description":"Required for chart","properties":{"type":{"type":"string","enum":["line","bar","scatter","pie","donut"]},"x":{"type":"string"},"y":{"type":"array","items":{"type":"string"}}},"required":["type","x","y"]}`,
			}),
			Handler: dashboardAddWidget,
		},
		{
			Name: "create_dashboard_app", Label: "Building dashboard app", ClientOnly: true,
			Description: "Build a ready-made dashboard from this backend's widgets (see the widget list in <miramarket_widgets>) with parameters pre-set (e.g. a market id or coin), linked parameter groups so one selection drives several widgets, and starter prompts. The user can open it as a new dashboard. Use for 'make me a dashboard for X'.",
			Schema: schema([]string{"name", "tabs"}, map[string]string{
				"name":          "string|App name",
				"description":   "string|",
				"tabs":          `{"type":"array","minItems":1,"items":{"type":"object","properties":{"name":{"type":"string"},"widgets":{"type":"array","minItems":1,"items":{"type":"object","properties":{"widget_id":{"type":"string"},"params":{"type":"object","additionalProperties":true},"w":{"type":"integer"},"h":{"type":"integer"}},"required":["widget_id"]}}},"required":["name","widgets"]}}`,
				"linked_params": `{"type":"array","description":"Parameter groups: one value shared by several widgets","items":{"type":"object","properties":{"param":{"type":"string"},"value":{"type":"string"},"widget_ids":{"type":"array","items":{"type":"string"}}},"required":["param","value","widget_ids"]}}`,
				"prompts":       "string[]|3-5 starter questions for this dashboard",
			}),
			Handler: createDashboardApp,
		},
	}
}

func dashboardAddWidget(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		WidgetType  string          `json:"widget_type"`
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Data        json.RawMessage `json:"data"`
		ChartName   string          `json:"chart_name"`
		Chart       *struct {
			Type string   `json:"type"`
			X    string   `json:"x"`
			Y    []string `json:"y"`
		} `json:"chart"`
	}](args)
	if err != nil {
		return nil, err
	}
	if c.In.Dashboard == nil {
		return nil, fmt.Errorf("no dashboard is open; ask the user to open one first")
	}
	input := map[string]any{"widget_type": a.WidgetType, "name": a.Name}
	if a.Description != "" {
		input["description"] = a.Description
	}
	if a.ChartName != "" {
		art, ok := c.data.chart(a.ChartName)
		if !ok {
			return nil, fmt.Errorf("no chart named %q in this chat; use the exact chart title", a.ChartName)
		}
		input["widget_type"], input["data"] = "chart", art.Content
		if art.Figure != nil {
			input["figure"] = art.Figure
		} else if art.ChartParams != nil {
			input["chart_params"] = art.ChartParams
		}
		if a.Name == "" {
			input["name"] = art.Name
		}
		return nil, c.SuspendFunction("add_generative_widget", input)
	}
	switch a.WidgetType {
	case "note", "html":
		var s string
		if json.Unmarshal(a.Data, &s) != nil {
			return nil, fmt.Errorf("%s widgets need data as a string", a.WidgetType)
		}
		input["data"] = s
	case "table", "chart":
		var rows []map[string]any
		if json.Unmarshal(a.Data, &rows) != nil || len(rows) == 0 {
			return nil, fmt.Errorf("%s widgets need data as a non-empty array of objects", a.WidgetType)
		}
		if len(rows) > 1000 {
			rows = rows[:1000]
		}
		input["data"] = rows
		if a.WidgetType == "chart" {
			if a.Chart == nil || a.Chart.X == "" || len(a.Chart.Y) == 0 {
				return nil, fmt.Errorf("chart widgets need chart {type, x, y[]}")
			}
			input["chart_params"] = map[string]any{"chartType": a.Chart.Type, "xKey": a.Chart.X, "yKey": a.Chart.Y}
		}
	default:
		return nil, fmt.Errorf("widget_type must be table, chart, note or html")
	}
	return nil, c.SuspendFunction("add_generative_widget", input)
}

func createDashboardApp(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Tabs        []struct {
			Name    string `json:"name"`
			Widgets []struct {
				WidgetID string         `json:"widget_id"`
				Params   map[string]any `json:"params"`
				W        int            `json:"w"`
				H        int            `json:"h"`
			} `json:"widgets"`
		} `json:"tabs"`
		LinkedParams []struct {
			Param     string   `json:"param"`
			Value     string   `json:"value"`
			WidgetIDs []string `json:"widget_ids"`
		} `json:"linked_params"`
		Prompts []string `json:"prompts"`
	}](args)
	if err != nil {
		return nil, err
	}
	catalog := map[string]WidgetInfo{}
	for _, w := range c.A.d.Widgets {
		catalog[w.ID] = w
	}
	groups := []map[string]any{}
	memberOf := map[string][]string{}
	for i, lp := range a.LinkedParams {
		name := fmt.Sprintf("Group %d", i+1)
		groups = append(groups, map[string]any{"name": name, "type": "param", "paramName": lp.Param, "defaultValue": lp.Value, "widgetIds": lp.WidgetIDs})
		for _, id := range lp.WidgetIDs {
			memberOf[id] = append(memberOf[id], name)
		}
	}
	tabs := map[string]any{}
	widgets := 0
	for ti, tab := range a.Tabs {
		x, y, rowH := 0, 0, 0
		var layout []map[string]any
		seen := map[string]bool{}
		for _, w := range tab.Widgets {
			info, ok := catalog[w.WidgetID]
			if !ok {
				return nil, fmt.Errorf("unknown widget %q; valid ids: %s", w.WidgetID, widgetIDs(c.A.d.Widgets))
			}
			if seen[w.WidgetID] {
				return nil, fmt.Errorf("widget %q appears twice in tab %q; a tab can hold each widget once", w.WidgetID, tab.Name)
			}
			seen[w.WidgetID] = true
			ww, hh := w.W, w.H
			if ww <= 0 || ww > 40 {
				ww = info.W
			}
			if hh <= 0 {
				hh = info.H
			}
			if x+ww > 40 {
				x, y, rowH = 0, y+rowH, 0
			}
			item := map[string]any{"i": w.WidgetID, "x": x, "y": y, "w": ww, "h": hh}
			if len(w.Params) > 0 {
				item["state"] = map[string]any{"params": w.Params}
			}
			if g := memberOf[w.WidgetID]; len(g) > 0 {
				item["groups"] = g
			}
			layout = append(layout, item)
			x += ww
			rowH = max(rowH, hh)
			widgets++
		}
		id := fmt.Sprintf("tab%d", ti+1)
		tabs[id] = map[string]any{"id": id, "name": tab.Name, "layout": layout}
	}
	app := map[string]any{"name": a.Name, "description": a.Description, "allowCustomization": true, "tabs": tabs, "groups": groups, "prompts": a.Prompts}
	if err := c.Out.Artifact(protocol.Artifact{Type: "app", Name: c.Name(a.Name), Description: a.Description, App: app}); err != nil {
		return nil, err
	}
	return map[string]any{"created": true, "tabs": len(a.Tabs), "widgets": widgets,
		"shown_to_user": "dashboard app card with an 'Open as dashboard' button"}, nil
}

// WidgetInfos converts a widget catalog for Deps.Widgets.
func WidgetInfos[T any](entries []T, conv func(T) WidgetInfo) []WidgetInfo {
	out := make([]WidgetInfo, 0, len(entries))
	for _, e := range entries {
		out = append(out, conv(e))
	}
	return out
}

func widgetIDs(ws []WidgetInfo) string {
	var ids []string
	for _, w := range ws {
		ids = append(ids, w.ID)
	}
	return strings.Join(ids, ", ")
}

func widgetCatalogPrompt(ws []WidgetInfo) string {
	if len(ws) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n<miramarket_widgets>\nWidgets this backend provides (for create_dashboard_app):\n")
	for _, w := range ws {
		fmt.Fprintf(&b, "- %s (%s; params: %s)\n", w.ID, w.Name, strings.Join(w.Params, ", "))
	}
	b.WriteString("</miramarket_widgets>")
	return b.String()
}
