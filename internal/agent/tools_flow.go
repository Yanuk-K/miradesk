package agent

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/flow"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

func flowTools() []*Tool {
	return []*Tool{{
		Name: "polymarket_flow", Label: "Reading Polymarket flow",
		Description: "Who is trading what on Polymarket.\n" +
			"- action=whales: recent large trades scored for unusual flow (size, share of the market's daily volume, fresh or concentrated wallets, longshot buys, near resolution), plus net flow per market. Sports are excluded unless include_sports.\n" +
			"- action=trader: a wallet's portfolio value, markets traded, open positions with PnL, best settled positions and recent activity.\n" +
			"- action=holders: the top holders of each outcome of a market.\n" +
			"- action=tape: recent fills in one market.\n" +
			"- action=leaderboard: top traders by PnL or volume (period day/week/month/all).\n" +
			"Use it to judge whether a big trade is informed: a fresh wallet with a concentrated bet before news is different from a market maker or a long-time winner rebalancing.",
		Schema: schema([]string{"action"}, map[string]string{
			"action":         "string(whales,trader,holders,tape,leaderboard)|",
			"market":         "string|Polymarket market id/slug/URL (holders, tape; optional filter for whales)",
			"wallet":         "string|0x… wallet (trader)",
			"min_usd":        "number|whales: minimum trade size in $ (default 5000)",
			"hours":          "number|whales: look-back in hours (default 6)",
			"include_sports": "boolean|whales: include sports and esports markets",
			"period":         "string(day,week,month,all)|leaderboard period (default week)",
			"order":          "string(pnl,vol)|leaderboard ranking (default pnl)",
		}),
		Handler: polymarketFlow, Timeout: 90 * time.Second, MaxChars: 16000,
	}}
}

func polymarketFlow(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Action        string  `json:"action"`
		Market        string  `json:"market"`
		Wallet        string  `json:"wallet"`
		MinUSD        float64 `json:"min_usd"`
		Hours         float64 `json:"hours"`
		IncludeSports bool    `json:"include_sports"`
		Period        string  `json:"period"`
		Order         string  `json:"order"`
	}](args)
	if err != nil {
		return nil, err
	}
	pm := c.A.d.Markets.PM
	market := func() (*polymarket.Market, error) {
		if a.Market == "" {
			return nil, fmt.Errorf("%s needs market", a.Action)
		}
		return findPM(c, a.Market)
	}
	switch a.Action {
	case "whales":
		ws, err := flow.Whales(c.Ctx, pm, flow.Options{MinUSD: a.MinUSD, Hours: a.Hours, IncludeSports: a.IncludeSports, Limit: 40}, time.Now())
		if err != nil {
			return nil, err
		}
		if a.Market != "" {
			m, err := market()
			if err != nil {
				return nil, err
			}
			var keep []flow.Whale
			for _, w := range ws {
				if strings.EqualFold(w.ConditionID, m.ConditionID) {
					keep = append(keep, w)
				}
			}
			ws = keep
		}
		rows := whaleRows(ws)
		if len(rows) > 0 {
			_ = c.Out.Table(c.Name("Whale flow"), "Large trades scored for unusual flow", rows)
		}
		top := rows
		if len(top) > 15 {
			top = top[:15]
		}
		return map[string]any{"shown_to_user": len(rows) > 0, "trades": len(ws), "top": top, "net_flow": flow.NetFlow(ws, 8)}, nil
	case "trader":
		t, err := flow.LookupTrader(c.Ctx, pm, a.Wallet)
		if err != nil {
			return nil, err
		}
		var rows []map[string]any
		for _, p := range t.Positions {
			rows = append(rows, map[string]any{"market": p.Title, "outcome": p.Outcome, "value_usd": math.Round(p.CurrentValue), "avg_price": p.AvgPrice,
				"price": p.CurPrice, "pnl_usd": math.Round(p.CashPnL), "pnl_pct": math.Round(p.PercentPnL)})
		}
		if len(rows) > 0 {
			_ = c.Out.Table(c.Name("Positions: "+short(t.Name, 30)), "Open positions by value", rows)
		}
		return t, nil
	case "holders":
		m, err := market()
		if err != nil {
			return nil, err
		}
		hs, err := pm.Holders(c.Ctx, m.ConditionID, 20)
		if err != nil {
			return nil, err
		}
		var rows []map[string]any
		for _, h := range hs {
			outcome := h.Outcome
			if i, err := strconv.Atoi(h.Outcome); err == nil && i < len(m.Outcomes) {
				outcome = m.Outcomes[i]
			}
			rows = append(rows, map[string]any{"outcome": outcome, "holder": h.Name, "wallet": h.Wallet, "shares": math.Round(h.Amount)})
		}
		_ = c.Out.Table(c.Name("Holders: "+short(m.Question, 40)), m.Question, rows)
		return map[string]any{"shown_to_user": true, "market": m.Question, "holders": rows}, nil
	case "tape":
		m, err := market()
		if err != nil {
			return nil, err
		}
		ts, err := pm.Tape(c.Ctx, polymarket.TapeFilter{ConditionID: m.ConditionID, Limit: 100})
		if err != nil {
			return nil, err
		}
		var rows []map[string]any
		buy, sell := 0.0, 0.0
		for _, t := range ts {
			rows = append(rows, map[string]any{"time": tsec(t.Time), "side": t.Side, "outcome": t.Outcome, "price": t.Price, "usd": math.Round(t.USD), "trader": t.Name, "wallet": t.Wallet})
			if t.Side == "BUY" {
				buy += t.USD
			} else {
				sell += t.USD
			}
		}
		_ = c.Out.Table(c.Name("Tape: "+short(m.Question, 40)), "Recent fills", rows)
		return map[string]any{"shown_to_user": true, "market": m.Question, "fills": len(rows), "buy_usd": math.Round(buy), "sell_usd": math.Round(sell)}, nil
	case "leaderboard":
		ls, err := pm.Leaderboard(c.Ctx, a.Period, a.Order, 25)
		if err != nil {
			return nil, err
		}
		_ = c.Out.Table(c.Name("Polymarket leaderboard"), "Top traders", leaderRows(ls))
		return map[string]any{"shown_to_user": true, "leaders": ls}, nil
	}
	return nil, fmt.Errorf("unknown action %q", a.Action)
}

func whaleRows(ws []flow.Whale) []map[string]any {
	rows := make([]map[string]any, 0, len(ws))
	for _, w := range ws {
		rows = append(rows, map[string]any{"time": tsec(w.Time), "market": w.Question, "market_id": w.MarketID, "side": w.Side, "outcome": w.Outcome,
			"price": w.Price, "usd": math.Round(w.USD), "score": w.Score, "flags": strings.Join(w.Flags, ", "), "trader": w.Name, "wallet": w.Wallet,
			"wallet_markets": w.Traded, "days_left": w.DaysLeft})
	}
	return rows
}

func leaderRows(ls []polymarket.Leader) []map[string]any {
	rows := make([]map[string]any, 0, len(ls))
	for _, l := range ls {
		rows = append(rows, map[string]any{"rank": l.Rank, "trader": l.Name, "wallet": l.Wallet, "pnl_usd": math.Round(l.PnL), "volume_usd": math.Round(l.Volume)})
	}
	return rows
}
