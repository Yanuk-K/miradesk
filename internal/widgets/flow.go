package widgets

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/flow"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// Polymarket flow: whale feed, tape, holders, trader drill-down, leaderboard.

func (s *Server) flowDefs() []*Def {
	trader := Param{Name: "trader", Value: "", Label: "Wallet (0x…)", Type: "text"}
	return []*Def{
		{ID: "mm_pm_flow", Name: "Polymarket — Whale Flow", Description: "Large recent trades scored for unusual flow: size, share of the market's daily volume, fresh or concentrated wallets, longshot buys, closeness to resolution. Click a market to investigate the trade, a trader to drill down.",
			Category: "Miramarket", SubCategory: "Polymarket", Type: "table", Endpoint: "widgets/pm/flow", GridData: grid(26, 16), Source: []string{"Polymarket"},
			Params: []Param{{Name: "min_usd", Value: 5000, Label: "Min $", Type: "number"}, {Name: "hours", Value: 6, Label: "Hours", Type: "number"},
				{Name: "sports", Value: false, Label: "Include sports", Type: "boolean"}, groupParam("market", ""), groupParam("trader", "")},
			Data: cols(col("question", "Market", "text", append([]any{"pinned", "left", "width", 300}, sendToAgent("Investigate this whale trade: {name} ({wallet}) {side} ${usd} of {outcome} at {price} in **{question}** (market {market_id}). Who is this trader (record, other positions), was the news already public, and is the trade informative? Use polymarket_flow.")...)...),
				col("time", "Time (UTC)", "text"), col("side", "Side", "text"), col("outcome", "Outcome", "text"), col("price", "Price", "number"),
				col("usd", "Size $", "number", "formatterFn", "int"), col("score", "Score", "number"), col("flags", "Flags", "text", "width", 220),
				col("name", "Trader", "text", groupBy("trader", "wallet")...), col("market_id", "Market ID", "text", groupBy("market", "market_id")...),
				col("wallet", "Wallet", "text", "hide", true)),
			Refetch: 60000, handler: s.pmFlow},
		{ID: "mm_pm_leaders", Name: "Polymarket — Leaderboard", Description: "Top traders by PnL or volume over a day, week, month or all time. Click a trader to drill down.",
			Category: "Miramarket", SubCategory: "Polymarket", Type: "table", Endpoint: "widgets/pm/leaders", GridData: grid(14, 16), Source: []string{"Polymarket"},
			Params: []Param{{Name: "period", Value: "week", Label: "Period", Type: "text", Options: opts("Day=day", "Week=week", "Month=month", "All=all")},
				{Name: "order", Value: "pnl", Label: "Rank by", Type: "text", Options: opts("PnL=pnl", "Volume=vol")}, groupParam("trader", "")},
			Data: cols(col("rank", "#", "number", "width", 50), col("name", "Trader", "text", groupBy("trader", "wallet")...),
				col("pnl_usd", "PnL $", "number", "renderFn", "greenRed", "formatterFn", "int"), col("volume_usd", "Volume $", "number", "formatterFn", "int"),
				col("wallet", "Wallet", "text", "hide", true)),
			Refetch: 300000, handler: s.pmLeaders},
		{ID: "mm_pm_trader", Name: "Polymarket — Trader", Description: "One wallet: portfolio value, markets traded, biggest open positions with PnL, best settled positions and recent activity.",
			Category: "Miramarket", SubCategory: "Polymarket", Type: "markdown", Endpoint: "widgets/pm/trader", GridData: grid(20, 20), Source: []string{"Polymarket"},
			Params: []Param{trader}, Refetch: 120000, handler: s.pmTrader},
		{ID: "mm_pm_holders", Name: "Polymarket — Top Holders", Description: "Largest holders of each outcome of a market. Click a holder to drill down.",
			Category: "Miramarket", SubCategory: "Polymarket", Type: "table", Endpoint: "widgets/pm/holders", GridData: grid(20, 12), Source: []string{"Polymarket"},
			Params: []Param{{Name: "market", Value: "", Label: "Market", Type: "text"}, groupParam("trader", "")},
			Data: cols(col("outcome", "Outcome", "text"), col("name", "Holder", "text", groupBy("trader", "wallet")...), col("shares", "Shares", "number", "formatterFn", "int"),
				col("wallet", "Wallet", "text", "hide", true)),
			Refetch: 120000, handler: s.pmHolders},
		{ID: "mm_pm_tape", Name: "Polymarket — Tape", Description: "Recent fills in one market, live when streaming is on.",
			Category: "Miramarket", SubCategory: "Polymarket", Type: "table", Endpoint: "widgets/pm/tape", GridData: grid(20, 12), Source: []string{"Polymarket"},
			Params: []Param{{Name: "market", Value: "", Label: "Market", Type: "text"}, groupParam("trader", "")},
			Data: cols(col("time", "Time (UTC)", "text"), col("side", "Side", "text"), col("outcome", "Outcome", "text"), col("price", "Price", "number"),
				col("size", "Shares", "number", "formatterFn", "int"), col("usd", "$", "number", "formatterFn", "int"), col("name", "Trader", "text", groupBy("trader", "wallet")...),
				col("wallet", "Wallet", "text", "hide", true)),
			Refetch: 20000, handler: s.pmTape},
	}
}

func (s *Server) pmFlow(ctx context.Context, q query) (any, error) {
	ws, err := flow.Whales(ctx, s.M.PM, flow.Options{MinUSD: q.f("min_usd", 5000), Hours: q.f("hours", 6), IncludeSports: q.b("sports", false), Limit: 60}, time.Now())
	if err != nil {
		return nil, err
	}
	return FlowRows(ws), nil
}

// FlowRows is the table view of whale trades.
func FlowRows(ws []flow.Whale) []map[string]any {
	out := make([]map[string]any, 0, len(ws))
	for _, w := range ws {
		out = append(out, map[string]any{"time": time.Unix(w.Time, 0).UTC().Format("01-02 15:04"), "question": w.Question, "side": w.Side, "outcome": w.Outcome,
			"price": w.Price, "usd": math.Round(w.USD), "score": w.Score, "flags": strings.Join(w.Flags, ", "), "name": w.Name, "wallet": w.Wallet,
			"market_id": w.MarketID, "days_left": w.DaysLeft, "share_of_volume": math.Round(w.Share*1000) / 1000})
	}
	return out
}

func (s *Server) pmLeaders(ctx context.Context, q query) (any, error) {
	ls, err := s.M.PM.Leaderboard(ctx, q.s("period", "week"), q.s("order", "pnl"), 50)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(ls))
	for _, l := range ls {
		out = append(out, map[string]any{"rank": l.Rank, "name": l.Name, "wallet": l.Wallet, "pnl_usd": math.Round(l.PnL), "volume_usd": math.Round(l.Volume)})
	}
	return out, nil
}

// conditionOf resolves a market reference (empty = the busiest market, as
// the other Polymarket widgets do).
func (s *Server) conditionOf(ctx context.Context, ref string) (*polymarket.Market, error) {
	return s.resolvePM(ctx, ref)
}

func (s *Server) pmHolders(ctx context.Context, q query) (any, error) {
	m, err := s.conditionOf(ctx, q.s("market", ""))
	if err != nil {
		return nil, err
	}
	hs, err := s.M.PM.Holders(ctx, m.ConditionID, 20)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(hs))
	for _, h := range hs {
		out = append(out, map[string]any{"outcome": outcomeLabel(m.Outcomes, h.Outcome), "name": h.Name, "wallet": h.Wallet, "shares": math.Round(h.Amount)})
	}
	return out, nil
}

func (s *Server) pmTape(ctx context.Context, q query) (any, error) {
	m, err := s.conditionOf(ctx, q.s("market", ""))
	if err != nil {
		return nil, err
	}
	ts, err := s.M.PM.Tape(ctx, polymarket.TapeFilter{ConditionID: m.ConditionID, Limit: 100})
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(ts))
	for _, t := range ts {
		out = append(out, map[string]any{"time": time.Unix(t.Time, 0).UTC().Format("01-02 15:04:05"), "side": t.Side, "outcome": t.Outcome, "price": t.Price,
			"size": math.Round(t.Size), "usd": math.Round(t.USD), "name": t.Name, "wallet": t.Wallet})
	}
	var topics []string
	for _, t := range m.TokenIDs {
		topics = append(topics, "pm:trades:"+t)
	}
	return map[string]any{"rows": out, "_live": map[string]any{"topics": topics, "labels": m.Outcomes, "mode": "tape", "dollars": true}}, nil
}

func (s *Server) pmTrader(ctx context.Context, q query) (any, error) {
	w := strings.TrimSpace(q.s("trader", ""))
	if w == "" {
		return "Pick a trader: click a name in Whale Flow, Leaderboard, Top Holders or Tape.", nil
	}
	return TraderMarkdown(ctx, s.M.PM, w)
}

// TraderMarkdown renders a wallet summary.
func TraderMarkdown(ctx context.Context, pm *polymarket.Client, wallet string) (string, error) {
	t, err := flow.LookupTrader(ctx, pm, wallet)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## %s\n`%s` · [profile](%s)\n\n", t.Name, t.Wallet, t.Profile)
	fmt.Fprintf(&b, "| Portfolio | Markets traded | Open PnL (top %d) | Realized (top %d settled) |\n|---|---|---|---|\n| $%.0f | %d | %s | %s |\n\n",
		len(t.Positions), len(t.Settled), t.Value, t.Traded, signed(t.OpenPnL), signed(t.Realized))
	if len(t.Positions) > 0 {
		b.WriteString("### Biggest open positions\n| Market | Outcome | Value | Avg → now | PnL |\n|---|---|---|---|---|\n")
		for _, p := range t.Positions {
			fmt.Fprintf(&b, "| %s | %s | $%.0f | %.3f → %.3f | %s (%+.0f%%) |\n", cell(short(p.Title, 70)), p.Outcome, p.CurrentValue, p.AvgPrice, p.CurPrice, signed(p.CashPnL), p.PercentPnL)
		}
	}
	if len(t.Settled) > 0 {
		b.WriteString("\n### Best settled positions\n| Market | Outcome | Avg price | Realized |\n|---|---|---|---|\n")
		for _, p := range t.Settled {
			fmt.Fprintf(&b, "| %s | %s | %.3f | %s |\n", cell(short(p.Title, 70)), p.Outcome, p.AvgPrice, signed(p.RealizedPnL))
		}
	}
	if len(t.Activity) > 0 {
		b.WriteString("\n### Recent activity\n| Time (UTC) | Action | Market | Outcome | Price | $ |\n|---|---|---|---|---|---|\n")
		for _, a := range t.Activity {
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %.3f | %.0f |\n", time.Unix(a.Time, 0).UTC().Format("01-02 15:04"), a.Side, cell(short(a.Title, 60)), a.Outcome, a.Price, a.USD)
		}
	}
	return b.String(), nil
}

func signed(v float64) string {
	if v >= 0 {
		return fmt.Sprintf("+$%.0f", v)
	}
	return fmt.Sprintf("−$%.0f", -v)
}

// outcomeLabel maps the data-api's outcome index ("0") to the market's label.
func outcomeLabel(outcomes []string, idx string) string {
	for i, o := range outcomes {
		if fmt.Sprint(i) == idx {
			return o
		}
	}
	return idx
}
