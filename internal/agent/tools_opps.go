package agent

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/opps"
)

// maxKindShare caps any one kind's share of the rows a list or scan shows (see
// opps.MaxKindShare). It is a display cap: matched counts and the stored inbox
// still include everything.
const maxKindShare = opps.MaxKindShare

func oppTools() []*Tool {
	return []*Tool{{
		Name: "opportunities", Label: "Checking the opportunity inbox",
		Description: "The opportunity scanner's inbox (refreshed in the background). Kinds:\n" +
			"- sum_to_one: exclusive outcomes whose YES asks sum below $1, or whose bids sum above $1. Priced from the order books after fees, with a basket spec.\n" +
			"- ladder: nested markets priced out of order (\"by Oct\" above \"by Dec\", a higher strike above a lower one), with a two-leg spec.\n" +
			"- crypto_threshold: Polymarket crypto price markets vs a lognormal model on the perp price and realized vol; fragile ones are flagged.\n" +
			"- longshot: NO yield on cheap YES near its deadline; needs a thesis.\n" +
			"- funding: Hyperliquid funding far from its 30-day norm.\n" +
			"- basis: long a stock token on Base and short the same ticker's HIP-3 perp, collecting positive funding while the price move cancels; net of both legs' round-trip costs, with a wide token-vs-perp gap flagged as an entry-timing problem.\n" +
			"- news_lag: a news burst on a liquid market whose price is flat.\n" +
			"- catalyst: a liquid market that closes just after a scheduled, important event (FOMC, a FRED release, earnings) and hasn't moved for it; the event is not keyword-matched to the question, so judge relevance with thesis_forecast.\n" +
			"- flow: an unusual large trade (fresh or concentrated wallet, big share of daily volume) in the last 3 hours.\n" +
			"- logical: markets in different events whose relation (implies, exclusive, same, opposite; LLM-labelled once and cached) the books violate; a two-leg basket that pays at least $1. Check both rulebooks.\n" +
			"- cross_venue: a Polymarket side cheaper than the same (or a linked) Kalshi question implies; a relative-value lead (Kalshi isn't tradable here).\n" +
			"- settlement_carry: an outcome is proposed to UMA and still trades under 0.99 while the dispute window runs out; priced from the proposed side's asks after Polymarket's p(1-p) fee and Miramarket's 10 bps, with the expected settlement time. The risk is a dispute (2-4 day delay, can flip); check the proposal against the rules.\n" +
			"action=list (filter by kind, min_score), get (one hit with legs, details and spec), scan (run now; kinds optional), dismiss (id, reason). Arbitrage hits are opportunities only after fees, depth and per-leg minimums; everything else is a lead for thesis_forecast (pass opportunity_id to link them).",
		Schema: schema([]string{"action"}, map[string]string{
			"action":    "string(list,get,scan,dismiss)|",
			"kind":      "string|Comma-separated kinds (list, scan): sum_to_one, ladder, logical, settlement_carry, crypto_threshold, longshot, funding, basis, news_lag, catalyst, flow, cross_venue",
			"status":    "string|list: new (default), all, dismissed, forecast, expired",
			"min_score": "number|list: minimum score 0-100",
			"limit":     "integer|list: max rows (default 25)",
			"offset":    "integer|list: skip the first N matching rows (paging)",
			"id":        "string|Opportunity id (get, dismiss)",
			"reason":    "string|Why it's dismissed",
		}),
		Handler: opportunities, Timeout: 8 * time.Minute, MaxChars: 16000,
	}}
}

func opportunities(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Action   string  `json:"action"`
		Kind     string  `json:"kind"`
		Status   string  `json:"status"`
		MinScore float64 `json:"min_score"`
		Limit    int     `json:"limit"`
		Offset   int     `json:"offset"`
		ID       string  `json:"id"`
		Reason   string  `json:"reason"`
	}](args)
	if err != nil {
		return nil, err
	}
	repo := c.A.d.Opps
	if repo == nil {
		return nil, fmt.Errorf("the opportunity scanner is not configured")
	}
	kinds, err := opps.KindsArg(a.Kind)
	if err != nil {
		return nil, err
	}
	switch a.Action {
	case "list":
		statuses := []string{opps.StatusNew}
		switch a.Status {
		case "", "new":
		case "all":
			statuses = nil
		default:
			statuses = []string{a.Status}
		}
		if a.Limit <= 0 {
			a.Limit = 25
		}
		os, err := repo.List(c.Ctx, statuses, kinds, 300)
		if err != nil {
			return nil, err
		}
		// Rows are added until the serialised payload nears the tool's char cap,
		// so a client never receives a document cut mid-object. has_more and
		// next_offset tell it how to ask for the rest.
		const budget = 12000
		var keep []opps.Opportunity
		matched, used, cut, skipped := 0, 0, false, 0
		for _, o := range os {
			if o.Score < a.MinScore {
				continue
			}
			matched++
			if skipped < a.Offset {
				skipped++
				continue
			}
			if len(keep) >= a.Limit {
				continue
			}
			b, err := json.Marshal(compactOpp(o))
			if err != nil {
				continue
			}
			if used+len(b) > budget {
				cut = true
				continue
			}
			keep = append(keep, o)
			used += len(b)
		}
		// An explicit kind filter is the owner asking for that kind, so it is
		// also how the rows the share cap hides stay reachable; don't cap it.
		kept, omitted := keep, map[string]int{}
		if len(kinds) == 0 {
			kept, omitted = opps.CapByKind(keep, maxKindShare, a.Limit)
		}
		out := map[string]any{"count": len(kept), "matched": matched, "limit": a.Limit,
			"has_more": len(kept) < matched || cut, "opportunities": compactOpps(kept)}
		if len(kept) > 0 {
			// The offset advances over the rows that were selected, including
			// any the cap dropped, so paging doesn't repeat a page.
			out["next_offset"] = a.Offset + len(keep)
		}
		var notes []string
		if cut {
			notes = append(notes, "The reply stopped at the payload size cap. Narrow it with kind, min_score, a smaller limit, or offset.")
		}
		if len(omitted) > 0 {
			out["omitted"] = omitted
			notes = append(notes, capNote(omitted, kept))
		}
		if len(notes) > 0 {
			out["note"] = strings.Join(notes, " ")
		}
		if s := c.A.d.OppScanner; s != nil {
			out["last_scan"] = s.Last()
		}
		if len(kept) > 0 {
			_ = c.Out.Table(c.Name("Opportunities"), "Scanner hits by score", opps.Rows(kept))
			out["shown_to_user"] = true
		} else {
			out["note"] = "Nothing matches. Try status=all, a lower min_score, or action=scan."
		}
		return out, nil
	case "get":
		if a.ID == "" {
			return nil, fmt.Errorf("get needs id")
		}
		return repo.Get(c.Ctx, a.ID)
	case "dismiss":
		if a.ID == "" {
			return nil, fmt.Errorf("dismiss needs id")
		}
		return map[string]any{"dismissed": a.ID}, repo.SetStatus(c.Ctx, a.ID, opps.StatusDismissed, a.Reason)
	case "scan":
		s := c.A.d.OppScanner
		if s == nil {
			return nil, fmt.Errorf("the opportunity scanner is not configured")
		}
		c.Status("Scanning Polymarket and Hyperliquid for opportunities")
		sum, err := s.Scan(c.Ctx, kinds)
		if err != nil {
			return nil, err
		}
		const topN = 15
		os, _ := repo.List(c.Ctx, []string{opps.StatusNew}, kinds, topN)
		kept, omitted := os, map[string]int{}
		if len(kinds) == 0 {
			kept, omitted = opps.CapByKind(os, maxKindShare, topN)
		}
		if len(kept) > 0 {
			_ = c.Out.Table(c.Name("Opportunities"), "Scanner hits by score", opps.Rows(kept))
		}
		out := map[string]any{"shown_to_user": len(kept) > 0, "scan": sum, "top": compactOpps(kept)}
		if len(omitted) > 0 {
			out["omitted"] = omitted
			out["note"] = capNote(omitted, kept)
		}
		return out, nil
	}
	return nil, fmt.Errorf("unknown action %q", a.Action)
}

func compactOpps(os []opps.Opportunity) []map[string]any {
	out := make([]map[string]any, 0, len(os))
	for _, o := range os {
		out = append(out, compactOpp(o))
	}
	return out
}

// capNote is the one-sentence disclosure for a reply the kind cap trimmed: what
// was hidden and the filter that shows it. When even keeping the best row of
// every kind cannot meet the share, the note says the cap was not met.
func capNote(omitted map[string]int, kept []opps.Opportunity) string {
	kinds := make([]string, 0, len(omitted))
	total := 0
	for k, n := range omitted {
		kinds = append(kinds, k)
		total += n
	}
	sort.Strings(kinds)
	parts := make([]string, 0, len(kinds))
	for _, k := range kinds {
		parts = append(parts, fmt.Sprintf("%d %s", omitted[k], k))
	}
	noun, them := "rows", "them"
	if total == 1 {
		noun, them = "row", "it"
	}
	filter := "kind=" + strings.Join(kinds, ",")
	if unmet := capUnmet(kept); unmet != "" {
		return fmt.Sprintf("Omitted %s %s to keep one kind from taking over the inbox, but the %d%% cap cannot be met because too few kinds matched to fill it; see %s with %s.",
			strings.Join(parts, ", "), noun, int(maxKindShare*100), them, filter)
	}
	return fmt.Sprintf("Omitted %s %s to keep one kind from taking over the inbox; see %s with %s.",
		strings.Join(parts, ", "), noun, them, filter)
}

// capUnmet names a kind still above the share after capping, if any.
func capUnmet(kept []opps.Opportunity) string {
	if len(kept) == 0 {
		return ""
	}
	counts := map[string]int{}
	for _, o := range kept {
		counts[o.Kind]++
	}
	worst, n := "", 0
	for k, c := range counts {
		if float64(c) > maxKindShare*float64(len(kept)) && (c > n || (c == n && k < worst)) {
			worst, n = k, c
		}
	}
	return worst
}

// compactOpp is one inbox row as the agent sees it.
func compactOpp(o opps.Opportunity) map[string]any {
	m := map[string]any{"id": o.ID, "kind": o.Kind, "score": o.Score, "title": o.Title, "why": o.Why, "action": o.Action,
		"edge": o.Edge, "return_pct": o.ReturnPct, "days_left": o.DaysLeft, "status": o.Status}
	if o.MarketID != "" {
		m["market_id"] = o.MarketID
	}
	if o.Coin != "" {
		m["coin"] = o.Coin
	}
	if o.Note != "" {
		m["note"] = o.Note
	}
	if o.MinUSD > 0 {
		m["min_principal_usd"] = o.MinUSD
	}
	if o.ThesisID != "" {
		m["thesis_id"] = o.ThesisID
	}
	return m
}
