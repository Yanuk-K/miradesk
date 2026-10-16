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
		o := Opportunity{ID: oppID(KindFlow, w.MarketID, w.Wallet), Kind: KindFlow, Venue: "polymarket", URL: w.URL, MarketID: w.MarketID,
			DaysLeft: w.DaysLeft, Liquidity: w.Liquidity,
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
