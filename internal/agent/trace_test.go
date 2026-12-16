package agent

import (
	"crypto/sha256"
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
	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/store"
)

type traceReply struct {
	tool string
	args string
	text string
}

func scriptedTraceLLM(t *testing.T, replies []traceReply) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	n := 0
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		idx := n
		if idx >= len(replies) {
			idx = len(replies) - 1
		}
		n++
		mu.Unlock()
		rep := replies[idx]
		w.Header().Set("Content-Type", "text/event-stream")
		usage := map[string]any{"prompt_tokens": 11, "completion_tokens": 7}
		if rep.tool != "" {
			tcs := []any{map[string]any{
				"index": 0, "id": fmt.Sprintf("call_%d", idx), "type": "function",
				"function": map[string]any{"name": rep.tool, "arguments": rep.args},
			}}
			c, _ := json.Marshal(map[string]any{
				"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": tcs}, "finish_reason": "tool_calls"}},
				"usage":   usage,
			})
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", c)
			return
		}
		c, _ := json.Marshal(map[string]any{
			"choices": []any{map[string]any{"delta": map[string]any{"content": rep.text}}},
			"usage":   usage,
		})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", c)
	}))
}

func newTraceTestAgent(t *testing.T, st *store.Store, srvURL string) *Agent {
	t.Helper()
	h := httpx.New()
	return New(Deps{
		LLM:        llm.New(srvURL, "k", "test", 5*time.Second),
		Model:      "m",
		MaxSteps:   5,
		Markets:    &markets.Hub{},
		Research:   research.NewHub(h),
		Scorer:     &research.Scorer{},
		Store:      st,
		Miramarket: miramarket.New(miramarket.Config{Command: "miramarket-cli-not-installed", WorkDir: t.TempDir()}),
	})
}

func TestHandleRecordsDecisionTrace(t *testing.T) {
	argsOK := `{"action":"add","subject":"trace-test"}`
	argsFail := `{"action":"add"}`
	srv := scriptedTraceLLM(t, []traceReply{
		{tool: "watchlist", args: argsOK},
		{tool: "watchlist", args: argsFail},
		{text: "final answer"},
	})
	defer srv.Close()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	a := newTraceTestAgent(t, st, srv.URL)
	rec := &recorder{}
	if err := a.Handle(t.Context(), &Input{Messages: []llm.Message{{Role: "user", Content: "go"}}}, rec); err != nil {
		t.Fatal(err)
	}
	if got := rec.text.String(); got != "final answer" {
		t.Fatalf("text = %q, want final answer", got)
	}

	runs, err := st.RecentAgentRuns(t.Context(), 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("got %d agent_runs rows, want 1", len(runs))
	}
	run := runs[0]
	if run.Model != "m" || run.SystemHash == "" || len(run.SystemHash) != 64 {
		t.Fatalf("run model/system_hash = %q/%q", run.Model, run.SystemHash)
	}
	if run.Question != "go" || run.StartedAt.IsZero() || run.FinishedAt.IsZero() {
		t.Fatalf("run started/finished/question = %v/%v/%q", run.StartedAt, run.FinishedAt, run.Question)
	}
	if run.Steps != 2 || run.Outcome != "answered" {
		t.Fatalf("run steps/outcome = %d/%q, want 2/answered", run.Steps, run.Outcome)
	}

	spans, err := st.TraceFor(t.Context(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantKinds := []string{"model", "tool", "model", "tool", "model", "outcome"}
	if len(spans) != len(wantKinds) {
		t.Fatalf("got %d spans, want %d: %+v", len(spans), len(wantKinds), spans)
	}
	for i, sp := range spans {
		if sp.Seq != i || sp.Kind != wantKinds[i] {
			t.Fatalf("span %d = seq %d kind %q, want seq %d kind %q", i, sp.Seq, sp.Kind, i, wantKinds[i])
		}
	}

	var seenModel, seenToolOK, seenToolFail bool
	for _, sp := range spans {
		switch sp.Kind {
		case "model":
			if sp.Name != "m" || !sp.OK || sp.Detail != "tokens in=11 out=7" {
				t.Fatalf("model span = %+v", sp)
			}
			seenModel = true
		case "tool":
			if sp.Name != "watchlist" {
				t.Fatalf("tool span name = %q", sp.Name)
			}
			raw := argsOK
			if sp.OK {
				seenToolOK = true
			} else {
				raw = argsFail
				seenToolFail = true
				if !strings.Contains(sp.Detail, "subject required") {
					t.Fatalf("failing tool detail = %q, want subject required", sp.Detail)
				}
			}
			wantHash := fmt.Sprintf("%x", sha256.Sum256([]byte(raw)))
			if sp.ArgsHash != wantHash || sp.ArgsPreview != raw {
				t.Fatalf("tool args hash/preview = %q/%q, want raw %q", sp.ArgsHash, sp.ArgsPreview, raw)
			}
		case "outcome":
			if !sp.OK || sp.Detail != "answered" {
				t.Fatalf("outcome span = %+v", sp)
			}
		}
	}
	if !seenModel || !seenToolOK || !seenToolFail {
		t.Fatalf("missing spans: model=%v toolOK=%v toolFail=%v", seenModel, seenToolOK, seenToolFail)
	}
}

func TestHandleCarriesOnWhenTraceStoreFails(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	srv := scriptedTraceLLM(t, []traceReply{
		{tool: "trace_echo", args: `{"value":"hi"}`},
		{text: "final answer"},
	})
	defer srv.Close()

	a := newTraceTestAgent(t, st, srv.URL)
	echo := &Tool{
		Name: "trace_echo", Description: "test echo", Schema: schema(nil, map[string]string{"value": "string|"}),
		Handler: func(c *Call, args json.RawMessage) (any, error) { return map[string]any{"echo": "hi"}, nil },
	}
	a.tools = append(a.tools, echo)
	a.byName[echo.Name] = echo

	rec := &recorder{}
	if err := a.Handle(t.Context(), &Input{Messages: []llm.Message{{Role: "user", Content: "go"}}}, rec); err != nil {
		t.Fatalf("Handle returned error with a failing trace store: %v", err)
	}
	if got := rec.text.String(); got != "final answer" {
		t.Fatalf("text = %q, want final answer", got)
	}
}
