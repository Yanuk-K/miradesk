package opps

import (
	"fmt"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/flow"
)

// Flow turns the last few hours' most unusual trades (score ≥ 60) into
// leads: someone may know something, or may be about to move the price.
func Flow(ws []flow.Whale, now time.Time) []Opportunity {
	var out []Opportunity
	for _, w := range ws {
		if w.Score < 60 || w.MarketID == "" || now.Sub(time.Unix(w.Time, 0)) > 3*time.Hour {
			continue
		}
		// A market that has already ended, or one pinned at its limit, is not a
		// lead: you cannot enter it, and a whale buying NO at 0.99 has nothing
		// left to take. Both showed up as "d=-0.8 d ... buy $176k of No at
		// 0.990" after the market had resolved.
		if w.DaysLeft <= 0 || w.Mid >= 0.995 || w.Mid <= 0.005 {
			continue
		}
		// The market's own tags are not on the whale, but its sports flag is
		// enough to keep a game out of the politics/economy reads.
		var tags []string
		if w.Sports {
			tags = []string{"sports"}
		}
		o := Opportunity{ID: oppID(KindFlow, w.MarketID, w.Wallet), Kind: KindFlow, Venue: "polymarket", URL: w.URL, MarketID: w.MarketID,
			DaysLeft: w.DaysLeft, Liquidity: w.Liquidity, Subject: subjectOf(w.Question, tags, ""),
			Title: fmt.Sprintf("%s %s $%.0f of %s at %.3f: %s", w.Name, strings.ToLower(w.Side), w.USD, w.Outcome, w.Price, short(w.Question, 70)),
			Why: fmt.Sprintf("Flow score %.0f: %s. Trade at %s UTC; the market now trades the outcome at %.3f.", w.Score, strings.Join(w.Flags, ", "),
				time.Unix(w.Time, 0).UTC().Format("Jan 2 15:04"), w.Mid),
			Action: "Look up the trader (polymarket_flow action=trader) and the news; if the trade looks informed, run thesis_forecast before following it.",
			Details: map[string]any{"wallet": w.Wallet, "trader": w.Name, "side": w.Side, "outcome": w.Outcome, "price": w.Price, "usd": w.USD,
				"share_of_volume": w.Share, "wallet_markets_traded": w.Traded, "flow_score": w.Score}}
		o.Score = round(w.Score*0.6, 1)
		out = append(out, o)
	}
	return out
}
