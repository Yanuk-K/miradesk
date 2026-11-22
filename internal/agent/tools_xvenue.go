package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/xvenue"
)

func xvenueTools() []*Tool {
	return []*Tool{{
		Name: "xvenue", Label: "Checking cross-venue bounds",
		Description: "Check the arithmetic that the Kalshi comparison's labelled relations impose, and report every violation as a bound_violation (never a locked trade): " +
			"same |p_pm-p_k|<=tol, a_implies_b p_pm<=p_k, b_implies_a p_k<=p_pm, opposite p_pm+p_k≈1, exclusive Σp<=1. " +
			"For each violated row it shows the quotes, the mid violation in cents, the executable basket, each venue's taker fee at the quoted price (takerOnly, maker rebate reported but not credited), the fee total, the cheapest venue, and the net edge after fees. " +
			"A row that does not clear fees is kept as not_tradeable with its shortfall. Relations are the same cached LLM labels the kalshi tool uses; the report counts cached vs fresh labels. " +
			"Kalshi is read-only from Miramarket, so these rows are checks on the relation, not executable cross-venue trades. action=scan: scan explicit markets or the watchlist.",
		Schema: schema([]string{"action"}, map[string]string{
			"action":         "string(scan)|",
			"markets":        "string[]|Polymarket market ids/slugs/URLs (scan); overrides subjects/watchlist",
			"subjects":       "string[]|Search terms to resolve to Polymarket markets (scan)",
			"per_subject":    "integer|Markets per subject (default 1)",
			"label_budget":   "integer|New LLM labels allowed across the scan (default 30; CLI can pass 0 for cached-only)",
			"fees":           "string|live (default) or flat:0.02 for a synthetic flat taker schedule",
			"hold":           "boolean|Hold to settlement: one fill per leg instead of a round trip",
			"tol":            "number|Tolerance in probability points (default 0.02)",
			"min_confidence": "number|Minimum label confidence (default 0.8)",
			"min_net_cents":  "number|Minimum net edge in cents to call a row tradeable (default 0)",
		}),
		Handler: xvenueTool, Timeout: 5 * time.Minute, MaxChars: 16000,
	}}
}

func xvenueTool(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Action        string   `json:"action"`
		Markets       []string `json:"markets"`
		Subjects      []string `json:"subjects"`
		PerSubject    int      `json:"per_subject"`
		LabelBudget   *int     `json:"label_budget"`
		Fees          string   `json:"fees"`
		Hold          bool     `json:"hold"`
		Tol           float64  `json:"tol"`
		MinConfidence float64  `json:"min_confidence"`
		MinNetCents   float64  `json:"min_net_cents"`
	}](args)
	if err != nil {
		return nil, err
	}
	if a.Action == "" {
		a.Action = "scan"
	}
	if a.Action != "scan" {
		return nil, fmt.Errorf("action must be scan")
	}
	if c.A.d.Markets == nil || c.A.d.Markets.PM == nil {
		return nil, errors.New("Polymarket is not configured")
	}
	if c.A.d.Kalshi == nil {
		return nil, errors.New("Kalshi is not configured")
	}
	budget := 30
	if a.LabelBudget != nil {
		budget = *a.LabelBudget
	}
	if budget < 0 {
		budget = 0
	}
	fees, err := xvenue.ParseFees(a.Fees)
	if err != nil {
		return nil, err
	}
	c.Status("Checking the arithmetic between Polymarket and Kalshi")
	sc := &xvenue.Scanner{Markets: c.A.d.Markets, Kalshi: c.A.d.Kalshi, Links: c.A.d.Links, Store: c.A.d.Store}
	rep, err := sc.Scan(c.Ctx, xvenue.Request{
		Markets: a.Markets, Subjects: a.Subjects, PerSubject: a.PerSubject,
		LabelBudget: budget, Fees: fees, Tolerance: a.Tol, MinConfidence: a.MinConfidence,
		HoldToSettlement: a.Hold, MinNetCents: a.MinNetCents,
	})
	if err != nil {
		return nil, err
	}
	rows := xvenueTableRows(rep.Rows)
	if len(rows) > 0 {
		_ = c.Out.Table(c.Name("Cross-venue bounds"), "Violated relations after fees; bound checks, not locked trades", rows)
	}
	out := map[string]any{
		"shown_to_user": len(rows) > 0,
		"report":        rep,
	}
	if len(rows) == 0 {
		out["note"] = "No bound violations. A quiet scan is the expected result most of the time."
	} else {
		out["note"] = "Every row is a bound_violation under an LLM-labelled relation; confirm both rulebooks. Kalshi is read-only here, so a tradeable row is still a check, not an executable cross-venue trade."
	}
	return out, nil
}

func xvenueTableRows(rows []xvenue.Row) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		var ks []string
		for _, k := range r.Kalshi {
			ks = append(ks, fmt.Sprintf("%s %.2f/%.2f", k.Market, k.YesBid, k.YesAsk))
		}
		out = append(out, map[string]any{
			"status":       r.Status,
			"relation":     r.Relation,
			"rule":         r.Rule,
			"polymarket":   fmt.Sprintf("%s %.2f/%.2f", r.Polymarket.Market, r.Polymarket.YesBid, r.Polymarket.YesAsk),
			"kalshi":       strings.Join(ks, " | "),
			"violation_c":  r.ViolationCents,
			"fees_c":       r.FeeTotalCents,
			"cheapest":     r.CheapestVenue,
			"net_c":        r.NetEdgeCents,
			"shortfall_c":  r.ShortfallCents,
			"confidence":   r.LabelConfidence,
			"label_source": r.LabelSource,
		})
	}
	return out
}
