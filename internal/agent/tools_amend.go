package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/miramarket"
)

func amendTools() []*Tool {
	return []*Tool{
		{
			Name: "strategy_edit", Label: "Editing a running Miramarket strategy",
			Description: "Change a strategy that is already running on Miramarket, in place: pulls it, applies the edits, sends it back and says what moved. Nodes the run has not reached may change freely. A condition the run is waiting on may move its level (trigger and threshold) and nothing else, and its armed trigger moves with it: use this to tighten or loosen a stop or take-profit without cancelling the run. Refused, with Miramarket's own reason: anything else on a node that has run or is waiting, the percentage of an ROI exit that is already armed (add a second exit instead), and the price of a limit order that is resting. Thresholds are in the strategy's units: a 0-1 probability on Polymarket, dollars on perps and stocks. A live (real-money) strategy needs the user's Live switch in the dock (refused with gate=live_off otherwise; never over MCP). Only call when the user asks to change a running strategy.",
			Schema: schema([]string{"strategy_id"}, map[string]string{
				"strategy_id": "string|Miramarket strategy id (from miramarket_account list/show)",
				"edits": `{"type":"array","description":"Field changes, each on one node of the pulled strategy","items":{"type":"object","properties":{
				 "node_id":{"type":"string","description":"node_id in the strategy (miramarket_account action=pull lists them)"},
				 "path":{"type":"string","description":"Field inside the node, dotted: condition.threshold, condition.trigger (CROSS_ABOVE/CROSS_BELOW), action.allocation_pct"},
				 "value":{"description":"New value (JSON)"}},"required":["node_id","path","value"]}}`,
				"strategy": `{"type":"object","description":"The whole strategy JSON to send instead of edits (advanced; start from a pull)"}`,
			}),
			Handler: strategyEdit, Timeout: 90 * time.Second,
		},
		{
			Name: "miramarket_close", Label: "Closing a Miramarket strategy",
			Description: "Close a strategy on Miramarket and what it holds. A run under way is cancelled: it stops watching, and its open positions are sold in the background. A strategy whose run has already completed is exited: archived, and anything it still holds is sold. On a live (real-money) strategy this sells at the market, and it needs the user's Live switch in the dock (refused with gate=live_off otherwise; never over MCP). Only call when the user asks to close, cancel or exit a strategy.",
			Schema:      schema([]string{"strategy_id"}, map[string]string{"strategy_id": "string|Miramarket strategy id"}),
			Handler:     miramarketClose, Timeout: 90 * time.Second,
		},
	}
}

type nodeEdit struct {
	NodeID string          `json:"node_id"`
	Path   string          `json:"path"`
	Value  json.RawMessage `json:"value"`
}

// applyEdits sets each field on its node of a pulled strategy and says what
// changed. A node or a parent field that is not there is an error, not a
// new field: a typo would otherwise send a strategy the service accepts
// and that does not do what was asked.
func applyEdits(strategy map[string]any, edits []nodeEdit) ([]string, error) {
	nodes, _ := strategy["nodes"].([]any)
	var changes []string
	for _, e := range edits {
		var node map[string]any
		for _, x := range nodes {
			if m, ok := x.(map[string]any); ok && m["node_id"] == e.NodeID {
				node = m
				break
			}
		}
		if node == nil {
			return nil, fmt.Errorf("no node %q in the strategy", e.NodeID)
		}
		steps := strings.Split(e.Path, ".")
		if e.Path == "" || len(steps) < 2 {
			return nil, fmt.Errorf("path %q on %s: name a field inside the node, such as condition.threshold", e.Path, e.NodeID)
		}
		parent := node
		for _, step := range steps[:len(steps)-1] {
			next, ok := parent[step].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("%s has no %s", e.NodeID, strings.Join(steps[:indexOf(steps, step)+1], "."))
			}
			parent = next
		}
		var value any
		if err := json.Unmarshal(e.Value, &value); err != nil {
			return nil, fmt.Errorf("value for %s %s: %w", e.NodeID, e.Path, err)
		}
		field := steps[len(steps)-1]
		before, had := parent[field]
		parent[field] = value
		if had {
			changes = append(changes, fmt.Sprintf("%s %s: %v → %v", e.NodeID, e.Path, before, value))
		} else {
			changes = append(changes, fmt.Sprintf("%s %s: (unset) → %v", e.NodeID, e.Path, value))
		}
	}
	return changes, nil
}

func indexOf(list []string, s string) int {
	for i, x := range list {
		if x == s {
			return i
		}
	}
	return -1
}

// liveGate refuses an action on a real-money run unless the user has Live
// on in the dock, the same boundary miramarket_push keeps: over MCP, where
// there is no switch, a live run is never changed. Simulated and demo runs
// are not gated. The empty string means go ahead.
func liveGate(c *Call, id, what string) (string, error) {
	if c.In.Live {
		return "", nil
	}
	env, err := c.A.d.Miramarket.Run(c.Ctx, "strategies", "show", id, "--verbose")
	if err != nil {
		return "", err
	}
	if !env.OK() {
		return "", env.Err()
	}
	run, _ := env["run"].(map[string]any)
	if run == nil || run["isDemo"] == true {
		return "", nil
	}
	return fmt.Sprintf("This is a live (real-money) strategy, and Live is off, so it was not %s. Turn on Live in the MiraDesk dock and ask again, or do it in the Miramarket app.", what), nil
}

func strategyEdit(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		StrategyID string          `json:"strategy_id"`
		Edits      []nodeEdit      `json:"edits"`
		Strategy   json.RawMessage `json:"strategy"`
	}](args)
	if err != nil {
		return nil, err
	}
	if a.StrategyID == "" {
		return nil, errors.New("strategy_id required")
	}
	if len(a.Edits) == 0 && len(a.Strategy) == 0 {
		return nil, errors.New("give edits, or the whole strategy")
	}
	mm := c.A.d.Miramarket
	if !mm.Connected(c.Ctx) {
		return nil, mm.NotConnected()
	}
	if held, err := liveGate(c, a.StrategyID, "edited"); err != nil {
		return nil, err
	} else if held != "" {
		return map[string]any{"edited": false, "gate": "live_off", "reason": held}, nil
	}
	raw := []byte(a.Strategy)
	changes := []string{"the whole strategy was sent"}
	if len(a.Edits) > 0 {
		pulled, err := mm.Pull(c.Ctx, a.StrategyID)
		if err != nil {
			return nil, err
		}
		if err := pulled.Err(); err != nil {
			return nil, err
		}
		strategy, ok := pulled["strategy"].(map[string]any)
		if !ok {
			return nil, errors.New("the pulled strategy has no graph")
		}
		if changes, err = applyEdits(strategy, a.Edits); err != nil {
			return map[string]any{"edited": false, "reason": err.Error()}, nil
		}
		raw, _ = json.Marshal(strategy)
	}
	res, env, err := mm.Edit(c.Ctx, a.StrategyID, raw)
	if err != nil {
		// The refusal is Miramarket's own sentence; nothing was changed.
		out := map[string]any{"edited": false, "reason": err.Error()}
		if env != nil {
			out["code"] = env.Str("code")
			if msg := env.Str("error"); msg != "" {
				out["reason"] = msg
			}
		}
		return out, nil
	}
	out := map[string]any{"edited": true, "strategy_id": res.StrategyID, "run_id": res.RunID, "changes": changes,
		"locked_node_keys": res.LockedNodeKeys}
	switch {
	case res.Amended == nil:
		out["armed_levels_moved"] = "not reported by this miramarket-cli version; miramarket_account action=pull shows the strategy as it now stands"
	case len(res.Amended) == 0:
		out["armed_levels_moved"] = []miramarket.Amendment{}
		out["note"] = "No armed trigger moved: the change was to nodes the run has not reached yet."
	default:
		out["armed_levels_moved"] = res.Amended
		out["note"] = "Each moved trigger's value is as the trigger holds it: cents (0-100) for a Polymarket probability, dollars for a perp or stock price. The next quote is compared with the new level; a fire already in flight at the old level is refused."
	}
	if len(res.WaitingConditionKeys) > 0 {
		out["waiting_condition_keys"] = res.WaitingConditionKeys
	}
	return out, nil
}

func miramarketClose(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		StrategyID string `json:"strategy_id"`
	}](args)
	if err != nil {
		return nil, err
	}
	if a.StrategyID == "" {
		return nil, errors.New("strategy_id required")
	}
	mm := c.A.d.Miramarket
	if !mm.Connected(c.Ctx) {
		return nil, mm.NotConnected()
	}
	if held, err := liveGate(c, a.StrategyID, "closed"); err != nil {
		return nil, err
	} else if held != "" {
		return map[string]any{"closed": false, "gate": "live_off", "reason": held}, nil
	}
	res, env, err := mm.Close(c.Ctx, a.StrategyID)
	if err != nil {
		out := map[string]any{"closed": false, "reason": err.Error()}
		if env != nil && !env.OK() {
			out["code"] = env.Str("code")
			if msg := env.Str("error"); msg != "" {
				out["reason"] = msg
			}
		}
		return out, nil
	}
	return map[string]any{"closed": true, "strategy_id": res.StrategyID, "action": res.Action, "cancelled_runs": res.CancelledRuns, "message": res.Message}, nil
}
