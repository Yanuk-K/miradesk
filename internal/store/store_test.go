package store

import (
	"context"
	"encoding/json"
	"testing"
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
