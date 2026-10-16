package agent

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"modernc.org/sqlite"

	"github.com/Yanuk-K/miradesk/internal/protocol"
	"github.com/Yanuk-K/miradesk/internal/viz"
)

// data_query: read-only SQL over the chat's datasets, in a throwaway
// in-memory SQLite. Each referenced dataset (d3) becomes a table named d3.

func queryTools() []*Tool {
	return []*Tool{
		{
			Name: "data_query", Label: "Querying chat data", ClientOnly: true, MaxChars: 12000,
			Description: "Run one read-only SQL query (SQLite dialect) over datasets from this chat. Each dataset id is a table (FROM d3, JOIN d5 …), numeric columns are REAL, others TEXT. Extra aggregates: stdev(x), corr(x, y). Use it to filter, join two sources on time (e.g. substr(time,1,13) for hourly buckets), resample (GROUP BY a time prefix), rank, compute returns with window functions (x / LAG(x) OVER (ORDER BY time) - 1) or build a table to chart. The result becomes a new dataset you can chart.",
			Schema: schema([]string{"sql"}, map[string]string{
				"sql":  "string|SELECT … (or WITH … SELECT); one statement",
				"as":   "string|Name for the result dataset",
				"show": "boolean|Also show the result as a table in the chat",
			}),
			Handler: dataQuery, Timeout: 30 * time.Second,
		},
		{
			Name: "update_chart", Label: "Updating chart", ClientOnly: true, MaxChars: 6000,
			Description: "Change a chart made with the chart tool earlier in this chat: pass its title and a JSON merge patch over its spec (e.g. {\"log_y\": true}, {\"y\": [\"close\",\"sma50\"]}, {\"hlines\": [{\"value\": 0.5, \"label\": \"even\"}]}, {\"type\": \"area\"}; null removes a field). The new version is shown under the same title with \"(edited)\".",
			Schema: schema([]string{"chart", "patch"}, map[string]string{
				"chart": "string|Title of the chart to change",
				"patch": `{"type":"object","description":"JSON merge patch (RFC 7396) over the chart spec","additionalProperties":true}`,
			}),
			Handler: updateChart,
		},
	}
}

var (
	dsRefRe = regexp.MustCompile(`(?i)\bd\d+\b`)
	// replace() is a string function; only REPLACE INTO is a write.
	forbidden = regexp.MustCompile(`(?i)\b(attach|detach|pragma|vacuum|load_extension|insert|update|delete|drop|create|alter|replace\s+into|reindex|savepoint|release|begin|commit|rollback)\b`)
	regOnce   sync.Once
)

func registerSQLFuncs() {
	regOnce.Do(func() {
		_ = sqlite.RegisterFunction("stdev", &sqlite.FunctionImpl{NArgs: 1, Deterministic: true,
			MakeAggregate: func(sqlite.FunctionContext) (sqlite.AggregateFunction, error) { return &stdevAgg{}, nil }})
		_ = sqlite.RegisterFunction("corr", &sqlite.FunctionImpl{NArgs: 2, Deterministic: true,
			MakeAggregate: func(sqlite.FunctionContext) (sqlite.AggregateFunction, error) { return &corrAgg{}, nil }})
	})
}

func fnum(v driver.Value) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int64:
		return float64(x), true
	}
	return 0, false
}

// stdevAgg is the sample standard deviation (Welford).
type stdevAgg struct{ n, mean, m2 float64 }

func (a *stdevAgg) Step(_ *sqlite.FunctionContext, args []driver.Value) error {
	if x, ok := fnum(args[0]); ok {
		a.n++
		d := x - a.mean
		a.mean += d / a.n
		a.m2 += d * (x - a.mean)
	}
	return nil
}
func (a *stdevAgg) WindowInverse(*sqlite.FunctionContext, []driver.Value) error {
	return fmt.Errorf("stdev can't be a sliding window")
}
func (a *stdevAgg) WindowValue(*sqlite.FunctionContext) (driver.Value, error) {
	if a.n < 2 {
		return nil, nil
	}
	return math.Sqrt(a.m2 / (a.n - 1)), nil
}
func (a *stdevAgg) Final(*sqlite.FunctionContext) {}

// corrAgg is Pearson's correlation over pairs where both values are numbers.
type corrAgg struct{ n, sx, sy, sxx, syy, sxy float64 }

func (a *corrAgg) Step(_ *sqlite.FunctionContext, args []driver.Value) error {
	x, ok1 := fnum(args[0])
	y, ok2 := fnum(args[1])
	if ok1 && ok2 {
		a.n++
		a.sx, a.sy, a.sxx, a.syy, a.sxy = a.sx+x, a.sy+y, a.sxx+x*x, a.syy+y*y, a.sxy+x*y
	}
	return nil
}
func (a *corrAgg) WindowInverse(*sqlite.FunctionContext, []driver.Value) error {
	return fmt.Errorf("corr can't be a sliding window")
}
func (a *corrAgg) WindowValue(*sqlite.FunctionContext) (driver.Value, error) {
	if a.n < 3 {
		return nil, nil
	}
	cov := a.sxy - a.sx*a.sy/a.n
	vx, vy := a.sxx-a.sx*a.sx/a.n, a.syy-a.sy*a.sy/a.n
	if vx <= 0 || vy <= 0 {
		return nil, nil
	}
	return cov / math.Sqrt(vx*vy), nil
}
func (a *corrAgg) Final(*sqlite.FunctionContext) {}

// RunQuery loads the referenced datasets into a fresh in-memory database
// and runs one read-only query.
func RunQuery(ctx context.Context, q string, lookup func(string) (*viz.Dataset, bool), maxRows int) ([]map[string]any, []string, error) {
	q = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(q), ";"))
	lower := strings.ToLower(q)
	if !strings.HasPrefix(lower, "select") && !strings.HasPrefix(lower, "with") {
		return nil, nil, fmt.Errorf("only SELECT (or WITH … SELECT) queries")
	}
	if strings.Contains(q, ";") {
		return nil, nil, fmt.Errorf("one statement only")
	}
	if m := forbidden.FindString(stripStrings(q)); m != "" {
		return nil, nil, fmt.Errorf("%q isn't allowed: queries are read-only", m)
	}
	registerSQLFuncs()
	db, err := sql.Open("sqlite", "file::memory:")
	if err != nil {
		return nil, nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1) // one connection = one in-memory database
	loaded := map[string]bool{}
	for _, ref := range dsRefRe.FindAllString(q, -1) {
		id := strings.ToLower(ref)
		if loaded[id] {
			continue
		}
		ds, ok := lookup(id)
		if !ok {
			return nil, nil, fmt.Errorf("unknown dataset %s", ref)
		}
		if err := loadTable(ctx, db, id, ds); err != nil {
			return nil, nil, err
		}
		loaded[id] = true
	}
	if len(loaded) == 0 {
		return nil, nil, fmt.Errorf("the query names no dataset (tables are dataset ids like d3)")
	}
	// Belt and braces: the database refuses writes from here on.
	if _, err := db.ExecContext(ctx, "PRAGMA query_only = ON"); err != nil {
		return nil, nil, err
	}
	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rows, err := db.QueryContext(qctx, q)
	if err != nil {
		return nil, nil, fmt.Errorf("sql: %w", err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var out []map[string]any
	for rows.Next() {
		if len(out) == maxRows {
			break
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, nil, err
		}
		row := map[string]any{}
		for i, c := range cols {
			switch v := vals[i].(type) {
			case []byte:
				row[c] = string(v)
			case float64:
				if math.IsNaN(v) || math.IsInf(v, 0) {
					row[c] = nil
				} else {
					row[c] = v
				}
			default:
				row[c] = v
			}
		}
		out = append(out, row)
	}
	return out, cols, rows.Err()
}

// stripStrings blanks quoted literals so keywords inside them don't count.
func stripStrings(q string) string {
	var b strings.Builder
	in := rune(0)
	for _, r := range q {
		switch {
		case in != 0:
			if r == in {
				in = 0
			}
			b.WriteRune(' ')
		case r == '\'' || r == '"':
			in = r
			b.WriteRune(' ')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

var identRe = regexp.MustCompile(`[^A-Za-z0-9_]`)

func loadTable(ctx context.Context, db *sql.DB, table string, ds *viz.Dataset) error {
	type colDef struct{ name, src string }
	var cols []colDef
	used := map[string]bool{}
	for _, c := range ds.Columns {
		name := identRe.ReplaceAllString(c, "_")
		if name == "" || name[0] >= '0' && name[0] <= '9' {
			name = "c_" + name
		}
		for used[strings.ToLower(name)] {
			name += "_"
		}
		used[strings.ToLower(name)] = true
		cols = append(cols, colDef{name, c})
	}
	if len(cols) == 0 {
		return fmt.Errorf("dataset %s has no columns", ds.ID)
	}
	numeric := func(src string) bool {
		n := 0
		for _, r := range ds.Rows {
			v, ok := r[src]
			if !ok || v == nil {
				continue
			}
			if _, isStr := v.(string); isStr {
				return false
			}
			if _, ok := viz.Num(v); !ok {
				return false
			}
			n++
		}
		return n > 0
	}
	var defs, marks []string
	for _, c := range cols {
		typ := "TEXT"
		if numeric(c.src) {
			typ = "REAL"
		}
		defs = append(defs, fmt.Sprintf(`"%s" %s`, c.name, typ))
		marks = append(marks, "?")
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE "%s" (%s)`, table, strings.Join(defs, ", "))); err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, fmt.Sprintf(`INSERT INTO "%s" VALUES (%s)`, table, strings.Join(marks, ",")))
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	for _, r := range ds.Rows {
		args := make([]any, len(cols))
		for i, c := range cols {
			switch v := r[c.src].(type) {
			case nil, string, float64, int, int64, bool:
				args[i] = v
			default:
				if f, ok := viz.Num(v); ok {
					args[i] = f
				} else {
					b, _ := json.Marshal(v)
					args[i] = string(b)
				}
			}
		}
		if _, err := stmt.ExecContext(ctx, args...); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	_ = stmt.Close()
	return tx.Commit()
}

func dataQuery(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		SQL  string `json:"sql"`
		As   string `json:"as"`
		Show bool   `json:"show"`
	}](args)
	if err != nil {
		return nil, err
	}
	rows, cols, err := RunQuery(c.Ctx, a.SQL, c.data.lookup, 5000)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(a.As)
	if name == "" {
		name = "query: " + short(strings.Join(strings.Fields(a.SQL), " "), 50)
	}
	out := map[string]any{"rows": len(rows), "columns": cols}
	if len(rows) == 0 {
		out["note"] = "The query returned no rows."
		return out, nil
	}
	name = c.Name(name)
	if a.Show {
		_ = c.Out.Table(name, a.SQL, rows) // registers the dataset too
		out["shown_to_user"] = true
	} else {
		ds := c.data.add(name, rows)
		out["datasets"] = []datasetInfo{info(ds)}
	}
	prev := rows
	if len(prev) > 15 {
		prev = prev[:15]
	}
	out["preview"] = prev
	return out, nil
}

// mergePatch applies an RFC 7396 JSON merge patch.
func mergePatch(target, patch any) any {
	p, ok := patch.(map[string]any)
	if !ok {
		return patch
	}
	t, ok := target.(map[string]any)
	if !ok {
		t = map[string]any{}
	}
	out := map[string]any{}
	for k, v := range t {
		out[k] = v
	}
	for k, v := range p {
		if v == nil {
			delete(out, k)
		} else {
			out[k] = mergePatch(out[k], v)
		}
	}
	return out
}

func updateChart(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Chart string         `json:"chart"`
		Patch map[string]any `json:"patch"`
	}](args)
	if err != nil {
		return nil, err
	}
	spec, desc, ok := c.data.spec(a.Chart)
	if !ok {
		return nil, fmt.Errorf("no chart titled %q made with the chart tool in this chat (charts: %s)", a.Chart, strings.Join(c.data.specNames(), "; "))
	}
	base, _ := json.Marshal(spec)
	var cur any
	_ = json.Unmarshal(base, &cur)
	merged, _ := json.Marshal(mergePatch(cur, a.Patch))
	next, d2, err := parseSpec(merged)
	if err != nil {
		return nil, err
	}
	if d2 != "" {
		desc = d2
	}
	res, err := viz.Compile(next, c.data.lookup)
	if err != nil {
		return nil, err
	}
	title := strings.TrimSuffix(a.Chart, " (edited)") + " (edited)"
	name := c.Name(title)
	rows := res.Rows
	if len(rows) > 1000 {
		rows = rows[len(rows)-1000:]
	}
	if rows == nil {
		rows = []map[string]any{}
	}
	art := protocol.Artifact{Type: "chart", Name: name, Description: desc, Content: rows, Figure: res.Figure, ChartParams: &protocol.ChartParams{ChartType: next.Type}}
	c.data.addChart(art)
	c.data.setSpec(name, next, desc)
	if err := c.Run.Out.Artifact(art); err != nil {
		return nil, err
	}
	return map[string]any{"shown_to_user": true, "chart": name, "series": res.Summary, "warnings": res.Warnings}, nil
}

// specNames lists the chart-tool charts of the session (for errors).
func (d *dataSession) specNames() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for k := range d.specs {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
