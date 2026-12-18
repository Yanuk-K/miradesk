package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/preflight"
	"github.com/Yanuk-K/miradesk/internal/strategy"
)

func preflightTools() []*Tool {
	return []*Tool{{
		Name: "strategy_preflight", Label: "X-raying strategy draft",
		Description: "Pre-flight X-ray of a strategy draft against today's markets, before it is posted or started. Walks each BUY's live order book for the capital it would receive (average/worst fill, slippage, unfilled size, exit depth), and checks spreads, order minimums, closed or ending markets, time conditions already past, triggers that are already true (fire the moment they arm), positions with no exit or no stop, leverage and liquidation distance, adverse funding, concentration, and fees plus slippage as a share of principal (fees observed on the account's live fills). Returns a verdict (ok/warn/fail) with checks and a per-leg table. Run it before miramarket_push and after editing a draft.",
		Schema: schema([]string{"strategy_id"}, map[string]string{
			"strategy_id": "string|Local strategy id (stg_…) or a Miramarket strategy id (pulled read-only)",
		}),
		Handler: strategyPreflight, Timeout: 90 * time.Second, MaxChars: 14000,
	}}
}

// preflightFor X-rays a local draft or a Miramarket strategy (pulled).
func preflightFor(c *Call, id string) (*preflight.Report, error) {
	var s *strategy.Strategy
	var name string
	var labels map[string]string
	if strings.HasPrefix(id, "stg_") {
		ss, err := loadStrategy(c, id)
		if err != nil {
			return nil, err
		}
		s, name, labels = ss.s, ss.row.Name, ss.labels
	} else {
		if c.A.d.Miramarket == nil {
			return nil, errors.New("pulling a Miramarket strategy needs miramarket-cli")
		}
		env, err := c.A.d.Miramarket.Pull(c.Ctx, id)
		if err != nil {
			return nil, err
		}
		if err := env.Err(); err != nil {
			return nil, err
		}
		raw, _ := json.Marshal(env["strategy"])
		if s, err = strategy.Parse(raw); err != nil {
			return nil, err
		}
		name, labels = env.Str("name"), graphLabels(c, s)
	}
	return preflight.Run(c.Ctx, s, name, labels, preflight.Inputs{Markets: c.A.d.Markets, Fees: c.feeFunc(), EnforceShape: true}), nil
}

func (c *Call) feeFunc() preflight.FeeFunc {
	if c.A.d.Runs == nil {
		return nil
	}
	return func(ctx context.Context, venue string) (float64, int) { return c.A.d.Runs.FeeRate(ctx, venue) }
}

func strategyPreflight(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		StrategyID string `json:"strategy_id"`
	}](args)
	if err != nil {
		return nil, err
	}
	rep, err := preflightFor(c, a.StrategyID)
	if err != nil {
		return nil, err
	}
	emitPreflight(c, rep)
	return map[string]any{"shown_to_user": true, "report": rep}, nil
}

func emitPreflight(c *Call, rep *preflight.Report) {
	var checks []map[string]any
	for _, ch := range rep.Checks {
		if ch.Level == preflight.OK {
			continue
		}
		checks = append(checks, map[string]any{"level": ch.Level, "check": ch.Title, "node": ch.Node, "detail": ch.Detail})
	}
	title := short(rep.Name, 36)
	desc := fmt.Sprintf("%s — %s Est. cost %.1f%% of principal.", strings.ToUpper(rep.Verdict), rep.Summary, rep.CostPct)
	if len(checks) > 0 {
		_ = c.Out.Table(c.Name("Pre-flight: "+title), desc, checks)
	}
	if len(rep.Legs) > 0 {
		var legs []map[string]any
		for _, l := range rep.Legs {
			legs = append(legs, map[string]any{"node": l.Node, "venue": l.Venue, "market": short(l.Label, 50), "side": l.Side, "capital_usd": l.CapitalUSD,
				"mid": l.Mid, "avg_fill": l.AvgFill, "worst_fill": l.WorstFill, "slippage_bps": l.SlippageBps, "exit_slip_bps": l.ExitSlipBps,
				"spread_bps": l.SpreadBps, "fees_usd": l.FeeUSD, "exits": l.Exits, "liq_dist_pct": l.LiqDistPct})
		}
		_ = c.Out.Table(c.Name("Pre-flight legs: "+title), "Each BUY priced against today's book", legs)
	}
}
