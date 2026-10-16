package widgets

import (
	"encoding/json"
	"testing"
)

func TestCatalogIsConsistent(t *testing.T) {
	s := &Server{}
	defs := s.Defs()
	ids, endpoints := map[string]bool{}, map[string]bool{}
	valid := map[string]bool{"table": true, "chart": true, "markdown": true, "metric": true, "newsfeed": true, "lwc": true}
	for _, d := range defs {
		if ids[d.ID] || endpoints[d.Endpoint] {
			t.Errorf("duplicate id/endpoint %s %s", d.ID, d.Endpoint)
		}
		ids[d.ID], endpoints[d.Endpoint] = true, true
		if d.handler == nil || d.Name == "" || d.Description == "" || !valid[d.Type] {
			t.Errorf("bad widget %s", d.ID)
		}
		if d.GridData["w"] > 40 || d.GridData["h"] > 100 {
			t.Errorf("%s grid too large", d.ID)
		}
		if _, err := json.Marshal(d); err != nil {
			t.Errorf("%s: %v", d.ID, err)
		}
	}
	for _, app := range apps() {
		for _, tb := range app["tabs"].(orderedTabs) {
			name := tb.ID
			for _, it := range tb.Layout {
				if !ids[it.I] {
					t.Errorf("apps.json tab %s references unknown widget %s", name, it.I)
				}
				if it.X+it.W > 40 {
					t.Errorf("tab %s widget %s overflows the 40-column grid", name, it.I)
				}
			}
		}
	}
}

func TestNullableDropsNaN(t *testing.T) {
	f := newFig("dark", "x")
	f.line("dark", "a", []string{"1", "2"}, []float64{1, nan()}, 0, nil)
	if _, err := json.Marshal(f); err != nil {
		t.Fatalf("figure with NaN must marshal: %v", err)
	}
}

func nan() float64 {
	var z float64
	return z / z
}
