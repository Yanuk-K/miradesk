package fred

import (
	"context"
	"math"
	"testing"
	"time"
)

func day(s string) time.Time { t, _ := time.Parse("2006-01-02", s); return t }

func TestParseCSVSkipsMissing(t *testing.T) {
	obs, err := parseCSV([]byte("observation_date,DGS10\n2026-09-01,4.79\n2026-09-02,.\n2026-09-03,4.77\n"))
	if err != nil || len(obs) != 2 || obs[1].Value != 4.77 || !obs[1].Date.Equal(day("2026-09-03")) {
		t.Fatalf("obs %+v %v", obs, err)
	}
}

func TestApplyTransforms(t *testing.T) {
	obs := []Obs{{day("2024-01-01"), 100}, {day("2024-07-01"), 102}, {day("2025-01-01"), 103}, {day("2025-07-01"), 104.04}}
	yoy, _ := Apply(obs, YoY)
	if len(yoy) != 2 || math.Abs(yoy[0].Value-3) > 1e-9 || math.Abs(yoy[1].Value-2) > 1e-9 {
		t.Fatalf("yoy %+v", yoy)
	}
	ch, _ := Apply(obs, Change)
	if len(ch) != 3 || math.Abs(ch[0].Value-2) > 1e-9 {
		t.Fatalf("change %+v", ch)
	}
	if _, err := Apply(obs, "bogus"); err == nil {
		t.Fatal("expected error for unknown transform")
	}
	// A gap longer than 45 days around the year-ago date yields no YoY point.
	sparse := []Obs{{day("2023-01-01"), 100}, {day("2025-01-01"), 110}}
	if y, _ := Apply(sparse, YoY); len(y) != 0 {
		t.Fatalf("yoy across a gap %+v", y)
	}
}

func TestSummarize(t *testing.T) {
	s := &Series{Info: Info{ID: "X"}, Obs: []Obs{{day("2025-01-01"), 50}, {day("2025-12-01"), 54}, {day("2026-01-01"), 55}}}
	l := Summarize(s)
	if l.Value != 55 || l.Prev == nil || *l.Prev != 54 || l.YoYPct == nil || math.Abs(*l.YoYPct-10) > 1e-9 || *l.YearAgo != 50 {
		t.Fatalf("summary %+v", l)
	}
}

func TestKeylessSearchAndIDs(t *testing.T) {
	c := New(nil, "")
	hits, err := c.Search(context.Background(), "core inflation", 5)
	if err != nil || len(hits) == 0 || (hits[0].ID != "CPILFESL" && hits[0].ID != "PCEPILFE") {
		t.Fatalf("search %+v %v", hits, err)
	}
	if _, err := NormalizeID("dgs10"); err != nil {
		t.Fatal(err)
	}
	if _, err := NormalizeID("DGS10&api_key=x"); err == nil {
		t.Fatal("expected invalid id")
	}
	seen := map[string]bool{}
	for _, p := range Popular {
		if seen[p.ID] || p.Title == "" || p.Group == "" {
			t.Errorf("bad popular entry %+v", p)
		}
		seen[p.ID] = true
	}
}

func TestRateLike(t *testing.T) {
	for u, want := range map[string]bool{"%": true, "pts": true, "Percent": true, "index": false, "thousands": false, "$/bbl": false} {
		if RateLike(u) != want {
			t.Errorf("RateLike(%q) = %v", u, !want)
		}
	}
}
