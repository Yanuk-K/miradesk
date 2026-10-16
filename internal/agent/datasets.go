package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/protocol"
	"github.com/Yanuk-K/miradesk/internal/viz"
)

// Every table or chart a tool emits is kept as a dataset ("d3") for the rest
// of the chat, so the chart tool can plot, combine and annotate earlier
// results by reference instead of the model copying rows into its call.

const (
	maxSessionDatasets = 40
	maxDatasetRows     = 5000
	sessionTTL         = 6 * time.Hour
	maxSessions        = 200
)

type dataSession struct {
	mu     sync.Mutex
	at     time.Time
	seq    int
	items  []*viz.Dataset
	charts map[string]protocol.Artifact // chart artifacts by name, for pinning
	specs  map[string]chartSpec         // chart-tool specs by title, for update_chart
}

type chartSpec struct {
	spec viz.Spec
	desc string
}

func (d *dataSession) setSpec(name string, s viz.Spec, desc string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.specs == nil {
		d.specs = map[string]chartSpec{}
	}
	d.specs[name] = chartSpec{s, desc}
}

// spec finds a chart-tool spec by title (exact, then case-insensitive).
func (d *dataSession) spec(name string) (viz.Spec, string, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	name = strings.TrimSpace(name)
	if cs, ok := d.specs[name]; ok {
		return cs.spec, cs.desc, true
	}
	for k, cs := range d.specs {
		if strings.EqualFold(k, name) {
			return cs.spec, cs.desc, true
		}
	}
	return viz.Spec{}, "", false
}

type dataStore struct {
	mu       sync.Mutex
	sessions map[string]*dataSession
}

func (s *dataStore) session(id string) *dataSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions == nil {
		s.sessions = map[string]*dataSession{}
	}
	now := time.Now()
	if len(s.sessions) > maxSessions {
		for k, v := range s.sessions {
			if now.Sub(v.at) > sessionTTL || len(s.sessions) > maxSessions {
				delete(s.sessions, k)
			}
		}
	}
	ds := s.sessions[id]
	if ds == nil || now.Sub(ds.at) > sessionTTL {
		ds = &dataSession{charts: map[string]protocol.Artifact{}}
		s.sessions[id] = ds
	}
	ds.at = now
	return ds
}

func (d *dataSession) add(name string, rows []map[string]any) *viz.Dataset {
	if len(rows) == 0 {
		return nil
	}
	if len(rows) > maxDatasetRows {
		rows = rows[len(rows)-maxDatasetRows:]
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.seq++
	ds := viz.NewDataset(fmt.Sprintf("d%d", d.seq), name, rows)
	d.items = append(d.items, ds)
	if len(d.items) > maxSessionDatasets {
		d.items = d.items[len(d.items)-maxSessionDatasets:]
	}
	return ds
}

func (d *dataSession) addChart(a protocol.Artifact) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.charts[strings.ToLower(a.Name)] = a
	if len(d.charts) > maxSessionDatasets {
		for k := range d.charts {
			delete(d.charts, k)
			break
		}
	}
}

func (d *dataSession) chart(name string) (protocol.Artifact, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	a, ok := d.charts[strings.ToLower(strings.TrimSpace(name))]
	return a, ok
}

// lookup resolves an id ("d3") or a dataset name (exact, then unique prefix).
func (d *dataSession) lookup(ref string) (*viz.Dataset, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	ref = strings.TrimSpace(ref)
	for _, ds := range d.items {
		if strings.EqualFold(ds.ID, ref) || strings.EqualFold(ds.Name, ref) {
			return ds, true
		}
	}
	var hit *viz.Dataset
	for _, ds := range d.items {
		if strings.HasPrefix(strings.ToLower(ds.Name), strings.ToLower(ref)) {
			if hit != nil {
				return nil, false
			}
			hit = ds
		}
	}
	return hit, hit != nil
}

type datasetInfo struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Columns []string `json:"columns"`
	Rows    int      `json:"rows"`
}

func info(ds *viz.Dataset) datasetInfo {
	cols := ds.Columns
	if len(cols) > 16 {
		cols = append(append([]string{}, cols[:16]...), "…")
	}
	return datasetInfo{ID: ds.ID, Name: ds.Name, Columns: cols, Rows: len(ds.Rows)}
}

// catalog renders the session's datasets for the model's context.
func (d *dataSession) catalog(limit int) string {
	d.mu.Lock()
	items := d.items
	if len(items) > limit {
		items = items[len(items)-limit:]
	}
	d.mu.Unlock()
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	for _, ds := range items {
		i := info(ds)
		fmt.Fprintf(&b, "- %s %q: %s (%d rows)\n", i.ID, i.Name, strings.Join(i.Columns, ", "), i.Rows)
	}
	return b.String()
}

// captureEmitter registers the rows of every table/chart a tool emits.
type captureEmitter struct {
	Emitter
	sess  *dataSession
	mu    sync.Mutex
	added []*viz.Dataset
}

func (c *captureEmitter) record(name string, rows []map[string]any) {
	if ds := c.sess.add(name, rows); ds != nil {
		c.mu.Lock()
		c.added = append(c.added, ds)
		c.mu.Unlock()
	}
}

func (c *captureEmitter) Table(name, desc string, rows []map[string]any) error {
	c.record(name, rows)
	return c.Emitter.Table(name, desc, rows)
}

func (c *captureEmitter) Chart(name, desc string, rows []map[string]any, p protocol.ChartParams) error {
	c.record(name, rows)
	c.sess.addChart(protocol.Artifact{Type: "chart", Name: name, Description: desc, Content: rows, ChartParams: &p})
	return c.Emitter.Chart(name, desc, rows, p)
}

func (c *captureEmitter) Artifact(a protocol.Artifact) error {
	if rows, ok := a.Content.([]map[string]any); ok && (a.Type == "table" || a.Type == "chart") {
		c.record(a.Name, rows)
	}
	if a.Type == "chart" {
		c.sess.addChart(a)
	}
	return c.Emitter.Artifact(a)
}

// withDatasets adds the datasets a call produced to its JSON result so the
// model learns their ids.
func withDatasets(result string, added []*viz.Dataset) string {
	if len(added) == 0 || !strings.HasPrefix(result, "{") {
		return result
	}
	infos := make([]datasetInfo, len(added))
	for i, ds := range added {
		infos[i] = info(ds)
	}
	b, err := json.Marshal(infos)
	if err != nil {
		return result
	}
	if result == "{}" {
		return `{"datasets":` + string(b) + `}`
	}
	return `{"datasets":` + string(b) + "," + result[1:]
}
