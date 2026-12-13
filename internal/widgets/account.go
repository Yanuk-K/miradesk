package widgets

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/account"
)

// Account widgets: holdings across the Miramarket account's wallets (the
// Polymarket CLOB V2 deposit/proxy wallet and the owner wallet), merged and
// tagged by wallet. See internal/account.

func (s *Server) accountDefs() []*Def {
	wallet := Param{Name: "wallet", Value: "all", Label: "Wallet", Type: "text", Options: opts("Both=all", "Proxy (CLOB V2 deposit)=proxy", "Owner=owner")}
	src := []string{"miramarket-cli", "Polymarket", "Hyperliquid"}
	return []*Def{
		{ID: "mm_acct_summary", Name: "Account — Summary", Description: "Cash, positions value, open and realized PnL across the proxy (CLOB V2 deposit) and owner wallets.",
			Category: "Miramarket", SubCategory: "Account", Type: "metric", Endpoint: "widgets/account/summary", GridData: grid(40, 5), Source: src,
			Refetch: 30000, handler: s.acctSummary},
		{ID: "mm_acct_positions", Name: "Account — Positions", Description: "Open positions in both wallets (Polymarket, Hyperliquid, stocks) with cost, value and PnL; resolved ones awaiting redemption below.",
			Category: "Miramarket", SubCategory: "Account", Type: "table", Endpoint: "widgets/account/positions", GridData: grid(40, 12), Source: src,
			Params: []Param{wallet, {Name: "status", Value: "open", Label: "Show", Type: "text", Options: opts("Open=open", "Open + resolved=all")}, groupParam("market", "")},
			Data: cols(col("wallet", "Wallet", "text", "pinned", "left", "width", 80), col("venue", "Venue", "text"),
				col("market", "Market", "text", append([]any{"width", 340}, sendToAgent("Review my position in **{market}** ({outcome}, {wallet} wallet): size {size} at avg {avg_price}, now {price}. Should I hold, add or exit, and what would change my mind?")...)...),
				col("outcome", "Side", "text"), col("size", "Size", "number"), col("avg_price", "Avg", "number"), col("price", "Price", "number"),
				col("cost_usd", "Cost $", "number"), col("value_usd", "Value $", "number"), col("pnl_usd", "PnL $", "number", "renderFn", "greenRed"),
				col("pnl_pct", "PnL %", "number", "renderFn", "greenRed"), col("status", "Status", "text"), col("end_date", "Ends", "text"),
				col("resolution", "Resolution", "text", "width", 240), col("detail", "Lev · liq · funding", "text"), col("slug", "Market (slug)", "text", groupBy("market", "slug")...)),
			Refetch: 30000, handler: s.acctPositions},
		{ID: "mm_acct_activity", Name: "Account — Activity", Description: "Recent fills, redemptions and splits in both wallets, newest first.",
			Category: "Miramarket", SubCategory: "Account", Type: "table", Endpoint: "widgets/account/activity", GridData: grid(20, 14), Source: src,
			Params: []Param{wallet, groupParam("market", "")},
			Data: cols(col("time", "Time (UTC)", "text"), col("wallet", "Wallet", "text"), col("side", "Side", "text"),
				col("market", "Market", "text", "width", 260), col("outcome", "Outcome", "text"), col("price", "Price", "number"),
				col("size", "Size", "number"), col("usd", "$", "number"), col("slug", "Market (slug)", "text", groupBy("market", "slug")...)),
			Refetch: 30000, handler: s.acctActivity},
		{ID: "mm_acct_settled", Name: "Account — Settled", Description: "Closed Polymarket positions in both wallets with realized PnL.",
			Category: "Miramarket", SubCategory: "Account", Type: "table", Endpoint: "widgets/account/settled", GridData: grid(20, 14), Source: src,
			Params: []Param{wallet},
			Data: cols(col("wallet", "Wallet", "text"), col("market", "Market", "text", "width", 260), col("outcome", "Outcome", "text"),
				col("avg_price", "Avg", "number"), col("size", "Size", "number"), col("pnl_usd", "Realized $", "number", "renderFn", "greenRed"), col("end_date", "Ended", "text")),
			Refetch: 120000, handler: s.acctSettled},
	}
}

func (s *Server) acctSnap(ctx context.Context) (*account.Snapshot, error) {
	if s.Account == nil {
		return nil, fmt.Errorf("account view needs miramarket-cli")
	}
	return s.Account.Snapshot(ctx, false)
}

func walletMatch(q query, role string) bool {
	w := q.s("wallet", "all")
	return w == "all" || w == role
}

func (s *Server) acctSummary(ctx context.Context, q query) (any, error) {
	sn, err := s.acctSnap(ctx)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{
		{"label": "Cash", "value": money(sn.CashUSD)},
		{"label": "Positions value", "value": money(sn.PositionsUSD), "delta": signedMoney(sn.OpenPnLUSD) + " open"},
		{"label": "Redeemable", "value": money(sn.RedeemableUSD)},
		{"label": "Realized PnL (settled + resolved)", "value": signedMoney(sn.RealizedUSD)},
	}
	for _, w := range sn.ByWallet {
		v := fmt.Sprintf("%d open · %s", w.Open, money(w.ValueUSD))
		if w.LastFill != "" {
			v += " · last fill " + w.LastFill
		}
		out = append(out, map[string]any{"label": strings.ToUpper(w.Role[:1]) + w.Role[1:] + " wallet " + shortAddr(w.Address), "value": v})
	}
	if sn.Perps != nil && (sn.Perps.AccountValue > 0 || sn.Perps.Withdrawable > 0) {
		out = append(out, map[string]any{"label": "Hyperliquid account", "value": money(sn.Perps.AccountValue)})
	}
	return out, nil
}

func shortAddr(a string) string {
	if len(a) < 12 {
		return a
	}
	return a[:6] + "…" + a[len(a)-4:]
}

func (s *Server) acctPositions(ctx context.Context, q query) (any, error) {
	sn, err := s.acctSnap(ctx)
	if err != nil {
		return nil, err
	}
	all := q.s("status", "open") == "all"
	out := []map[string]any{}
	for _, p := range sn.Positions {
		if !walletMatch(q, p.Wallet) || (!all && p.Status != "open") {
			continue
		}
		row := map[string]any{"wallet": p.Wallet, "venue": p.Venue, "market": p.Market, "outcome": p.Outcome, "size": p.Size, "avg_price": p.AvgPrice,
			"price": p.Price, "cost_usd": p.CostUSD, "value_usd": p.ValueUSD, "pnl_usd": p.PnLUSD, "pnl_pct": p.PnLPct, "status": p.Status,
			"end_date": p.EndDate, "slug": p.Slug}
		// A simulated perp records no leverage or liquidation price; zeros
		// would read as a 0x position at liquidation.
		if p.Venue == "hyperliquid" && p.Leverage > 0 {
			row["detail"] = fmt.Sprintf("%.0fx · liq %.4g (%.1f%% away) · funding paid %s", p.Leverage, p.LiqPrice, p.LiqDistPct, money(p.FundingUSD))
		}
		if p.Resolution != "" {
			row["resolution"] = p.ResolutionNote
		}
		out = append(out, row)
	}
	return out, nil
}

func (s *Server) acctActivity(ctx context.Context, q query) (any, error) {
	sn, err := s.acctSnap(ctx)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, f := range sn.Activity {
		if !walletMatch(q, f.Wallet) {
			continue
		}
		out = append(out, map[string]any{"time": time.Unix(f.Time, 0).UTC().Format("2006-01-02 15:04:05"), "wallet": f.Wallet, "side": f.Side,
			"market": f.Market, "outcome": f.Outcome, "price": f.Price, "size": f.Size, "usd": f.USD, "slug": f.Slug})
	}
	return out, nil
}

func (s *Server) acctSettled(ctx context.Context, q query) (any, error) {
	sn, err := s.acctSnap(ctx)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, p := range sn.Settled {
		if walletMatch(q, p.Wallet) {
			out = append(out, map[string]any{"wallet": p.Wallet, "market": p.Market, "outcome": p.Outcome, "avg_price": p.AvgPrice, "size": p.Size,
				"pnl_usd": p.PnLUSD, "end_date": p.EndDate})
		}
	}
	return out, nil
}
