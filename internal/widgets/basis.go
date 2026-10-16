package widgets

import (
	"context"
	"time"

	"github.com/Yanuk-K/miradesk/internal/markets"
)

func (s *Server) basisDefs() []*Def {
	return []*Def{
		{ID: "mm_stock_basis", Name: "Stocks — Token vs Perp vs Close", Description: "Each stock across Miramarket's venues: the Base token and its oracle, the HIP-3 perp (24/7) and the listed equity's last price. While the exchange is closed, the perp's gap to the close is the move it implies at the open.",
			Category: "Miramarket", SubCategory: "Stocks", Type: "table", Endpoint: "widgets/stocks/basis", GridData: grid(40, 12), Source: []string{"Hyperliquid", "Miramarket", "Yahoo Finance"},
			Params: []Param{{Name: "universe", Value: "miramarket", Label: "Stocks", Type: "text", Options: opts("Miramarket tokens=miramarket", "Top HIP-3 stock perps=hip3")}, groupParam("symbol", "TSLA")},
			Data: cols(col("symbol", "Stock", "text", append([]any{"pinned", "left"}, groupBy("symbol", "symbol")...)...), col("session", "Session", "text"),
				col("equity_last", "Last close $", "number"), col("perp", "Perp", "text"), col("perp_mark", "Perp $", "number"),
				col("perp_vs_equity_pct", "Perp vs close %", "number", "renderFn", "greenRed"), col("token", "Token", "text"), col("token_price", "Token $", "number"),
				col("token_vs_perp_bps", "Token vs perp bps", "number", "renderFn", "greenRed"), col("oracle_price", "Oracle $", "number"),
				col("perp_funding_apr_pct", "Funding APR %", "number", "renderFn", "greenRed"), col("perp_volume_24h_usd_m", "Perp vol $M", "number"),
				col("note", "Note", "text", "width", 260)),
			Refetch: 60000, handler: s.stockBasis},
	}
}

func (s *Server) stockBasis(ctx context.Context, q query) (any, error) {
	rows, err := s.M.StockBasis(ctx, markets.BasisOptions{Universe: q.s("universe", "miramarket")}, time.Now())
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		m := map[string]any{"symbol": r.Symbol, "session": r.Session, "perp": r.Perp, "token": r.Token, "note": r.Note}
		for k, v := range map[string]float64{"equity_last": r2(r.Equity), "perp_mark": r.PerpMark, "token_price": r2(r.TokenPrice), "oracle_price": r2(r.OraclePrice)} {
			if v > 0 { // blank, not $0, when a venue has no price
				m[k] = v
			}
		}
		if r.Perp != "" {
			m["perp_funding_apr_pct"], m["perp_volume_24h_usd_m"] = r.FundingAPR, r2(r.PerpVolumeUSD/1e6)
		}
		if r.PerpVsEquity != nil {
			m["perp_vs_equity_pct"] = *r.PerpVsEquity
		}
		if r.TokenVsPerp != nil {
			m["token_vs_perp_bps"] = *r.TokenVsPerp
		}
		out = append(out, m)
	}
	return out, nil
}
