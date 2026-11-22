package links

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/llm"
	"github.com/Yanuk-K/miradesk/internal/store"
)

func seedLabel(t *testing.T, st *store.Store, a, b string) {
	t.Helper()
	lb := Label{A: a, B: b, Relation: Same, Confidence: 0.9, Reason: "seeded"}
	js, _ := json.Marshal(lb)
	if err := st.Put(t.Context(), key(a, b), string(js)); err != nil {
		t.Fatal(err)
	}
}

func labelServer(t *testing.T, relation string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		body := fmt.Sprintf(`{"pairs":[{"i":1,"relation":%q,"confidence":0.9,"reason":"llm"}]}`, relation)
		chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": body}}}})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
	}))
}

func TestLabelStatsCountsCachedFreshPending(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := labelServer(t, Same)
	defer srv.Close()
	seedLabel(t, st, "a1", "b1")
	seedLabel(t, st, "a2", "b2")

	l := &Labeler{LLM: llm.New(srv.URL, "k", "test", 5*time.Second), Model: "m", Store: st, Batch: 8, Parallel: 1}
	pairs := []Pair{
		{A: Doc{Key: "a1"}, B: Doc{Key: "b1"}},
		{A: Doc{Key: "a2"}, B: Doc{Key: "b2"}},
		{A: Doc{Key: "a3"}, B: Doc{Key: "b3"}},
		{A: Doc{Key: "a4"}, B: Doc{Key: "b4"}},
	}
	labels, stats, err := l.LabelStats(t.Context(), pairs, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(labels) != 3 {
		t.Fatalf("labels = %d, want 3", len(labels))
	}
	if stats.Pairs != 4 || stats.Cached != 2 || stats.Fresh != 1 || stats.Attempted != 1 || stats.Pending != 1 || stats.Failed != 0 {
		t.Fatalf("stats = %+v, want 4/2/1/1/1/0", stats)
	}
}

func TestLabelStatsWithoutLLM(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	seedLabel(t, st, "a1", "b1")
	l := &Labeler{Store: st}
	_, stats, err := l.LabelStats(t.Context(), []Pair{
		{A: Doc{Key: "a1"}, B: Doc{Key: "b1"}},
		{A: Doc{Key: "a2"}, B: Doc{Key: "b2"}},
	}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Pairs != 2 || stats.Cached != 1 || stats.Fresh != 0 || stats.Attempted != 0 || stats.Pending != 1 {
		t.Fatalf("stats = %+v, want 2/1/0/0/1", stats)
	}
}

func TestLabelStatsFailureIsCounted(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	seedLabel(t, st, "a1", "b1")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer srv.Close()
	l := &Labeler{LLM: llm.New(srv.URL, "k", "test", 5*time.Second), Model: "m", Store: st, Batch: 8, Parallel: 1}
	_, stats, err := l.LabelStats(t.Context(), []Pair{
		{A: Doc{Key: "a1"}, B: Doc{Key: "b1"}},
		{A: Doc{Key: "a2"}, B: Doc{Key: "b2"}},
		{A: Doc{Key: "a3"}, B: Doc{Key: "b3"}},
	}, 1)
	if err == nil {
		t.Fatal("want the model error")
	}
	if stats.Pairs != 3 || stats.Cached != 1 || stats.Fresh != 0 || stats.Attempted != 1 || stats.Pending != 1 || stats.Failed != 1 {
		t.Fatalf("stats = %+v, want 3/1/0/1/1/1", stats)
	}
}
