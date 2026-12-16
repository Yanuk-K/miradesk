package agent

import (
	"encoding/json"
	"errors"
)

func traceTools() []*Tool {
	return []*Tool{
		{
			Name: "agent_trace", Label: "Reading decision traces",
			Description: "Read-only view of the agent's own decision traces. Without run_id: list the 20 most recent runs (id, started_at, model, steps, outcome, question). With run_id: that run's spans in order (seq, kind, name, args_hash, args_preview, ok, ms, detail): tool calls, model round-trips and the final outcome.",
			Schema:      schema(nil, map[string]string{"run_id": "string|Run id from the recent runs list (run_…)"}),
			Handler:     agentTrace,
			MaxChars:    30000,
		},
	}
}

func agentTrace(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		RunID string `json:"run_id"`
	}](args)
	if err != nil {
		return nil, err
	}
	st := c.A.d.Store
	if st == nil {
		return nil, errors.New("store unavailable")
	}
	if a.RunID == "" {
		runs, err := st.RecentAgentRuns(c.Ctx, 20)
		if err != nil {
			return nil, err
		}
		return map[string]any{"runs": runs}, nil
	}
	spans, err := st.TraceFor(c.Ctx, a.RunID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"run_id": a.RunID, "spans": spans}, nil
}
