package agent

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/opps"
)

// maxGroupShare caps any one kind's, and any one subject's, share of the rows
// a list or scan shows (see opps.MaxSharePerGroup). It is a display cap:
// matched counts and the stored inbox still include everything.
const maxGroupShare = opps.MaxSharePerGroup

// capWindow is how many candidate rows the display caps get to choose from per
// row the caller asked for. One kind can otherwise fill the whole window.
const capWindow = 8

// capWindowSize is the number of rows to collect before the display caps run.
// Floor 60 and ceiling 300 are measured, not round numbers: under 60 a
// tier-ordered page of 8 was entirely one kind and the caps trimmed it to a
// single row while 53 had matched; 300 is where the store query stops being
// worth the rows nobody renders.
func capWindowSize(limit int) int {
	n := limit * capWindow
	if n < 60 {
		n = 60
	}
	if n > 300 {
		n = 300
	}
	return n
}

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
			"Every row also has a subject (crypto, stocks, politics, geopolitics, economy, sports, culture, weather, other) derived from the market itself, not from the kind: a BTC ladder, a BTC whale and a BTC event are all crypto. Both kind and subject are capped at 40% of the inbox, so filter by subject (subject=crypto) or kind to see what a cap held back.\n" +
			"action=list (filter by kind, subject, min_score), get (one hit with legs, details and spec), scan (run now; kinds and subject optional), dismiss (id, reason). Arbitrage hits are opportunities only after fees, depth and per-leg minimums; everything else is a lead for thesis_forecast (pass opportunity_id to link them).",
		Schema: schema([]string{"action"}, map[string]string{
			"action":    "string(list,get,scan,dismiss)|",
			"kind":      "string|Comma-separated kinds (list, scan): sum_to_one, ladder, logical, settlement_carry, crypto_threshold, longshot, funding, basis, news_lag, catalyst, flow, cross_venue",
			"subject":   "string|list, scan: only this subject (crypto, stocks, politics, geopolitics, economy, sports, culture, weather, other)",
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
		Subject  string  `json:"subject"`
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
		subject := strings.ToLower(strings.TrimSpace(a.Subject))
		// Rows are added until the serialised payload nears the tool's char cap,
		// so a client never receives a document cut mid-object. has_more and
		// next_offset tell it how to ask for the rest.
		const budget = 12000
		// The caps below are display caps: they need a superset to choose from, or
		// a tier-ordered window that is all one kind trims itself to its single
		// best row and the inbox reads empty while 50 rows matched. Collect a
		// window, cap, then trim to the caller's limit.
		collectLimit := capWindowSize(a.Limit)
		var keep []opps.Opportunity
		matched, used, cut, skipped := 0, 0, false, 0
		for _, o := range os {
			if o.Score < a.MinScore {
				continue
			}
			if subject != "" && !strings.EqualFold(o.SubjectOrOther(), subject) {
				continue
			}
			matched++
			if skipped < a.Offset {
				skipped++
				continue
			}
			if len(keep) >= collectLimit {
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
		// An explicit kind or subject filter is the owner asking for that group,
		// so it is also how the rows a cap hides stay reachable; don't cap the
		// dimension that was filtered. Both caps still run when neither is set:
		// crypto arrives as a longshot, a flow and a catalyst at once.
		kept := keep
		kindOmitted, subjectOmitted := map[string]int{}, map[string]int{}
		if len(kinds) == 0 {
			kept, kindOmitted = opps.CapByKind(kept, maxGroupShare, a.Limit)
		}
		if subject == "" {
			kept, subjectOmitted = opps.CapBySubject(kept, maxGroupShare, a.Limit)
		}
		if len(kept) > a.Limit {
			kept = kept[:a.Limit]
		}
		out := map[string]any{"count": len(kept), "matched": matched, "limit": a.Limit,
			"has_more": len(kept) < matched || cut, "ranking": opps.Ranking, "opportunities": compactOpps(kept)}
		if len(kept) > 0 {
			// The offset advances over the rows that were selected, including
			// any the cap dropped, so paging doesn't repeat a page.
			out["next_offset"] = a.Offset + len(keep)
		}
		var notes []string
		if cut {
			notes = append(notes, "The reply stopped at the payload size cap. Narrow it with kind, min_score, a smaller limit, or offset.")
		}
		if omitted := mergeCounts(kindOmitted, subjectOmitted); len(omitted) > 0 {
			out["omitted"] = omitted
			notes = append(notes, capNote(kindOmitted, subjectOmitted, kept))
		}
		if len(notes) > 0 {
			out["note"] = strings.Join(notes, " ")
		}
		if s := c.A.d.OppScanner; s != nil {
			out["last_scan"] = s.Last()
		}
		if len(kept) > 0 {
			_ = c.Out.Table(c.Name("Opportunities"), "Scanner hits by edge tier, then score", opps.Rows(kept))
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
		subject := strings.ToLower(strings.TrimSpace(a.Subject))
		n := topN
		if subject != "" {
			n = 300 // filter first, then take the top of the subject
		}
		os, _ := repo.List(c.Ctx, []string{opps.StatusNew}, kinds, n)
		kept := os
		if subject != "" {
			filtered := make([]opps.Opportunity, 0, len(os))
			for _, o := range os {
				if strings.EqualFold(o.SubjectOrOther(), subject) {
					filtered = append(filtered, o)
				}
			}
			kept = filtered
		}
		kindOmitted, subjectOmitted := map[string]int{}, map[string]int{}
		if len(kinds) == 0 {
			kept, kindOmitted = opps.CapByKind(kept, maxGroupShare, topN)
		}
		if subject == "" {
			kept, subjectOmitted = opps.CapBySubject(kept, maxGroupShare, topN)
		}
		if len(kept) > 0 {
			_ = c.Out.Table(c.Name("Opportunities"), "Scanner hits by edge tier, then score", opps.Rows(kept))
		}
		out := map[string]any{"shown_to_user": len(kept) > 0, "scan": sum, "ranking": opps.Ranking, "top": compactOpps(kept)}
		if omitted := mergeCounts(kindOmitted, subjectOmitted); len(omitted) > 0 {
			out["omitted"] = omitted
			out["note"] = capNote(kindOmitted, subjectOmitted, kept)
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

// capNote is the disclosure for a reply a cap trimmed: what was hidden and the
// filter that shows it. Kinds and subjects are reported separately because
// each is reachable through its own filter.
func capNote(kindOmitted, subjectOmitted map[string]int, kept []opps.Opportunity) string {
	var notes []string
	if len(kindOmitted) > 0 {
		notes = append(notes, groupNote(kindOmitted, "kind", "kinds",
			groupShare(kept, func(o opps.Opportunity) string { return o.Kind })))
	}
	if len(subjectOmitted) > 0 {
		notes = append(notes, groupNote(subjectOmitted, "subject", "subjects",
			groupShare(kept, func(o opps.Opportunity) string { return o.SubjectOrOther() })))
	}
	return strings.Join(notes, " ")
}

// groupNote renders one cap's disclosure. unmet names a group still above the
// share after capping, if any.
func groupNote(omitted map[string]int, filter, plural, unmet string) string {
	names := make([]string, 0, len(omitted))
	total := 0
	for k, n := range omitted {
		names = append(names, k)
		total += n
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, k := range names {
		parts = append(parts, fmt.Sprintf("%d %s", omitted[k], k))
	}
	noun, them := "rows", "them"
	if total == 1 {
		noun, them = "row", "it"
	}
	filterArg := filter + "=" + strings.Join(names, ",")
	if unmet != "" {
		return fmt.Sprintf("Omitted %s %s to keep one %s from taking over the inbox, but the %d%% cap cannot be met because too few %s matched to fill it; see %s with %s.",
			strings.Join(parts, ", "), noun, filter, int(maxGroupShare*100), plural, them, filterArg)
	}
	return fmt.Sprintf("Omitted %s %s to keep one %s from taking over the inbox; see %s with %s.",
		strings.Join(parts, ", "), noun, filter, them, filterArg)
}

// groupShare names a group still above the share after capping, if any.
func groupShare(kept []opps.Opportunity, group func(opps.Opportunity) string) string {
	if len(kept) == 0 {
		return ""
	}
	counts := map[string]int{}
	for _, o := range kept {
		counts[group(o)]++
	}
	worst, n := "", 0
	for k, c := range counts {
		if float64(c) > maxGroupShare*float64(len(kept)) && (c > n || (c == n && k < worst)) {
			worst, n = k, c
		}
	}
	return worst
}

// mergeCounts folds the two caps' omission counts into one map for the reply.
// Kind slugs and subject names don't overlap, so the keys stay unambiguous.
func mergeCounts(ms ...map[string]int) map[string]int {
	out := map[string]int{}
	for _, m := range ms {
		for k, n := range m {
			out[k] += n
		}
	}
	return out
}

// compactOpp is one inbox row as the agent sees it.
func compactOpp(o opps.Opportunity) map[string]any {
	tier, class, _ := opps.EdgeTier(o.Kind)
	m := map[string]any{"id": o.ID, "kind": o.Kind, "edge_class": class, "rank_tier": tier, "subject": o.SubjectOrOther(), "underlying": o.Underlying, "underlying_note": o.UnderlyingNote, "score": o.Score, "title": o.Title, "why": o.Why, "action": o.Action,
		"edge": o.Edge, "edge_cents": r(o.Edge*100, 2), "edge_roi": o.ReturnPct, "return_pct": o.ReturnPct, "days_left": o.DaysLeft, "status": o.Status}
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
