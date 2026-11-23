package widgets

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Yanuk-K/miradesk/internal/preflight"
	"github.com/Yanuk-K/miradesk/internal/strategy"
)

func (s *Server) preflightDefs() []*Def {
	return []*Def{
		{ID: "mm_preflight", Name: "Pre-flight X-ray", Description: "A strategy draft checked against today's markets: book walk per BUY (fill, slippage, exit depth), minimums, timing, triggers already true, missing stops, leverage, funding, and fees + slippage vs principal.",
			Category: "Miramarket", SubCategory: "Strategies", Type: "markdown", Endpoint: "widgets/strategy/preflight", GridData: grid(20, 20),
			Source:  []string{"Polymarket", "Hyperliquid", "Miramarket"},
			Params:  []Param{{Name: "strategy_id", Value: "", Label: "Strategy", Type: "endpoint", OptionsEndpt: "widgets/options/strategies"}},
			Refetch: 60000, handler: s.preflight},
	}
}

func (s *Server) preflight(ctx context.Context, q query) (any, error) {
	id := q.s("strategy_id", "")
	if id == "" {
		rows, _ := s.Store.ListStrategies(ctx, 1)
		if len(rows) == 0 {
			return "No strategy drafts yet.", nil
		}
		id = rows[0].ID
	}
	r, err := s.Store.GetStrategy(ctx, id)
	if err != nil {
		return nil, err
	}
	st, err := strategy.Parse(r.Graph)
	if err != nil {
		return nil, err
	}
	labels := map[string]string{}
	_ = json.Unmarshal(r.Labels, &labels)
	in := preflight.Inputs{Markets: s.M}
	if s.Runs != nil {
		in.Fees = s.Runs.FeeRate
	}
	return preflightMarkdown(preflight.Run(ctx, st, r.Name, labels, in)), nil
}

func preflightMarkdown(rep *preflight.Report) string {
	var b strings.Builder
	icon := map[string]string{preflight.Fail: "⛔", preflight.Warn: "⚠️", preflight.Info: "ℹ️", preflight.OK: "✅"}
	fmt.Fprintf(&b, "## %s %s\n**%s** · principal $%.2f · est. cost $%.2f (%.1f%% of principal) · %s\n\n", icon[rep.Verdict], rep.Name, rep.Summary,
		rep.PrincipalUSD, rep.CostUSD, rep.CostPct, rep.At)
	for _, c := range rep.Checks {
		node := ""
		if c.Node != "" {
			node = " `" + short(c.Node, 28) + "`"
		}
		fmt.Fprintf(&b, "- %s **%s**%s — %s\n", icon[c.Level], c.Title, node, c.Detail)
	}
	if len(rep.Legs) > 0 {
		b.WriteString("\n### Legs against today's book\n| Leg | Side | Capital $ | Mid | Avg fill | Slip bps | Exit slip bps | Spread bps | Fees $ (source) | Exits |\n|---|---|---|---|---|---|---|---|---|---|\n")
		for _, l := range rep.Legs {
			extra := ""
			if l.Leverage > 1 {
				extra = fmt.Sprintf(" · %.0fx, liq %.1f%% away", l.Leverage, l.LiqDistPct)
			}
			fee := fmt.Sprintf("%.3f", l.FeeUSD)
			if l.FeeSource != "" {
				fee += " " + l.FeeSource
			}
			fmt.Fprintf(&b, "| %s%s | %s | %.2f | %.4g | %.4g | %.0f | %.0f | %.0f | %s | %s |\n", short(l.Label, 48), extra, l.Side, l.CapitalUSD, l.Mid,
				l.AvgFill, l.SlippageBps, l.ExitSlipBps, l.SpreadBps, fee, l.Exits)
		}
	}
	if len(rep.FeeRates) > 0 {
		b.WriteString("\n<small>Fees: " + strings.Join(rep.FeeRates, "; ") + "</small>\n")
	}
	return b.String()
}
