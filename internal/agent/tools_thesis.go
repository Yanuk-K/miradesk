package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/opps"
	"github.com/Yanuk-K/miradesk/internal/protocol"
	"github.com/Yanuk-K/miradesk/internal/strategy"
	"github.com/Yanuk-K/miradesk/internal/thesis"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

func thesisTools() []*Tool {
	return []*Tool{
		{
			Name: "thesis_forecast", Label: "Forecasting thesis (price withheld)",
			Description: "Turn research on a binary Polymarket market into a tracked thesis. Steps: frame the resolution rules, status quo and base rate; gather news and web evidence with odds scrubbed and prediction-market sites removed; take several blind forecasts (each model with an outside-view and an inside-view prompt, never shown the price); then median → blend with the market price in code (the model alone loses to liquid markets) → edge net of fees → quarter-Kelly size. A red-team pass writes machine-checkable invalidations and catalysts. Saves the thesis, re-forecasts an open thesis on the same market, and returns a suggested strategy spec whose exits cover the invalidations. Takes 30–90 s.",
			Schema: schema(nil, map[string]string{
				"market":         "string|Polymarket market id, slug, URL or description",
				"opportunity_id": "string|Scanner hit this thesis comes from (links them; market defaults to its market)",
				"claim":          "string|The user's thesis in their own words (optional; evaluated, not assumed)",
				"days":           "integer|Evidence lookback in days (default 14)",
				"rounds":         "integer|Samples per model and view (default 1 → 4 samples; 2 for important calls)",
				"bankroll_usd":   "number|Bankroll for quarter-Kelly sizing (default: your Miramarket cash when connected, else MMR_BANKROLL_USD, 250)",
				"min_edge":       "number|Legacy cents-only override, in USD per share: when set it replaces both gates below",
				"min_edge_cents": "number|Absolute edge floor per share in USD (default 0.01); both gates must pass",
				"min_edge_roi":   "number|Return on committed capital, (p - ask - fees)/ask, as a fraction (default 0.08 = 8%)",
				"new":            "boolean|Start a new thesis even if one is open on this market",
			}),
			Handler: thesisForecast, Timeout: 4 * time.Minute, MaxChars: 18000,
		},
		{
			Name: "thesis", Label: "Managing theses",
			Description: "Tracked theses (from thesis_forecast). action=list: all theses with status, blind/market/blend probabilities and edge. action=get: one thesis in full. action=link: attach a local strategy (strategy_id) and check that its exits cover every price/date invalidation (strategy_create with thesis_id does this automatically). action=check: refresh now (resolution and scoring, triggered invalidations, passed catalysts). action=kill: close it (reason). action=note: add a note, or record the post-mortem lesson (lesson) that later forecasts on the same event will see. action=calibration: Brier scores of blind, extremized, market and blend forecasts over resolved theses, plus a reliability chart.",
			Schema: schema([]string{"action"}, map[string]string{
				"action":      "string(list,get,link,check,kill,note,calibration)|",
				"thesis_id":   "string|th_… (get, link, check, kill, note)",
				"strategy_id": "string|Local strategy id (link)",
				"status":      "string|Filter for list: open, resolved, killed or a single status",
				"text":        "string|Note text or kill reason",
				"lesson":      "string|One-line post-mortem lesson (note)",
			}),
			Handler: thesisManage, Timeout: 90 * time.Second, MaxChars: 16000,
		},
	}
}

func (a *Agent) thesisPipeline(c *Call) *thesis.Pipeline {
	var candidates []string
	candidates = append(candidates, c.In.Model, a.d.Model)
	candidates = append(candidates, a.d.ForecastModels...)
	candidates = append(candidates, a.d.FastModel)
	models := []string{}
	for _, m := range candidates {
		if m != "" && !slices.Contains(models, m) {
			models = append(models, m)
		}
	}
	if len(models) > 2 {
		models = models[:2]
	}
	return &thesis.Pipeline{LLM: a.d.LLM, Models: models, FrameModel: a.d.FastModel, Search: a.d.Research, Jev: a.d.Jev, Status: func(m string) { c.Status(m) },
		Anchor: func(ctx context.Context, question string, endDate time.Time) (thesis.VolInput, bool) {
			if a.d.Markets == nil || a.d.Markets.HL == nil {
				return thesis.VolInput{}, false
			}
			coin, _ := opps.UnderlyingOf(question, nil, "polymarket", "", "")
			if coin == "" {
				return thesis.VolInput{}, false
			}
			now := time.Now().UTC()
			spot, vol, atr, err := opps.SpotVolsATR(ctx, a.d.Markets.HL, []string{coin}, now)
			if err != nil || spot[coin] <= 0 || vol[coin] <= 0 && atr[coin] <= 0 {
				return thesis.VolInput{}, false
			}
			br, ok := opps.BarrierProb(question, spot[coin], vol[coin], atr[coin], endDate, now)
			if !ok {
				return thesis.VolInput{}, false
			}
			return thesis.VolInput{P: br.P, Kind: br.Kind, Vol: br.Vol, Source: br.VolSource, Note: br.VolNote}, true
		},
		Resolve: func(ctx context.Context, ref string) (*polymarket.Market, error) {
			m, _, err := a.d.Markets.FindPolymarket(ctx, ref)
			return m, err
		}}
}

func thesisForecast(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Market       string  `json:"market"`
		Claim        string  `json:"claim"`
		Days         int     `json:"days"`
		Rounds       int     `json:"rounds"`
		Bankroll     float64 `json:"bankroll_usd"`
		MinEdge      float64 `json:"min_edge"`
		MinEdgeCents float64 `json:"min_edge_cents"`
		MinEdgeROI   float64 `json:"min_edge_roi"`
		New          bool    `json:"new"`
		OppID        string  `json:"opportunity_id"`
	}](args)
	if err != nil {
		return nil, err
	}
	d := c.A.d
	if !d.LLM.Configured() {
		return nil, fmt.Errorf("thesis_forecast needs LLM_API_KEY")
	}
	if d.Theses == nil {
		return nil, fmt.Errorf("theses are not configured")
	}
	if a.Market == "" && a.OppID != "" && d.Opps != nil {
		if o, err := d.Opps.Get(c.Ctx, a.OppID); err == nil {
			a.Market = o.MarketID
		}
	}
	if a.Market == "" {
		return nil, fmt.Errorf("give market (or an opportunity_id with a market)")
	}
	m, err := findPM(c, a.Market)
	if err != nil {
		return nil, err
	}
	if a.Rounds > 3 {
		a.Rounds = 3
	}
	// Fee per side: the market's own schedule is applied in the pipeline
	// (it varies by price and most markets are fee-free), so pass 0 unless a
	// live fill has told us what this account actually pays.
	fee, feeNote := 0.0, "priced from the market's own fee schedule (+0.1% builder)"
	if d.Runs != nil {
		if r, n := d.Runs.FeeRate(c.Ctx, "polymarket"); n > 0 && r > 0 && r < 0.1 {
			fee, feeNote = r, fmt.Sprintf("%.2f%% per side, observed on %d live Polymarket leg(s)", r*100, n)
		}
	}
	bankroll, bankNote := a.Bankroll, ""
	if bankroll <= 0 && d.Miramarket != nil && d.Miramarket.Connected(c.Ctx) {
		ctx, cancel := context.WithTimeout(c.Ctx, 20*time.Second)
		if st, err := d.Miramarket.AccountStatus(ctx); err == nil && st.CashUSD != nil && *st.CashUSD > 0 {
			bankroll, bankNote = *st.CashUSD, "your Miramarket cash"
		}
		cancel()
	}
	if bankroll <= 0 {
		// No explicit bankroll and no connected account: fall back to the
		// configured desk bankroll so sizing still says what it would post.
		bankroll, bankNote = d.BankrollUSD, "configured desk bankroll"
	}
	var prev *thesis.Thesis
	if !a.New {
		if open, err := d.Theses.List(c.Ctx, thesis.Open, 500); err == nil {
			for i := range open {
				if open[i].MarketID == m.ID {
					prev = &open[i]
					break
				}
			}
		}
	}
	o := thesis.Options{Claim: a.Claim, Days: a.Days, Rounds: a.Rounds, FeeRate: fee, MinEdge: a.MinEdge,
		MinEdgeCents: a.MinEdgeCents, MinEdgeROI: a.MinEdgeROI, Bankroll: bankroll,
		Lessons: d.Theses.Lessons(c.Ctx, m.EventID, 5), Resolved: d.Theses.ResolvedCount(c.Ctx)}
	if prev != nil && prev.PBlind > 0 && prev.PBlind < 1 {
		prior := prev.PBlind
		o.PriorPBlind = &prior
	}
	if o.Claim == "" && prev != nil && prev.Claim != prev.Question {
		o.Claim = prev.Claim
	}
	t, err := c.A.thesisPipeline(c).Forecast(c.Ctx, m, o)
	if err != nil {
		return nil, err
	}
	if prev != nil { // re-forecast: same thesis, history in the notes
		t.ID, t.CreatedAt, t.StrategyID, t.MiramarketID, t.Notes = prev.ID, prev.CreatedAt, prev.StrategyID, prev.MiramarketID, prev.Notes
		if prev.Status == thesis.StatusDrafted || prev.Status == thesis.StatusLive {
			t.Status = prev.Status
		}
		t.AddNote(fmt.Sprintf("Re-forecast: blind %.2f → %.2f (swing %.2f), market %.2f → %.2f, blend %.2f → %.2f, side %s → %s.",
			prev.PBlind, t.PBlind, t.PBlindSwing, prev.PMarket, t.PMarket, prev.PBlend, t.PBlend, prev.Side, t.Side))
	}
	if a.OppID != "" {
		t.AddNote("From scanner opportunity " + a.OppID)
	}
	conflict, conflictNote := t.Conflict()
	if err := d.Theses.Save(c.Ctx, t); err != nil {
		return nil, err
	}
	if a.OppID != "" && d.Opps != nil {
		if conflict {
			if o, err := d.Opps.Get(c.Ctx, a.OppID); err == nil {
				o.Conflicting, o.ConflictNote = true, conflictNote
				_ = d.Opps.Save(c.Ctx, o)
			}
		}
		_ = d.Opps.LinkThesis(c.Ctx, a.OppID, t.ID)
	}
	emitThesis(c, t)
	out := map[string]any{"shown_to_user": true, "thesis_id": t.ID, "status": t.Status, "claim": t.Claim, "question": t.Question,
		"resolution": t.Resolution, "reference_class": t.ReferenceClass, "base_rate": t.BaseRate,
		"p_blind": t.PBlind, "p_llm_raw": t.PLLMRaw, "p_det": t.PDet, "realized_vol": t.Vol, "vol_source": t.VolSource, "vol_note": t.VolNote, "barrier_kind": t.BarrierKind, "anchor": t.Anchor, "clamped": t.Clamped,
		"p_extremized": t.PExt, "samples_iqr": t.IQR, "p_market": t.PMarket, "spread": t.Spread, "blend_weight_on_model": t.BlendWeight, "p_blend": t.PBlend,
		"ask_yes": t.AskYes, "ask_no": t.AskNo, "fee": feeNote, "fee_per_side": t.FeeSide, "fee_source": t.FeeSource,
		"side": t.Side, "edge_yes": t.EdgeYes, "edge_no": t.EdgeNo, "edge": t.Edge,
		"edge_cents": t.EdgeCents, "edge_roi": t.EdgeROI, "min_edge_cents": t.MinEdgeCents, "min_edge_roi": t.MinEdgeROI,
		"sizing":                   thesis.Recommend(t, bankroll),
		"return_to_resolution_pct": t.ReturnPct, "annualized_pct": t.AnnualizedPct, "days_left": t.DaysLeft,
		"quarter_kelly_fraction": t.Kelly, "size_usd": t.SizeUSD, "flags": t.Flags, "risks": t.Risks, "kill_criteria": t.KillCriteria,
		"invalidations": t.Invalidations, "catalysts": t.Catalysts, "samples": sampleRows(t), "evidence_items": len(t.Evidence)}
	if t.PriorPBlind > 0 {
		out["prior_p_blind"], out["p_blind_swing"] = t.PriorPBlind, t.PBlindSwing
	}
	if t.SizingBlocked != "" {
		out["sizing_blocked"] = t.SizingBlocked
	}
	if conflict {
		out["conflict"] = conflictNote
		out["warning"] = "The deterministic barrier model and the blended forecast point to opposite sides. Do not present this as a trade until the disagreement is resolved."
	}
	if bankroll > 0 {
		out["bankroll"] = fmt.Sprintf("$%.2f (%s)", bankroll, firstNonEmpty(bankNote, "given"))
	}
	if t.SuggestedSpec != nil {
		out["suggested_spec"] = t.SuggestedSpec
		out["next"] = "If the user wants to act: strategy_create with this spec (adjust as needed), thesis_id=" + t.ID + " and the user's words as user_request; then strategy_backtest. Post only when asked."
	} else {
		out["next"] = "No side clears the edge bar after fees: present this as PASS (say what would change the call), or watch it."
	}
	if prev != nil {
		out["reforecast_of"] = prev.ForecastAt
	}
	return out, nil
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

func sampleRows(t *thesis.Thesis) []map[string]any {
	var out []map[string]any
	for _, s := range t.Samples {
		row := map[string]any{"model": s.Model, "view": s.View}
		if s.Err != "" {
			row["error"] = s.Err
		} else {
			row["p"], row["rationale"] = s.P, short(s.Rationale, 240)
		}
		out = append(out, row)
	}
	return out
}

func emitThesis(c *Call, t *thesis.Thesis) {
	title := short(t.Question, 50)
	if fig, rows, err := thesis.Chart(t); err == nil {
		_ = c.Out.Artifact(protocol.Artifact{Type: "chart", Name: c.Name("Forecast: " + title), Description: "Blind forecasts vs the market", Content: rows, Figure: fig,
			ChartParams: &protocol.ChartParams{ChartType: "dot plot"}})
	}
	pct := func(v float64) string { return fmt.Sprintf("%.1f%%", v*100) }
	rows := []map[string]any{
		{"item": "Thesis", "value": t.ID + " · " + t.Status},
		{"item": "Blind forecast (median)", "value": pct(t.PBlind) + fmt.Sprintf(" (IQR %.2f, extremized %s)", t.IQR, pct(t.PExt))},
		{"item": "Market (mid)", "value": pct(t.PMarket)},
		{"item": "Blend", "value": fmt.Sprintf("%s (%.0f%% model)", pct(t.PBlend), t.BlendWeight*100)},
	}
	if t.Anchor == "barrier" {
		clamped := ""
		if t.Clamped {
			clamped = fmt.Sprintf(" · LLM median %s clamped", pct(t.PLLMRaw))
		}
		rows = append(rows, map[string]any{"item": "Barrier model", "value": fmt.Sprintf("%s at %.0f%% realized vol%s", pct(t.PDet), t.Vol*100, clamped)})
	}
	rows = append(rows, []map[string]any{
		{"item": "Side · edge after fees", "value": fmt.Sprintf("%s · %+.3f per share (YES %+.3f, NO %+.3f)", t.Side, t.Edge, t.EdgeYes, t.EdgeNo)},
		{"item": "Edge bars", "value": fmt.Sprintf("%+.2f c vs %.2f c floor · ROI %+.1f%% vs %.0f%%", t.EdgeCents, t.MinEdgeCents*100, t.EdgeROI*100, t.MinEdgeROI*100)},
		{"item": "Return to resolution", "value": fmt.Sprintf("%.1f%% over %.0f days", t.ReturnPct, t.DaysLeft)},
		{"item": "Quarter Kelly", "value": fmt.Sprintf("%.1f%% of bankroll%s", t.Kelly*100, map[bool]string{true: fmt.Sprintf(" = $%.2f", t.SizeUSD)}[t.SizeUSD > 0])},
	}...)
	if t.BaseRate != nil {
		rows = append(rows, map[string]any{"item": "Base rate", "value": fmt.Sprintf("%s (%s)", pct(*t.BaseRate), t.ReferenceClass)})
	}
	rows = append(rows, map[string]any{"item": "Status quo", "value": t.Resolution.StatusQuo})
	for _, f := range t.Flags {
		rows = append(rows, map[string]any{"item": "Flag", "value": f})
	}
	_ = c.Out.Table(c.Name("Thesis: "+title), t.Claim, rows)
	if len(t.Invalidations) > 0 {
		var inv []map[string]any
		for _, i := range t.Invalidations {
			what := i.Description
			if i.Kind == "price" {
				what = fmt.Sprintf("%s (%s %s %s %g)", i.Description, firstNonEmpty(i.Label, i.Market), i.Outcome, i.Op, i.Threshold)
			} else if i.Kind == "date" {
				what = fmt.Sprintf("%s (by %s)", i.Description, i.Date)
			}
			inv = append(inv, map[string]any{"kind": i.Kind, "invalidation": what, "exit_node": i.CoveredBy, "triggered": i.Triggered})
		}
		_ = c.Out.Table(c.Name("Invalidations: "+title), "What breaks the thesis; price/date kinds become strategy exits", inv)
	}
}

func thesisManage(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Action     string `json:"action"`
		ThesisID   string `json:"thesis_id"`
		StrategyID string `json:"strategy_id"`
		Status     string `json:"status"`
		Text       string `json:"text"`
		Lesson     string `json:"lesson"`
	}](args)
	if err != nil {
		return nil, err
	}
	repo := c.A.d.Theses
	if repo == nil {
		return nil, fmt.Errorf("theses are not configured")
	}
	get := func() (*thesis.Thesis, error) {
		if a.ThesisID == "" {
			return nil, fmt.Errorf("%s needs thesis_id", a.Action)
		}
		return repo.Get(c.Ctx, a.ThesisID)
	}
	switch a.Action {
	case "list":
		var statuses []string
		switch a.Status {
		case "", "all":
		case "open":
			statuses = thesis.Open
		default:
			statuses = []string{a.Status}
		}
		ts, err := repo.List(c.Ctx, statuses, 200)
		if err != nil {
			return nil, err
		}
		rows := thesis.Rows(ts)
		_ = c.Out.Table(c.Name("Theses"), "Tracked theses", rows)
		return map[string]any{"shown_to_user": true, "count": len(rows), "theses": rows}, nil
	case "get":
		t, err := get()
		if err != nil {
			return nil, err
		}
		return t, nil
	case "link":
		t, err := get()
		if err != nil {
			return nil, err
		}
		row, err := c.A.d.Store.GetStrategy(c.Ctx, a.StrategyID)
		if err != nil {
			return nil, err
		}
		s, err := strategy.Parse(row.Graph)
		if err != nil {
			return nil, err
		}
		return linkThesis(c, t, row.ID, s)
	case "check":
		t, err := get()
		if err != nil {
			return nil, err
		}
		if c.A.d.ThesisMonitor == nil {
			return nil, fmt.Errorf("no thesis monitor")
		}
		changed, err := c.A.d.ThesisMonitor.Check(c.Ctx, t)
		if err != nil {
			return nil, err
		}
		return map[string]any{"changed": changed, "status": t.Status, "scores": t.Scores, "invalidations": t.Invalidations, "catalysts": t.Catalysts, "notes": lastNotes(t, 5)}, nil
	case "kill":
		t, err := get()
		if err != nil {
			return nil, err
		}
		t.Status = thesis.StatusKilled
		t.AddNote("Killed: " + firstNonEmpty(a.Text, "no reason given"))
		return map[string]any{"status": t.Status}, repo.Save(c.Ctx, t)
	case "note":
		t, err := get()
		if err != nil {
			return nil, err
		}
		if a.Lesson != "" {
			t.Lesson = short(strings.TrimSpace(a.Lesson), 300)
		}
		if a.Text != "" {
			t.AddNote(a.Text)
		}
		return map[string]any{"saved": true, "lesson": t.Lesson}, repo.Save(c.Ctx, t)
	case "calibration":
		ts, err := repo.List(c.Ctx, nil, 10000)
		if err != nil {
			return nil, err
		}
		cal := thesis.Calibrate(ts)
		if fig, rows := thesis.CalibrationChart(cal); fig != nil {
			_ = c.Out.Artifact(protocol.Artifact{Type: "chart", Name: c.Name("Forecast calibration"), Description: "Hit rate vs forecast by bucket", Content: rows, Figure: fig})
		}
		return cal, nil
	}
	return nil, fmt.Errorf("unknown action %q", a.Action)
}

func lastNotes(t *thesis.Thesis, n int) []thesis.Note {
	if len(t.Notes) > n {
		return t.Notes[len(t.Notes)-n:]
	}
	return t.Notes
}

// linkThesis attaches a strategy to a thesis and reports which invalidations
// its exits don't cover.
func linkThesis(c *Call, t *thesis.Thesis, strategyID string, s *strategy.Strategy) (map[string]any, error) {
	missing := thesis.Coverage(t, s)
	t.StrategyID = strategyID
	if t.Status == thesis.StatusForecast || t.Status == thesis.StatusInvalidated {
		t.Status = thesis.StatusDrafted
	}
	t.AddNote(fmt.Sprintf("Linked strategy %s (%d of %d compilable invalidations covered).", strategyID, countCompilable(t)-len(missing), countCompilable(t)))
	if err := c.A.d.Theses.Save(c.Ctx, t); err != nil {
		return nil, err
	}
	out := map[string]any{"thesis_id": t.ID, "status": t.Status, "strategy_id": strategyID, "invalidations": t.Invalidations}
	if len(missing) > 0 {
		out["uncovered"] = missing
		out["hint"] = "These price/date invalidations have no matching exit. Add them as exit_when / time_exit and recreate with replace_id, or tell the user why they are left out."
	} else {
		out["coverage"] = "every price/date invalidation has an exit"
	}
	return out, nil
}

func countCompilable(t *thesis.Thesis) int {
	n := 0
	for _, i := range t.Invalidations {
		if i.Kind != "news" {
			n++
		}
	}
	return n
}
