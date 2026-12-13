package miramarket

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// amendService stands in for a self-hosted service holding three strategies:
// one running, one completed, one draft. PATCH refuses any body that does
// not carry the word "allowed", as the engine refuses a locked-node change.
func amendService(t *testing.T) (*CLI, *[]string) {
	t.Helper()
	var calls []string
	reply := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	states := map[string]string{"s-run": "running", "s-done": "completed", "s-draft": "draft"}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/strategies/{id}", func(w http.ResponseWriter, r *http.Request) {
		state, ok := states[r.PathValue("id")]
		if !ok {
			reply(w, 404, map[string]any{"error": map[string]any{"code": "not_found", "message": "no such strategy"}})
			return
		}
		out := map[string]any{"_id": r.PathValue("id"), "name": "n", "status": "active", "runs": []any{}}
		switch state {
		case "running":
			run := map[string]any{"_id": "r-1", "status": "running", "isDemo": true}
			out["runs"], out["latestRun"] = []any{run}, run
		case "completed":
			run := map[string]any{"_id": "r-2", "status": "completed", "isDemo": true}
			out["status"], out["runs"], out["latestRun"] = "completed", []any{run}, run
		default:
			out["status"] = "draft"
		}
		reply(w, 200, out)
	})
	mux.HandleFunc("GET /v1/orders", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"trades": []any{}, "limitOrders": []any{}})
	})
	mux.HandleFunc("PATCH /v1/strategies/{id}", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		calls = append(calls, "PATCH "+r.PathValue("id"))
		raw, _ := body["rawJson"].(string)
		if !strings.Contains(raw, "allowed") {
			reply(w, 409, map[string]any{"error": map[string]any{"code": "RUN_EDIT_REJECTED",
				"message": "Strategy update rejected:\nLocked node \"cond_tp\" was modified. Only future nodes can be edited during a run."}})
			return
		}
		amended := []any{}
		if strings.Contains(raw, "level") {
			amended = append(amended, map[string]any{"nodeKey": "cond_tp", "operator": "gt", "value": 85.0})
		}
		reply(w, 200, map[string]any{"strategyId": r.PathValue("id"), "runId": "r-1", "amended": amended,
			"lockedNodeKeys": []any{"act_entry", "cond_tp"}, "waitingConditionKeys": []any{"cond_tp"}})
	})
	mux.HandleFunc("POST /v1/strategies/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, "cancel "+r.PathValue("id"))
		reply(w, 200, map[string]any{"strategyId": r.PathValue("id"), "cancelledRuns": []any{"r-1"}})
	})
	mux.HandleFunc("POST /v1/strategies/{id}/exit", func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, "exit "+r.PathValue("id"))
		reply(w, 200, map[string]any{"strategyId": r.PathValue("id"), "message": "Strategy archived; closing any open positions in the background."})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return New(Config{SelfHostURL: srv.URL, SelfHostToken: "tok", WorkDir: filepath.Join(t.TempDir(), "work")}), &calls
}

func TestSelfHostedEdit(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		amended  int
		refusal  string // part of the error, verbatim from the service; "" for success
		wantCode string
	}{
		{name: "a level moves", body: `{"allowed":"level"}`, amended: 1},
		{name: "a future node changes, nothing armed moves", body: `{"allowed":"future"}`, amended: 0},
		{name: "a locked node is refused in the engine's words", body: `{"changed":"lock"}`, refusal: `Locked node "cond_tp" was modified`, wantCode: "RUN_EDIT_REJECTED"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := amendService(t)
			res, env, err := c.Edit(context.Background(), "s-run", []byte(tc.body))
			if tc.refusal != "" {
				if err == nil || res != nil || !strings.Contains(err.Error(), tc.refusal) || env.Str("code") != tc.wantCode || env.OK() {
					t.Fatalf("want a refusal %q [%s], got %+v %v %v", tc.refusal, tc.wantCode, res, env, err)
				}
				return
			}
			if err != nil || res.Amended == nil || len(res.Amended) != tc.amended || res.RunID != "r-1" || len(res.WaitingConditionKeys) != 1 {
				t.Fatalf("edit: %+v %v", res, err)
			}
			if tc.amended == 1 && (res.Amended[0] != Amendment{NodeKey: "cond_tp", Operator: "gt", Value: 85}) {
				t.Fatalf("amended: %+v", res.Amended)
			}
		})
	}
}

func TestSelfHostedClose(t *testing.T) {
	cases := []struct {
		id, action, call string
		nothing          bool
	}{
		{id: "s-run", action: "cancelled", call: "cancel s-run"},
		{id: "s-done", action: "exited", call: "exit s-done"},
		{id: "s-draft", nothing: true},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			c, calls := amendService(t)
			res, _, err := c.Close(context.Background(), tc.id)
			if tc.nothing {
				if !errors.Is(err, ErrNothingToClose) || len(*calls) != 0 {
					t.Fatalf("a draft has nothing to close: %+v %v %v", res, err, *calls)
				}
				return
			}
			if err != nil || res.Action != tc.action || len(*calls) != 1 || (*calls)[0] != tc.call {
				t.Fatalf("close: %+v %v %v", res, err, *calls)
			}
			if tc.action == "cancelled" && (len(res.CancelledRuns) != 1 || res.CancelledRuns[0] != "r-1") {
				t.Fatalf("cancelled runs: %+v", res.CancelledRuns)
			}
		})
	}
	c, _ := amendService(t)
	if _, _, err := c.Close(context.Background(), "s-gone"); err == nil || !strings.Contains(err.Error(), "STRATEGY_NOT_FOUND") {
		t.Fatalf("an unknown strategy: %v", err)
	}
}
