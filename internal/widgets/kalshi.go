package widgets

import (
	"context"
	"fmt"
	"time"

	"github.com/Yanuk-K/miradesk/internal/opps"
)

func (s *Server) kalshiDefs() []*Def {
	return []*Def{
		{ID: "mm_pm_kalshi", Name: "Polymarket vs Kalshi", Description: "The Kalshi questions matching a Polymarket market: how they relate (LLM-labelled, cached), both venues' quotes and the gap.",
			Category: "Miramarket", SubCategory: "Polymarket", Type: "table", Endpoint: "widgets/pm/kalshi", GridData: grid(26, 10), Source: []string{"Kalshi", "Polymarket"},
			Params: []Param{{Name: "market", Value: "", Label: "Market (id / slug / URL)", Type: "text"}},
			Data: cols(col("kalshi_market", "Kalshi market", "text", "width", 300), col("relation", "Relation", "text"), col("confidence", "Conf.", "number"),
				col("k_bid", "K bid", "number"), col("k_ask", "K ask", "number"), col("pm_bid", "PM bid", "number"), col("pm_ask", "PM ask", "number"),
				col("gap_pts", "Gap pts", "number", "renderFn", "greenRed"), col("lead", "Lead", "text", "width", 200), col("why", "Why", "text", "width", 260),
				col("url", "Kalshi", "text")),
			Refetch: 120000, handler: s.pmKalshi},
	}
}

func (s *Server) pmKalshi(ctx context.Context, q query) (any, error) {
	if s.Kalshi == nil {
		return nil, fmt.Errorf("Kalshi is not configured")
	}
	m, err := s.resolvePM(ctx, q.s("market", ""))
	if err != nil {
		return nil, err
	}
	fee := 0.02
	if s.Runs != nil {
		if r, n := s.Runs.FeeRate(ctx, "polymarket"); n > 0 {
			fee = r
		}
	}
	ms, err := opps.KalshiMatches(ctx, s.Kalshi, s.Links, s.M.PM, m, nil, fee, 5, time.Now())
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, x := range ms {
		row := map[string]any{"kalshi_market": x.Kalshi.Title + yesLabel(x.Kalshi.YesLabel), "k_bid": x.Kalshi.YesBid, "k_ask": x.Kalshi.YesAsk,
			"pm_bid": x.PMBid, "pm_ask": x.PMAsk, "url": x.Kalshi.URL(), "relation": "unlabelled"}
		if x.Label != nil {
			row["relation"], row["confidence"], row["why"] = x.Label.Relation, x.Label.Confidence, x.Label.Reason
		}
		if x.GapPts != nil {
			row["gap_pts"] = *x.GapPts
		}
		if x.Lead != nil {
			row["lead"] = fmt.Sprintf("buy %s at %.3f (%+.1f pts)", x.Lead.Legs[0].Outcome, x.Lead.Legs[0].Price, x.Lead.Edge*100)
		}
		out = append(out, row)
	}
	return out, nil
}

func yesLabel(s string) string {
	if s == "" || s == "Yes" {
		return ""
	}
	return " — " + s
}
