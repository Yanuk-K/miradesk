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

// pushAgent wires an agent to a fake miramarket-cli that logs its arguments
// and answers a started post with startReply.
func pushAgent(t *testing.T, startReply string) (*Agent, *store.Store, string) {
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
	a := New(Deps{LLM: llm.New("http://127.0.0.1:1", "k", "test", 0), Model: "m", Markets: &markets.Hub{},
		Research: research.NewHub(httpx.New()), Scorer: &research.Scorer{}, Store: st,
		Miramarket: miramarket.New(miramarket.Config{Command: cli, WorkDir: filepath.Join(dir, "work")})})
	return a, st, log
}

// A cash-only strategy passes the pre-flight with no market data; a perp BUY
// fails it (the empty hub lists no perps).
const (
	cashOnly = `{"version":"1","strategy_id":"s","initial_principal_usd":20,"root_node_id":"out","nodes":[
{"node_id":"out","type":"ACTION","level":0,"action":{"action_type":"MOVE_TO_WALLET","allocation_pct":100,"target":{}}}],"edges":[],"decision_groups":[]}`
	perpBuy = `{"version":"1","strategy_id":"s","initial_principal_usd":20,"root_node_id":"buy","nodes":[
{"node_id":"buy","type":"ACTION","level":0,"action":{"action_type":"BUY_MARKET_OUTCOME","allocation_pct":100,
 "target":{"venue":"HYPERLIQUID","leverage":2,"market":{"market_id":"hl:ETH","outcome_token":"LONG","token_id":"hl:ETH"}}}}],"edges":[],"decision_groups":[]}`
)

func push(t *testing.T, a *Agent, st *store.Store, graph string, live bool) (map[string]any, *store.StrategyRow) {
	t.Helper()
	row := &store.StrategyRow{Name: "n", Graph: json.RawMessage(graph)}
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
