package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/llm"
	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/miramarket"
	"github.com/Yanuk-K/miradesk/internal/protocol"
	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/store"
)

func TestApplyEdits(t *testing.T) {
	pulled := func() map[string]any {
		var s map[string]any
		_ = json.Unmarshal([]byte(`{"nodes":[{"node_id":"tp","condition":{"threshold":0.7,"trigger":"CROSS_ABOVE"}},{"node_id":"buy","action":{"allocation_pct":100}}]}`), &s)
		return s
	}
	cases := []struct {
		name   string
		edit   nodeEdit
		change string // "" when the edit must be refused
		err    string
	}{
		{name: "a threshold", edit: nodeEdit{"tp", "condition.threshold", json.RawMessage(`0.85`)}, change: "tp condition.threshold: 0.7 → 0.85"},
		{name: "a new field", edit: nodeEdit{"tp", "condition.timing", json.RawMessage(`null`)}, change: "tp condition.timing: (unset) → <nil>"},
		{name: "no such node", edit: nodeEdit{"sl", "condition.threshold", json.RawMessage(`0.3`)}, err: `no node "sl"`},
		{name: "no such parent", edit: nodeEdit{"buy", "condition.threshold", json.RawMessage(`0.3`)}, err: "buy has no condition"},
		{name: "a whole node", edit: nodeEdit{"tp", "condition", json.RawMessage(`{}`)}, err: "name a field inside the node"},
		{name: "not JSON", edit: nodeEdit{"tp", "condition.threshold", json.RawMessage(`.85`)}, err: "value for tp"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := pulled()
			changes, err := applyEdits(s, []nodeEdit{tc.edit})
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("want %q, got %v %v", tc.err, changes, err)
				}
				return
			}
			if err != nil || len(changes) != 1 || changes[0] != tc.change {
				t.Fatalf("want %q, got %v %v", tc.change, changes, err)
			}
		})
	}
}

// editAgent wires an agent to a fake miramarket-cli whose strategy runs live
// or not (isDemo), and whose update answers update.
func editAgent(t *testing.T, isDemo bool, update string) (*Agent, string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "args.log")
	demo := "false"
	if isDemo {
		demo = "true"
	}
	script := `#!/bin/sh
echo "$*" >> '` + log + `'
case "$1 $2" in
"auth status") echo '{"ok":true,"command":"auth status","authenticated":true}';;
"strategies show") echo '{"ok":true,"command":"strategies show","id":"k1","status":"active","runId":"r1","runStatus":"running","run":{"isDemo":` + demo + `}}';;
"strategies pull") echo '{"ok":true,"command":"strategies pull","strategy":{"nodes":[{"node_id":"tp","condition":{"threshold":0.7}}]}}';;
"strategies update") printf '%s\n' '` + update + `';;
"strategies cancel") echo '{"ok":true,"command":"strategies cancel","runId":"r1","message":"Strategy exited; closing any open positions in the background."}';;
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
	a := New(Deps{LLM: llm.New("http://127.0.0.1:1", "k", "test", 0), Model: "m", Markets: &markets.Hub{},
		Research: research.NewHub(httpx.New()), Scorer: &research.Scorer{}, Store: st,
		Miramarket: miramarket.New(miramarket.Config{Command: cli, WorkDir: filepath.Join(dir, "work")})})
	return a, log
}

func callTool(t *testing.T, a *Agent, name string, live bool, args map[string]any) map[string]any {
	t.Helper()
	run := &Run{Ctx: t.Context(), A: a, Out: &recorder{}, In: &Input{Live: live}, data: &dataSession{charts: map[string]protocol.Artifact{}}}
	raw, _ := json.Marshal(args)
	var out map[string]any
	if err := json.Unmarshal([]byte(a.callTool(run, llm.ToolCall{ID: "t", Name: name, Arguments: string(raw)})), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestStrategyEditAndClose(t *testing.T) {
	const refused = `{"ok":false,"command":"strategies update","error":"Strategy update rejected:\nLocked node \"tp\" was modified. Only future (child) nodes can be edited during a run.","code":"LOCKED_NODE_EDIT"}`
	const accepted = `{"ok":true,"command":"strategies update","strategyId":"k1","runId":"r1","lockedNodeKeys":["tp"]}`
	edit := map[string]any{"strategy_id": "k1", "edits": []any{map[string]any{"node_id": "tp", "path": "condition.threshold", "value": 0.85}}}
	cases := []struct {
		name         string
		isDemo, live bool
		update       string
		tool         string
		args         map[string]any
		check        func(t *testing.T, out map[string]any, log string)
	}{
		{name: "a refusal is relayed in Miramarket's words, never as done", isDemo: true, update: refused, tool: "strategy_edit", args: edit,
			check: func(t *testing.T, out map[string]any, log string) {
				if out["edited"] != false || out["code"] != "LOCKED_NODE_EDIT" || !strings.Contains(out["reason"].(string), `Locked node "tp" was modified`) {
					t.Fatalf("%v", out)
				}
			}},
		{name: "an accepted edit says what changed", isDemo: true, update: accepted, tool: "strategy_edit", args: edit,
			check: func(t *testing.T, out map[string]any, log string) {
				changes, _ := out["changes"].([]any)
				if out["edited"] != true || len(changes) != 1 || changes[0] != "tp condition.threshold: 0.7 → 0.85" || !strings.Contains(log, "strategies update k1 ") {
					t.Fatalf("%v\n%s", out, log)
				}
				// miramarket-cli does not report the armed levels; the result says so.
				if s, _ := out["armed_levels_moved"].(string); !strings.Contains(s, "not reported") {
					t.Fatalf("%v", out)
				}
			}},
		{name: "a live run is not edited with Live off", update: accepted, tool: "strategy_edit", args: edit,
			check: func(t *testing.T, out map[string]any, log string) {
				if out["edited"] != false || out["gate"] != "live_off" || strings.Contains(log, "strategies update") {
					t.Fatalf("%v\n%s", out, log)
				}
			}},
		{name: "a live run is edited with Live on", live: true, update: accepted, tool: "strategy_edit", args: edit,
			check: func(t *testing.T, out map[string]any, log string) {
				if out["edited"] != true || !strings.Contains(log, "strategies update") {
					t.Fatalf("%v\n%s", out, log)
				}
			}},
		{name: "a running strategy is closed by cancelling its run", isDemo: true, tool: "miramarket_close", args: map[string]any{"strategy_id": "k1"},
			check: func(t *testing.T, out map[string]any, log string) {
				runs, _ := out["cancelled_runs"].([]any)
				if out["closed"] != true || out["action"] != "cancelled" || len(runs) != 1 || !strings.Contains(log, "strategies cancel r1 --strategy-id k1") {
					t.Fatalf("%v\n%s", out, log)
				}
			}},
		{name: "a live run is not closed with Live off", tool: "miramarket_close", args: map[string]any{"strategy_id": "k1"},
			check: func(t *testing.T, out map[string]any, log string) {
				if out["closed"] != false || out["gate"] != "live_off" || strings.Contains(log, "strategies cancel") {
					t.Fatalf("%v\n%s", out, log)
				}
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, log := editAgent(t, tc.isDemo, tc.update)
			out := callTool(t, a, tc.tool, tc.live, tc.args)
			b, _ := os.ReadFile(log)
			tc.check(t, out, string(b))
		})
	}
}
