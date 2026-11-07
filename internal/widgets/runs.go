package widgets

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/Yanuk-K/miradesk/internal/runs"
	"github.com/Yanuk-K/miradesk/internal/viz"
)

// Widgets over the Miramarket account's run history (see internal/runs).

func (s *Server) runDefs() []*Def {
	mode := Param{Name: "mode", Value: "all", Label: "Mode", Type: "text", Options: opts("All=all", "Live=live", "Demo=demo")}
	pick := Param{Name: "mm_strategy", Value: "", Label: "Strategy", Type: "endpoint", OptionsEndpt: "widgets/options/runs"}
	return []*Def{
		{ID: "mm_run_record", Name: "Track Record", Description: "Settled and marked PnL, win rate and profit factor on the net figure (minus fees modelled from the market's schedule), fees, fee source and failure rate across your Miramarket runs.",
			Category: "Miramarket", SubCategory: "Runs", Type: "metric", Endpoint: "widgets/runs/record", GridData: grid(40, 5), Source: []string{"miramarket-cli"},
			Params: []Param{mode}, Refetch: 60000, handler: s.runRecord},
		{ID: "mm_runs", Name: "Strategy Runs", Description: "Every strategy that ran on your Miramarket account (latest run): mode, status, gross and net settled PnL, open PnL marked at the current mid, fees and whether they were recorded or modelled. A marked or modelled figure is an estimate. Click a row to analyse it.",
			Category: "Miramarket", SubCategory: "Runs", Type: "table", Endpoint: "widgets/runs", GridData: grid(40, 13), Source: []string{"miramarket-cli"},
			Params: []Param{mode, groupParam("mm_strategy", "")},
			Data: cols(col("name", "Strategy", "text", append([]any{"pinned", "left", "width", 260}, sendToAgent("Analyse my Miramarket run **{name}** (strategy {strategy_id}): what happened, why it made or lost money, and what I should change.")...)...),
				col("mode", "Mode", "text"), col("status", "Status", "text"), col("ended", "Ended", "dateString"),
				col("pnl_usd", "PnL $ (gross)", "number", "renderFn", "greenRed"),
				col("pnl_net_usd", "PnL $ (net)", "number", "renderFn", "greenRed"),
				col("open_pnl_usd", "Open PnL $ (marked)", "number", "renderFn", "greenRed"),
				col("marks", "Marks", "text"), col("return_pct", "Return % (net)", "number", "renderFn", "greenRed"),
				col("principal_usd", "Principal $", "number"), col("fees_usd", "Fees $", "number"),
				col("fee_source", "Fee source", "text"), col("venues", "Venues", "text"),
				col("markets", "Markets", "text", "width", 280), col("failure", "Failure", "text"),
				col("strategy_id", "ID", "text", groupBy("mm_strategy", "strategy_id")...)),
			Refetch: 60000, handler: s.runsTable},
		{ID: "mm_run_pnl", Name: "Cumulative Run PnL", Description: "Running total of gross realized PnL as runs finish, live vs demo (net figures are on Strategy Runs and Track Record).",
			Category: "Miramarket", SubCategory: "Runs", Type: "chart", Endpoint: "widgets/runs/pnl", GridData: grid(20, 11), Source: []string{"miramarket-cli"},
			Params: []Param{mode}, Refetch: 60000, handler: s.runPnL},
		{ID: "mm_run_detail", Name: "Run Analysis", Description: "One run explained: gross and net PnL per leg from real fills, recorded vs modelled fees, timing, failure cause and findings.",
			Category: "Miramarket", SubCategory: "Runs", Type: "markdown", Endpoint: "widgets/runs/detail", GridData: grid(20, 22), Source: []string{"miramarket-cli"},
			Params: []Param{pick}, Refetch: 120000, handler: s.runDetail},
		{ID: "mm_run_fills", Name: "Run Fills on Price", Description: "Price around a run with its buys and sells marked (Polymarket and Hyperliquid legs).",
			Category: "Miramarket", SubCategory: "Runs", Type: "chart", Endpoint: "widgets/runs/fills", GridData: grid(20, 11), Source: []string{"miramarket-cli", "Polymarket", "Hyperliquid"},
			Params: []Param{pick}, handler: s.runFills},
	}
}

func (s *Server) runRows(ctx context.Context, q query) ([]runs.Row, runs.Progress, error) {
	if s.Runs == nil {
		return nil, runs.Progress{}, fmt.Errorf("run history needs miramarket-cli")
	}
	rows, prog, err := s.Runs.Rows(ctx, false)
	if err != nil {
		return nil, prog, err
	}
	return runs.Filter(rows, q.s("mode", "all")), prog, nil
}

func money(v float64) string {
	sign := ""
	if v < 0 {
		sign, v = "-", -v
	}
	if v < 10 {
		return fmt.Sprintf("%s$%.2f", sign, v)
	}
	return fmt.Sprintf("%s$%.0f", sign, v)
}

func (s *Server) runRecord(ctx context.Context, q query) (any, error) {
	rows, prog, err := s.runRows(ctx, q)
	if err != nil {
		return nil, err
	}
	return recordMetrics(rows, q.s("mode", "all"), prog), nil
}

// recordMetrics builds the Track Record KPI block. Settled PnL and marked
// open PnL sit side by side and are labelled as such: one is money already
// banked, the other a current-mid estimate.
func recordMetrics(rows []runs.Row, mode string, prog runs.Progress) []map[string]any {
	// Demo runs use paper principals (often $1000s) and live runs real ones,
	// so their dollars are never added together.
	modes := []string{mode}
	if modes[0] != "live" && modes[0] != "demo" {
		modes = []string{"live", "demo"}
	}
	var out []map[string]any
	var fails []runs.Bucket
	for _, m := range modes {
		sub := runs.Filter(rows, m)
		rec := runs.Summarize(sub)
		mark := runs.SumMarks(sub)
		label := strings.ToUpper(m[:1]) + m[1:]
		grossRet, netRet := "", ""
		if rec.PrincipalUSD > 0 {
			grossRet = fmt.Sprintf("%+.1f%%", rec.SettledUSD/rec.PrincipalUSD*100)
			netRet = fmt.Sprintf("%+.1f%%", rec.SettledNetUSD/rec.PrincipalUSD*100)
		}
		out = append(out,
			map[string]any{"label": label + " PnL (gross)", "value": money(rec.SettledUSD), "delta": grossRet},
			map[string]any{"label": label + " PnL (net)", "value": money(rec.SettledNetUSD), "delta": netRet},
			map[string]any{"label": label + " open P&L (marked)", "value": markedLabel(mark)},
			map[string]any{"label": label + " priced legs", "value": legsLabel(mark)},
			map[string]any{"label": label + " runs · win rate", "value": fmt.Sprintf("%d · %.0f%%", rec.Runs, rec.WinRatePct)},
			map[string]any{"label": label + " profit factor", "value": dash(rec.ProfitFactor)},
			map[string]any{"label": label + " fees", "value": money(rec.FeesUSD)},
			map[string]any{"label": label + " fee source", "value": fmt.Sprintf("%s · %s modelled", rec.FeeSource, money(rec.ModelledFeesUSD))})
		if m == "live" {
			out = append(out, map[string]any{"label": "Live failed", "value": fmt.Sprintf("%.0f%%", rec.FailRatePct)})
			fails = rec.Failures
		}
	}
	if len(modes) == 1 {
		fails = runs.Summarize(runs.Filter(rows, modes[0])).Failures
	}
	if len(fails) > 0 {
		out = append(out, map[string]any{"label": "Top failure cause", "value": fails[0].Key})
	}
	if prog.Syncing {
		out = append(out, map[string]any{"label": "Syncing run history", "value": fmt.Sprintf("%d/%d", prog.Done, prog.Total)})
	}
	return out
}

// markedLabel never renders an absent mark as $0.00: nothing open says so,
// and a run whose open legs could not be priced says "unpriced".
func markedLabel(m runs.RunMark) string {
	switch {
	case m.PricedLegs+m.UnpricedLegs == 0:
		return "no open positions"
	case m.PricedLegs == 0:
		return "unpriced"
	}
	return signedMoney(m.MarkedUSD)
}

// legsLabel is priced/unpriced.
func legsLabel(m runs.RunMark) string {
	return fmt.Sprintf("%d/%d", m.PricedLegs, m.UnpricedLegs)
}

func dash(v *float64) string {
	if v == nil || math.IsInf(*v, 0) {
		return "—"
	}
	return fmt.Sprintf("%.2f", *v)
}

func (s *Server) runsTable(ctx context.Context, q query) (any, error) {
	rows, prog, err := s.runRows(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	priced, unpriced, loading, modelled := 0, 0, 0, 0
	for _, r := range rows {
		m := map[string]any{"name": r.Name, "strategy_id": r.StrategyID, "mode": r.Mode, "status": r.RunStatus, "ended": r.EndedAt, "venues": r.Venues, "markets": r.Markets}
		if r.Loaded {
			ret := r.ReturnPct
			if r.PrincipalUSD > 0 {
				ret = r.SettledNetUSD / r.PrincipalUSD * 100
			}
			m["pnl_usd"], m["pnl_net_usd"], m["return_pct"], m["principal_usd"], m["fees_usd"], m["fee_source"] =
				r.SettledUSD, r.SettledNetUSD, ret, r.PrincipalUSD, r.FeesUSD, r.FeeSource
			m["modelled_fees_usd"] = r.ModelledFeesUSD
			m["failure"] = r.FailureCategory
			if r.FeeSource == runs.FeeSourceModelled || r.FeeSource == runs.FeeSourceMixed {
				modelled++
			}
			priced, unpriced = priced+r.PricedLegs, unpriced+r.UnpricedLegs
			if r.PricedLegs > 0 {
				m["open_pnl_usd"] = r.OpenPnLUSD
			}
			if r.Marks != "" {
				m["marks"] = r.Marks
			}
			m["priced_legs"], m["unpriced_legs"] = r.PricedLegs, r.UnpricedLegs
		} else {
			loading++
			m["markets"] = fmt.Sprintf("loading… (%d/%d synced)", prog.Done, prog.Total)
		}
		out = append(out, m)
	}
	return map[string]any{"rows": out, "_footer": marksFooter(priced, unpriced, loading, modelled)}, nil
}

// marksFooter carries the disclaimer and the count of legs the mark could
// not price, so a partial figure is never read as a complete one. It also
// flags modelled fees: those runs recorded none, so their cost is estimated.
func marksFooter(priced, unpriced, loading, modelled int) string {
	var b strings.Builder
	b.WriteString("Open P&L is marked at the current mid — an estimate, not a sale price")
	switch {
	case priced+unpriced == 0 && loading > 0:
		fmt.Fprintf(&b, "; %d run(s) still loading, so open legs are not priced yet.", loading)
	case priced+unpriced == 0:
		b.WriteString("; no open positions.")
	case unpriced > 0:
		fmt.Fprintf(&b, "; %d of %d open leg(s) could not be priced.", unpriced, priced+unpriced)
	default:
		fmt.Fprintf(&b, "; all %d open leg(s) were priced.", priced)
	}
	if modelled > 0 {
		fmt.Fprintf(&b, " %d run(s) recorded no fee on their fills, so fees and net PnL are estimated from the market's schedule at the fill price.", modelled)
	}
	return b.String()
}

func (s *Server) runPnL(ctx context.Context, q query) (any, error) {
	rows, _, err := s.runRows(ctx, q)
	if err != nil {
		return nil, err
	}
	cum := runs.Cumulative(rows)
	if len(cum) == 0 {
		return emptyFig(q.theme, "No finished runs yet"), nil
	}
	sp := runs.CumulativeSpec(cum, q.s("mode", "all"))
	sp.Title = ""
	res, err := viz.Compile(sp, nil)
	if err != nil {
		return nil, err
	}
	return res.Figure, nil
}

func (s *Server) runAnalysis(ctx context.Context, q query) (*runs.Analysis, error) {
	if s.Runs == nil {
		return nil, fmt.Errorf("run history needs miramarket-cli")
	}
	ref := q.s("mm_strategy", "")
	if ref == "" {
		rows, _, err := s.Runs.Rows(ctx, false)
		if err != nil {
			return nil, err
		}
		end := ""
		for _, r := range rows { // the most recent run with fills
			if r.Loaded && r.Trades > 0 && r.EndedAt > end {
				ref, end = r.StrategyID, r.EndedAt
			}
		}
		if ref == "" {
			return nil, nil
		}
	}
	return s.Runs.Analysis(ctx, ref)
}

func (s *Server) runDetail(ctx context.Context, q query) (any, error) {
	a, err := s.runAnalysis(ctx, q)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return "No runs with fills yet. Runs appear here once your Miramarket strategies have run (the first sync takes a minute or two).", nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## %s\n`%s` · **%s** · %s · %s → %s (%.1f min)\n\n", a.Name, a.StrategyID, a.Mode, a.RunStatus, a.StartedAt, a.EndedAt, a.DurationMin)
	netRet := 0.0
	if a.PrincipalUSD > 0 {
		netRet = a.PnLNetUSD / a.PrincipalUSD * 100
	}
	fmt.Fprintf(&b, "| Principal | PnL $ (gross) | PnL $ (net) | Return %% (gross) | Return %% (net) | Fees | Modelled fees | Fee source |\n|---|---|---|---|---|---|---|---|\n| %s | **%s** | **%s** | %+.2f%% | %+.2f%% | %s | %s | %s |\n\n",
		money(a.PrincipalUSD), signedMoney(a.PnLUSD), signedMoney(a.PnLNetUSD), a.ReturnPct, netRet, money(a.FeesUSD), money(a.ModelledFeesUSD), a.FeeSource)
	if len(a.Findings) > 0 {
		b.WriteString("### Findings\n")
		for _, f := range a.Findings {
			b.WriteString("- " + f + "\n")
		}
		b.WriteString("\n")
	}
	if len(a.Legs) > 0 {
		b.WriteString("### Legs\n| Leg | Venue | In $ | Out $ | Fees $ | Modelled $ | PnL $ (gross) | PnL $ (net) | Entry → exit | Exit |\n|---|---|---|---|---|---|---|---|---|---|\n")
		for _, l := range a.Legs {
			fmt.Fprintf(&b, "| %s | %s | %.4g | %.4g | %.4g | %.4g | %s | %s | %.4g → %.4g | %s |\n", strings.ReplaceAll(l.Label, "|", "/"), l.Venue, l.BoughtUSD,
				l.SoldUSD+l.SettledUSD+l.OpenValue, l.FeesUSD, l.ModelledFeesUSD, signedMoney(l.PnLUSD), signedMoney(l.PnLNetUSD), l.EntryPrice, l.ExitPrice, l.Exit)
		}
		b.WriteString("\n")
	}
	if len(a.Trades) > 0 {
		b.WriteString("### Fills\n| Time (UTC) | Leg | Side | Status | Price | Shares | $ | Note |\n|---|---|---|---|---|---|---|---|\n")
		for _, t := range a.Trades {
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %.4g | %.4g | %.4g | %s |\n", t.At, strings.ReplaceAll(short(t.Leg, 40), "|", "/"), t.Side, t.Status, t.Price, t.Shares, t.USD, strings.ReplaceAll(t.Note, "|", "/"))
		}
	}
	return b.String(), nil
}

func signedMoney(v float64) string {
	if v > 0 {
		return "+" + money(v)
	}
	return money(v)
}

func (s *Server) runFills(ctx context.Context, q query) (any, error) {
	a, err := s.runAnalysis(ctx, q)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return emptyFig(q.theme, "No runs with fills yet"), nil
	}
	fig, _ := runs.PriceWithFills(ctx, s.M, a)
	if fig == nil {
		return emptyFig(q.theme, "No intraday price history for this run's main leg (tokenized-stock pools are too coarse)"), nil
	}
	return fig, nil
}

// emptyFig is a chart that only says why it is empty.
func emptyFig(theme, msg string) *Fig {
	f := newFig(theme, "")
	f.Data = []map[string]any{}
	f.Layout["xaxis"] = map[string]any{"visible": false}
	f.Layout["yaxis"] = map[string]any{"visible": false}
	f.Layout["annotations"] = []map[string]any{{"text": msg, "xref": "paper", "yref": "paper", "x": 0.5, "y": 0.5, "showarrow": false, "font": map[string]any{"size": 12}}}
	return f
}

func (s *Server) runOptions(ctx context.Context) []Option {
	var out []Option
	if s.Runs == nil {
		return out
	}
	rows, _, err := s.Runs.Rows(ctx, false)
	if err != nil {
		return out
	}
	for _, r := range rows {
		label := fmt.Sprintf("%s · %s %s", short(r.Name, 40), r.Mode, r.RunStatus)
		if r.Loaded {
			label += " · " + signedMoney(r.PnLNetUSD) + " net"
		}
		out = append(out, Option{Label: label, Value: r.StrategyID})
	}
	return out
}
