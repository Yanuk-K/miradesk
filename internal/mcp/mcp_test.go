package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/agent"
	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/llm"
	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/miramarket"
	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/store"
)

func newServer(t *testing.T) *Server {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	h := httpx.New()
	a := agent.New(agent.Deps{LLM: llm.New("http://127.0.0.1:1", "", "t", time.Second), Model: "m", Markets: &markets.Hub{},
		Research: research.NewHub(h), Scorer: &research.Scorer{}, Store: st, Miramarket: miramarket.New(miramarket.Config{Command: "none-x", WorkDir: t.TempDir()})})
	return &Server{Agent: a, Version: "test"}
}

func rpc(t *testing.T, h http.Handler, body string) (int, map[string]any) {
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestHTTPTransport(t *testing.T) {
	s := newServer(t)
	code, out := rpc(t, s, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"x","version":"1"}}}`)
	res := out["result"].(map[string]any)
	if code != 200 || res["protocolVersion"] != "2025-03-26" || res["serverInfo"].(map[string]any)["name"] != serverName {
		t.Fatalf("initialize: %d %v", code, out)
	}
	if code, _ := rpc(t, s, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); code != http.StatusAccepted {
		t.Fatalf("notification should be 202, got %d", code)
	}
	_, out = rpc(t, s, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	names := map[string]bool{}
	for _, x := range out["result"].(map[string]any)["tools"].([]any) {
		tl := x.(map[string]any)
		names[tl["name"].(string)] = true
		if tl["inputSchema"].(map[string]any)["type"] != "object" {
			t.Fatalf("tool %v has a bad inputSchema", tl["name"])
		}
	}
	for _, want := range []string{"polymarket_search", "strategy_backtest", "sentiment_analysis", "ask_miramarket_agent"} {
		if !names[want] {
			t.Errorf("missing tool %s", want)
		}
	}
	for _, hidden := range []string{"dashboard_widget_read", "dashboard_add_widget", "create_dashboard_app"} {
		if names[hidden] {
			t.Errorf("client-only tool %s must not be exposed over MCP", hidden)
		}
	}
	_, out = rpc(t, s, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"watchlist","arguments":{"action":"add","subject":"ETH price rising"}}}`)
	r := out["result"].(map[string]any)
	text := r["content"].([]any)[0].(map[string]any)["text"].(string)
	if r["isError"] != false || !strings.Contains(text, "eth price rising") {
		t.Fatalf("tools/call: %v", out)
	}
	_, out = rpc(t, s, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"nope","arguments":{}}}`)
	if out["result"].(map[string]any)["isError"] != true {
		t.Fatalf("unknown tool should be isError: %v", out)
	}
	_, out = rpc(t, s, `{"jsonrpc":"2.0","id":5,"method":"bogus"}`)
	if out["error"].(map[string]any)["code"].(float64) != -32601 {
		t.Fatalf("expected method not found: %v", out)
	}
}

func TestStdioTransport(t *testing.T) {
	s := newServer(t)
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"ping"}
`)
	var out bytes.Buffer
	if err := s.ServeStdio(context.Background(), in, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 responses (notification gets none), got %d: %s", len(lines), out.String())
	}
}
