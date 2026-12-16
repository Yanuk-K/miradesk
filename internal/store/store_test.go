package store

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// TestListOpportunitiesTiersBeforeScore pins the inbox's enforcement point:
// the LIMIT is applied to an already-tiered set, so a 7.5-score book
// contradiction is not truncated below a 92-score catalyst lead.
func TestListOpportunitiesTiersBeforeScore(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	rows := []OpportunityRow{
		{ID: "cat", Kind: "catalyst", Status: "new", Score: 92, JSON: json.RawMessage(`{"id":"cat"}`)},
		{ID: "cry", Kind: "crypto_threshold", Status: "new", Score: 35, JSON: json.RawMessage(`{"id":"cry"}`)},
		{ID: "fun", Kind: "funding", Status: "new", Score: 25, JSON: json.RawMessage(`{"id":"fun"}`)},
		{ID: "bas", Kind: "basis", Status: "new", Score: 12, JSON: json.RawMessage(`{"id":"bas"}`)},
		{ID: "sum", Kind: "sum_to_one", Status: "new", Score: 7.5, JSON: json.RawMessage(`{"id":"sum"}`)},
		{ID: "mys", Kind: "mystery", Status: "new", Score: 99, JSON: json.RawMessage(`{"id":"mys"}`)},
	}
	// Insert in a shuffled order so insertion time cannot stand in for rank.
	for _, i := range []int{3, 0, 5, 2, 4, 1} {
		r := rows[i]
		if err := st.UpsertOpportunity(ctx, &r); err != nil {
			t.Fatal(err)
		}
	}

	got, err := st.ListOpportunities(ctx, nil, nil, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("limit 3 returned %d rows", len(got))
	}
	want := []string{"basis", "sum_to_one", "funding"}
	for i := range want {
		if got[i].Kind != want[i] {
			t.Fatalf("row %d = %q (%s), want %q; full order = %v", i, got[i].Kind, got[i].ID, want[i], kindsOf(got))
		}
	}
	if got[0].ID != "bas" || got[1].ID != "sum" || got[2].ID != "fun" {
		t.Fatalf("tier ordering broke inside a tier: %v", idsOf(got))
	}
}

func kindsOf(rows []OpportunityRow) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Kind
	}
	return out
}

func idsOf(rows []OpportunityRow) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.ID
	}
	return out
}

func TestAgentTraceRoundTrip(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	base := time.Unix(1700000000, 0).UTC()
	run := AgentRun{ID: "run_a", StartedAt: base, Model: "model-a", SystemHash: "hash-a", Question: "first question"}
	if err := st.StartAgentRun(ctx, &run); err != nil {
		t.Fatal(err)
	}
	spans := []TraceSpan{
		{RunID: "run_a", Seq: 2, Kind: "tool", Name: "second", ArgsHash: "h2", ArgsPreview: `{"b":2}`, OK: false, MS: 12, Detail: "boom"},
		{RunID: "run_a", Seq: 0, Kind: "model", Name: "model-a", OK: true, MS: 30, Detail: "tokens in=1 out=2"},
		{RunID: "run_a", Seq: 1, Kind: "tool", Name: "first", ArgsHash: "h1", ArgsPreview: `{"a":1}`, OK: true, MS: 5},
	}
	for i := range spans {
		if err := st.AddTraceSpan(ctx, &spans[i]); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.FinishAgentRun(ctx, "run_a", 2, "answered"); err != nil {
		t.Fatal(err)
	}

	got, err := st.TraceFor(ctx, "run_a")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d spans, want 3", len(got))
	}
	for i, want := range []TraceSpan{spans[1], spans[2], spans[0]} {
		g := got[i]
		if g.Seq != i || g.RunID != "run_a" || g.Kind != want.Kind || g.Name != want.Name ||
			g.ArgsHash != want.ArgsHash || g.ArgsPreview != want.ArgsPreview || g.OK != want.OK ||
			g.MS != want.MS || g.Detail != want.Detail {
			t.Fatalf("span %d = %+v, want seq=%d fields of %+v", i, g, i, want)
		}
		if g.ID == 0 {
			t.Fatalf("span %d has no rowid", i)
		}
	}

	// A newer run must sort ahead of the older one.
	run2 := AgentRun{ID: "run_b", StartedAt: base.Add(time.Minute), Model: "model-b", Question: "second question"}
	if err := st.StartAgentRun(ctx, &run2); err != nil {
		t.Fatal(err)
	}
	runs, err := st.RecentAgentRuns(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || runs[0].ID != "run_b" || runs[1].ID != "run_a" {
		t.Fatalf("RecentAgentRuns = %+v, want run_b then run_a", runs)
	}
	if !runs[1].StartedAt.Equal(base) || runs[1].FinishedAt.IsZero() || runs[1].Model != "model-a" ||
		runs[1].SystemHash != "hash-a" || runs[1].Steps != 2 || runs[1].Outcome != "answered" ||
		runs[1].Question != "first question" {
		t.Fatalf("finished run = %+v", runs[1])
	}
	if !runs[0].FinishedAt.IsZero() || runs[0].Outcome != "" {
		t.Fatalf("unfinished run = %+v, want zero finished_at and empty outcome", runs[0])
	}
}

func TestAgentTraceClipsQuestionAndPreview(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	question := strings.Repeat("Q", 700)
	run := AgentRun{ID: "run_clip", StartedAt: time.Unix(1700000000, 0).UTC(), Question: question}
	if err := st.StartAgentRun(ctx, &run); err != nil {
		t.Fatal(err)
	}
	preview := strings.Repeat("P", 900)
	sp := TraceSpan{RunID: "run_clip", Seq: 0, Kind: "tool", Name: "t", ArgsPreview: preview, OK: true}
	if err := st.AddTraceSpan(ctx, &sp); err != nil {
		t.Fatal(err)
	}

	runs, err := st.RecentAgentRuns(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || len(runs[0].Question) != 300 || runs[0].Question != question[:300] {
		t.Fatalf("question len = %d, want clipped exactly to 300", len(runs[0].Question))
	}
	spans, err := st.TraceFor(ctx, "run_clip")
	if err != nil {
		t.Fatal(err)
	}
	if len(spans) != 1 || len(spans[0].ArgsPreview) != 400 || spans[0].ArgsPreview != preview[:400] {
		t.Fatalf("preview len = %d, want clipped exactly to 400", len(spans[0].ArgsPreview))
	}
}
