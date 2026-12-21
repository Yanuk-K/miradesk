package agent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/llm"
	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/miramarket"
	"github.com/Yanuk-K/miradesk/internal/protocol"
	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// pushAgent wires an agent to a fake miramarket-cli that logs its arguments
// and answers a started post with startReply.
func pushAgent(t *testing.T, startReply string) (*Agent, *store.Store, string) {
	t.Helper()
	return pushAgentWithMarkets(t, startReply, &markets.Hub{})
}

func pushAgentWithMarkets(t *testing.T, startReply string, hub *markets.Hub) (*Agent, *store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "args.log")
	script := `#!/bin/sh
echo "$*" >> '` + log + `'
case "$1 $2" in
"auth status") echo '{"ok":true,"command":"auth status","authenticated":true}';;
post*) case "$*" in
  *--no-start*) echo '{"ok":true,"command":"post","posted":true,"started":false,"strategyId":"k1","name":"n","demo":false}';;
  *) echo '` + startReply + `';;
  esac;;
esac
`
	cli := filepath.Join(dir, "fake-miramarket-cli")
	if err := os.WriteFile(cli, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	a := New(Deps{LLM: llm.New("http://127.0.0.1:1", "k", "test", 0), Model: "m", Markets: hub,
		Research: research.NewHub(httpx.New()), Scorer: &research.Scorer{}, Store: st,
		Miramarket: miramarket.New(miramarket.Config{Command: cli, WorkDir: filepath.Join(dir, "work")})})
	return a, st, log
}

// A cash-only strategy passes the pre-flight with no market data; a perp BUY
// fails it (the empty hub lists no perps).
const (
	cashOnly = `{"version":"1","strategy_id":"s","initial_principal_usd":20,"root_node_id":"out","nodes":[
{"node_id":"out","type":"ACTION","level":0,"action":{"action_type":"MOVE_TO_WALLET","allocation_pct":100,"target":{}}}],"edges":[],"decision_groups":[]}`
	// The take-profit is there so this fixture fails on the missing perp data,
	// not on the take-profit gate (which would refuse the post outright).
	perpBuy = `{"version":"1","strategy_id":"s","initial_principal_usd":20,"root_node_id":"buy","nodes":[
{"node_id":"buy","type":"ACTION","level":0,"action":{"action_type":"BUY_MARKET_OUTCOME","allocation_pct":100,
 "target":{"venue":"HYPERLIQUID","leverage":2,"market":{"market_id":"hl:ETH","outcome_token":"LONG","token_id":"hl:ETH"}}}},
{"node_id":"tp","type":"CONDITION","level":1,"condition":{"watch":{"venue":"HYPERLIQUID","market_id":"hl:ETH","outcome_token":"LONG","token_id":"hl:ETH"},"signal":"ROI_PCT","trigger":"CROSS_ABOVE","threshold":20}},
{"node_id":"exit","type":"ACTION","level":1,"action":{"action_type":"MOVE_TO_WALLET","allocation_pct":100,"target":{}}}],
"edges":[{"edge_id":"e1","from_node_id":"buy","to_node_id":"tp"}],
"decision_groups":[{"group_id":"g1","condition_node_id":"tp","action_node_ids":["exit"],"level":1,"mode":"SINGLE"}]}`
)

func push(t *testing.T, a *Agent, st *store.Store, graph string, live bool) (map[string]any, *store.StrategyRow) {
	t.Helper()
	return pushGraph(t, a, st, graph, nil, live)
}

func pushGraph(t *testing.T, a *Agent, st *store.Store, graph string, labels json.RawMessage, live bool) (map[string]any, *store.StrategyRow) {
	t.Helper()
	row := &store.StrategyRow{Name: "n", Graph: json.RawMessage(graph), Labels: labels}
	if err := st.SaveStrategy(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	run := &Run{Ctx: t.Context(), A: a, Out: &recorder{}, In: &Input{Live: live}, data: &dataSession{charts: map[string]protocol.Artifact{}}}
	args, _ := json.Marshal(map[string]string{"strategy_id": row.ID})
	var out map[string]any
	if err := json.Unmarshal([]byte(a.callTool(run, llm.ToolCall{ID: "t", Name: "miramarket_push", Arguments: string(args)})), &out); err != nil {
		t.Fatal(err)
	}
	saved, err := st.GetStrategy(t.Context(), row.ID)
	if err != nil {
		t.Fatal(err)
	}
	return out, saved
}

// fakeSelfHostService stands in for a self-hosted Miramarket and counts the
// POST /v1/strategies calls so a refused post can be proven never to reach it.
type fakeSelfHostService struct {
	server *httptest.Server
	base   string
	posts  atomic.Int32
	starts atomic.Int32
}

func newFakeSelfHostService(t *testing.T) *fakeSelfHostService {
	t.Helper()
	f := &fakeSelfHostService{}
	reply := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	authed := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer tok" {
				reply(w, 401, map[string]any{"error": map[string]any{"code": "unauthorized", "message": "present the API token"}})
				return
			}
			h(w, r)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", authed(func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"mode": "simulate", "wallet": nil, "killSwitch": map[string]any{"engaged": false},
			"limits": map[string]any{"marketAllowlist": []any{"polymarket:*"}}})
	}))
	mux.HandleFunc("POST /v1/strategies", authed(func(w http.ResponseWriter, r *http.Request) {
		f.posts.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if raw, _ := body["rawJson"].(string); raw == "" || !strings.Contains(raw, "root_node_id") {
			t.Errorf("create body: %v", body)
		}
		reply(w, 201, map[string]any{"strategyId": "strategies:1"})
	}))
	mux.HandleFunc("POST /v1/strategies/{id}/start", authed(func(w http.ResponseWriter, r *http.Request) {
		f.starts.Add(1)
		reply(w, 200, map[string]any{"runId": "strategyRuns:1"})
	}))
	mux.HandleFunc("POST /v1/observations/watch", authed(func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"watching": 1})
	}))
	mux.HandleFunc("GET /v1/observations", authed(func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"latest": map[string]any{"price": "0.5"}})
	}))
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	f.base = f.server.URL
	return f
}

func pushSelfHostAgent(t *testing.T, hub *markets.Hub, f *fakeSelfHostService) (*Agent, *store.Store) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	a := New(Deps{LLM: llm.New("http://127.0.0.1:1", "k", "test", 0), Model: "m", Markets: hub,
		Research: research.NewHub(httpx.New()), Scorer: &research.Scorer{}, Store: st,
		Miramarket: miramarket.New(miramarket.Config{SelfHostURL: f.base, SelfHostToken: "tok", WorkDir: filepath.Join(t.TempDir(), "work")})})
	return a, st
}

func touchMarketHub(t *testing.T) *markets.Hub {
	t.Helper()
	end := time.Now().Add(5 * 24 * time.Hour).UTC().Format(time.RFC3339)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/markets"):
			fmt.Fprintf(w, `[{"id":"777","question":"Will ETH dip to $3,000 by Friday?","conditionId":"0xabc",`+
				`"outcomes":"[\"Yes\",\"No\"]","outcomePrices":"[\"0.25\",\"0.75\"]","clobTokenIds":"[\"yes777\",\"no777\"]",`+
				`"endDate":%q,"active":true,"closed":false,"negRisk":false,"liquidity":"10000","volume":"10000",`+
				`"bestBid":"0.24","bestAsk":"0.26"}]`, end)
		case strings.HasSuffix(r.URL.Path, "/book"):
			fmt.Fprint(w, `{"bids":[{"price":"0.24","size":"1000"}],"asks":[{"price":"0.26","size":"1000"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	h := httpx.New()
	h.HTTP().Transport = testRedirect{u}
	return &markets.Hub{PM: polymarket.New(h)}
}

func lastPost(t *testing.T, log string) string {
	t.Helper()
	b, _ := os.ReadFile(log)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], "post ") {
			return lines[i]
		}
	}
	t.Fatalf("no post in %q", b)
	return ""
}

func TestPushDraftUnlessLive(t *testing.T) {
	a, st, log := pushAgent(t, `{"ok":true,"command":"post","posted":true,"started":true,"strategyId":"k2","runId":"r9","name":"n","demo":false}`)

	out, row := push(t, a, st, cashOnly, false)
	if !strings.Contains(lastPost(t, log), "--no-start") || row.MiramarketStatus != "draft" || out["started"] != nil {
		t.Fatalf("live off must post a draft: %v / %s", out, lastPost(t, log))
	}

	out, row = push(t, a, st, cashOnly, true)
	if strings.Contains(lastPost(t, log), "--no-start") || row.MiramarketStatus != "live_running" || out["started"] != true || out["live_run_id"] != "r9" {
		t.Fatalf("live on must start the run: %v / %s", out, lastPost(t, log))
	}
}

func TestPushLiveHeldByFailingPreflight(t *testing.T) {
	a, st, log := pushAgent(t, `{"ok":true,"command":"post","posted":true,"started":true,"strategyId":"k2","runId":"r9","name":"n","demo":false}`)
	out, row := push(t, a, st, perpBuy, true)
	if !strings.Contains(lastPost(t, log), "--no-start") || row.MiramarketStatus != "draft" || !strings.Contains(out["note"].(string), "pre-flight failed") {
		t.Fatalf("a failing pre-flight must keep it a draft: %v / %s", out, lastPost(t, log))
	}
}

func TestPushLiveStartRejectedKeepsDraft(t *testing.T) {
	a, st, _ := pushAgent(t, `{"ok":false,"command":"post","error":"Strategy saved (id=k3) but run failed to start: Insufficient USDC","code":"SERVER_ERROR"}`)
	out, row := push(t, a, st, cashOnly, true)
	if out["posted"] != true || out["started"] != false || row.MiramarketID != "k3" || row.MiramarketStatus != "draft" ||
		!strings.Contains(out["start_error"].(string), "Insufficient USDC") {
		t.Fatalf("a rejected start must record the saved draft: %v %+v", out, row)
	}
}

// Three BTC legs in one draft, different strikes, no account book needed to
// see them: the third is refused at the point the post is prepared, before
// the CLI is called.
const threeBTCLegs = `{"version":"1","strategy_id":"s","initial_principal_usd":30,"root_node_id":"b1","nodes":[
{"node_id":"b1","type":"ACTION","level":0,"action":{"action_type":"BUY_MARKET_OUTCOME","allocation_pct":33,"target":{"venue":"POLYMARKET","market":{"market_id":"6507384","outcome_token":"NO","token_id":"n1"}}}},
{"node_id":"b2","type":"ACTION","level":0,"action":{"action_type":"BUY_MARKET_OUTCOME","allocation_pct":33,"target":{"venue":"POLYMARKET","market":{"market_id":"6507386","outcome_token":"NO","token_id":"n2"}}}},
{"node_id":"b3","type":"ACTION","level":0,"action":{"action_type":"BUY_MARKET_OUTCOME","allocation_pct":34,"target":{"venue":"POLYMARKET","market":{"market_id":"6507388","outcome_token":"NO","token_id":"n3"}}}}],"edges":[],"decision_groups":[]}`

func TestPushRefusedByUnderlyingCap(t *testing.T) {
	a, st, log := pushAgent(t, `{"ok":true,"command":"post","posted":true,"started":false,"strategyId":"k1","name":"n","demo":false}`)
	labels := json.RawMessage(`{"POLYMARKET|6507384":"Will Bitcoin dip to $60,000 in November?","POLYMARKET|6507386":"Will Bitcoin dip to $62,500 in November?","POLYMARKET|6507388":"Will Bitcoin dip to $65,000 in November?"}`)
	row := &store.StrategyRow{Name: "n", Graph: json.RawMessage(threeBTCLegs), Labels: labels}
	if err := st.SaveStrategy(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	run := &Run{Ctx: t.Context(), A: a, Out: &recorder{}, In: &Input{}, data: &dataSession{charts: map[string]protocol.Artifact{}}}
	args, _ := json.Marshal(map[string]string{"strategy_id": row.ID})
	var out map[string]any
	if err := json.Unmarshal([]byte(a.callTool(run, llm.ToolCall{ID: "t", Name: "miramarket_push", Arguments: string(args)})), &out); err != nil {
		t.Fatal(err)
	}
	if out["posted"] != false || out["allowed"] != false || !strings.Contains(out["reason"].(string), "underlying BTC already at 2 open legs") {
		t.Fatalf("third BTC leg must be refused with a structured reason: %v", out)
	}
	if b, _ := os.ReadFile(log); strings.Contains(string(b), "post ") {
		t.Fatalf("a refused post must not reach the CLI: %s", b)
	}
}

// A directional BUY with no take-profit is refused before the CLI is called:
// pre-flight only downgrades other failures to a draft, but a position with no
// take-profit can only round-trip, so it never reaches the venue at all.
const pmBuyNoTP = `{"version":"1","strategy_id":"s","initial_principal_usd":20,"root_node_id":"buy","nodes":[
{"node_id":"buy","type":"ACTION","level":0,"action":{"action_type":"BUY_MARKET_OUTCOME","allocation_pct":100,
 "target":{"venue":"POLYMARKET","market":{"market_id":"1","outcome_token":"YES","token_id":"t","current_price":0.25}}}}],"edges":[],"decision_groups":[]}`

func TestPushRefusedWithoutTakeProfit(t *testing.T) {
	a, st, log := pushAgent(t, `{"ok":true,"command":"post","posted":true,"started":false,"strategyId":"k1","name":"n","demo":false}`)
	// A label lets the exposure gate classify the underlying, so this is
	// refused by the take-profit gate and not earlier by the exposure rule.
	row := &store.StrategyRow{Name: "n", Graph: json.RawMessage(pmBuyNoTP),
		Labels: json.RawMessage(`{"POLYMARKET|1":"Will Bitcoin dip to $60,000?"}`)}
	if err := st.SaveStrategy(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	run := &Run{Ctx: t.Context(), A: a, Out: &recorder{}, In: &Input{}, data: &dataSession{charts: map[string]protocol.Artifact{}}}
	args, _ := json.Marshal(map[string]string{"strategy_id": row.ID})
	var out map[string]any
	if err := json.Unmarshal([]byte(a.callTool(run, llm.ToolCall{ID: "t", Name: "miramarket_push", Arguments: string(args)})), &out); err != nil {
		t.Fatal(err)
	}
	if out["posted"] != false || out["allowed"] != false || out["gate"] != "take_profit_required" {
		t.Fatalf("a leg without a take-profit must be refused: %v", out)
	}
	reason, _ := out["reason"].(string)
	if !strings.Contains(reason, "take-profit") {
		t.Fatalf("refusal must explain the missing take-profit: %v", out)
	}
	pre, ok := out["preflight"].(map[string]any)
	if !ok || pre["verdict"] != "fail" {
		t.Fatalf("refusal must carry the pre-flight: %v", out)
	}
	if b, _ := os.ReadFile(log); strings.Contains(string(b), "post ") {
		t.Fatalf("a refused post must not reach the CLI: %s", b)
	}
}

// testRedirect sends the Polymarket client's Gamma and CLOB requests to one
// local handler, so a push test can supply market metadata and a book without
// touching the network.
type testRedirect struct{ target *url.URL }

func (r testRedirect) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.URL.Scheme, req.URL.Host = r.target.Scheme, r.target.Host
	return http.DefaultTransport.RoundTrip(req)
}

// A 25c, 5-day ETH touch BUY with a take-profit: it clears the take-profit
// gate, so the class gate is the one that must refuse it.
const pmTouchBuy = `{"version":"1","strategy_id":"s","initial_principal_usd":20,"root_node_id":"buy","nodes":[
{"node_id":"buy","type":"ACTION","level":0,"action":{"action_type":"BUY_MARKET_OUTCOME","allocation_pct":100,
 "target":{"venue":"POLYMARKET","market":{"market_id":"777","outcome_token":"YES","token_id":"yes777","current_price":0.25}}}},
{"node_id":"tp","type":"CONDITION","level":1,"condition":{"watch":{"venue":"POLYMARKET","market_id":"777","outcome_token":"YES","token_id":"yes777"},"signal":"ROI_PCT","trigger":"CROSS_ABOVE","threshold":25}},
{"node_id":"exit","type":"ACTION","level":1,"action":{"action_type":"MOVE_TO_WALLET","allocation_pct":100,"target":{}}}],
"edges":[{"edge_id":"e1","from_node_id":"buy","to_node_id":"tp"}],
"decision_groups":[{"group_id":"g1","condition_node_id":"tp","action_node_ids":["exit"],"level":1,"mode":"SINGLE"}]}`

const pmTouchDemo = `{"version":"1","strategy_id":"s","initial_principal_usd":20,"is_demo":true,"root_node_id":"buy","nodes":[
{"node_id":"buy","type":"ACTION","level":0,"action":{"action_type":"BUY_MARKET_OUTCOME","allocation_pct":100,
 "target":{"venue":"POLYMARKET","market":{"market_id":"777","outcome_token":"YES","token_id":"yes777","current_price":0.25}}}},
{"node_id":"tp","type":"CONDITION","level":1,"condition":{"watch":{"venue":"POLYMARKET","market_id":"777","outcome_token":"YES","token_id":"yes777"},"signal":"ROI_PCT","trigger":"CROSS_ABOVE","threshold":25}},
{"node_id":"exit","type":"ACTION","level":1,"action":{"action_type":"MOVE_TO_WALLET","allocation_pct":100,"target":{}}}],
"edges":[{"edge_id":"e1","from_node_id":"buy","to_node_id":"tp"}],
"decision_groups":[{"group_id":"g1","condition_node_id":"tp","action_node_ids":["exit"],"level":1,"mode":"SINGLE"}]}`

func TestPushRefusedByClassCalibration(t *testing.T) {
	end := time.Now().Add(5 * 24 * time.Hour).UTC().Format(time.RFC3339)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/markets"):
			fmt.Fprintf(w, `[{"id":"777","question":"Will ETH dip to $3,000 by Friday?","conditionId":"0xabc",`+
				`"outcomes":"[\"Yes\",\"No\"]","outcomePrices":"[\"0.25\",\"0.75\"]","clobTokenIds":"[\"yes777\",\"no777\"]",`+
				`"endDate":%q,"active":true,"closed":false,"negRisk":false,"liquidity":"10000","volume":"10000",`+
				`"bestBid":"0.24","bestAsk":"0.26"}]`, end)
		case strings.HasSuffix(r.URL.Path, "/book"):
			fmt.Fprint(w, `{"bids":[{"price":"0.24","size":"1000"}],"asks":[{"price":"0.26","size":"1000"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	h := httpx.New()
	h.HTTP().Transport = testRedirect{u}
	a, st, log := pushAgentWithMarkets(t, `{"ok":true,"command":"post","posted":true,"started":false,"strategyId":"k1","name":"n","demo":false}`,
		&markets.Hub{PM: polymarket.New(h)})

	for _, tc := range []struct {
		name  string
		graph string
		live  bool
	}{
		{"draft", pmTouchBuy, false},
		{"live", pmTouchBuy, true},
		{"demo", pmTouchDemo, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, row := push(t, a, st, tc.graph, tc.live)
			if out["posted"] != false || out["allowed"] != false || out["gate"] != "class_calibration" {
				t.Fatalf("a paused-class leg must be refused by the class gate: %v / %s", out, row.MiramarketStatus)
			}
			reason, _ := out["reason"].(string)
			if !strings.Contains(reason, "paused") || !strings.Contains(reason, "resolved legs") {
				t.Fatalf("refusal must explain the paused class and its count: %v", out)
			}
			pol, ok := out["policy"].(map[string]any)
			if !ok {
				t.Fatalf("refusal must carry the policy object: %v", out)
			}
			if pol["class"] != string("polymarket_short_touch_longshot") {
				t.Fatalf("policy class = %v", pol["class"])
			}
			if pol["resolved"] != float64(0) || pol["required"] != float64(20) || pol["skill"] != float64(0) {
				t.Fatalf("policy calibration = %v", pol)
			}
			if legs, ok := pol["legs"].([]any); !ok || len(legs) != 1 {
				t.Fatalf("policy legs = %v", pol["legs"])
			}
		})
	}
	if b, _ := os.ReadFile(log); strings.Contains(string(b), "post ") {
		t.Fatalf("a refused post must not reach the CLI: %s", b)
	}
}

// The same push gates apply when Miramarket is a self-hosted service: the
// refused post must never reach POST /v1/strategies.
func TestPushSelfHostRefusedByClassCalibration(t *testing.T) {
	f := newFakeSelfHostService(t)
	a, st := pushSelfHostAgent(t, touchMarketHub(t), f)
	for _, tc := range []struct {
		name  string
		graph string
	}{
		{"draft", pmTouchBuy},
		{"demo", pmTouchDemo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, row := push(t, a, st, tc.graph, false)
			if out["posted"] != false || out["allowed"] != false || out["gate"] != "class_calibration" {
				t.Fatalf("a paused-class leg must be refused by the class gate before POST: %v / %s", out, row.MiramarketStatus)
			}
			pol, ok := out["policy"].(map[string]any)
			if !ok || pol["class"] != string("polymarket_short_touch_longshot") {
				t.Fatalf("refusal must carry the class policy: %v", out)
			}
		})
	}
	if got := f.posts.Load(); got != 0 {
		t.Fatalf("refused self-host post reached POST /v1/strategies %d time(s)", got)
	}
}

func TestPushSelfHostRefusedByUnderlyingCap(t *testing.T) {
	f := newFakeSelfHostService(t)
	a, st := pushSelfHostAgent(t, &markets.Hub{}, f)
	labels := json.RawMessage(`{"POLYMARKET|6507384":"Will Bitcoin dip to $60,000 in November?","POLYMARKET|6507386":"Will Bitcoin dip to $62,500 in November?","POLYMARKET|6507388":"Will Bitcoin dip to $65,000 in November?"}`)
	out, _ := pushGraph(t, a, st, threeBTCLegs, labels, false)
	if out["posted"] != false || out["allowed"] != false || !strings.Contains(out["reason"].(string), "underlying BTC already at 2 open legs") {
		t.Fatalf("duplicate-underlying self-host post must be refused: %v", out)
	}
	if got := f.posts.Load(); got != 0 {
		t.Fatalf("refused self-host post reached POST /v1/strategies %d time(s)", got)
	}
}

func TestPushSelfHostPostsDraftWhenGatesPass(t *testing.T) {
	f := newFakeSelfHostService(t)
	a, st := pushSelfHostAgent(t, &markets.Hub{}, f)
	out, row := push(t, a, st, cashOnly, false)
	if out["posted"] != true || out["miramarket_strategy_id"] != "strategies:1" || row.MiramarketStatus != "draft" {
		t.Fatalf("an allowed self-host push must post a draft: %v / %+v", out, row)
	}
	if got := f.posts.Load(); got != 1 {
		t.Fatalf("POST /v1/strategies calls = %d, want 1", got)
	}
}

// The raw self-host `post` path (used by miramarket-cli-selfhost) shares the
// same gates through Agent.PostGated, so it cannot bypass them either.
func TestPostGatedSelfHostRefusesBeforeCreate(t *testing.T) {
	f := newFakeSelfHostService(t)
	a, st := pushSelfHostAgent(t, touchMarketHub(t), f)
	_ = st
	env, err := a.PostGated(t.Context(), []byte(pmTouchDemo), "touch-demo", nil, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if env["ok"] != false || env["posted"] != false || env["gate"] != "class_calibration" {
		t.Fatalf("raw self-host post must be refused by the class gate: %v", env)
	}
	if got := f.posts.Load(); got != 0 {
		t.Fatalf("refused raw self-host post reached POST /v1/strategies %d time(s)", got)
	}

	// A second agent with no live Gamma data: labels supply the underlyings, so
	// the exposure gate sees three BTC legs and refuses before the take-profit
	// check or any HTTP POST.
	a2, _ := pushSelfHostAgent(t, &markets.Hub{}, f)
	labels := map[string]string{
		"POLYMARKET|6507384": "Will Bitcoin dip to $60,000 in November?",
		"POLYMARKET|6507386": "Will Bitcoin dip to $62,500 in November?",
		"POLYMARKET|6507388": "Will Bitcoin dip to $65,000 in November?",
	}
	env, err = a2.PostGated(t.Context(), []byte(threeBTCLegs), "three-btc", labels, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if env["ok"] != false || env["posted"] != false || !strings.Contains(fmt.Sprint(env["reason"]), "underlying BTC already at 2 open legs") {
		t.Fatalf("raw self-host duplicate-underlying post must be refused: %v", env)
	}
	if got := f.posts.Load(); got != 0 {
		t.Fatalf("refused raw self-host post reached POST /v1/strategies %d time(s)", got)
	}

	env, err = a2.PostGated(t.Context(), []byte(cashOnly), "cash", map[string]string{}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if env["ok"] != true || env["posted"] != true || env["strategyId"] != "strategies:1" {
		t.Fatalf("an allowed raw self-host post should create the strategy: %v", env)
	}
	if got := f.posts.Load(); got != 1 {
		t.Fatalf("POST /v1/strategies calls = %d, want 1", got)
	}
}
