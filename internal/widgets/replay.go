package widgets

import (
	"context"
	"fmt"
	"strings"

	"github.com/Yanuk-K/miradesk/internal/replay"
)

// Replay vs live and execution calibration (see internal/replay and
// runs.Calibration).

func (s *Server) replayDefs() []*Def {
	pick := Param{Name: "mm_strategy", Value: "", Label: "Strategy", Type: "endpoint", OptionsEndpt: "widgets/options/runs"}
	return []*Def{
		{ID: "mm_run_replay", Name: "Replay vs Live", Description: "The run's strategy backtested over the exact run window at market prices, diffed per node against the live fills: fired in both / live only / replay only, Δtime, Δfill, and the PnL gap split into execution and logic.",
			Category: "Miramarket", SubCategory: "Runs", Type: "markdown", Endpoint: "widgets/runs/replay", GridData: grid(20, 22), Source: []string{"miramarket-cli", "Polymarket", "Hyperliquid"},
			Params: []Param{pick}, handler: s.runReplay},
		{ID: "mm_exec_calibration", Name: "Execution Calibration", Description: "Slippage of your live fills against the price when each order was decided, and the fee rate you pay, per venue. Backtests default to these.",
			Category: "Miramarket", SubCategory: "Runs", Type: "table", Endpoint: "widgets/runs/calibration", GridData: grid(20, 8), Source: []string{"miramarket-cli", "Polymarket", "Hyperliquid"},
			Data: cols(col("venue", "Venue", "text"), col("fills", "Fills", "number"), col("median_slippage_bps", "Median slip bps", "number"),
				col("p75_slippage_bps", "p75 bps", "number"), col("mean_slippage_bps", "Mean bps", "number"), col("fee_pct_per_side", "Fee % / side", "number"),
				col("fee_legs", "Fee legs", "number"), col("median_latency_s", "Latency s", "number")),
			Refetch: 600000, handler: s.execCalibration},
	}
}

func (s *Server) runReplay(ctx context.Context, q query) (any, error) {
	a, err := s.runAnalysis(ctx, q)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return "No runs with fills yet.", nil
	}
	res, err := replay.ForRun(ctx, s.Runs, s.Store, s.M, a.StrategyID, false)
	if err != nil {
		return fmt.Sprintf("## %s\nReplay unavailable: %s", a.Name, err), nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## Replay vs live: %s\n`%s` · %s · %s → %s\n\n", res.Name, res.StrategyID, res.Mode, res.Start, res.End)
	fmt.Fprintf(&b, "| Live PnL | Replay PnL | Gap | Execution | Logic |\n|---|---|---|---|---|\n| %s | %s | **%s** | %s | %s |\n\n",
		signedMoney(res.LivePnL), signedMoney(res.ReplayPnL), signedMoney(res.GapUSD), signedMoney(res.ExecutionUSD), signedMoney(res.LogicUSD))
	for _, f := range res.Findings {
		b.WriteString("- " + f + "\n")
	}
	icon := map[string]string{"both": "✅ both", "live_only": "🟠 live only", "replay_only": "🔵 replay only", "neither": "· neither"}
	b.WriteString("\n### Nodes\n| Node | What | Fired | Live at | Replay at | Δt s | Live fill | Replay fill | Δfill bps |\n|---|---|---|---|---|---|---|---|---|\n")
	for _, n := range res.Nodes {
		dt, df := "", ""
		if n.DeltaS != nil {
			dt = fmt.Sprintf("%+.0f", *n.DeltaS)
		}
		if n.FillBps != nil {
			df = fmt.Sprintf("%+.0f", *n.FillBps)
		}
		what := strings.ReplaceAll(n.What, "|", "/")
		if n.Note != "" {
			what += " <small>(" + n.Note + ")</small>"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s | %s | %s | %s | %s |\n", short(n.Node, 22), what, icon[n.Status], hhmm(n.LiveAt), hhmm(n.ReplayAt), dt,
			num(n.LiveFill), num(n.ReplayFill), df)
	}
	if len(res.Legs) > 0 {
		b.WriteString("\n### Legs\n| Leg | Live PnL | Replay PnL | Δ | Entry live / replay | Exit live / replay |\n|---|---|---|---|---|---|\n")
		for _, l := range res.Legs {
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s / %s | %s / %s |\n", strings.ReplaceAll(short(l.Leg, 48), "|", "/"), signedMoney(l.LivePnL), signedMoney(l.ReplayPnL),
				signedMoney(l.DeltaUSD), num(l.LiveEntry), num(l.ReplayEntry), num(l.LiveExit), num(l.ReplayExit))
		}
	}
	if len(res.Notes) > 0 {
		b.WriteString("\n<details><summary>Replay notes</summary>\n\n")
		for _, n := range res.Notes {
			b.WriteString("- " + n + "\n")
		}
		b.WriteString("\n</details>\n")
	}
	return b.String(), nil
}

func hhmm(ts string) string {
	if len(ts) >= 19 {
		return ts[5:19]
	}
	return ts
}

func num(v float64) string {
	if v == 0 {
		return "—"
	}
	return fmt.Sprintf("%.4g", v)
}

func (s *Server) execCalibration(ctx context.Context, q query) (any, error) {
	if s.Runs == nil {
		return nil, fmt.Errorf("calibration needs miramarket-cli")
	}
	cal, err := s.Runs.Calibration(ctx, s.M, false)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, v := range cal.Venues {
		out = append(out, map[string]any{"venue": v.Venue, "fills": v.Fills, "median_slippage_bps": v.MedianBps, "p75_slippage_bps": v.P75Bps,
			"mean_slippage_bps": v.MeanBps, "fee_pct_per_side": r2(v.FeeRate * 100), "fee_legs": v.FeeLegs, "median_latency_s": v.MedianLatencyS})
	}
	return out, nil
}
