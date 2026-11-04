package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Yanuk-K/miradesk/internal/opps"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

func kalshiTools() []*Tool {
	return []*Tool{{
		Name: "kalshi", Label: "Checking Kalshi",
		Description: "Kalshi's public prices as a second opinion on Polymarket questions (Kalshi can't be traded from Miramarket). action=compare: find the Kalshi questions matching a Polymarket market, label how each relates (same / opposite / implies / exclusive / unrelated, cached), and show both venues' quotes and the gap; a cheap Polymarket side becomes a cross-venue lead. action=search: Kalshi open markets whose titles contain all the words of query.",
		Schema: schema([]string{"action"}, map[string]string{
			"action": "string(compare,search)|",
			"market": "string|Polymarket market id/slug/URL (compare)",
			"query":  "string|Words to search Kalshi titles for (search)",
		}),
		Handler: kalshiTool, Timeout: 150 * time.Second, MaxChars: 14000,
	}}
}

func kalshiTool(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Action string `json:"action"`
		Market string `json:"market"`
		Query  string `json:"query"`
	}](args)
	if err != nil {
		return nil, err
	}
	kc := c.A.d.Kalshi
	if kc == nil {
		return nil, errors.New("Kalshi is not configured")
	}
	switch a.Action {
	case "search":
		if a.Query == "" {
			return nil, errors.New("search needs query")
		}
		c.Status("Loading Kalshi's open markets")
		ms, err := kc.Search(c.Ctx, a.Query, 40)
		if err != nil {
			return nil, err
		}
		var rows []map[string]any
		for _, m := range ms {
			rows = append(rows, map[string]any{"ticker": m.Ticker, "event": m.EventTitle, "market": m.Title, "yes": m.YesLabel, "yes_bid": m.YesBid, "yes_ask": m.YesAsk,
				"volume_24h": m.Volume24h, "open_interest": m.OpenInterest, "resolves": m.Resolves().Format("2006-01-02"), "url": m.URL()})
		}
		if len(rows) > 0 {
			_ = c.Out.Table(c.Name("Kalshi: "+short(a.Query, 40)), "Open Kalshi markets", rows)
		}
		return map[string]any{"shown_to_user": len(rows) > 0, "markets": rows}, nil
	case "compare":
		if a.Market == "" {
			return nil, errors.New("compare needs market")
		}
		m, err := findPM(c, a.Market)
		if err != nil {
			return nil, err
		}
		// Price with the market's own schedule where we have it: shares × rate ×
		// p(1−p) at the YES mid, plus the builder fee. The old 2% per side was
		// an invented number that made every cross-venue comparison pessimistic.
		fee := polymarket.BuilderFeeRate
		if m.FeeRate > 0 {
			mid := (m.BestBid + m.BestAsk) / 2
			if mid > 0 && mid < 1 {
				fee += m.FeeRate * (1 - mid)
			}
		}
		if c.A.d.Runs != nil {
			if r, n := c.A.d.Runs.FeeRate(c.Ctx, "polymarket"); n > 0 && r > 0 && r < 0.1 {
				fee = r
			}
		}
		c.Status("Matching against Kalshi")
		ms, err := opps.KalshiMatches(c.Ctx, kc, c.A.d.Links, c.A.d.Markets.PM, m, nil, fee, 6, time.Now())
		if err != nil {
			return nil, err
		}
		var rows []map[string]any
		for _, x := range ms {
			row := map[string]any{"kalshi_market": x.Kalshi.Title, "kalshi_yes": x.Kalshi.YesLabel, "ticker": x.Kalshi.Ticker, "k_bid": x.Kalshi.YesBid, "k_ask": x.Kalshi.YesAsk,
				"pm_bid": x.PMBid, "pm_ask": x.PMAsk, "match": x.Score, "url": x.Kalshi.URL()}
			if x.Label != nil {
				row["relation"], row["confidence"], row["why"] = x.Label.Relation, x.Label.Confidence, x.Label.Reason
			}
			if x.GapPts != nil {
				row["gap_pts"] = *x.GapPts
			}
			if x.Lead != nil {
				row["lead"] = fmt.Sprintf("buy %s at %.3f (%+.1f pts after fees)", x.Lead.Legs[0].Outcome, x.Lead.Legs[0].Price, x.Lead.Edge*100)
			}
			rows = append(rows, row)
		}
		if len(rows) > 0 {
			_ = c.Out.Table(c.Name("Kalshi vs "+short(m.Question, 40)), "Matching Kalshi questions, their relation and quotes", rows)
		}
		return map[string]any{"shown_to_user": len(rows) > 0, "polymarket": m.Question, "matches": rows,
			"note": "Relations are LLM-labelled; read both rulebooks before treating a gap as mispricing. A 'lead' is relative value, not a locked arbitrage."}, nil
	}
	return nil, fmt.Errorf("action must be compare or search")
}
