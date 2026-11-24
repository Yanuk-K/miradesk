package thesis

import (
	"fmt"

	"github.com/Yanuk-K/miradesk/internal/viz"
)

// Views shared by the agent tools and the dashboard widgets.

// Chart is the samples dot plot with the market, blind median and blend
// as reference lines (in the legend, so close values stay readable).
func Chart(t *Thesis) (*viz.Figure, []map[string]any, error) {
	var rows []map[string]any
	for _, s := range t.Samples {
		if s.Err == "" {
			rows = append(rows, map[string]any{"sample": s.Model + " · " + s.View, "p_yes": s.P, "market": t.PMarket, "blind": t.PBlind, "blend": t.PBlend})
		}
	}
	if len(rows) == 0 {
		return nil, nil, fmt.Errorf("no samples")
	}
	res, err := viz.Compile(viz.Spec{Type: "line", Data: rows, X: "sample", YTitle: "P(YES)", Series: []viz.Series{
		{Y: "p_yes", Name: "blind forecasts", Type: "markers"},
		{Y: "market", Name: fmt.Sprintf("market %.2f", t.PMarket)},
		{Y: "blind", Name: fmt.Sprintf("blind median %.2f", t.PBlind)},
		{Y: "blend", Name: fmt.Sprintf("blend %.2f", t.PBlend)},
	}}, nil)
	if err != nil {
		return nil, nil, err
	}
	res.Figure.Layout["yaxis"].(map[string]any)["range"] = []float64{0, 1}
	return res.Figure, rows, nil
}

// Rows is the table view of theses.
func Rows(ts []Thesis) []map[string]any {
	rows := make([]map[string]any, 0, len(ts))
	for _, t := range ts {
		next := ""
		switch {
		case t.Status == StatusResolved && t.Lesson == "":
			next = "Write post-mortem"
		case t.Status == StatusForecast && (t.Side == "YES" || t.Side == "NO"):
			next = "Draft strategy"
		case t.Status == StatusForecast:
			next = "Re-forecast later"
		case t.Status == StatusInvalidated:
			next = "Review invalidation"
		case t.Status == StatusDrafted:
			next = "Backtest / post draft"
		}
		row := map[string]any{"id": t.ID, "claim": short(t.Claim, 120), "question": short(t.Question, 90), "status": t.Status, "side": t.Side,
			"p_blind": t.PBlind, "p_llm_raw": t.PLLMRaw, "p_det": t.PDet, "realized_vol": t.Vol, "vol_source": t.VolSource, "vol_note": t.VolNote, "barrier_kind": t.BarrierKind, "anchor": t.Anchor, "clamped": t.Clamped,
			"p_market": t.PMarket, "spread": t.Spread, "p_blend": t.PBlend, "edge": t.Edge, "edge_cents": t.EdgeCents, "edge_roi": t.EdgeROI,
			"kelly_pct": round(t.Kelly*100, 2), "size_usd": t.SizeUSD,
			"days_left": t.DaysLeft, "flags": len(t.Flags), "strategy": t.StrategyID, "forecast_at": t.ForecastAt, "next": next}
		if t.Scores != nil {
			row["outcome"], row["brier_blend"], row["brier_market"] = t.Scores.Outcome, t.Scores.BrierBlend, t.Scores.BrierMarket
		}
		rows = append(rows, row)
	}
	return rows
}

// CalibrationChart is the reliability diagram: observed hit rate against the
// mean forecast per bucket, with the diagonal for perfect calibration.
func CalibrationChart(cal Calibration) (*viz.Figure, []map[string]any) {
	if len(cal.Buckets) == 0 {
		return nil, nil
	}
	var rows []map[string]any
	for _, b := range cal.Buckets {
		rows = append(rows, map[string]any{"forecast": b.MeanBlind, "blind": b.HitRate, "n": b.N, "bucket": b.Range})
	}
	rows = append(rows, map[string]any{"forecast": 0.0, "perfect": 0.0}, map[string]any{"forecast": 1.0, "perfect": 1.0})
	res, err := viz.Compile(viz.Spec{Type: "scatter", Data: rows, X: "forecast", Series: []viz.Series{{Y: "blind", Name: "hit rate (blind forecast)", Type: "markers"},
		{Y: "perfect", Name: "perfectly calibrated", Type: "line"}}, YTitle: "observed frequency",
		Title: fmt.Sprintf("Brier: blind %.3f · market %.3f · blend %.3f (%d resolved)", cal.BrierBlind, cal.BrierMarket, cal.BrierBlend, cal.Resolved)}, nil)
	if err != nil {
		return nil, nil
	}
	return res.Figure, rows
}
