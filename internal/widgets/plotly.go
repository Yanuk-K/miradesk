package widgets

import "math"

// Minimal Plotly figure builders. MiraDesk renders the returned
// {"data": [...], "layout": {...}} for widgets of type "chart" and passes
// theme=dark|light with the request.

type Fig struct {
	Data   []map[string]any `json:"data"`
	Layout map[string]any   `json:"layout"`
}

func palette(theme string) (fg, grid string, colors []string) {
	if theme == "light" {
		return "#1f2328", "rgba(0,0,0,0.08)", []string{"#2563eb", "#d97706", "#059669", "#dc2626", "#7c3aed", "#0891b2"}
	}
	return "#e6e6e6", "rgba(255,255,255,0.08)", []string{"#60a5fa", "#fbbf24", "#34d399", "#f87171", "#a78bfa", "#22d3ee"}
}

func newFig(theme, title string) *Fig {
	fg, grid, _ := palette(theme)
	axis := map[string]any{"gridcolor": grid, "zeroline": false, "color": fg}
	return &Fig{Layout: map[string]any{
		"title":         map[string]any{"text": title, "font": map[string]any{"size": 13}},
		"paper_bgcolor": "rgba(0,0,0,0)", "plot_bgcolor": "rgba(0,0,0,0)",
		"font":   map[string]any{"color": fg, "family": "Inter, system-ui, sans-serif", "size": 11},
		"margin": map[string]any{"l": 50, "r": 20, "t": 36, "b": 36},
		"xaxis":  axis, "yaxis": copyMap(axis),
		"legend":    map[string]any{"orientation": "h", "y": 1.08, "x": 0},
		"hovermode": "x unified",
	}}
}

func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// nullable converts NaN to JSON null (encoding/json rejects NaN).
func nullable(xs []float64) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		if math.IsNaN(x) || math.IsInf(x, 0) {
			out[i] = nil
		} else {
			out[i] = x
		}
	}
	return out
}

func (f *Fig) line(theme, name string, x []string, y []float64, idx int, extra map[string]any) {
	_, _, c := palette(theme)
	tr := map[string]any{"type": "scatter", "mode": "lines", "name": name, "x": x, "y": nullable(y), "line": map[string]any{"color": c[idx%len(c)], "width": 1.6}}
	for k, v := range extra {
		tr[k] = v
	}
	f.Data = append(f.Data, tr)
}

func (f *Fig) bar(theme, name string, x []string, y []float64, colors []string, extra map[string]any) {
	_, _, c := palette(theme)
	marker := map[string]any{"color": c[0]}
	if colors != nil {
		marker["color"] = colors
	}
	tr := map[string]any{"type": "bar", "name": name, "x": x, "y": nullable(y), "marker": marker}
	for k, v := range extra {
		tr[k] = v
	}
	f.Data = append(f.Data, tr)
}

func signColors(ys []float64) []string {
	out := make([]string, len(ys))
	for i, y := range ys {
		if y >= 0 {
			out[i] = "#22c55e"
		} else {
			out[i] = "#ef4444"
		}
	}
	return out
}
