package widgets

import (
	"context"
	"fmt"
	"strings"

	"github.com/Yanuk-K/miradesk/internal/thesis"
)

// Widgets over tracked theses (see internal/thesis).

func (s *Server) thesisDefs() []*Def {
	pick := Param{Name: "thesis_id", Value: "", Label: "Thesis", Type: "endpoint", OptionsEndpt: "widgets/options/theses"}
	status := Param{Name: "status", Value: "open", Label: "Show", Type: "text", Options: opts("Open=open", "All=all", "Resolved=resolved", "Killed=killed")}
	return []*Def{
		{ID: "mm_thesis_record", Name: "Forecast Record", Description: "Open and resolved theses, and how the blind, market and blended forecasts score (Brier) once markets resolve.",
			Category: "Miramarket", SubCategory: "Theses", Type: "metric", Endpoint: "widgets/theses/record", GridData: grid(40, 5), Refetch: 120000, handler: s.thesisRecord},
		{ID: "mm_theses", Name: "Theses", Description: "Tracked theses: status, side, blind / market / blended probability, edge after fees, Kelly size and the next step. Click a claim to review it.",
			Category: "Miramarket", SubCategory: "Theses", Type: "table", Endpoint: "widgets/theses", GridData: grid(40, 12),
			Params: []Param{status, groupParam("thesis_id", "")},
			Data: cols(col("claim", "Claim", "text", append([]any{"pinned", "left", "width", 300}, sendToAgent("Review thesis {id} ({question}): check what changed since the forecast, re-forecast if it's stale, and tell me whether to draft, hold or kill it.")...)...),
				col("status", "Status", "text"), col("side", "Side", "text"), col("p_blind", "Blind", "number"), col("p_market", "Market", "number"),
				col("p_blend", "Blend", "number"), col("edge", "Edge", "number", "renderFn", "greenRed"), col("kelly_pct", "¼ Kelly %", "number"),
				col("size_usd", "Size $", "number"), col("days_left", "Days left", "number"), col("flags", "Flags", "number"),
				col("next", "Next", "text", sendToAgent("For thesis {id}: {next}. Use its suggested spec and thesis_id if drafting, backtest it, and show me before posting anything.")...),
				col("id", "ID", "text", groupBy("thesis_id", "id")...)),
			Refetch: 60000, handler: s.thesesTable},
		{ID: "mm_thesis", Name: "Thesis Card", Description: "One thesis: claim, resolution, forecasts, edge and sizing, evidence, invalidations with their strategy exits, catalysts, notes and scores.",
			Category: "Miramarket", SubCategory: "Theses", Type: "markdown", Endpoint: "widgets/thesis", GridData: grid(20, 26),
			Params: []Param{pick}, Refetch: 60000, handler: s.thesisCard},
		{ID: "mm_thesis_chart", Name: "Thesis Forecasts", Description: "Dot plot of the blind forecasts against the market price, the blind median and the blend.",
			Category: "Miramarket", SubCategory: "Theses", Type: "chart", Endpoint: "widgets/thesis/chart", GridData: grid(20, 12),
			Params: []Param{pick}, Refetch: 60000, handler: s.thesisChart},
		{ID: "mm_calibration", Name: "Forecast Calibration", Description: "Reliability diagram of resolved theses: how often forecasts in each band came true.",
			Category: "Miramarket", SubCategory: "Theses", Type: "chart", Endpoint: "widgets/theses/calibration", GridData: grid(20, 12), Refetch: 300000, handler: s.calibration},
	}
}

func (s *Server) theses(ctx context.Context, status string) ([]thesis.Thesis, error) {
	if s.Theses == nil {
		return nil, fmt.Errorf("theses are not configured")
	}
	var st []string
	switch status {
	case "", "all":
	case "open":
		st = thesis.Open
	default:
		st = []string{status}
	}
	return s.Theses.List(ctx, st, 300)
}

func (s *Server) thesisRecord(ctx context.Context, q query) (any, error) {
	all, err := s.theses(ctx, "all")
	if err != nil {
		return nil, err
	}
	open, edge := 0, 0
	for _, t := range all {
		if contains(thesis.Open, t.Status) {
			open++
			if t.Side == "YES" || t.Side == "NO" {
				edge++
			}
		}
	}
	cal := thesis.Calibrate(all)
	out := []map[string]any{
		{"label": "Open theses", "value": fmt.Sprint(open)},
		{"label": "With an edge", "value": fmt.Sprint(edge)},
		{"label": "Resolved", "value": fmt.Sprint(cal.Resolved)},
	}
	if cal.Resolved > 0 {
		skill := fmt.Sprintf("%+.1f%%", cal.SkillBlend*100)
		out = append(out,
			map[string]any{"label": "Brier blind", "value": fmt.Sprintf("%.3f", cal.BrierBlind)},
			map[string]any{"label": "Brier market", "value": fmt.Sprintf("%.3f", cal.BrierMarket)},
			map[string]any{"label": "Brier blend", "value": fmt.Sprintf("%.3f", cal.BrierBlend), "delta": skill})
		if cal.Traded > 0 {
			out = append(out, map[string]any{"label": "Calls right", "value": fmt.Sprintf("%.0f%% of %d", cal.WinRatePct, cal.Traded)})
		}
	}
	if cal.Resolved < 30 {
		out = append(out, map[string]any{"label": "Calibration", "value": fmt.Sprintf("%d/30 resolved", cal.Resolved)})
	}
	return out, nil
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func (s *Server) thesesTable(ctx context.Context, q query) (any, error) {
	ts, err := s.theses(ctx, q.s("status", "open"))
	if err != nil {
		return nil, err
	}
	return thesis.Rows(ts), nil
}

func (s *Server) pickThesis(ctx context.Context, q query) (*thesis.Thesis, error) {
	if s.Theses == nil {
		return nil, fmt.Errorf("theses are not configured")
	}
	if id := q.s("thesis_id", ""); id != "" {
		return s.Theses.Get(ctx, id)
	}
	ts, err := s.Theses.List(ctx, nil, 1)
	if err != nil || len(ts) == 0 {
		return nil, err
	}
	return &ts[0], nil
}

func (s *Server) thesisCard(ctx context.Context, q query) (any, error) {
	t, err := s.pickThesis(ctx, q)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return "No theses yet. Ask the agent to forecast a Polymarket market (thesis_forecast) and it will appear here.", nil
	}
	return ThesisMarkdown(t), nil
}

// stages draws the thesis's progress through the pipeline.
func stages(t *thesis.Thesis) string {
	steps := []string{"forecast", "drafted", "live", "resolved"}
	at := map[string]int{thesis.StatusForecast: 0, thesis.StatusInvalidated: 0, thesis.StatusDrafted: 1, thesis.StatusLive: 2, thesis.StatusResolved: 3, thesis.StatusKilled: -1}[t.Status]
	var b strings.Builder
	for i, s := range steps {
		if i > 0 {
			b.WriteString(" → ")
		}
		switch {
		case i == at:
			b.WriteString("**" + strings.ToUpper(s) + "**")
		case i < at:
			b.WriteString("~~" + s + "~~")
		default:
			b.WriteString(s)
		}
	}
	if t.Status == thesis.StatusKilled || t.Status == thesis.StatusInvalidated {
		b.WriteString(" · **" + strings.ToUpper(t.Status) + "**")
	}
	return b.String()
}

func cell(s string) string { return strings.ReplaceAll(strings.ReplaceAll(s, "|", "/"), "\n", " ") }

// ThesisMarkdown renders the thesis card.
func ThesisMarkdown(t *thesis.Thesis) string {
	var b strings.Builder
	pct := func(v float64) string { return fmt.Sprintf("%.1f%%", v*100) }
	fmt.Fprintf(&b, "## %s\n`%s` · forecast %s UTC · [market](%s)\n\n%s\n\n", t.Claim, t.ID, t.ForecastAt, t.URL, stages(t))
	if t.Claim != t.Question {
		fmt.Fprintf(&b, "**Market:** %s\n\n", t.Question)
	}
	fmt.Fprintf(&b, "| Blind (median of %d) | Market | Blend (%.0f%% model) | Side | Edge after fees | ¼ Kelly | Size |\n|---|---|---|---|---|---|---|\n",
		len(t.Samples), t.BlendWeight*100)
	size := "—"
	if t.SizeUSD > 0 {
		size = fmt.Sprintf("$%.2f", t.SizeUSD)
	}
	fmt.Fprintf(&b, "| %s (IQR %.2f) | %s | **%s** | **%s** | %+.3f (%.1f%% to resolution) | %.1f%% | %s |\n\n",
		pct(t.PBlind), t.IQR, pct(t.PMarket), pct(t.PBlend), t.Side, t.Edge, t.ReturnPct, t.Kelly*100, size)
	if t.Scores != nil {
		fmt.Fprintf(&b, "**Resolved %s.** Brier: blind %.3f · extremized %.3f · market %.3f · blend %.3f", map[bool]string{true: "YES", false: "NO"}[t.Scores.Outcome >= 0.5],
			t.Scores.BrierBlind, t.Scores.BrierExt, t.Scores.BrierMarket, t.Scores.BrierBlend)
		if t.Scores.PnLUSD != nil {
			fmt.Fprintf(&b, " · strategy PnL $%.2f", *t.Scores.PnLUSD)
		}
		b.WriteString("\n\n")
		if t.Lesson != "" {
			b.WriteString("**Lesson:** " + t.Lesson + "\n\n")
		}
	}
	if len(t.Flags) > 0 {
		b.WriteString("**Flags**\n")
		for _, f := range t.Flags {
			b.WriteString("- " + f + "\n")
		}
		b.WriteString("\n")
	}
	r := t.Resolution
	fmt.Fprintf(&b, "### Resolution\n%s  \nSource: %s · deadline %s (%.0f days left)  \nStatus quo: %s\n", r.Criteria, r.Source, r.Deadline, t.DaysLeft, r.StatusQuo)
	for _, e := range r.EdgeCases {
		b.WriteString("- Edge case: " + e + "\n")
	}
	if t.BaseRate != nil {
		fmt.Fprintf(&b, "\nBase rate **%s** (%s)\n", pct(*t.BaseRate), t.ReferenceClass)
	}
	if len(t.Samples) > 0 {
		b.WriteString("\n### Forecasts (price withheld)\n| Model | View | P(YES) | Rationale |\n|---|---|---|---|\n")
		for _, s := range t.Samples {
			p := "error"
			if s.Err == "" {
				p = pct(s.P)
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", s.Model, s.View, p, cell(short(firstNonEmpty(s.Rationale, s.Err), 220)))
		}
	}
	if len(t.Invalidations) > 0 {
		b.WriteString("\n### Invalidations\n| | Kind | What breaks it | Exit |\n|---|---|---|---|\n")
		for _, i := range t.Invalidations {
			mark, exit := "○", "watched"
			switch {
			case i.Triggered != "":
				mark = "⚠ " + i.Triggered
			case i.CoveredBy != "":
				mark = "✓"
			}
			if i.Kind != "news" {
				exit = firstNonEmpty(i.CoveredBy, "**not covered**")
				if t.StrategyID == "" {
					exit = "no strategy yet"
				}
			}
			what := i.Description
			switch i.Kind {
			case "price":
				what += fmt.Sprintf(" (%s %s %s %g)", short(firstNonEmpty(i.Label, i.Market), 50), i.Outcome, i.Op, i.Threshold)
			case "date":
				what += " (" + i.Date + ")"
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", mark, i.Kind, cell(what), exit)
		}
	}
	if t.KillCriteria != "" || len(t.Risks) > 0 {
		b.WriteString("\n### Red team\n")
		if t.KillCriteria != "" {
			b.WriteString("**Kill if:** " + t.KillCriteria + "\n")
		}
		for _, r := range t.Risks {
			b.WriteString("- " + r + "\n")
		}
	}
	if len(t.Catalysts) > 0 {
		b.WriteString("\n### Catalysts\n")
		for _, c := range t.Catalysts {
			done := ""
			if c.Passed {
				done = " (passed)"
			}
			fmt.Fprintf(&b, "- %s: %s%s\n", c.Date, c.Event, done)
		}
	}
	if len(t.Evidence) > 0 {
		b.WriteString("\n### Evidence\n")
		for i, e := range t.Evidence {
			if i == 8 {
				fmt.Fprintf(&b, "- … and %d more\n", len(t.Evidence)-8)
				break
			}
			tag := ""
			if e.BaseRate {
				tag = " · base rate"
			}
			if e.URL != "" {
				fmt.Fprintf(&b, "- [%s](%s) · %s %s%s\n", cell(e.Title), e.URL, e.Source, e.Published, tag)
			} else {
				fmt.Fprintf(&b, "- %s · %s %s%s\n", cell(e.Title), e.Source, e.Published, tag)
			}
		}
	}
	if t.StrategyID != "" {
		fmt.Fprintf(&b, "\n**Strategy:** `%s`", t.StrategyID)
		if t.MiramarketID != "" {
			fmt.Fprintf(&b, " · Miramarket `%s`", t.MiramarketID)
		}
		b.WriteString("\n")
	}
	if len(t.Notes) > 0 {
		b.WriteString("\n### Log\n")
		for i := len(t.Notes) - 1; i >= 0 && i >= len(t.Notes)-8; i-- {
			fmt.Fprintf(&b, "- %s: %s\n", t.Notes[i].At, t.Notes[i].Text)
		}
	}
	return b.String()
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

func (s *Server) thesisChart(ctx context.Context, q query) (any, error) {
	t, err := s.pickThesis(ctx, q)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return emptyFig(q.theme, "No theses yet"), nil
	}
	fig, _, err := thesis.Chart(t)
	if err != nil {
		return emptyFig(q.theme, "No forecast samples"), nil
	}
	return fig, nil
}

func (s *Server) calibration(ctx context.Context, q query) (any, error) {
	all, err := s.theses(ctx, "all")
	if err != nil {
		return nil, err
	}
	cal := thesis.Calibrate(all)
	fig, _ := thesis.CalibrationChart(cal)
	if fig == nil {
		return emptyFig(q.theme, "No resolved theses yet: calibration appears as forecasts resolve"), nil
	}
	return fig, nil
}

func (s *Server) thesisOptions(ctx context.Context) []Option {
	var out []Option
	if s.Theses == nil {
		return out
	}
	ts, err := s.Theses.List(ctx, nil, 200)
	if err != nil {
		return out
	}
	for _, t := range ts {
		out = append(out, Option{Label: fmt.Sprintf("%s · %s %s", short(t.Claim, 50), t.Status, t.Side), Value: t.ID})
	}
	return out
}
