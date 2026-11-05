package widgets

import (
	"context"
	"fmt"
	"sort"

	"github.com/Yanuk-K/miradesk/internal/runs"
	"github.com/Yanuk-K/miradesk/internal/viz"
)

// Run metrics, phase 2: trading quality across runs and per-leg excursions
// (see runs.Quality and runs.Stats).

func (s *Server) qualityDefs() []*Def {
	// Default to all: a demo-only account (this one) had a settled loss and the
	// widget still read "0 resolved legs", which contradicted the track record.
	mode := Param{Name: "mode", Value: "all", Label: "Mode", Type: "text", Options: opts("All=all", "Live=live", "Demo=demo")}
	pick := Param{Name: "mm_strategy", Value: "", Label: "Strategy", Type: "endpoint", OptionsEndpt: "widgets/options/runs"}
	src := []string{"miramarket-cli", "Polymarket", "Hyperliquid"}
	return []*Def{
		{ID: "mm_run_quality", Name: "Trading Quality", Description: "Brier score and realized edge of your entries on resolved Polymarket legs, closing-line value, average adverse/favourable excursion, perp funding, and Sharpe/Sortino once there are 30 daily points.",
			Category: "Miramarket", SubCategory: "Runs", Type: "metric", Endpoint: "widgets/runs/quality", GridData: grid(40, 5), Source: src,
			Params: []Param{mode}, Refetch: 300000, handler: s.runQuality},
		{ID: "mm_run_reliability", Name: "Entry Reliability", Description: "Resolved Polymarket legs bucketed by entry price: how often each bucket won vs the price paid. Above the diagonal = the market underpriced your picks.",
			Category: "Miramarket", SubCategory: "Runs", Type: "chart", Endpoint: "widgets/runs/reliability", GridData: grid(16, 12), Source: src,
			Params: []Param{mode}, Refetch: 300000, handler: s.runReliability},
		{ID: "mm_run_legs", Name: "Leg Excursions", Description: "Per leg of a run: worst and best move while held (MAE/MFE), closing-line value, perp funding and distance to liquidation.",
			Category: "Miramarket", SubCategory: "Runs", Type: "table", Endpoint: "widgets/runs/legs", GridData: grid(24, 10), Source: src,
			Params: []Param{pick},
			Data: cols(col("leg", "Leg", "text", "width", 260), col("side", "Side", "text"), col("entry", "Entry", "number"),
				col("mae_pct", "MAE %", "number", "renderFn", "greenRed"), col("mfe_pct", "MFE %", "number", "renderFn", "greenRed"),
				col("closing_price", "Close", "number"), col("clv_pts", "CLV pts", "number", "renderFn", "greenRed"), col("closing_kind", "Close is", "text"),
				col("funding_usd", "Funding $", "number", "renderFn", "greenRed"), col("liq_distance_at_entry_pct", "Liq dist %", "number"),
				col("closest_to_liq_pct", "Closest %", "number"), col("hold", "Held", "text"), col("note", "Note", "text")),
			handler: s.runLegs},
	}
}

func (s *Server) runExtras() runs.Extras {
	if s.Account != nil {
		return s.Runs.Extras(s.Account.Funding)
	}
	return s.Runs.Extras(nil)
}

func (s *Server) quality(ctx context.Context, q query) (*runs.Quality, error) {
	if s.Runs == nil {
		return nil, fmt.Errorf("run metrics need miramarket-cli")
	}
	return s.Runs.Quality(ctx, s.M, q.s("mode", "all"), s.runExtras(), 6)
}

func (s *Server) runQuality(ctx context.Context, q query) (any, error) {
	qq, err := s.quality(ctx, q)
	if err != nil {
		return nil, err
	}
	f := func(p *float64, format string) string {
		if p == nil {
			return "—"
		}
		return fmt.Sprintf(format, *p)
	}
	out := []map[string]any{
		{"label": fmt.Sprintf("Brier (%d resolved legs)", qq.ResolvedLegs), "value": f(qq.Brier, "%.3f"), "delta": f(qq.EdgePts, "%+.1f pts edge")},
		{"label": fmt.Sprintf("Closing-line value (%d legs)", qq.CLVLegs), "value": f(qq.AvgCLVPts, "%+.2f pts"), "delta": f(qq.BeatClosePct, "%.0f%% beat the close")},
		{"label": "Avg MAE / MFE", "value": f(qq.AvgMAEPct, "%.1f%%") + " / " + f(qq.AvgMFEPct, "%+.1f%%")},
		{"label": "Perp funding", "value": f(qq.FundingUSD, "%+.3f USD")},
	}
	if qq.Sharpe != nil {
		out = append(out, map[string]any{"label": fmt.Sprintf("Sharpe / Sortino (%d days)", qq.DailyPoints), "value": f(qq.Sharpe, "%.2f") + " / " + f(qq.Sortino, "%.2f")})
	} else {
		out = append(out, map[string]any{"label": "Sharpe / Sortino", "value": fmt.Sprintf("needs 30 days (have %d)", qq.DailyPoints)})
	}
	if qq.Pending > 0 {
		out = append(out, map[string]any{"label": "Measuring runs", "value": fmt.Sprintf("%d done, %d to go", qq.Measured, qq.Pending)})
	}
	return out, nil
}

func (s *Server) runReliability(ctx context.Context, q query) (any, error) {
	qq, err := s.quality(ctx, q)
	if err != nil {
		return nil, err
	}
	if len(qq.Reliability) == 0 {
		return emptyFig(q.theme, "No resolved Polymarket legs yet"), nil
	}
	var rows []map[string]any
	for _, b := range qq.Reliability {
		rows = append(rows, map[string]any{"avg_entry": b.AvgEntry, "win_rate": b.WinRate, "priced_in": b.AvgEntry, "legs": b.N, "bucket": b.Range})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i]["avg_entry"].(float64) < rows[j]["avg_entry"].(float64) })
	sp := viz.Spec{Type: "line", Data: rows, X: "avg_entry", YTitle: "win rate (x: average entry price)",
		Series: []viz.Series{{Y: "win_rate", Name: "win rate", Type: "markers"}, {Y: "priced_in", Name: "priced in", Type: "line"}}}
	res, err := viz.Compile(sp, nil)
	if err != nil {
		return nil, err
	}
	return res.Figure, nil
}

func (s *Server) runLegs(ctx context.Context, q query) (any, error) {
	a, err := s.runAnalysis(ctx, q)
	if err != nil || a == nil {
		return []map[string]any{}, err
	}
	rs, err := s.Runs.Stats(ctx, s.M, a, s.runExtras())
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, l := range rs.Legs {
		row := map[string]any{"leg": l.Leg, "side": l.Side, "entry": l.Entry, "closing_price": l.Close, "closing_kind": l.CloseKind,
			"hold": l.HoldFrom + " → " + l.HoldTo[11:], "note": l.Note}
		for k, p := range map[string]*float64{"mae_pct": l.MAEPct, "mfe_pct": l.MFEPct, "clv_pts": l.CLVPts, "funding_usd": l.FundingUSD,
			"liq_distance_at_entry_pct": l.LiqDistPct, "closest_to_liq_pct": l.MinLiqDistPct} {
			if p != nil {
				row[k] = *p
			}
		}
		out = append(out, row)
	}
	return out, nil
}
