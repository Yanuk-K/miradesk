package viz

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

func series(n int, start time.Time, step time.Duration, f func(i int) float64, layout string) []Row {
	rows := make([]Row, n)
	for i := range rows {
		rows[i] = Row{"time": start.Add(time.Duration(i) * step).Format(layout), "close": f(i)}
	}
	return rows
}

func lookupOf(ds ...*Dataset) Lookup {
	return func(ref string) (*Dataset, bool) {
		for _, d := range ds {
			if d.ID == ref || strings.EqualFold(d.Name, ref) {
				return d, true
			}
		}
		return nil, false
	}
}

func TestMultiSourceRightAxisAndMarkers(t *testing.T) {
	t0 := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	btc := NewDataset("d1", "BTC-PERP 1h", series(48, t0, time.Hour, func(i int) float64 { return 60000 + float64(i)*10 }, "2006-01-02 15:04"))
	// Unix-second timestamps in a field named "t" must align with the strings.
	odds := make([]Row, 12)
	for i := range odds {
		odds[i] = Row{"t": t0.Add(time.Duration(i*4) * time.Hour).Unix(), "probability_pct": 40 + float64(i)}
	}
	pm := NewDataset("d2", "Fed cut odds", odds)
	res, err := Compile(Spec{Title: "BTC vs odds", Type: "line",
		Series:  []Series{{Source: "d1", Y: "close"}, {Source: "d2", Y: "probability_pct", Axis: "right", Name: "P(cut) %"}},
		Markers: []Marker{{X: "2026-10-01 05:00", Kind: "buy", Label: "entry", Series: "BTC-PERP 1h · close"}, {X: t0.Add(30 * time.Hour).Format(time.RFC3339), Kind: "event", Label: "CPI"}},
		HLines:  []Ref{{Value: 60200, Label: "stop"}},
	}, lookupOf(btc, pm))
	if err != nil {
		t.Fatal(err)
	}
	f := res.Figure
	if len(f.Data) != 3 {
		t.Fatalf("want 2 series + buys, got %d traces", len(f.Data))
	}
	if f.Data[1]["yaxis"] != "y2" || f.Layout["yaxis2"] == nil {
		t.Fatalf("right-axis series not on y2: %v", f.Data[1]["yaxis"])
	}
	if f.Layout["xaxis"].(map[string]any)["type"] != "date" {
		t.Fatal("x axis should be a date axis")
	}
	if x := f.Data[1]["x"].([]any)[1]; x != "2026-10-01T04:00:00Z" {
		t.Fatalf("unix x not normalised: %v", x)
	}
	buys := f.Data[2]
	if buys["name"] != "buys" || buys["y"].([]any)[0] != 60050.0 {
		t.Fatalf("buy marker should snap to close at 05:00 (60050): %v", buys["y"])
	}
	if len(f.Layout["shapes"].([]map[string]any)) != 2 { // CPI vline + stop hline
		t.Fatalf("shapes: %v", f.Layout["shapes"])
	}
	if _, err := json.Marshal(f); err != nil {
		t.Fatal(err)
	}
	if res.Summary[0].Change == 0 || res.Summary[0].Points != 48 {
		t.Fatalf("summary: %+v", res.Summary[0])
	}
}

func TestErrorsListColumns(t *testing.T) {
	ds := NewDataset("d1", "x", []Row{{"time": "2026-10-01", "close": 1.0}})
	_, err := Compile(Spec{Source: "d1", Y: []string{"price"}}, lookupOf(ds))
	if err == nil || !strings.Contains(err.Error(), "columns: close, time") {
		t.Fatalf("want column list in error, got %v", err)
	}
	if _, err := Compile(Spec{Source: "d9", Y: []string{"close"}}, lookupOf(ds)); err == nil || !strings.Contains(err.Error(), "unknown dataset") {
		t.Fatalf("want unknown dataset, got %v", err)
	}
	if _, err := Compile(Spec{Type: "radar", Data: ds.Rows}, nil); err == nil {
		t.Fatal("unknown type should fail")
	}
}

func TestNumericXIsNotTime(t *testing.T) {
	rows := []Row{}
	for i := range 10 {
		rows = append(rows, Row{"volume_24h": 2e9 + float64(i)*1e8, "funding_apr": float64(i)})
	}
	res, err := Compile(Spec{Type: "scatter", Data: rows, X: "volume_24h", Y: []string{"funding_apr"}, Trendline: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Figure.Layout["xaxis"].(map[string]any)["type"] == "date" {
		t.Fatal("a volume axis must not become a date axis")
	}
	if len(res.Figure.Data) != 2 || !strings.HasPrefix(res.Figure.Data[1]["name"].(string), "fit funding_apr") {
		t.Fatalf("want trendline, got %v", res.Figure.Data)
	}
}

func TestCandlesVolumeAndOverlay(t *testing.T) {
	t0 := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	var rows []Row
	for i := range 30 {
		c := 100 + float64(i)
		rows = append(rows, Row{"time": t0.Add(time.Duration(i) * time.Hour).UnixMilli(), "open": c - 1, "high": c + 2, "low": c - 2, "close": c, "volume": 1000.0, "sma20": c - 3})
	}
	ds := NewDataset("d1", "ETH 1h", rows)
	res, err := Compile(Spec{Type: "candlestick", Source: "d1", Y: []string{"sma20"}, Markers: []Marker{{X: rows[10]["time"], Kind: "sell", Label: "TP"}}}, lookupOf(ds))
	if err != nil {
		t.Fatal(err)
	}
	types := []string{}
	for _, tr := range res.Figure.Data {
		types = append(types, fmt.Sprint(tr["type"]))
	}
	if strings.Join(types, ",") != "candlestick,scatter,bar,scatter" {
		t.Fatalf("traces: %v", types)
	}
	if res.Figure.Layout["yaxis3"] == nil {
		t.Fatal("volume pane missing")
	}
	if y := res.Figure.Data[3]["y"].([]any)[0]; y != 110.0 {
		t.Fatalf("sell marker should snap to close 110, got %v", y)
	}
}

func TestCorrelationAlignsSources(t *testing.T) {
	t0 := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	a := NewDataset("d1", "A", series(200, t0, time.Hour, func(i int) float64 { return 100 + math.Sin(float64(i)/3)*5 + float64(i)*0.1 }, time.RFC3339))
	b := NewDataset("d2", "B", series(50, t0, 4*time.Hour, func(i int) float64 { return 100 + math.Sin(float64(i*4)/3)*5 + float64(i*4)*0.1 }, "2006-01-02 15:04"))
	c := NewDataset("d3", "C", series(200, t0, time.Hour, func(i int) float64 { return 100 - math.Sin(float64(i)/3)*5 }, time.RFC3339))
	res, err := Compile(Spec{Type: "correlation", Series: []Series{{Source: "d1", Y: "close"}, {Source: "d2", Y: "close"}, {Source: "d3", Y: "close"}}}, lookupOf(a, b, c))
	if err != nil {
		t.Fatal(err)
	}
	z := res.Figure.Data[0]["z"].([][]any)
	if z[0][0] != 1.0 || z[0][1].(float64) < 0.8 || z[0][2].(float64) > -0.5 {
		t.Fatalf("unexpected correlations: %v", z)
	}
}

func TestHeatmapWaterfallPie(t *testing.T) {
	long := []Row{{"month": "2026-08", "venue": "polymarket", "pnl": 1.5}, {"month": "2026-09", "venue": "polymarket", "pnl": -0.5}, {"month": "2026-09", "venue": "stocks", "pnl": 0.2}}
	res, err := Compile(Spec{Type: "heatmap", Data: long, X: "month", Y: []string{"venue"}, Z: "pnl"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	z := res.Figure.Data[0]["z"].([][]any)
	if len(z) != 2 || z[1][0] != nil || z[0][1] != -0.5 {
		t.Fatalf("pivot wrong: %v", z)
	}
	res, err = Compile(Spec{Type: "waterfall", Data: []Row{{"leg": "TSLAc", "pnl": -0.04}, {"leg": "Yes", "pnl": -0.06}}, X: "leg", Y: []string{"pnl"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if y := res.Figure.Data[0]["y"].([]any); math.Abs(y[2].(float64)+0.1) > 1e-9 {
		t.Fatalf("waterfall total: %v", y)
	}
	res, err = Compile(Spec{Type: "donut", Data: []Row{{"venue": "pm", "usd": 3.0}, {"venue": "base", "usd": 2.7}, {"venue": "hl", "usd": 0.0}}, X: "venue", Y: []string{"usd"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Figure.Data[0]["values"].([]float64)) != 2 {
		t.Fatal("zero slices should be dropped")
	}
}

func TestGroupAndTransform(t *testing.T) {
	rows := []Row{}
	for i := range 6 {
		v := "live"
		if i%2 == 1 {
			v = "demo"
		}
		rows = append(rows, Row{"completed_at": fmt.Sprintf("2026-09-%02d", i+1), "mode": v, "pnl": 1.0})
	}
	res, err := Compile(Spec{Type: "line", Data: rows, X: "completed_at", Y: []string{"pnl"}, Group: "mode", Transform: "cumsum"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Figure.Data) != 2 || res.Figure.Data[0]["name"] != "live" {
		t.Fatalf("group split: %v", res.Figure.Data)
	}
	if y := res.Figure.Data[0]["y"].([]any); y[2] != 3.0 {
		t.Fatalf("cumsum: %v", y)
	}
}

func TestTreemap(t *testing.T) {
	rows := []Row{{"event": "Fed in Oct", "cat": "economy", "vol": 3e6, "chg": -2.0, "id": "m1"},
		{"event": "Election", "cat": "politics", "vol": 5e6, "chg": 4.0, "id": "m2"},
		{"event": "CPI", "cat": "economy", "vol": 1e6, "chg": 1.0, "id": "m3"},
		{"event": "dead", "cat": "economy", "vol": 0.0, "chg": 1.0, "id": "m4"}}
	res, err := Compile(Spec{Type: "treemap", Data: rows, X: "event", Group: "cat", Y: []string{"vol"}, Z: "chg", Ref: "id", ClickParam: "market"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tr := res.Figure.Data[0]
	ids := tr["ids"].([]string)
	vals := tr["values"].([]float64)
	if len(ids) != 5 || ids[3] != "g:economy" || vals[3] != 4e6 || tr["parents"].([]string)[0] != "g:economy" {
		t.Fatalf("hierarchy: %v %v", ids, vals)
	}
	// economy colour = volume-weighted (-2*3 + 1*1)/4 = -1.25
	if c := tr["marker"].(map[string]any)["colors"].([]any)[3]; c != -1.25 {
		t.Fatalf("parent colour %v", c)
	}
	if res.Figure.Layout["meta"].(map[string]any)["clickParam"] != "market" || tr["customdata"].([]any)[1] != "m2" {
		t.Fatal("click wiring")
	}
}
