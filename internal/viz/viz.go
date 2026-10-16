// Package viz compiles a compact chart spec (what the agent writes) into a
// Plotly figure. Data comes inline or from datasets: the tables and charts
// earlier tool calls produced, referenced by id, so the model never copies
// large arrays into the spec. Several sources can share one chart (each
// series names its own), which is how "BTC vs the Fed-cut odds" is drawn.
package viz

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Row = map[string]any

// Dataset is a table of flat rows with a stable id ("d3") and a name (the
// artifact title it came from).
type Dataset struct {
	ID      string
	Name    string
	Rows    []Row
	Columns []string
}

// NewDataset records rows under id/name with columns in first-seen order.
func NewDataset(id, name string, rows []Row) *Dataset {
	seen := map[string]bool{}
	var cols []string
	for _, r := range rows {
		keys := make([]string, 0, len(r))
		for k := range r {
			if !seen[k] {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			seen[k] = true
			cols = append(cols, k)
		}
	}
	return &Dataset{ID: id, Name: name, Rows: rows, Columns: cols}
}

// Lookup resolves a dataset reference (id or name).
type Lookup func(ref string) (*Dataset, bool)

type Spec struct {
	Title string `json:"title"`
	Type  string `json:"type"`
	// Source is a dataset id/name; Data is inline rows. One of them feeds
	// every series that doesn't name its own source.
	Source string   `json:"source,omitempty"`
	Data   []Row    `json:"data,omitempty"`
	X      string   `json:"x,omitempty"`
	Y      []string `json:"y,omitempty"`
	// Y2 fields are drawn against a right-hand axis.
	Y2 []string `json:"y2,omitempty"`
	// Group splits long-form rows into one series per value.
	Group  string   `json:"group,omitempty"`
	Series []Series `json:"series,omitempty"`
	// Candlestick fields (auto-detected when empty).
	Open   string `json:"open,omitempty"`
	High   string `json:"high,omitempty"`
	Low    string `json:"low,omitempty"`
	Close  string `json:"close,omitempty"`
	Volume string `json:"volume,omitempty"`
	// Z is the value field of a long-form heatmap (x, y, z).
	Z          string   `json:"z,omitempty"`
	Transform  string   `json:"transform,omitempty"` // rebase | pct_change | cumsum | drawdown
	Markers    []Marker `json:"markers,omitempty"`
	HLines     []Ref    `json:"hlines,omitempty"`
	VLines     []Ref    `json:"vlines,omitempty"`
	YTitle     string   `json:"y_title,omitempty"`
	Y2Title    string   `json:"y2_title,omitempty"`
	LogY       bool     `json:"log_y,omitempty"`
	Bins       int      `json:"bins,omitempty"`
	Trendline  bool     `json:"trendline,omitempty"`
	Sort       string   `json:"sort,omitempty"` // asc | desc (categorical bars)
	Limit      int      `json:"limit,omitempty"`
	Horizontal bool     `json:"horizontal,omitempty"`
	// Ref is a field whose value a click on a treemap tile reports
	// (customdata), with ClickParam naming the linked parameter it sets.
	Ref        string `json:"ref,omitempty"`
	ClickParam string `json:"click_param,omitempty"`
	// Text is a hover-text field (treemap).
	Text string `json:"text,omitempty"`
}

type Series struct {
	Source    string `json:"source,omitempty"`
	X         string `json:"x,omitempty"`
	Y         string `json:"y"`
	Name      string `json:"name,omitempty"`
	Type      string `json:"type,omitempty"` // line | area | bar | markers | step
	Axis      string `json:"axis,omitempty"` // left | right
	Transform string `json:"transform,omitempty"`
}

// Marker is a labelled point (a fill, an event) drawn over the series. With
// no y it snaps to the named (or first) series at x; an "event" with no y
// becomes a vertical line instead.
type Marker struct {
	X      any      `json:"x"`
	Y      *float64 `json:"y,omitempty"`
	Label  string   `json:"label,omitempty"`
	Kind   string   `json:"kind,omitempty"` // buy | sell | event | note
	Series string   `json:"series,omitempty"`
}

type Ref struct {
	Value any    `json:"value"`
	Label string `json:"label,omitempty"`
	Axis  string `json:"axis,omitempty"` // hlines: left | right
}

type Figure struct {
	Data   []map[string]any `json:"data"`
	Layout map[string]any   `json:"layout"`
}

// SeriesSummary lets the model describe a chart without re-reading data.
type SeriesSummary struct {
	Name   string  `json:"name"`
	Points int     `json:"points"`
	First  any     `json:"first,omitempty"`
	Last   any     `json:"last,omitempty"`
	Min    float64 `json:"min"`
	Max    float64 `json:"max"`
	Change float64 `json:"change_pct,omitempty"`
}

type Result struct {
	Figure   *Figure
	Rows     []Row // the primary rows, for tables/pinning
	Summary  []SeriesSummary
	Warnings []string
}

var Types = []string{"line", "step", "area", "bar", "stacked_bar", "scatter", "histogram", "box", "candlestick", "heatmap", "correlation", "pie", "donut", "waterfall", "treemap"}

var Palette = []string{"#ffb547", "#6cb6ff", "#3ddc97", "#ff5d6c", "#c792ea", "#7fdbca", "#f78c6c", "#82aaff"}

const (
	green = "#3ddc97"
	red   = "#ff5d6c"
	amber = "#ffb547"

	maxLinePoints = 2000
	maxCandles    = 1500
	maxSeries     = 12
)

type compiler struct {
	s        *Spec
	lookup   Lookup
	primary  *Dataset
	fig      *Figure
	sums     []SeriesSummary
	warnings []string
	timeX    bool
	color    int
}

// Compile turns a spec into a figure. Errors name the offending field and
// list the available columns so the model can repair its call.
func Compile(s Spec, lookup Lookup) (*Result, error) {
	s.Type = strings.ToLower(strings.TrimSpace(s.Type))
	if s.Type == "" {
		s.Type = "line"
	}
	if !contains(Types, s.Type) {
		return nil, fmt.Errorf("unknown chart type %q (use one of %s)", s.Type, strings.Join(Types, ", "))
	}
	c := &compiler{s: &s, lookup: lookup, fig: &Figure{Data: []map[string]any{}, Layout: map[string]any{}}}
	switch {
	case len(s.Data) > 0:
		c.primary = NewDataset("inline", "inline data", s.Data)
	case s.Source != "":
		ds, err := c.dataset(s.Source)
		if err != nil {
			return nil, err
		}
		c.primary = ds
	case len(s.Series) == 0:
		return nil, fmt.Errorf("give data (inline rows) or source (a dataset id from an earlier tool result)")
	}
	if c.primary != nil && len(c.primary.Rows) == 0 {
		return nil, fmt.Errorf("dataset %s has no rows", c.primary.ID)
	}
	var err error
	switch s.Type {
	case "candlestick":
		err = c.candles()
	case "pie", "donut":
		err = c.pie()
	case "histogram", "box":
		err = c.distribution()
	case "heatmap":
		err = c.heatmap()
	case "correlation":
		err = c.correlation()
	case "waterfall":
		err = c.waterfall()
	case "treemap":
		err = c.treemap()
	default:
		err = c.xy()
	}
	if err != nil {
		return nil, err
	}
	if err := c.overlays(); err != nil {
		return nil, err
	}
	c.layout()
	res := &Result{Figure: c.fig, Summary: c.sums, Warnings: c.warnings}
	if c.primary != nil {
		res.Rows = c.primary.Rows
	}
	return res, nil
}

func (c *compiler) dataset(ref string) (*Dataset, error) {
	if c.lookup != nil {
		if ds, ok := c.lookup(ref); ok {
			return ds, nil
		}
	}
	return nil, fmt.Errorf("unknown dataset %q: use an id from a tool result's datasets list", ref)
}

func (c *compiler) next() string {
	col := Palette[c.color%len(Palette)]
	c.color++
	return col
}

// field resolves a column name case-insensitively.
func field(ds *Dataset, name string) (string, error) {
	if name == "" {
		return "", fmt.Errorf("missing field name")
	}
	for _, col := range ds.Columns {
		if col == name {
			return col, nil
		}
	}
	for _, col := range ds.Columns {
		if strings.EqualFold(col, name) {
			return col, nil
		}
	}
	return "", fmt.Errorf("no column %q in %s (columns: %s)", name, ds.ID, strings.Join(ds.Columns, ", "))
}

// guessX picks a time-like or first non-numeric column.
func guessX(ds *Dataset) string {
	for _, want := range []string{"time", "date", "t", "timestamp", "ts", "period", "at"} {
		for _, col := range ds.Columns {
			if strings.EqualFold(col, want) {
				return col
			}
		}
	}
	for _, col := range ds.Columns {
		if _, ok := Num(ds.Rows[0][col]); !ok {
			return col
		}
	}
	if len(ds.Columns) > 0 {
		return ds.Columns[0]
	}
	return ""
}

// ---- x/y charts ----

type seriesData struct {
	name   string
	x      []any
	y      []float64
	kind   string
	right  bool
	parsed []time.Time // when x is time-like
	// timeHint: the x field is named like a time, so unix numbers count.
	timeHint bool
}

func (c *compiler) xy() error {
	s := c.s
	var series []seriesData
	if c.primary != nil && (len(s.Y) > 0 || len(s.Y2) > 0 || len(s.Series) == 0) {
		ds := c.primary
		xf := s.X
		if xf == "" {
			xf = guessX(ds)
		}
		xf, err := field(ds, xf)
		if err != nil {
			return err
		}
		ys := s.Y
		if len(ys) == 0 && len(s.Y2) == 0 {
			for _, col := range ds.Columns {
				if col != xf && col != s.Group && numericCol(ds, col) {
					ys = append(ys, col)
				}
			}
			if len(ys) > 6 {
				ys = ys[:6]
			}
			if len(ys) == 0 {
				return fmt.Errorf("no numeric columns to plot in %s (columns: %s)", ds.ID, strings.Join(ds.Columns, ", "))
			}
		}
		rows := ds.Rows
		if s.Sort != "" || s.Limit > 0 {
			rows = sortLimit(rows, ys, s.Sort, s.Limit)
		}
		add := func(fields []string, right bool) error {
			for _, f := range fields {
				yf, err := field(ds, f)
				if err != nil {
					return err
				}
				if s.Group != "" {
					gf, err := field(ds, s.Group)
					if err != nil {
						return err
					}
					series = append(series, groupSplit(rows, xf, yf, gf, right, timeHint(xf))...)
					continue
				}
				sd := seriesData{name: yf, right: right, timeHint: timeHint(xf)}
				for _, r := range rows {
					sd.x = append(sd.x, r[xf])
					v, _ := Num(r[yf])
					sd.y = append(sd.y, v)
				}
				series = append(series, sd)
			}
			return nil
		}
		if err := add(ys, false); err != nil {
			return err
		}
		if err := add(s.Y2, true); err != nil {
			return err
		}
	}
	for _, se := range s.Series {
		ds := c.primary
		if se.Source != "" {
			var err error
			if ds, err = c.dataset(se.Source); err != nil {
				return err
			}
		}
		if ds == nil {
			return fmt.Errorf("series %q needs a source", se.Y)
		}
		xf := se.X
		if xf == "" {
			xf = s.X
		}
		if xf == "" {
			xf = guessX(ds)
		}
		xf, err := field(ds, xf)
		if err != nil {
			return err
		}
		yf, err := field(ds, se.Y)
		if err != nil {
			return err
		}
		sd := seriesData{name: se.Name, kind: se.Type, right: strings.EqualFold(se.Axis, "right")}
		if sd.name == "" {
			sd.name = yf
			if se.Source != "" && (len(s.Series) > 1 || c.primary != nil) {
				sd.name = short(ds.Name, 28) + " · " + yf
			}
		}
		sd.timeHint = timeHint(xf)
		for _, r := range ds.Rows {
			sd.x = append(sd.x, r[xf])
			v, _ := Num(r[yf])
			sd.y = append(sd.y, v)
		}
		if se.Transform != "" {
			if sd.y, err = transform(sd.y, se.Transform); err != nil {
				return err
			}
			sd.name += " (" + se.Transform + ")"
		}
		series = append(series, sd)
	}
	if len(series) == 0 {
		return fmt.Errorf("nothing to plot: give y fields or series")
	}
	if len(series) > maxSeries {
		c.warnings = append(c.warnings, fmt.Sprintf("only the first %d of %d series are drawn", maxSeries, len(series)))
		series = series[:maxSeries]
	}
	// One x axis: time when every series' x parses as time.
	c.timeX = true
	for i := range series {
		ts, ok := timeAxis(series[i].x, series[i].timeHint)
		if !ok {
			c.timeX = false
			break
		}
		series[i].parsed = ts
	}
	for i := range series {
		sd := &series[i]
		if c.timeX {
			sortByTime(sd)
			sd.x = isoTimes(sd.parsed)
		}
		if s.Transform != "" {
			var err error
			if sd.y, err = transform(sd.y, s.Transform); err != nil {
				return err
			}
		}
		c.trace(sd)
	}
	if s.Type == "stacked_bar" {
		c.fig.Layout["barmode"] = "stack"
	}
	if s.Type == "scatter" && s.Trendline {
		for _, sd := range series {
			c.trend(sd)
		}
	}
	return nil
}

func (c *compiler) trace(sd *seriesData) {
	kind := sd.kind
	if kind == "" {
		switch c.s.Type {
		case "bar", "stacked_bar":
			kind = "bar"
		case "scatter":
			kind = "markers"
		case "area":
			kind = "area"
		case "step":
			kind = "step"
		default:
			kind = "line"
		}
	}
	x, y := sd.x, sd.y
	if kind != "bar" && len(y) > maxLinePoints {
		idx := downsample(len(y), maxLinePoints)
		x2, y2 := make([]any, len(idx)), make([]float64, len(idx))
		for k, i := range idx {
			x2[k], y2[k] = x[i], y[i]
		}
		x, y = x2, y2
		c.warnings = append(c.warnings, fmt.Sprintf("%s downsampled to %d points", sd.name, maxLinePoints))
	}
	col := c.next()
	t := map[string]any{"name": sd.name, "x": x, "y": nullable(y)}
	switch kind {
	case "bar":
		t["type"] = "bar"
		t["marker"] = map[string]any{"color": col}
		if c.s.Horizontal {
			t["orientation"] = "h"
			t["x"], t["y"] = nullable(y), x
		}
		if c.s.Type == "bar" && len(c.s.Y)+len(c.s.Y2)+len(c.s.Series) == 1 && c.s.Group == "" {
			t["marker"] = map[string]any{"color": signColors(y, col)}
		}
	case "markers":
		t["type"], t["mode"] = "scatter", "markers"
		t["marker"] = map[string]any{"color": col, "size": 6, "opacity": 0.85}
	case "area":
		t["type"], t["mode"], t["fill"] = "scatter", "lines", "tozeroy"
		t["line"] = map[string]any{"color": col, "width": 1.5}
	case "step":
		t["type"], t["mode"] = "scatter", "lines"
		t["line"] = map[string]any{"color": col, "width": 1.6, "shape": "hv"}
	default:
		t["type"], t["mode"] = "scatter", "lines"
		t["line"] = map[string]any{"color": col, "width": 1.6}
	}
	if sd.right {
		t["yaxis"] = "y2"
	}
	c.fig.Data = append(c.fig.Data, t)
	c.summarize(sd.name, x, y)
}

func (c *compiler) summarize(name string, x []any, y []float64) {
	sm := SeriesSummary{Name: name, Min: math.Inf(1), Max: math.Inf(-1)}
	var first, last = math.NaN(), math.NaN()
	for i, v := range y {
		if math.IsNaN(v) {
			continue
		}
		sm.Points++
		if math.IsNaN(first) {
			first = v
			sm.First = map[string]any{"x": x[i], "y": round(v)}
		}
		last = v
		sm.Last = map[string]any{"x": x[i], "y": round(v)}
		sm.Min, sm.Max = math.Min(sm.Min, v), math.Max(sm.Max, v)
	}
	if sm.Points == 0 {
		c.warnings = append(c.warnings, fmt.Sprintf("%s has no numeric values", name))
		sm.Min, sm.Max = 0, 0
	} else {
		sm.Min, sm.Max = round(sm.Min), round(sm.Max)
		if first != 0 && c.s.Type != "bar" && c.s.Type != "stacked_bar" {
			sm.Change = round((last/first - 1) * 100)
		}
	}
	c.sums = append(c.sums, sm)
}

func (c *compiler) trend(sd seriesData) {
	var xs, ys []float64
	for i, v := range sd.y {
		xv, ok := Num(sd.x[i])
		if ok && !math.IsNaN(v) {
			xs, ys = append(xs, xv), append(ys, v)
		}
	}
	if len(xs) < 3 {
		return
	}
	slope, icpt, r2 := ols(xs, ys)
	lo, hi := xs[0], xs[0]
	for _, v := range xs {
		lo, hi = math.Min(lo, v), math.Max(hi, v)
	}
	c.fig.Data = append(c.fig.Data, map[string]any{"type": "scatter", "mode": "lines", "name": fmt.Sprintf("fit %s (slope %.3g, R² %.2f)", sd.name, slope, r2),
		"x": []float64{lo, hi}, "y": []float64{icpt + slope*lo, icpt + slope*hi}, "line": map[string]any{"color": "#8b9bb4", "dash": "dash", "width": 1.2}})
}

func groupSplit(rows []Row, xf, yf, gf string, right, hint bool) []seriesData {
	idx := map[string]int{}
	var out []seriesData
	for _, r := range rows {
		g := fmt.Sprint(r[gf])
		i, ok := idx[g]
		if !ok {
			i = len(out)
			idx[g] = i
			out = append(out, seriesData{name: g, right: right, timeHint: hint})
		}
		v, _ := Num(r[yf])
		out[i].x = append(out[i].x, r[xf])
		out[i].y = append(out[i].y, v)
	}
	return out
}

func sortLimit(rows []Row, ys []string, order string, limit int) []Row {
	out := append([]Row(nil), rows...)
	if order != "" && len(ys) > 0 {
		k := ys[0]
		sort.SliceStable(out, func(i, j int) bool {
			a, _ := Num(out[i][k])
			b, _ := Num(out[j][k])
			if strings.EqualFold(order, "asc") {
				return a < b
			}
			return a > b
		})
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// ---- candlesticks ----

func (c *compiler) candles() error {
	ds := c.primary
	if ds == nil {
		return fmt.Errorf("candlestick needs source or data with open/high/low/close")
	}
	pick := func(given, def string) (string, error) {
		if given == "" {
			given = def
		}
		return field(ds, given)
	}
	xf := c.s.X
	if xf == "" {
		xf = guessX(ds)
	}
	xf, err := field(ds, xf)
	if err != nil {
		return err
	}
	var of, hf, lf, cf string
	if of, err = pick(c.s.Open, "open"); err != nil {
		return fmt.Errorf("candlestick: %w", err)
	}
	if hf, err = pick(c.s.High, "high"); err != nil {
		return fmt.Errorf("candlestick: %w", err)
	}
	if lf, err = pick(c.s.Low, "low"); err != nil {
		return fmt.Errorf("candlestick: %w", err)
	}
	if cf, err = pick(c.s.Close, "close"); err != nil {
		return fmt.Errorf("candlestick: %w", err)
	}
	rows := ds.Rows
	if len(rows) > maxCandles {
		rows = rows[len(rows)-maxCandles:]
		c.warnings = append(c.warnings, fmt.Sprintf("showing the last %d candles", maxCandles))
	}
	xs := make([]any, len(rows))
	o, h, l, cl := make([]float64, len(rows)), make([]float64, len(rows)), make([]float64, len(rows)), make([]float64, len(rows))
	for i, r := range rows {
		xs[i] = r[xf]
		o[i], _ = Num(r[of])
		h[i], _ = Num(r[hf])
		l[i], _ = Num(r[lf])
		cl[i], _ = Num(r[cf])
	}
	if ts, ok := timeAxis(xs, true); ok {
		c.timeX = true
		xs = isoTimes(ts)
	}
	name := short(ds.Name, 30)
	if ds.ID == "inline" {
		name = cf
	}
	c.fig.Data = append(c.fig.Data, map[string]any{"type": "candlestick", "name": name, "x": xs,
		"open": nullable(o), "high": nullable(h), "low": nullable(l), "close": nullable(cl),
		"increasing": map[string]any{"line": map[string]any{"color": green, "width": 1}, "fillcolor": green},
		"decreasing": map[string]any{"line": map[string]any{"color": red, "width": 1}, "fillcolor": red}})
	c.summarize("close", xs, cl)
	for _, f := range append(append([]string{}, c.s.Y...), c.s.Y2...) {
		yf, err := field(ds, f)
		if err != nil {
			return err
		}
		sd := seriesData{name: yf, x: xs, right: contains(c.s.Y2, f)}
		for _, r := range rows {
			v, _ := Num(r[yf])
			sd.y = append(sd.y, v)
		}
		c.trace(&sd)
	}
	if c.s.Volume != "" || hasCol(ds, "volume") {
		vf := c.s.Volume
		if vf == "" {
			vf = "volume"
		}
		vf, err := field(ds, vf)
		if err != nil {
			return err
		}
		v := make([]float64, len(rows))
		cols := make([]string, len(rows))
		for i, r := range rows {
			v[i], _ = Num(r[vf])
			cols[i] = "rgba(61,220,151,0.35)"
			if cl[i] < o[i] {
				cols[i] = "rgba(255,93,108,0.35)"
			}
		}
		c.fig.Data = append(c.fig.Data, map[string]any{"type": "bar", "name": "volume", "x": xs, "y": nullable(v), "yaxis": "y3", "marker": map[string]any{"color": cols}, "showlegend": false})
		c.fig.Layout["yaxis3"] = map[string]any{"domain": []float64{0, 0.18}, "showgrid": false, "tickformat": "~s"}
		c.fig.Layout["yaxis"] = map[string]any{"domain": []float64{0.22, 1}}
	}
	c.fig.Layout["xaxis"] = map[string]any{"rangeslider": map[string]any{"visible": false}}
	return nil
}

// ---- pie, distributions, heatmaps, waterfall ----

func (c *compiler) pie() error {
	ds := c.primary
	if ds == nil {
		return fmt.Errorf("pie needs source or data")
	}
	xf := c.s.X
	if xf == "" {
		xf = guessX(ds)
	}
	xf, err := field(ds, xf)
	if err != nil {
		return err
	}
	if len(c.s.Y) == 0 {
		return fmt.Errorf("pie needs y: [value field]")
	}
	yf, err := field(ds, c.s.Y[0])
	if err != nil {
		return err
	}
	rows := sortLimit(ds.Rows, []string{yf}, "desc", c.s.Limit)
	var labels []any
	var vals []float64
	for _, r := range rows {
		v, _ := Num(r[yf])
		if v > 0 {
			labels, vals = append(labels, r[xf]), append(vals, v)
		}
	}
	hole := 0.0
	if c.s.Type == "donut" {
		hole = 0.55
	}
	c.fig.Data = append(c.fig.Data, map[string]any{"type": "pie", "hole": hole, "labels": labels, "values": vals, "sort": false,
		"marker": map[string]any{"colors": Palette}, "textinfo": "label+percent", "textfont": map[string]any{"color": "#07090d"}})
	c.summarize(yf, labels, vals)
	return nil
}

func (c *compiler) distribution() error {
	ds := c.primary
	if ds == nil || len(c.s.Y) == 0 {
		return fmt.Errorf("%s needs source/data and y fields", c.s.Type)
	}
	for _, f := range c.s.Y {
		yf, err := field(ds, f)
		if err != nil {
			return err
		}
		var vals []float64
		for _, r := range ds.Rows {
			if v, ok := Num(r[yf]); ok {
				vals = append(vals, v)
			}
		}
		if c.s.Transform != "" {
			if vals, err = transform(vals, c.s.Transform); err != nil {
				return err
			}
		}
		col := c.next()
		t := map[string]any{"name": yf, "marker": map[string]any{"color": col}}
		if c.s.Type == "histogram" {
			t["type"], t["x"], t["opacity"] = "histogram", nullable(vals), 0.75
			if c.s.Bins > 0 {
				t["nbinsx"] = c.s.Bins
			}
		} else {
			t["type"], t["y"], t["boxmean"] = "box", nullable(vals), true
		}
		c.fig.Data = append(c.fig.Data, t)
		xs := make([]any, len(vals))
		c.summarize(yf, xs, vals)
	}
	if c.s.Type == "histogram" && len(c.s.Y) > 1 {
		c.fig.Layout["barmode"] = "overlay"
	}
	return nil
}

func (c *compiler) heatmap() error {
	ds := c.primary
	if ds == nil {
		return fmt.Errorf("heatmap needs source or data")
	}
	xf := c.s.X
	if xf == "" {
		xf = guessX(ds)
	}
	xf, err := field(ds, xf)
	if err != nil {
		return err
	}
	var xs, ys []any
	var z [][]any
	if c.s.Z != "" {
		// long form: x, y[0], z
		if len(c.s.Y) == 0 {
			return fmt.Errorf("long-form heatmap needs x, y: [row field] and z")
		}
		yf, err := field(ds, c.s.Y[0])
		if err != nil {
			return err
		}
		zf, err := field(ds, c.s.Z)
		if err != nil {
			return err
		}
		xi, yi := map[string]int{}, map[string]int{}
		for _, r := range ds.Rows {
			if _, ok := xi[fmt.Sprint(r[xf])]; !ok {
				xi[fmt.Sprint(r[xf])] = len(xs)
				xs = append(xs, r[xf])
			}
			if _, ok := yi[fmt.Sprint(r[yf])]; !ok {
				yi[fmt.Sprint(r[yf])] = len(ys)
				ys = append(ys, r[yf])
			}
		}
		z = make([][]any, len(ys))
		for i := range z {
			z[i] = make([]any, len(xs))
		}
		for _, r := range ds.Rows {
			if v, ok := Num(r[zf]); ok {
				z[yi[fmt.Sprint(r[yf])]][xi[fmt.Sprint(r[xf])]] = round(v)
			}
		}
	} else {
		// wide form: each row is a heatmap row labelled by x; y fields are columns
		fields := c.s.Y
		if len(fields) == 0 {
			for _, col := range ds.Columns {
				if col != xf && numericCol(ds, col) {
					fields = append(fields, col)
				}
			}
		}
		for _, f := range fields {
			yf, err := field(ds, f)
			if err != nil {
				return err
			}
			xs = append(xs, yf)
		}
		for _, r := range ds.Rows {
			ys = append(ys, r[xf])
			row := make([]any, len(xs))
			for j, f := range xs {
				if v, ok := Num(r[f.(string)]); ok {
					row[j] = round(v)
				}
			}
			z = append(z, row)
		}
	}
	c.fig.Data = append(c.fig.Data, heatTrace(xs, ys, z))
	return nil
}

func heatTrace(xs, ys []any, z [][]any) map[string]any {
	neg := false
	for _, row := range z {
		for _, v := range row {
			if f, ok := v.(float64); ok && f < 0 {
				neg = true
			}
		}
	}
	t := map[string]any{"type": "heatmap", "x": xs, "y": ys, "z": z, "hoverongaps": false, "texttemplate": "%{z}", "textfont": map[string]any{"size": 10}}
	if neg {
		t["colorscale"] = [][]any{{0, red}, {0.5, "#1b2330"}, {1, green}}
		t["zmid"] = 0
	} else {
		t["colorscale"] = [][]any{{0, "#141b25"}, {1, amber}}
	}
	if len(xs)*len(ys) > 400 {
		delete(t, "texttemplate")
	}
	return t
}

// correlation draws the return-correlation matrix of y fields (one source)
// or of series from several sources, aligned on a common time grid.
func (c *compiler) correlation() error {
	type col struct {
		name string
		t    []int64
		v    []float64
	}
	var cols []col
	addFrom := func(ds *Dataset, xf, yf, name string) error {
		xf2 := xf
		if xf2 == "" {
			xf2 = guessX(ds)
		}
		xf2, err := field(ds, xf2)
		if err != nil {
			return err
		}
		yf, err = field(ds, yf)
		if err != nil {
			return err
		}
		cc := col{name: name}
		if cc.name == "" {
			cc.name = yf
		}
		type pt struct {
			t int64
			v float64
		}
		var pts []pt
		for _, r := range ds.Rows {
			tm, ok := ParseTime(r[xf2])
			v, ok2 := Num(r[yf])
			if ok && ok2 {
				pts = append(pts, pt{tm.Unix(), v})
			}
		}
		sort.Slice(pts, func(i, j int) bool { return pts[i].t < pts[j].t })
		for _, p := range pts {
			cc.t, cc.v = append(cc.t, p.t), append(cc.v, p.v)
		}
		if len(cc.t) < 3 {
			return fmt.Errorf("%s: need a time column and at least 3 numeric points", cc.name)
		}
		cols = append(cols, cc)
		return nil
	}
	if c.primary != nil {
		for _, f := range c.s.Y {
			if err := addFrom(c.primary, c.s.X, f, ""); err != nil {
				return err
			}
		}
	}
	for _, se := range c.s.Series {
		ds := c.primary
		if se.Source != "" {
			var err error
			if ds, err = c.dataset(se.Source); err != nil {
				return err
			}
		}
		if ds == nil {
			return fmt.Errorf("series %q needs a source", se.Y)
		}
		name := se.Name
		if name == "" {
			name = short(ds.Name, 24) + " · " + se.Y
		}
		if err := addFrom(ds, se.X, se.Y, name); err != nil {
			return err
		}
	}
	if len(cols) < 2 {
		return fmt.Errorf("correlation needs at least 2 series (y fields or series)")
	}
	// Grid step = the coarsest median spacing, so no series is upsampled much.
	var step int64
	for _, cc := range cols {
		step = max(step, medianStep(cc.t))
	}
	ts := make([][]int64, len(cols))
	vs := make([][]float64, len(cols))
	for i, cc := range cols {
		ts[i], vs[i] = cc.t, cc.v
	}
	grid, aligned := align(ts, vs, step)
	if len(grid) < 4 {
		return fmt.Errorf("the series barely overlap in time (%d common points); widen the windows", len(grid))
	}
	tf := c.s.Transform
	if tf == "" {
		tf = "pct_change"
	}
	if tf == "none" || tf == "level" {
		tf = ""
	}
	for i := range aligned {
		if tf != "" {
			var err error
			if aligned[i], err = transform(aligned[i], tf); err != nil {
				return err
			}
		}
	}
	names := make([]any, len(cols))
	for i, cc := range cols {
		names[i] = cc.name
	}
	z := make([][]any, len(cols))
	for i := range cols {
		z[i] = make([]any, len(cols))
		for j := range cols {
			z[i][j] = math.Round(corr(aligned[i], aligned[j])*100) / 100
		}
	}
	t := heatTrace(names, names, z)
	t["zmin"], t["zmax"], t["zmid"] = -1, 1, 0
	t["colorscale"] = [][]any{{0, red}, {0.5, "#1b2330"}, {1, green}}
	c.fig.Data = append(c.fig.Data, t)
	what := "returns"
	if tf == "" {
		what = "levels"
	} else if tf != "pct_change" {
		what = tf
	}
	c.warnings = append(c.warnings, fmt.Sprintf("correlation of %s over %d aligned points (step %s)", what, len(grid), time.Duration(step)*time.Second))
	return nil
}

func (c *compiler) waterfall() error {
	ds := c.primary
	if ds == nil || len(c.s.Y) == 0 {
		return fmt.Errorf("waterfall needs source/data, x (labels) and y: [delta field]")
	}
	xf := c.s.X
	if xf == "" {
		xf = guessX(ds)
	}
	xf, err := field(ds, xf)
	if err != nil {
		return err
	}
	yf, err := field(ds, c.s.Y[0])
	if err != nil {
		return err
	}
	var xs []any
	var ys []float64
	var measure []string
	total := 0.0
	for _, r := range ds.Rows {
		v, ok := Num(r[yf])
		if !ok {
			continue
		}
		xs, ys, measure = append(xs, r[xf]), append(ys, v), append(measure, "relative")
		total += v
	}
	xs, ys, measure = append(xs, "Total"), append(ys, total), append(measure, "total")
	c.fig.Data = append(c.fig.Data, map[string]any{"type": "waterfall", "name": yf, "x": xs, "y": nullable(ys), "measure": measure,
		"increasing": map[string]any{"marker": map[string]any{"color": green}}, "decreasing": map[string]any{"marker": map[string]any{"color": red}},
		"totals": map[string]any{"marker": map[string]any{"color": amber}}, "connector": map[string]any{"line": map[string]any{"color": "#3a4659", "width": 1}}})
	c.summarize(yf, xs, ys)
	return nil
}

// treemap: tiles labelled by x, sized by y[0], optionally grouped under
// group and coloured by z (diverging around 0 when z goes negative).
func (c *compiler) treemap() error {
	ds := c.primary
	if ds == nil || len(c.s.Y) == 0 {
		return fmt.Errorf("treemap needs source/data, x (labels) and y: [size field]")
	}
	xf := c.s.X
	if xf == "" {
		xf = guessX(ds)
	}
	xf, err := field(ds, xf)
	if err != nil {
		return err
	}
	yf, err := field(ds, c.s.Y[0])
	if err != nil {
		return err
	}
	opt := func(name string) (string, error) {
		if name == "" {
			return "", nil
		}
		return field(ds, name)
	}
	gf, err := opt(c.s.Group)
	if err != nil {
		return err
	}
	zf, err := opt(c.s.Z)
	if err != nil {
		return err
	}
	rf, err := opt(c.s.Ref)
	if err != nil {
		return err
	}
	tf, err := opt(c.s.Text)
	if err != nil {
		return err
	}
	var ids, labels, parents, text []string
	var values []float64
	var colors, refs []any
	type agg struct{ size, wsum, w float64 }
	groups := map[string]*agg{}
	var order []string
	seen := map[string]int{}
	neg := false
	for _, r := range ds.Rows {
		size, ok := Num(r[yf])
		if !ok || size <= 0 {
			continue
		}
		label := fmt.Sprint(r[xf])
		parent := ""
		if gf != "" {
			parent = "g:" + fmt.Sprint(r[gf])
			g := groups[parent]
			if g == nil {
				g = &agg{}
				groups[parent] = g
				order = append(order, parent)
			}
			g.size += size
			if zf != "" {
				if z, ok := Num(r[zf]); ok {
					g.wsum += z * size
					g.w += size
				}
			}
		}
		id := parent + "/" + label
		seen[id]++
		if seen[id] > 1 {
			id += fmt.Sprintf("#%d", seen[id])
		}
		ids, labels, parents, values = append(ids, id), append(labels, short(label, 60)), append(parents, parent), append(values, size)
		var z any
		if zf != "" {
			if v, ok := Num(r[zf]); ok {
				z = round(v)
				neg = neg || v < 0
			}
		}
		colors = append(colors, z)
		var ref any
		if rf != "" {
			ref = r[rf]
		}
		refs = append(refs, ref)
		tx := ""
		if tf != "" {
			tx = fmt.Sprint(r[tf])
		}
		text = append(text, tx)
	}
	if len(ids) == 0 {
		return fmt.Errorf("treemap: no positive %s values", yf)
	}
	for _, p := range order {
		g := groups[p]
		ids, labels, parents, values = append(ids, p), append(labels, strings.TrimPrefix(p, "g:")), append(parents, ""), append(values, g.size)
		var z any
		if g.w > 0 {
			z = round(g.wsum / g.w)
		}
		colors, refs, text = append(colors, z), append(refs, nil), append(text, "")
	}
	t := map[string]any{"type": "treemap", "ids": ids, "labels": labels, "parents": parents, "values": values, "branchvalues": "total",
		"customdata": refs, "text": text, "textinfo": "label", "hovertemplate": "<b>%{label}</b><br>%{value:,.0f}<br>%{text}<extra></extra>",
		"tiling": map[string]any{"pad": 1}, "pathbar": map[string]any{"visible": gf != ""}}
	if zf != "" {
		m := map[string]any{"colors": colors, "line": map[string]any{"width": 0.5, "color": "#07090d"}, "showscale": true,
			"colorbar": map[string]any{"thickness": 10, "title": map[string]any{"text": zf}}}
		if neg {
			m["colorscale"], m["cmid"] = [][]any{{0, red}, {0.5, "#1b2330"}, {1, green}}, 0
			// A few huge moves would wash everything else out: clamp at the
			// 90th percentile of |z|.
			var abs []float64
			for _, c := range colors {
				if f, ok := c.(float64); ok {
					abs = append(abs, math.Abs(f))
				}
			}
			if len(abs) > 0 {
				sort.Float64s(abs)
				if lim := abs[int(float64(len(abs)-1)*0.9)]; lim > 0 {
					m["cmin"], m["cmax"] = -lim, lim
				}
			}
		} else {
			m["colorscale"] = [][]any{{0, "#141b25"}, {1, amber}}
		}
		t["marker"] = m
		t["hovertemplate"] = "<b>%{label}</b><br>%{value:,.0f}<br>" + zf + ": %{color}<br>%{text}<extra></extra>"
	}
	c.fig.Data = append(c.fig.Data, t)
	c.fig.Layout["margin"] = map[string]any{"l": 4, "r": 4, "t": 30, "b": 4}
	if c.s.ClickParam != "" {
		c.fig.Layout["meta"] = map[string]any{"clickParam": c.s.ClickParam}
	}
	return nil
}

// ---- markers & reference lines ----

func (c *compiler) overlays() error {
	var shapes, notes []map[string]any
	type group struct {
		x    []any
		y    []any
		text []string
	}
	groups := map[string]*group{}
	order := []string{}
	for _, m := range c.s.Markers {
		kind := strings.ToLower(m.Kind)
		if kind == "" {
			kind = "note"
		}
		x := m.X
		if c.timeX {
			if t, ok := ParseTime(x); ok {
				x = t.UTC().Format("2006-01-02T15:04:05Z")
			}
		}
		if m.Y == nil && kind == "event" {
			shapes = append(shapes, map[string]any{"type": "line", "xref": "x", "yref": "paper", "x0": x, "x1": x, "y0": 0, "y1": 1,
				"line": map[string]any{"color": amber, "width": 1, "dash": "dot"}})
			if m.Label != "" {
				notes = append(notes, map[string]any{"x": x, "xref": "x", "yref": "paper", "y": 1, "yanchor": "bottom", "text": short(m.Label, 40),
					"showarrow": false, "font": map[string]any{"size": 9.5, "color": amber}, "textangle": 0})
			}
			continue
		}
		var y any
		if m.Y != nil {
			y = *m.Y
		} else if v, ok := c.valueAt(x, m.Series); ok {
			y = v
		} else {
			c.warnings = append(c.warnings, fmt.Sprintf("marker %q: no series value at %v; give y", m.Label, m.X))
			continue
		}
		g := groups[kind]
		if g == nil {
			g = &group{}
			groups[kind] = g
			order = append(order, kind)
		}
		g.x, g.y, g.text = append(g.x, x), append(g.y, y), append(g.text, m.Label)
	}
	for _, kind := range order {
		g := groups[kind]
		sym, col, name := "diamond", amber, "notes"
		switch kind {
		case "buy":
			sym, col, name = "triangle-up", green, "buys"
		case "sell":
			sym, col, name = "triangle-down", red, "sells"
		case "event":
			name = "events"
		}
		c.fig.Data = append(c.fig.Data, map[string]any{"type": "scatter", "mode": "markers", "name": name, "x": g.x, "y": g.y, "text": g.text,
			"hovertemplate": "%{text}<br>%{y}<extra>" + name + "</extra>",
			"marker":        map[string]any{"symbol": sym, "size": 11, "color": col, "line": map[string]any{"color": "#07090d", "width": 1}}})
	}
	for _, h := range c.s.HLines {
		v, ok := Num(h.Value)
		if !ok {
			return fmt.Errorf("hline value %v is not a number", h.Value)
		}
		yref := "y"
		if strings.EqualFold(h.Axis, "right") {
			yref = "y2"
		}
		shapes = append(shapes, map[string]any{"type": "line", "xref": "paper", "yref": yref, "x0": 0, "x1": 1, "y0": v, "y1": v,
			"line": map[string]any{"color": "#8b9bb4", "width": 1, "dash": "dash"}})
		if h.Label != "" {
			notes = append(notes, map[string]any{"xref": "paper", "x": 1, "xanchor": "right", "yref": yref, "y": v, "yanchor": "bottom",
				"text": short(h.Label, 40), "showarrow": false, "font": map[string]any{"size": 9.5, "color": "#8b9bb4"}})
		}
	}
	for _, vl := range c.s.VLines {
		x := vl.Value
		if t, ok := ParseTime(x); ok && c.timeX {
			x = t.UTC().Format("2006-01-02T15:04:05Z")
		}
		shapes = append(shapes, map[string]any{"type": "line", "xref": "x", "yref": "paper", "x0": x, "x1": x, "y0": 0, "y1": 1,
			"line": map[string]any{"color": amber, "width": 1, "dash": "dot"}})
		if vl.Label != "" {
			notes = append(notes, map[string]any{"x": x, "xref": "x", "yref": "paper", "y": 1, "yanchor": "bottom", "text": short(vl.Label, 40),
				"showarrow": false, "font": map[string]any{"size": 9.5, "color": amber}})
		}
	}
	if len(shapes) > 0 {
		c.fig.Layout["shapes"] = shapes
	}
	if len(notes) > 0 {
		c.fig.Layout["annotations"] = notes
	}
	return nil
}

// valueAt finds the plotted y of a series (by name, else the first line or
// candle close) at the x nearest to x.
func (c *compiler) valueAt(x any, series string) (float64, bool) {
	for _, t := range c.fig.Data {
		name, _ := t["name"].(string)
		if series != "" && !strings.EqualFold(name, series) {
			continue
		}
		xs, _ := t["x"].([]any)
		var ys []any
		switch t["type"] {
		case "candlestick":
			ys, _ = t["close"].([]any)
		case "scatter", "bar":
			ys, _ = t["y"].([]any)
		default:
			continue
		}
		if len(xs) == 0 || len(xs) != len(ys) {
			continue
		}
		best, bestD := -1, math.Inf(1)
		if tx, ok := ParseTime(x); ok {
			for i, xv := range xs {
				if t2, ok := ParseTime(xv); ok {
					if d := math.Abs(float64(t2.Sub(tx))); d < bestD {
						best, bestD = i, d
					}
				}
			}
		} else {
			for i, xv := range xs {
				if fmt.Sprint(xv) == fmt.Sprint(x) {
					best = i
					break
				}
			}
		}
		if best >= 0 {
			if v, ok := Num(ys[best]); ok {
				return v, true
			}
		}
		if series != "" {
			return 0, false
		}
	}
	return 0, false
}

func (c *compiler) layout() {
	l := c.fig.Layout
	if c.s.Title != "" {
		l["title"] = map[string]any{"text": c.s.Title}
	}
	x, _ := l["xaxis"].(map[string]any)
	if x == nil {
		x = map[string]any{}
	}
	if c.timeX {
		x["type"] = "date"
		l["hovermode"] = "x unified"
	}
	l["xaxis"] = x
	y, _ := l["yaxis"].(map[string]any)
	if y == nil {
		y = map[string]any{}
	}
	if c.s.YTitle != "" {
		y["title"] = map[string]any{"text": c.s.YTitle}
	}
	if c.s.LogY {
		y["type"] = "log"
	}
	l["yaxis"] = y
	right := false
	for _, t := range c.fig.Data {
		if t["yaxis"] == "y2" {
			right = true
		}
	}
	if right {
		y2 := map[string]any{"overlaying": "y", "side": "right", "showgrid": false}
		if d, ok := y["domain"]; ok {
			y2["domain"] = d
		}
		if c.s.Y2Title != "" {
			y2["title"] = map[string]any{"text": c.s.Y2Title}
		}
		l["yaxis2"] = y2
		l["margin"] = map[string]any{"r": 48}
	}
	n := 0
	for _, t := range c.fig.Data {
		if t["showlegend"] != false {
			n++
		}
	}
	l["showlegend"] = n > 1 || c.s.Type == "pie" || c.s.Type == "donut"
}

// ---- values, time, transforms ----

// Num reads a number from JSON-ish values ("1,234", "$5", "12%" included).
func Num(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x)
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case int32:
		return float64(x), true
	case uint64:
		return float64(x), true
	case bool:
		return 0, false
	case interface{ Float64() (float64, error) }:
		f, err := x.Float64()
		return f, err == nil
	case string:
		s := strings.TrimSpace(x)
		s = strings.TrimPrefix(s, "$")
		s = strings.TrimSuffix(s, "%")
		s = strings.ReplaceAll(s, ",", "")
		if s == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(s, 64)
		return f, err == nil
	}
	return math.NaN(), false
}

var timeLayouts = []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02", "2006-01"}

// ParseTime reads timestamps: RFC 3339 and common date layouts, plus unix
// seconds or milliseconds.
func ParseTime(v any) (time.Time, bool) {
	switch x := v.(type) {
	case string:
		s := strings.TrimSpace(x)
		for _, l := range timeLayouts {
			if t, err := time.Parse(l, s); err == nil {
				return t, true
			}
		}
		if len(s) >= 9 && strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }) < 0 {
			if f, err := strconv.ParseFloat(s, 64); err == nil {
				return epoch(f)
			}
		}
	case time.Time:
		return x, true
	default:
		if f, ok := Num(v); ok {
			return epoch(f)
		}
	}
	return time.Time{}, false
}

func epoch(f float64) (time.Time, bool) {
	switch {
	case f > 1e11 && f < 1e14: // ms
		return time.UnixMilli(int64(f)).UTC(), true
	case f > 1e8 && f < 1e11: // s (1973..5138)
		return time.Unix(int64(f), 0).UTC(), true
	}
	return time.Time{}, false
}

// timeAxis parses every x as time, or reports false. Numbers (and digit
// strings) count as unix times only when the field is named like a time, so
// a scatter over volume is never mistaken for dates.
func timeAxis(xs []any, numeric bool) ([]time.Time, bool) {
	if len(xs) == 0 {
		return nil, false
	}
	out := make([]time.Time, len(xs))
	for i, x := range xs {
		var t time.Time
		ok := false
		if s, isStr := x.(string); isStr && !numeric {
			for _, l := range timeLayouts {
				if tt, err := time.Parse(l, strings.TrimSpace(s)); err == nil {
					t, ok = tt, true
					break
				}
			}
		} else if isStr || numeric {
			t, ok = ParseTime(x)
		}
		if !ok {
			return nil, false
		}
		out[i] = t
	}
	return out, true
}

func timeHint(name string) bool {
	n := strings.ToLower(name)
	for _, w := range []string{"time", "date", "t", "ts", "timestamp", "at", "day", "period"} {
		if n == w {
			return true
		}
	}
	return strings.HasSuffix(n, "_at") || strings.HasSuffix(n, "_time") || strings.HasSuffix(n, "_ts") || strings.HasSuffix(n, "_date")
}

func isoTimes(ts []time.Time) []any {
	out := make([]any, len(ts))
	for i, t := range ts {
		out[i] = t.UTC().Format("2006-01-02T15:04:05Z")
	}
	return out
}

func sortByTime(sd *seriesData) {
	if sort.SliceIsSorted(sd.parsed, func(i, j int) bool { return sd.parsed[i].Before(sd.parsed[j]) }) {
		return
	}
	idx := make([]int, len(sd.parsed))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return sd.parsed[idx[a]].Before(sd.parsed[idx[b]]) })
	p, x, y := make([]time.Time, len(idx)), make([]any, len(idx)), make([]float64, len(idx))
	for k, i := range idx {
		p[k], x[k], y[k] = sd.parsed[i], sd.x[i], sd.y[i]
	}
	sd.parsed, sd.x, sd.y = p, x, y
}

func transform(y []float64, kind string) ([]float64, error) {
	out := make([]float64, len(y))
	switch strings.ToLower(kind) {
	case "", "none", "level":
		copy(out, y)
	case "rebase":
		base := math.NaN()
		for i, v := range y {
			if math.IsNaN(base) && !math.IsNaN(v) && v != 0 {
				base = v
			}
			out[i] = v / base * 100
		}
	case "pct_change":
		prev := math.NaN()
		for i, v := range y {
			out[i] = math.NaN()
			if !math.IsNaN(prev) && prev != 0 && !math.IsNaN(v) {
				out[i] = (v/prev - 1) * 100
			}
			if !math.IsNaN(v) {
				prev = v
			}
		}
	case "cumsum":
		s := 0.0
		for i, v := range y {
			if !math.IsNaN(v) {
				s += v
			}
			out[i] = s
		}
	case "drawdown":
		peak := math.Inf(-1)
		for i, v := range y {
			out[i] = math.NaN()
			if math.IsNaN(v) {
				continue
			}
			peak = math.Max(peak, v)
			if peak > 0 {
				out[i] = (v/peak - 1) * 100
			}
		}
	default:
		return nil, fmt.Errorf("unknown transform %q (rebase, pct_change, cumsum, drawdown)", kind)
	}
	return out, nil
}

func numericCol(ds *Dataset, col string) bool {
	n, ok := 0, 0
	for _, r := range ds.Rows {
		v, present := r[col]
		if !present || v == nil {
			continue
		}
		n++
		if _, isNum := Num(v); isNum {
			if _, isStr := v.(string); !isStr {
				ok++
			}
		}
		if n >= 20 {
			break
		}
	}
	return n > 0 && ok == n
}

func hasCol(ds *Dataset, name string) bool {
	_, err := field(ds, name)
	return err == nil
}

func medianStep(t []int64) int64 {
	if len(t) < 2 {
		return 60
	}
	d := make([]int64, 0, len(t)-1)
	for i := 1; i < len(t); i++ {
		if t[i] > t[i-1] {
			d = append(d, t[i]-t[i-1])
		}
	}
	if len(d) == 0 {
		return 60
	}
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	return max(d[len(d)/2], 60)
}

// align resamples (t, v) series onto a common grid (last observation carried
// forward) over their overlapping window.
func align(ts [][]int64, vs [][]float64, step int64) ([]int64, [][]float64) {
	var start, end int64 = math.MinInt64, math.MaxInt64
	for _, t := range ts {
		start, end = max(start, t[0]), min(end, t[len(t)-1])
	}
	if end <= start {
		return nil, nil
	}
	start = start / step * step
	if start < 0 {
		return nil, nil
	}
	var grid []int64
	for t := start; t <= end && len(grid) < 20000; t += step {
		grid = append(grid, t)
	}
	out := make([][]float64, len(ts))
	for k := range ts {
		out[k] = make([]float64, len(grid))
		j := 0
		for i, g := range grid {
			for j+1 < len(ts[k]) && ts[k][j+1] <= g {
				j++
			}
			if ts[k][j] <= g {
				out[k][i] = vs[k][j]
			} else {
				out[k][i] = math.NaN()
			}
		}
	}
	return grid, out
}

func corr(a, b []float64) float64 {
	var xs, ys []float64
	for i := range a {
		if !math.IsNaN(a[i]) && !math.IsNaN(b[i]) && !math.IsInf(a[i], 0) && !math.IsInf(b[i], 0) {
			xs, ys = append(xs, a[i]), append(ys, b[i])
		}
	}
	if len(xs) < 3 {
		return math.NaN()
	}
	var ma, mb float64
	for i := range xs {
		ma += xs[i]
		mb += ys[i]
	}
	ma /= float64(len(xs))
	mb /= float64(len(xs))
	var cov, va, vb float64
	for i := range xs {
		cov += (xs[i] - ma) * (ys[i] - mb)
		va += (xs[i] - ma) * (xs[i] - ma)
		vb += (ys[i] - mb) * (ys[i] - mb)
	}
	if va == 0 || vb == 0 {
		return 0
	}
	return cov / math.Sqrt(va*vb)
}

func ols(x, y []float64) (slope, icpt, r2 float64) {
	n := float64(len(x))
	var sx, sy, sxx, sxy float64
	for i := range x {
		sx += x[i]
		sy += y[i]
		sxx += x[i] * x[i]
		sxy += x[i] * y[i]
	}
	den := n*sxx - sx*sx
	if den == 0 {
		return 0, sy / n, 0
	}
	slope = (n*sxy - sx*sy) / den
	icpt = (sy - slope*sx) / n
	c := corr(x, y)
	return slope, icpt, c * c
}

func downsample(length, n int) []int {
	if length <= n {
		out := make([]int, length)
		for i := range out {
			out[i] = i
		}
		return out
	}
	out := make([]int, 0, n)
	step := float64(length-1) / float64(n-1)
	for i := 0; i < n; i++ {
		out = append(out, int(math.Round(float64(i)*step)))
	}
	return out
}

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

func signColors(ys []float64, def string) []string {
	neg := false
	for _, v := range ys {
		if v < 0 {
			neg = true
		}
	}
	out := make([]string, len(ys))
	for i, v := range ys {
		switch {
		case !neg:
			out[i] = def
		case v < 0:
			out[i] = red
		default:
			out[i] = green
		}
	}
	return out
}

func round(f float64) float64 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	a := math.Abs(f)
	p := 2.0
	switch {
	case a == 0:
		return 0
	case a < 0.01:
		p = 6
	case a < 1:
		p = 4
	}
	m := math.Pow(10, p)
	return math.Round(f*m) / m
}

func short(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}
