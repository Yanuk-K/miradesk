package agent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/llm"
	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/miramarket"
	"github.com/Yanuk-K/miradesk/internal/protocol"
	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/store"
)

type recorder struct {
	mu     sync.Mutex
	text   strings.Builder
	status []string
}

func (r *recorder) Chunk(d string) error {
	r.mu.Lock()
	r.text.WriteString(d)
	r.mu.Unlock()
	return nil
}
func (r *recorder) Status(_, m string, _ ...map[string]any) error {
	r.mu.Lock()
	r.status = append(r.status, m)
	r.mu.Unlock()
	return nil
}
func (r *recorder) Table(string, string, []map[string]any) error                       { return nil }
func (r *recorder) Chart(string, string, []map[string]any, protocol.ChartParams) error { return nil }
func (r *recorder) HTML(string, string, string) error                                  { return nil }
func (r *recorder) Citations([]protocol.Citation) error                                { return nil }
func (r *recorder) Suggestions([]string) error                                         { return nil }
func (r *recorder) FunctionCall(string, map[string]any, map[string]any) error          { return nil }
func (r *recorder) Artifact(protocol.Artifact) error                                   { return nil }

// greedyLLM always asks for two parallel watchlist calls, unless tools are
// forbidden (tool_choice "none"), in which case it answers in text.
func greedyLLM(t *testing.T, calls *int) *httptest.Server {
	var mu sync.Mutex
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		*calls++
		n := *calls
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if req["tool_choice"] == "none" {
			c, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": "final answer"}}}})
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", c)
			return
		}
		var tcs []any
		for k := 0; k < 2; k++ {
			args, _ := json.Marshal(map[string]any{"action": "add", "subject": fmt.Sprintf("subject %d-%d", n, k)})
			tcs = append(tcs, map[string]any{"index": k, "id": fmt.Sprintf("c%d_%d", n, k), "type": "function",
				"function": map[string]any{"name": "watchlist", "arguments": string(args)}})
		}
		c, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": tcs}, "finish_reason": "tool_calls"}}})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", c)
	}))
}

func TestBudgetExhaustionForcesFinalAnswer(t *testing.T) {
	calls := 0
	srv := greedyLLM(t, &calls)
	defer srv.Close()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	h := httpx.New()
	a := New(Deps{LLM: llm.New(srv.URL, "k", "test", 5*time.Second), Model: "m", MaxSteps: 3,
		Markets: &markets.Hub{}, Research: research.NewHub(h), Scorer: &research.Scorer{}, Store: st,
		Miramarket: miramarket.New(miramarket.Config{Command: "miramarket-cli-not-installed", WorkDir: t.TempDir()})})
	rec := &recorder{}
	if err := a.Handle(t.Context(), &Input{Messages: []llm.Message{{Role: "user", Content: "go"}}}, rec); err != nil {
		t.Fatal(err)
	}
	if got := rec.text.String(); got != "final answer" {
		t.Fatalf("text = %q after %d LLM calls", got, calls)
	}
	ws, _ := st.Watchlist(t.Context())
	if calls != 3 || len(ws) != 4 { // 2 tool steps x 2 parallel calls, then the forced answer
		t.Fatalf("calls=%d watchlist=%d", calls, len(ws))
	}
}
