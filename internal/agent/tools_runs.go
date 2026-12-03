package agent

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/Yanuk-K/miradesk/internal/protocol"
	"github.com/Yanuk-K/miradesk/internal/replay"
	"github.com/Yanuk-K/miradesk/internal/runs"
	"github.com/Yanuk-K/miradesk/internal/viz"
)

func runTools() []*Tool {
	return []*Tool{{
		Name: "strategy_runs", Label: "Analysing Miramarket runs",
		Description: "Analyse strategies that already ran on the user's Miramarket account (live or demo). action=summary: track record across runs (PnL, win rate, profit factor, fees, failure causes, by venue/mode/source) plus a cumulative PnL chart and a runs table. action=analyze: one run in depth (strategy id or name): PnL per leg from fills and settlements, fees and their share of the result, timing, failure cause, fills table, a price chart with the fills marked, and findings. action=replay: pull the graph that ran and backtest the run's exact window at market prices with the account's real fee rate, then diff per node (fired in both / live only / replay only, Δtime, Δfill) and split the PnL gap into execution (fills) and logic (what fired). action=calibration: slippage of the account's live fills vs the price at intent, per venue, plus observed fee rates; strategy_backtest uses these by default. action=quality: Brier score and realized edge of entries on resolved Polymarket legs with a reliability table, closing-line value, average MAE/MFE, perp funding paid, and Sharpe/Sortino (only with ≥30 daily points). analyze also returns per-leg MAE/MFE, CLV, funding and liquidation distance.",
		Schema: schema([]string{"action"}, map[string]string{
			"action":      "string(summary,analyze,replay,calibration,quality)|",
			"strategy_id": "string|Miramarket strategy id, run id or part of its name (analyze, replay)",
			"mode":        "string(live,demo,all)|Filter for summary (default all) and quality (default live)",
			"refresh":     "boolean|Re-list strategies from the CLI now (summary); recompute (replay, calibration)",
		}),
		Handler: strategyRuns, Timeout: 150 * time.Second, MaxChars: 16000,
	}}
}

func strategyRuns(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Action     string `json:"action"`
		StrategyID string `json:"strategy_id"`
		Mode       string `json:"mode"`
		Refresh    bool   `json:"refresh"`
	}](args)
	if err != nil {
		return nil, err
	}
	b := c.A.d.Runs
	if b == nil {
		return nil, fmt.Errorf("run analysis is not configured")
	}
	if err := c.A.d.Miramarket.Available(); err != nil {
		return nil, err
	}
	switch a.Action {
	case "summary":
		rows, prog, err := b.Rows(c.Ctx, a.Refresh)
		if err != nil {
			return nil, err
		}
		// A first sync walks every strategy (≈1.5 s each); wait a little so
		// small accounts come back complete.
		for wait := 0; prog.Syncing && wait < 40; wait++ {
			select {
			case <-c.Ctx.Done():
				return nil, c.Ctx.Err()
			case <-time.After(2 * time.Second):
			}
			if rows, prog, err = b.Rows(c.Ctx, false); err != nil {
				return nil, err
			}
		}
		rows = runs.Filter(rows, a.Mode)
		// A book that was reset measures from its own start: what ran before it
		// is history, and counting it would keep a record nobody believes in.
		since := b.ResetAt(c.Ctx)
		// Demo principals are paper money (often $1000s): never add them to live.
		recs := map[string]runs.Record{}
		if a.Mode == "live" || a.Mode == "demo" {
			recs[a.Mode] = runs.SummarizeSince(rows, since)
		} else {
			recs["live"], recs["demo"] = runs.SummarizeSince(runs.Filter(rows, "live"), since), runs.SummarizeSince(runs.Filter(rows, "demo"), since)
		}
		table := make([]map[string]any, 0, len(rows))
		for _, r := range rows {
			table = append(table, map[string]any{"name": r.Name, "strategy_id": r.StrategyID, "mode": r.Mode, "status": r.RunStatus, "ended": r.EndedAt,
				"principal_usd": r.PrincipalUSD, "pnl_gross_usd": r.PnLUSD, "pnl_net_usd": r.PnLNetUSD, "return_pct": r.ReturnPct,
				"fees_usd": r.FeesUSD, "modelled_fees_usd": r.ModelledFeesUSD, "fee_source": r.FeeSource, "venues": r.Venues,
				"markets": r.Markets, "failure": r.FailureCategory})
		}
		_ = c.Out.Table(c.Name("Miramarket runs"), "Latest run of each strategy", table)
		if cum := runs.Cumulative(rows); len(cum) > 1 {
			if res, err := viz.Compile(runs.CumulativeSpec(cum, a.Mode), nil); err == nil {
				_ = c.Out.Artifact(protocol.Artifact{Type: "chart", Name: c.Name("Cumulative PnL by mode"), Description: "Running total of realized PnL per run end", Content: cum, Figure: res.Figure})
			}
		}
		out := map[string]any{"shown_to_user": true, "records": recs, "sync": prog}
		if prog.Syncing {
			out["note"] = fmt.Sprintf("Still syncing run history (%d/%d); figures cover loaded runs only.", prog.Done, prog.Total)
		}
		return out, nil
	case "analyze":
		if a.StrategyID == "" {
			return nil, fmt.Errorf("analyze needs strategy_id (id, run id or part of the name); use action=summary to list runs")
		}
		an, err := b.Analysis(c.Ctx, a.StrategyID)
		if err != nil {
			return nil, err
		}
		emitRunArtifacts(c, an)
		var legStats any
		if rs, err := b.Stats(c.Ctx, c.A.d.Markets, an, c.runExtras()); err == nil && len(rs.Legs) > 0 {
			legStats = rs.Legs
		}
		return map[string]any{"shown_to_user": true, "analysis": an, "leg_stats": legStats,
			"replay_window": map[string]string{"start": rfc(an.StartedAt), "end": rfc(an.EndedAt)}, "next": "action=replay diffs this run against a backtest of the same window"}, nil
	case "replay":
		if a.StrategyID == "" {
			return nil, fmt.Errorf("replay needs strategy_id (id, run id or part of the name)")
		}
		c.Status("Pulling the strategy and loading the run window")
		res, err := replay.ForRun(c.Ctx, b, c.A.d.Store, c.A.d.Markets, a.StrategyID, a.Refresh)
		if err != nil {
			return nil, err
		}
		emitReplay(c, res)
		return map[string]any{"shown_to_user": true, "replay": res}, nil
	case "quality":
		mode := a.Mode
		if mode == "" {
			// All modes, not live: a demo-only account still has a record, and
			// defaulting to live made the whole quality report read as empty.
			mode = "all"
		}
		c.Status("Measuring runs against price history")
		q, err := b.Quality(c.Ctx, c.A.d.Markets, mode, c.runExtras(), 25)
		if err != nil {
			return nil, err
		}
		if len(q.Reliability) > 0 {
			var rows []map[string]any
			for _, bk := range q.Reliability {
				rows = append(rows, map[string]any{"entry_bucket": bk.Range, "legs": bk.N, "avg_entry": bk.AvgEntry, "win_rate": bk.WinRate, "edge_pts": r((bk.WinRate-bk.AvgEntry)*100, 1)})
			}
			_ = c.Out.Table(c.Name("Entry reliability ("+mode+")"), "Resolved Polymarket legs by entry price: win rate vs price paid", rows)
		}
		legs := q.Legs
		if len(legs) > 25 {
			legs = legs[:25]
		}
		return map[string]any{"shown_to_user": len(q.Reliability) > 0, "quality": q, "recent_legs": legs}, nil
	case "calibration":
		cal, err := b.Calibration(c.Ctx, c.A.d.Markets, a.Refresh)
		if err != nil {
			return nil, err
		}
		if len(cal.Venues) > 0 {
			_ = c.Out.Table(c.Name("Execution calibration"), "Live fills vs the price at intent, and fees paid, per venue", calRows(cal))
		}
		obs := cal.Obs
		if len(obs) > 20 {
			obs = obs[len(obs)-20:]
		}
		return map[string]any{"shown_to_user": len(cal.Venues) > 0, "runs": cal.Runs, "venues": cal.Venues, "recent_fills": obs, "note": cal.Note,
			"used_by": "strategy_backtest and strategy_sweep default to these fees (≥1 measured leg) and median slippage (≥3 fills) unless overridden or calibrated=false"}, nil
	}
	return nil, fmt.Errorf("action must be summary, analyze, replay or calibration")
}

func calRows(cal *runs.Calibration) []map[string]any {
	var rows []map[string]any
	for _, v := range cal.Venues {
		rows = append(rows, map[string]any{"venue": v.Venue, "fills": v.Fills, "median_slippage_bps": v.MedianBps, "p75_slippage_bps": v.P75Bps,
			"mean_slippage_bps": v.MeanBps, "median_latency_s": v.MedianLatencyS, "fee_pct_per_side": r(v.FeeRate*100, 3), "fee_legs": v.FeeLegs})
	}
	return rows
}

func emitReplay(c *Call, res *replay.Result) {
	title := short(res.Name, 36)
	var nodes []map[string]any
	for _, n := range res.Nodes {
		row := map[string]any{"node": short(n.Node, 30), "type": n.Type, "what": n.What, "status": n.Status, "live_at": n.LiveAt, "replay_at": n.ReplayAt,
			"live_fill": n.LiveFill, "replay_fill": n.ReplayFill, "note": n.Note}
		if n.DeltaS != nil {
			row["delta_s"] = *n.DeltaS
		}
		if n.FillBps != nil {
			row["fill_delta_bps"] = *n.FillBps
		}
		nodes = append(nodes, row)
	}
	desc := fmt.Sprintf("Live %+.4f vs replay %+.4f USD: execution %+.4f, logic %+.4f", res.LivePnL, res.ReplayPnL, res.ExecutionUSD, res.LogicUSD)
	_ = c.Out.Table(c.Name("Replay vs live: "+title), desc, nodes)
	if len(res.Legs) > 0 {
		var legs []map[string]any
		for _, l := range res.Legs {
			legs = append(legs, map[string]any{"leg": l.Leg, "venue": l.Venue, "live_pnl_usd": l.LivePnL, "replay_pnl_usd": l.ReplayPnL, "delta_usd": l.DeltaUSD,
				"live_entry": l.LiveEntry, "replay_entry": l.ReplayEntry, "live_exit": l.LiveExit, "replay_exit": l.ReplayExit})
		}
		_ = c.Out.Table(c.Name("Replay legs: "+title), "PnL per instrument, live vs replay", legs)
	}
	if an, err := c.A.d.Runs.Analysis(c.Ctx, res.StrategyID); err == nil {
		fig, rows := runs.PriceWithFills(c.Ctx, c.A.d.Markets, an, func(token string) []viz.Marker { return replayMarkers(res, token) })
		if fig != nil {
			_ = c.Out.Artifact(protocol.Artifact{Type: "chart", Name: c.Name("Live vs replay fills: " + title), Description: "Live fills (▲▼) and replay fills (◆) on price", Content: rows, Figure: fig})
		}
	}
}

// replayMarkers marks the replay's fills on the leg's token.
func replayMarkers(res *replay.Result, token string) []viz.Marker {
	var out []viz.Marker
	for _, n := range res.Nodes {
		if n.Token != token || n.ReplayFill <= 0 || n.ReplayAt == "" {
			continue
		}
		y := n.ReplayFill
		out = append(out, viz.Marker{X: n.ReplayAt, Y: &y, Kind: "event", Label: "replay: " + n.What})
	}
	return out
}

func rfc(s string) string {
	t, err := time.Parse("2006-01-02 15:04:05", s)
	if err != nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func emitRunArtifacts(c *Call, an *runs.Analysis) {
	title := short(an.Name, 40)
	if len(an.Legs) > 0 {
		legs := make([]map[string]any, 0, len(an.Legs))
		attrib := []map[string]any{}
		for _, l := range an.Legs {
			legs = append(legs, map[string]any{"leg": l.Label, "venue": l.Venue, "bought_usd": l.BoughtUSD, "sold_usd": l.SoldUSD, "settled_usd": l.SettledUSD,
				"fees_usd": l.FeesUSD, "modelled_fees_usd": l.ModelledFeesUSD, "open_usd": l.OpenValue, "pnl_gross_usd": r(l.PnLUSD, 4), "pnl_net_usd": r(l.PnLNetUSD, 4),
				"return_pct": l.ReturnPct, "avg_entry": l.EntryPrice, "avg_exit": l.ExitPrice, "exit": l.Exit, "hold_min": l.HoldMinutes})
			attrib = append(attrib, map[string]any{"item": short(l.Label, 30), "usd": r(l.PnLUSD+l.FeesUSD, 4)})
		}
		_ = c.Out.Table(c.Name("Legs: "+title), "PnL per instrument from fills and settlements", legs)
		if an.FeesUSD > 0 {
			attrib = append(attrib, map[string]any{"item": "fees", "usd": -an.FeesUSD})
		}
		if res, err := viz.Compile(viz.Spec{Title: "PnL attribution (USD)", Type: "waterfall", Data: attrib, X: "item", Y: []string{"usd"}}, nil); err == nil {
			_ = c.Out.Artifact(protocol.Artifact{Type: "chart", Name: c.Name("Attribution: " + title), Description: "Price PnL per leg, then fees", Content: attrib, Figure: res.Figure})
		}
	}
	if len(an.Trades) > 0 {
		rows := make([]map[string]any, 0, len(an.Trades))
		for _, t := range an.Trades {
			rows = append(rows, map[string]any{"time": t.At, "leg": t.Leg, "side": t.Side, "status": t.Status, "price": t.Price, "shares": t.Shares,
				"usd": t.USD, "fee_usd": t.FeeUSD, "fee_modelled": t.FeeModelled, "fee_assumed": t.FeeAssumed, "latency_s": t.LatencyS, "note": t.Note})
		}
		_ = c.Out.Table(c.Name("Fills: "+title), "Executed trades in time order", rows)
	}
	if fig, rows := runs.PriceWithFills(c.Ctx, c.A.d.Markets, an); fig != nil {
		name := c.Name("Fills on price: " + title)
		art := protocol.Artifact{Type: "chart", Name: name, Description: "Price around the run with buys and sells marked", Content: rows, Figure: fig}
		_ = c.Out.Artifact(art)
	}
}

func (c *Call) runExtras() runs.Extras {
	if c.A.d.Account != nil {
		return c.A.d.Runs.Extras(c.A.d.Account.Funding)
	}
	return c.A.d.Runs.Extras(nil)
}
