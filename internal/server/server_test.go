package server

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/agent"
	"github.com/Yanuk-K/miradesk/internal/config"
	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/llm"
	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/mcp"
	"github.com/Yanuk-K/miradesk/internal/miramarket"
	"github.com/Yanuk-K/miradesk/internal/protocol"
	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/venues/basestocks"
	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
	"github.com/Yanuk-K/miradesk/internal/widgets"
)

// mockLLM replays scripted chat-completions turns as SSE and records requests.
type mockLLM struct {
	mu       sync.Mutex
	turns    []func(req map[string]any) string // returns SSE body
	requests []map[string]any
}

func (m *mockLLM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req map[string]any
	_ = json.NewDecoder(r.Body).Decode(&req)
	m.mu.Lock()
	m.requests = append(m.requests, req)
	i := len(m.requests) - 1
	m.mu.Unlock()
	w.Header().Set("Content-Type", "text/event-stream")
	if i >= len(m.turns) {
		fmt.Fprint(w, textTurn("done"))
		return
	}
	fmt.Fprint(w, m.turns[i](req))
}

func textTurn(text string) string {
	var b strings.Builder
	for _, part := range strings.SplitAfter(text, " ") {
		c, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": part}}}})
		fmt.Fprintf(&b, "data: %s\n\n", c)
	}
	fin, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{}, "finish_reason": "stop"}}, "usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5}})
	fmt.Fprintf(&b, "data: %s\n\ndata: [DONE]\n\n", fin)
	return b.String()
}

func toolTurn(name string, args any) string {
	a, _ := json.Marshal(args)
	half := len(a) / 2
	var b strings.Builder
	idx := 0
	for i, frag := range []string{string(a[:half]), string(a[half:])} {
		tc := map[string]any{"index": idx, "function": map[string]any{"arguments": frag}}
		if i == 0 {
			tc["id"], tc["type"] = "call_1", "function"
			tc["function"].(map[string]any)["name"] = name
		}
		c, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{tc}}}}})
		fmt.Fprintf(&b, "data: %s\n\n", c)
	}
	fin, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{}, "finish_reason": "tool_calls"}}})
	fmt.Fprintf(&b, "data: %s\n\ndata: [DONE]\n\n", fin)
	return b.String()
}

type sse struct {
	Event string
	Data  map[string]any
}

func readSSE(t *testing.T, body io.Reader) []sse {
	t.Helper()
	var out []sse
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 1<<20), 8<<20)
	var ev string
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			ev = line[7:]
		case strings.HasPrefix(line, "data: "):
			var d map[string]any
			if err := json.Unmarshal([]byte(line[6:]), &d); err != nil {
				t.Fatalf("bad SSE json %q: %v", line, err)
			}
			out = append(out, sse{ev, d})
		}
	}
	return out
}

func setup(t *testing.T, m *mockLLM) *httptest.Server {
	t.Helper()
	llmSrv := httptest.NewServer(m)
	t.Cleanup(llmSrv.Close)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	h := httpx.New()
	cfg := config.Config{AllowedOrigin: []string{"https://desk.example"}, LLMModel: "mock", LLMModels: []string{"mock"}, PublicURL: "http://test"}
	lc := llm.New(llmSrv.URL, "test-key", "miradesk-test", 10*time.Second)
	mk := &markets.Hub{PM: polymarket.New(h), HL: hyperliquid.New(h), BS: basestocks.New(h, "")}
	rh := research.NewHub(h)
	ag := agent.New(agent.Deps{LLM: lc, Model: "mock", Markets: mk, Research: rh, Scorer: &research.Scorer{}, Store: st,
		Widgets: agent.WidgetInfos((&widgets.Server{}).Catalog(), func(e widgets.CatalogEntry) agent.WidgetInfo {
			return agent.WidgetInfo{ID: e.ID, Name: e.Name, Desc: e.Description, W: e.W, H: e.H, Params: e.Params}
		}),
		Miramarket: miramarket.New(miramarket.Config{Command: "miramarket-cli-not-installed", WorkDir: t.TempDir()}), PublicURL: "http://test"})
	s := &Server{Cfg: cfg, Agent: ag, Store: st, Res: rh, Widgets: &widgets.Server{M: mk, R: rh, Store: st}, MCP: &mcp.Server{Agent: ag, Version: "test"}}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv
}

func post(t *testing.T, srv *httptest.Server, body any) []sse {
	t.Helper()
	b, _ := json.Marshal(body)
	resp, err := http.Post(srv.URL+"/v1/query", "application/json", strings.NewReader(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("content-type %q body %s", ct, raw)
	}
	return readSSE(t, resp.Body)
}

func text(evs []sse) string {
	var b strings.Builder
	for _, e := range evs {
		if e.Event == "chunk" {
			b.WriteString(e.Data["delta"].(string))
		}
	}
	return b.String()
}

func TestQueryToolLoopStreamsText(t *testing.T) {
	m := &mockLLM{turns: []func(map[string]any) string{
		func(map[string]any) string {
			return toolTurn("watchlist", map[string]any{"action": "add", "subject": "ETH price rising", "symbol": "ETH.X", "crypto": true})
		},
		func(req map[string]any) string {
			msgs := req["messages"].([]any)
			last := msgs[len(msgs)-1].(map[string]any)
			if last["role"] != "tool" || last["tool_call_id"] != "call_1" || !strings.Contains(fmt.Sprint(last["content"]), "eth price rising") {
				return textTurn(fmt.Sprintf("BAD tool message: %v", last))
			}
			return textTurn("Added ETH to your watchlist.")
		},
	}}
	srv := setup(t, m)
	evs := post(t, srv, map[string]any{"messages": []any{
		map[string]any{"role": "human", "content": "hi"},
		map[string]any{"role": "ai", "content": "hello"},
		map[string]any{"role": "human", "content": "track ETH sentiment"},
	}})
	if got := text(evs); got != "Added ETH to your watchlist." {
		t.Fatalf("text = %q", got)
	}
	var sawStatus bool
	for _, e := range evs {
		if e.Event == "status" && e.Data["message"] == "Updating watchlist" {
			sawStatus = true
		}
	}
	if !sawStatus {
		t.Fatalf("no reasoning step for the tool: %+v", evs)
	}
	// History mapping: human->user, ai->assistant, system prompt first.
	first := m.requests[0]["messages"].([]any)
	roles := []string{}
	for _, x := range first {
		roles = append(roles, x.(map[string]any)["role"].(string))
	}
	if strings.Join(roles, ",") != "system,user,assistant,user" {
		t.Fatalf("roles = %v", roles)
	}
	if tools := m.requests[0]["tools"].([]any); len(tools) < 20 {
		t.Fatalf("expected tool definitions, got %d", len(tools))
	}
}

func TestPrimaryWidgetPrefetchAndResume(t *testing.T) {
	m := &mockLLM{turns: []func(map[string]any) string{
		// 1st LLM call happens after the client returns primary widget data.
		func(req map[string]any) string {
			msgs := req["messages"].([]any)
			last := msgs[len(msgs)-1].(map[string]any)
			if !strings.Contains(fmt.Sprint(last["content"]), "AAPL close 250") {
				return textTurn("BAD: widget data missing")
			}
			return toolTurn("dashboard_widget_read", map[string]any{"widget": "Price chart", "params": map[string]any{"symbol": "TSLA"}})
		},
		// 2nd call: resumed with the dashboard widget data as a tool result.
		func(req map[string]any) string {
			msgs := req["messages"].([]any)
			last := msgs[len(msgs)-1].(map[string]any)
			if last["role"] != "tool" || !strings.Contains(fmt.Sprint(last["content"]), "TSLA close 400") {
				return textTurn(fmt.Sprintf("BAD resume: %v", last))
			}
			return textTurn("TSLA is at 400.")
		},
	}}
	srv := setup(t, m)
	widgetsBody := map[string]any{
		"primary":   []any{map[string]any{"uuid": "11111111-1111-1111-1111-111111111111", "origin": "Miramarket Research", "widget_id": "quote", "name": "Quote", "description": "q", "params": []any{map[string]any{"name": "symbol", "type": "ticker", "description": "s", "current_value": "AAPL"}}}},
		"secondary": []any{map[string]any{"uuid": "22222222-2222-2222-2222-222222222222", "origin": "Miramarket Research", "widget_id": "chart", "name": "Price chart", "description": "c", "params": []any{map[string]any{"name": "symbol", "type": "ticker", "description": "s", "current_value": "MSFT"}}}},
	}
	human := map[string]any{"role": "human", "content": "compare"}
	// Turn 1: server must ask the client for the primary widget data.
	evs := post(t, srv, map[string]any{"messages": []any{human}, "widgets": widgetsBody})
	last := evs[len(evs)-1]
	if last.Event != "function_call" || last.Data["function"] != "get_widget_data" {
		t.Fatalf("expected get_widget_data, got %+v", evs)
	}
	ds := last.Data["input_arguments"].(map[string]any)["data_sources"].([]any)[0].(map[string]any)
	if ds["input_args"].(map[string]any)["symbol"] != "AAPL" || ds["widget_uuid"] != "11111111-1111-1111-1111-111111111111" {
		t.Fatalf("bad data source %+v", ds)
	}
	// Turn 2: the client returns data; the agent then asks for a dashboard widget.
	callMsg := map[string]any{"role": "ai", "content": `{"function":"get_widget_data","input_arguments":{}}`}
	tool1 := map[string]any{"role": "tool", "function": "get_widget_data", "input_arguments": last.Data["input_arguments"],
		"data": []any{map[string]any{"items": []any{map[string]any{"content": `[{"AAPL close 250": true}]`}}}}, "extra_state": last.Data["extra_state"]}
	evs = post(t, srv, map[string]any{"messages": []any{human, callMsg, tool1}, "widgets": widgetsBody})
	last = evs[len(evs)-1]
	if last.Event != "function_call" {
		t.Fatalf("expected suspend for dashboard widget, got %+v", evs)
	}
	ds = last.Data["input_arguments"].(map[string]any)["data_sources"].([]any)[0].(map[string]any)
	if ds["input_args"].(map[string]any)["symbol"] != "TSLA" {
		t.Fatalf("param override not applied: %+v", ds)
	}
	resume, _ := last.Data["extra_state"].(map[string]any)["mmr_resume"].(string)
	if resume == "" {
		t.Fatal("missing resume id")
	}
	// Turn 3: the client returns the dashboard widget data; agent resumes.
	tool2 := map[string]any{"role": "tool", "function": "get_widget_data", "input_arguments": last.Data["input_arguments"],
		"data": []any{map[string]any{"items": []any{map[string]any{"content": "TSLA close 400"}}}}, "extra_state": last.Data["extra_state"]}
	evs = post(t, srv, map[string]any{"messages": []any{human, callMsg, tool1, callMsg, tool2}, "widgets": widgetsBody})
	if got := text(evs); got != "TSLA is at 400." {
		t.Fatalf("resume text = %q (%+v)", got, evs)
	}
	var cited bool
	for _, e := range evs {
		if e.Event == "citations" {
			cited = true
		}
	}
	if !cited {
		t.Fatal("expected a widget citation")
	}
}

func TestCORSAndAuth(t *testing.T) {
	srv := setup(t, &mockLLM{})
	req, _ := http.NewRequest(http.MethodOptions, srv.URL+"/v1/query", nil)
	req.Header.Set("Origin", "https://desk.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 204 || resp.Header.Get("Access-Control-Allow-Origin") != "https://desk.example" {
		t.Fatalf("preflight: %d %v", resp.StatusCode, resp.Header)
	}
	for origin, want := range map[string]bool{"http://localhost:1420": true, "http://127.0.0.1:3000": true, "http://localhost.attacker.com": false, "https://evil.example": false} {
		req, _ := http.NewRequest(http.MethodOptions, srv.URL+"/v1/query", nil)
		req.Header.Set("Origin", origin)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if got := resp.Header.Get("Access-Control-Allow-Origin") == origin; got != want {
			t.Errorf("origin %s allowed=%v want %v", origin, got, want)
		}
	}
}

func TestSuggestionsBecomeChipsAndClientToolsAreScoped(t *testing.T) {
	m := &mockLLM{turns: []func(map[string]any) string{
		func(req map[string]any) string {
			names := map[string]bool{}
			for _, x := range req["tools"].([]any) {
				names[x.(map[string]any)["function"].(map[string]any)["name"].(string)] = true
			}
			if !names["dashboard_widget_read"] || !names["fred_series"] || !names["sec_filings"] {
				return textTurn(fmt.Sprintf("BAD tools: %v", names))
			}
			return textTurn("TSLA trades at $382.70.<suggestions><suggestion>Chart TSLA vs TSLAc</suggestion><suggestion>Check TSLA sentiment</suggestion></suggestions>")
		},
	}}
	srv := setup(t, m)
	evs := post(t, srv, map[string]any{"messages": []any{map[string]any{"role": "human", "content": "quote TSLA"}}})
	if got := text(evs); got != "TSLA trades at $382.70." {
		t.Fatalf("text = %q", got)
	}
	var sug []any
	for _, e := range evs {
		if e.Event == "suggestions" {
			sug = e.Data["suggestions"].([]any)
		}
	}
	if len(sug) != 2 {
		t.Fatalf("suggestions = %v (events %+v)", sug, evs)
	}
}

func TestAgentInfo(t *testing.T) {
	srv := setup(t, &mockLLM{})
	resp, err := http.Get(srv.URL + "/v1/agent")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var info struct {
		Name   string              `json:"name"`
		Models []map[string]string `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil || info.Name == "" || len(info.Models) != 1 || info.Models[0]["id"] != "mock" {
		t.Fatalf("agent info %+v %v", info, err)
	}
	for _, gone := range []string{"/agents.json", "/logo.svg"} {
		if r, _ := http.Get(srv.URL + gone); r.StatusCode != 404 {
			t.Errorf("%s still served (%d)", gone, r.StatusCode)
		}
	}
}

func TestDashboardAppArtifact(t *testing.T) {
	m := &mockLLM{turns: []func(map[string]any) string{
		func(map[string]any) string {
			return toolTurn("create_dashboard_app", map[string]any{"name": "ETH desk", "tabs": []any{map[string]any{"name": "ETH", "widgets": []any{
				map[string]any{"widget_id": "mm_hl_chart", "params": map[string]any{"coin": "ETH"}}, map[string]any{"widget_id": "mm_hl_funding"}}}},
				"linked_params": []any{map[string]any{"param": "coin", "value": "ETH", "widget_ids": []any{"mm_hl_chart", "mm_hl_funding"}}}})
		},
		func(map[string]any) string { return textTurn("Done.") },
	}}
	srv := setup(t, m)
	evs := post(t, srv, map[string]any{"messages": []any{map[string]any{"role": "human", "content": "eth dashboard"}}})
	var app map[string]any
	for _, e := range evs {
		if e.Event == "artifact" && e.Data["type"] == "app" {
			app = e.Data
		}
	}
	if app == nil {
		t.Fatalf("no app artifact: %+v", evs)
	}
	layout := app["app"].(map[string]any)["tabs"].(map[string]any)["tab1"].(map[string]any)["layout"].([]any)
	first := layout[0].(map[string]any)
	if first["i"] != "mm_hl_chart" || first["groups"].([]any)[0] != "Group 1" || layout[1].(map[string]any)["x"].(float64) == 0 {
		t.Fatalf("bad layout %v", layout)
	}
}

func TestRenderToolData(t *testing.T) {
	msg := toolMsg(t, `{"role":"tool","function":"get_widget_data","input_arguments":{"data_sources":[{"id":"mm_hl_perps","input_args":{"sort":"volume"}}]},"data":[
		{"items":[{"content":"[{\"coin\":\"BTC\"}]","data_format":{"data_type":"object","parse_as":"table"}}]},
		{"status":"success","message":"Widget 'X' added","data":{"widget_uuid":"u1"}},
		{"error_type":"widget_error","content":"boom"}]}`)
	out := RenderToolData(msg)
	for _, want := range []string{"widget mm_hl_perps", `"coin":"BTC"`, "status=success", "ERROR widget_error: boom"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func toolMsg(t *testing.T, raw string) protocol.RawMessage {
	t.Helper()
	var m protocol.RawMessage
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestMCPOriginGuard(t *testing.T) {
	srv := setup(t, &mockLLM{})
	for origin, want := range map[string]int{"": 200, "http://localhost:3080": 200, "https://evil.example": 403} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			t.Errorf("origin %q: status %d, want %d", origin, resp.StatusCode, want)
		}
	}
}
