package miramarket

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// fakeService stands in for a self-hosted Miramarket's API.
func fakeService(t *testing.T, mode string, startFails bool) (*CLI, *int32) {
	t.Helper()
	var polls int32
	mux := http.NewServeMux()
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
	mux.HandleFunc("GET /v1/status", authed(func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"mode": mode, "wallet": nil, "killSwitch": map[string]any{"engaged": false},
			"limits": map[string]any{"marketAllowlist": []any{"polymarket:*"}}})
	}))
	mux.HandleFunc("POST /v1/strategies/validate", authed(func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"valid": false, "errors": []any{map[string]any{"message": "root node missing"}}})
	}))
	mux.HandleFunc("POST /v1/strategies", authed(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["name"] != "n" || !strings.Contains(body["rawJson"].(string), "root_node_id") {
			t.Errorf("create body: %v", body)
		}
		reply(w, 201, map[string]any{"strategyId": "strategies:1"})
	}))
	mux.HandleFunc("POST /v1/strategies/{id}/start", authed(func(w http.ResponseWriter, r *http.Request) {
		if startFails {
			reply(w, 409, map[string]any{"error": map[string]any{"code": "kill_switch", "message": "the kill switch is engaged"}})
			return
		}
		reply(w, 200, map[string]any{"runId": "strategyRuns:1"})
	}))
	mux.HandleFunc("GET /v1/strategies", authed(func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"strategies": []any{map[string]any{"_id": "strategies:1", "name": "n", "status": "active", "source": "cli",
			"liveMode": "demo", "allRunsCount": 1, "latestRun": map[string]any{"_id": "strategyRuns:1", "status": "running"}}}})
	}))
	mux.HandleFunc("GET /v1/strategies/{id}", authed(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "strategies:1" {
			reply(w, 404, map[string]any{"error": map[string]any{"code": "not_found", "message": "no such strategy"}})
			return
		}
		run := map[string]any{"_id": "strategyRuns:1", "status": "completed", "isDemo": true, "startedAt": 1765000000000.0,
			"realizedPnlUsd": 4.5, "executedTrades": []any{map[string]any{"side": "BUY", "status": "completed"}, map[string]any{"side": "SELL", "status": "completed"}}}
		reply(w, 200, map[string]any{"_id": "strategies:1", "name": "n", "status": "completed", "runs": []any{run}, "latestRun": run})
	}))
	mux.HandleFunc("GET /v1/orders", authed(func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"trades": []any{}, "limitOrders": []any{}})
	}))
	mux.HandleFunc("POST /v1/generate", authed(func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"result": "working", "job_id": "j1", "steps": []any{"Reading the request"}, "seen": 1})
	}))
	mux.HandleFunc("GET /v1/generate/{job}", authed(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&polls, 1) < 2 {
			reply(w, 200, map[string]any{"result": "working", "job_id": "j1", "steps": []any{}, "seen": 1})
			return
		}
		reply(w, 200, map[string]any{"result": "market_selection", "question": "Which?", "candidates": []any{}, "resumable": true, "selection": "sel-1"})
	}))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return New(Config{SelfHostURL: srv.URL, SelfHostToken: "tok", WorkDir: filepath.Join(t.TempDir(), "work")}), &polls
}

const strategyJSON = `{"version":"1.1.0","root_node_id":"buy","nodes":[]}`

func TestSelfHostedAccountAndPosting(t *testing.T) {
	ctx := context.Background()
	c, _ := fakeService(t, "simulate", false)
	if !c.SelfHosted() || c.Available() != nil || !c.Connected(ctx) {
		t.Fatal("a self-hosted service with a token is connected")
	}
	st, err := c.AccountStatus(ctx)
	if err != nil || !st.Ready || len(st.Venues) != 3 {
		t.Fatalf("account status: %+v %v", st, err)
	}
	for _, v := range st.Venues {
		if v.Available != (v.Venue == "polymarket") {
			t.Errorf("venue %s available=%v with allowlist polymarket:*", v.Venue, v.Available)
		}
	}
	v, err := c.Validate(ctx, []byte(strategyJSON), "n")
	if err != nil || v.Valid || len(v.Errors) != 1 || v.Errors[0] != "root node missing" {
		t.Fatalf("validate: %+v %v", v, err)
	}
	// A live run asked of a simulating service is a simulated run, and says so.
	res, _, err := c.Post(ctx, []byte(strategyJSON), "n", false, true)
	if err != nil || !res.Started || !res.Demo || res.StrategyID != "strategies:1" || res.RunID != "strategyRuns:1" {
		t.Fatalf("post: %+v %v", res, err)
	}
	items, err := c.Strategies(ctx)
	if err != nil || len(items) != 1 || items[0].ID != "strategies:1" || items[0].RunStatus != "running" || items[0].RunCount != 1 {
		t.Fatalf("strategies: %+v %v", items, err)
	}
	d, _, err := c.Detail(ctx, "strategies:1")
	if err != nil || d.Run == nil || !d.Run.IsDemo || d.Run.StartedAt != "2025-12-06T05:46:40.000Z" || len(d.Trades) != 2 || *d.RealizedPnlUSD != 4.5 {
		t.Fatalf("detail: %+v %v", d, err)
	}
	if _, _, err := c.Detail(ctx, "strategies:2"); err == nil || !strings.Contains(err.Error(), "STRATEGY_NOT_FOUND") {
		t.Fatalf("an unknown strategy: %v", err)
	}
	if _, err := c.StartLogin(ctx); !errors.Is(err, errSelfHostedLogin) {
		t.Fatalf("login: %v", err)
	}
}

func TestSelfHostedRefusals(t *testing.T) {
	ctx := context.Background()
	live, _ := fakeService(t, "live", false)
	if _, env, err := live.Post(ctx, []byte(strategyJSON), "n", true, true); err == nil || env.Str("code") != "DEMO_NEEDS_SIMULATE" {
		t.Fatalf("a paper run on a live service must be refused: %v %v", env, err)
	}
	failing, _ := fakeService(t, "simulate", true)
	res, _, err := failing.Post(ctx, []byte(strategyJSON), "n", false, true)
	if err == nil || res == nil || res.StrategyID != "strategies:1" {
		t.Fatalf("a failed start keeps the saved draft's id: %+v %v", res, err)
	}
	wrong := New(Config{SelfHostURL: failing.self.base, SelfHostToken: "nope"})
	if wrong.Connected(ctx) {
		t.Fatal("a wrong token is not connected")
	}
	if _, err := wrong.Strategies(ctx); !errors.Is(err, ErrSelfHostedToken) || !errors.Is(wrong.NotConnected(), ErrSelfHostedToken) {
		t.Fatalf("a wrong token names the token, not a login: %v", err)
	}
}

func TestSelfHostedGenerateFollowsTheJob(t *testing.T) {
	c, polls := fakeService(t, "simulate", false)
	env, err := c.Generate(context.Background(), "buy the dip", "", "")
	if err != nil || env.Str("result") != "market_selection" || env.Str("selectionId") != "sel-1" || atomic.LoadInt32(polls) != 2 {
		t.Fatalf("generate: %v %v (polls %d)", env, err, atomic.LoadInt32(polls))
	}
	if env, _ := c.Generate(context.Background(), "", "2", ""); env.OK() {
		t.Fatal("a choice without its selection is refused")
	}
}

func TestTokensForWatchReadsEveryTokenTheStrategyNames(t *testing.T) {
	raw := []byte(`{"nodes":[
		{"action":{"target":{"venue":"POLYMARKET","token_id":"111"}}},
		{"condition":{"watch":{"venue":"POLYMARKET","token_id":"111"}}},
		{"action":{"target":{"venue":"POLYMARKET","token_id":"222"}}},
		{"action":{"target":{"venue":"HYPERLIQUID","tokenId":"hl:BTC"}}},
		{"action":{"target":{"venue":"BASE_STOCKS","token_id":"tsla"}}}
	]}`)
	got := tokensForWatch(raw)
	if a := got["polymarket"]; len(a) != 2 || a[0] != "111" || a[1] != "222" {
		t.Fatalf("polymarket = %v, want [111 222] deduped in order", a)
	}
	if a := got["hyperliquid"]; len(a) != 1 || a[0] != "hl:BTC" {
		t.Fatalf("hyperliquid = %v", a)
	}
	if a := got["base_stocks"]; len(a) != 1 || a[0] != "tsla" {
		t.Fatalf("base_stocks = %v", a)
	}
	if got := tokensForWatch([]byte("not json")); got != nil {
		t.Fatalf("garbage must give no tokens, got %v", got)
	}
}
