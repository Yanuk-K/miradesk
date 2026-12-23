package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/Yanuk-K/miradesk/internal/account"
	"github.com/Yanuk-K/miradesk/internal/miramarket"
	"github.com/Yanuk-K/miradesk/internal/preflight"
	"github.com/Yanuk-K/miradesk/internal/protocol"
	"github.com/Yanuk-K/miradesk/internal/strategy"
)

// PostGateResult is the verdict of the desk's hard posting gates: the
// underlying exposure rule, the mandatory take-profit check, and the
// class-calibration policy. miramarket_push and the self-host CLI `post`
// path both go through CheckPostGates, so neither can bypass them.
type PostGateResult struct {
	Allowed           bool                    `json:"allowed"`
	Gate              string                  `json:"gate,omitempty"`
	Reason            string                  `json:"reason,omitempty"`
	Exposure          account.PostDecision    `json:"exposure,omitempty"`
	Policy            *account.PolicyDecision `json:"policy,omitempty"`
	Preflight         *preflight.Report       `json:"preflight,omitempty"`
	MissingTakeProfit []string                `json:"-"`
}

// Refusal is the structured tool answer for a refused post.
func (g *PostGateResult) Refusal() map[string]any {
	out := map[string]any{"posted": false, "allowed": false, "gate": g.Gate, "reason": g.Reason}
	switch g.Gate {
	case "exposure":
		out["exposure"] = g.Exposure
	case "take_profit_required", "preflight_failed":
		out["preflight"] = preflightBrief(g.Preflight)
	default:
		if g.Policy != nil {
			out["policy"] = *g.Policy
		}
	}
	return out
}

// gateCall gives the gate code a Call carrying the agent's dependencies and
// context. Posting gates do not emit UI tables.
func (a *Agent) gateCall(ctx context.Context) *Call {
	run := &Run{Ctx: ctx, A: a, Out: &silentPostEmitter{}, In: &Input{}, data: &dataSession{charts: map[string]protocol.Artifact{}}}
	return &Call{Ctx: ctx, Run: run, Out: run.Out, ID: "post", tool: "miramarket_push"}
}

// CheckPostGates runs the hard desk gates in the same order as
// miramarket_push: exposure, pre-flight's mandatory take-profit check, the
// class-calibration policy, and (for demo posts) any remaining pre-flight
// failure. A failure is a refusal before POST.
//
// Demo posts pass EnforceShape to pre-flight and block on ANY preflight.Fail
// (shape, cost, minimum, already_true, closed market, ...), not only a missing
// take-profit. Non-demo posts keep the existing live-draft behaviour: only a
// missing take-profit refuses outright, while other pre-flight failures let
// miramarket_push import a draft instead of starting a live run.
func (a *Agent) CheckPostGates(ctx context.Context, s *strategy.Strategy, labels map[string]string, name string, demo ...bool) *PostGateResult {
	c := a.gateCall(ctx)
	exp, legs := postExposure(c, s, labels)
	g := &PostGateResult{Exposure: exp}
	if !exp.Allowed {
		g.Allowed, g.Gate, g.Reason = false, "exposure", exp.Reason
		return g
	}
	if name == "" {
		name = s.StrategyID
	}
	isDemo := s.IsDemo || len(demo) > 0 && demo[0]
	pre := preflight.Run(ctx, s, name, labels, preflight.Inputs{Markets: a.d.Markets, Fees: c.feeFunc(), EnforceShape: isDemo})
	g.Preflight = pre
	legName := map[string]string{}
	for _, l := range pre.Legs {
		legName[l.Node] = l.Label
	}
	var otherFails []preflight.Check
	for _, chk := range pre.Checks {
		if chk.Level != preflight.Fail {
			continue
		}
		if chk.Code == "no_take_profit" {
			n := legName[chk.Node]
			if n == "" {
				n = chk.Node
			}
			g.MissingTakeProfit = append(g.MissingTakeProfit, n)
			continue
		}
		otherFails = append(otherFails, chk)
	}
	if len(g.MissingTakeProfit) > 0 {
		g.Allowed, g.Gate = false, "take_profit_required"
		g.Reason = "Every directional position needs a take-profit; these legs have none: " + strings.Join(g.MissingTakeProfit, ", ") +
			". Add a take-profit (roi_pct, +20% on perps/stocks and +25% on Polymarket), or set hold_to_resolution on a multi-leg basket that is meant to settle."
		return g
	}
	pol := postPolicy(c, legs)
	g.Policy = &pol
	if !pol.Allowed {
		g.Allowed, g.Gate, g.Reason = false, pol.Gate, pol.Reason
		return g
	}
	if isDemo && len(otherFails) > 0 {
		parts := make([]string, 0, len(otherFails))
		for _, chk := range otherFails {
			n := legName[chk.Node]
			if n == "" {
				n = chk.Node
			}
			part := chk.Code + ": " + chk.Title
			if n != "" {
				part = n + " — " + part
			}
			if strings.TrimSpace(chk.Detail) != "" {
				part += " (" + strings.TrimSpace(chk.Detail) + ")"
			}
			parts = append(parts, part)
		}
		g.Allowed, g.Gate = false, "preflight_failed"
		g.Reason = fmt.Sprintf("Pre-flight failed with %d blocking issue(s): %s", len(otherFails), strings.Join(parts, "; "))
		return g
	}
	g.Allowed = true
	return g
}

// StrategyLabels resolves human labels for a graph's markets (best effort).
func (a *Agent) StrategyLabels(ctx context.Context, s *strategy.Strategy) map[string]string {
	return graphLabels(a.gateCall(ctx), s)
}

// PostGated is the one gated posting path for a raw strategy document, used
// by the self-host `miradesk miramarket post` command. It returns the JSON
// envelope the CLI prints; refusals are ok=false with posted=false and the
// gate that refused them, and never reach POST /v1/strategies.
func (a *Agent) PostGated(ctx context.Context, raw []byte, name string, labels map[string]string, demo, start bool) (miramarket.Envelope, error) {
	s, err := strategy.Parse(raw)
	if err != nil {
		return miramarket.Envelope{"ok": false, "command": "post", "error": err.Error()}, nil
	}
	if name == "" {
		name = s.StrategyID
	}
	if labels == nil {
		labels = a.StrategyLabels(ctx, s)
	}
	g := a.CheckPostGates(ctx, s, labels, name, demo || s.IsDemo)
	if !g.Allowed {
		out := miramarket.Envelope{"ok": false, "command": "post"}
		for k, v := range g.Refusal() {
			out[k] = v
		}
		if g.Preflight != nil {
			out["preflight"] = preflightBrief(g.Preflight)
		}
		return out, nil
	}
	if a.d.Miramarket == nil {
		return miramarket.Envelope{"ok": false, "command": "post", "error": "Miramarket is not configured"}, nil
	}
	res, env, perr := a.d.Miramarket.Post(ctx, raw, name, demo, start)
	if env != nil {
		out := miramarket.Envelope{}
		for k, v := range env {
			out[k] = v
		}
		if perr != nil && out["ok"] == nil {
			out["ok"] = false
		}
		return out, nil
	}
	if perr != nil && (res == nil || res.StrategyID == "") {
		return miramarket.Envelope{"ok": false, "command": "post", "error": perr.Error()}, nil
	}
	out := miramarket.Envelope{"ok": true, "command": "post", "posted": true, "strategyId": res.StrategyID,
		"started": res.Started, "demo": res.Demo, "name": name}
	if res.RunID != "" {
		out["runId"] = res.RunID
	}
	return out, nil
}

// silentPostEmitter satisfies Emitter for the gate helper (no output).
type silentPostEmitter struct{}

func (*silentPostEmitter) Chunk(string) error                             { return nil }
func (*silentPostEmitter) Status(string, string, ...map[string]any) error { return nil }
func (*silentPostEmitter) Table(string, string, []map[string]any) error   { return nil }
func (*silentPostEmitter) Chart(string, string, []map[string]any, protocol.ChartParams) error {
	return nil
}
func (*silentPostEmitter) HTML(string, string, string) error                         { return nil }
func (*silentPostEmitter) Citations([]protocol.Citation) error                       { return nil }
func (*silentPostEmitter) Suggestions([]string) error                                { return nil }
func (*silentPostEmitter) FunctionCall(string, map[string]any, map[string]any) error { return nil }
func (*silentPostEmitter) Artifact(protocol.Artifact) error                          { return nil }
