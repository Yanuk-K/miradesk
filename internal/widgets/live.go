package widgets

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/Yanuk-K/miradesk/internal/quant"
)

// Live widgets: lightweight-charts candles and probability lines, order books
// and tapes that the browser keeps current from /v1/stream (internal/stream).
// Responses carry a "live" (charts) or "_live" (tables) descriptor naming the
// stream topics.

func (s *Server) liveDefs() []*Def {
	coin := Param{Name: "coin", Value: "BTC", Label: "Coin", Type: "text"}
	return []*Def{
		{ID: "mm_hl_book", Name: "Hyperliquid — Order Book", Description: "Live L2 book for a perp (top 15 levels).", Category: "Miramarket", SubCategory: "Hyperliquid",
			Type: "table", Endpoint: "widgets/hl/book", GridData: grid(14, 14), Source: []string{"Hyperliquid"}, Params: []Param{coin},
			Data:    cols(col("bid_size", "Bid size", "number"), col("bid", "Bid", "number"), col("ask", "Ask", "number"), col("ask_size", "Ask size", "number")),
			handler: s.hlBook},
		{ID: "mm_hl_tape", Name: "Hyperliquid — Tape", Description: "Live public fills for a perp.", Category: "Miramarket", SubCategory: "Hyperliquid",
			Type: "table", Endpoint: "widgets/hl/tape", GridData: grid(14, 14), Source: []string{"Hyperliquid"}, Params: []Param{coin},
			Data:    cols(col("time", "Time (UTC)", "text"), col("side", "Side", "text"), col("price", "Price", "number"), col("size", "Size", "number"), col("usd", "$", "number", "formatterFn", "int")),
			handler: s.hlTape},
	}
}

func (s *Server) hlBook(ctx context.Context, q query) (any, error) {
	c, _, err := s.M.HL.NormalizeCoin(ctx, q.s("coin", "BTC"))
	if err != nil {
		return nil, err
	}
	b, err := s.M.HL.L2Book(ctx, c)
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	for i := 0; i < 15; i++ {
		row := map[string]any{}
		if i < len(b.Bids) {
			row["bid"], row["bid_size"] = b.Bids[i].Px, b.Bids[i].Sz
		}
		if i < len(b.Asks) {
			row["ask"], row["ask_size"] = b.Asks[i].Px, b.Asks[i].Sz
		}
		rows = append(rows, row)
	}
	return map[string]any{"rows": rows, "_live": map[string]any{"topics": []string{"hl:book:" + c}, "mode": "book"}}, nil
}

func (s *Server) hlTape(ctx context.Context, q query) (any, error) {
	c, _, err := s.M.HL.NormalizeCoin(ctx, q.s("coin", "BTC"))
	if err != nil {
		return nil, err
	}
	ts, err := s.M.HL.RecentTrades(ctx, c)
	if err != nil {
		return nil, err
	}
	rows := make([]map[string]any, 0, len(ts))
	for _, t := range ts {
		rows = append(rows, map[string]any{"time": time.UnixMilli(t.Time).UTC().Format("15:04:05"), "side": t.Side, "price": t.Price, "size": t.Size, "usd": math.Round(t.Price * t.Size)})
	}
	return map[string]any{"rows": rows, "_live": map[string]any{"topics": []string{"hl:trades:" + c}, "mode": "tape"}}, nil
}

// priceFormat picks decimals from the price level (BTC 2, PUMP 7).
func priceFormat(px float64) map[string]any {
	p := 2
	if px > 0 {
		p = int(math.Max(2, math.Min(8, 4-math.Floor(math.Log10(px)))))
	}
	return map[string]any{"type": "price", "precision": p, "minMove": math.Pow(10, -float64(p))}
}

// hlChart: candles with SMA20/50 and dollar volume, kept live by the
// candle stream.
func (s *Server) hlChart(ctx context.Context, q query) (any, error) {
	coin, _, err := s.M.HL.NormalizeCoin(ctx, q.s("coin", "BTC"))
	if err != nil {
		return nil, err
	}
	iv := q.s("interval", "1h")
	end := time.Now()
	cs, err := s.M.HL.Candles(ctx, coin, iv, end.Add(-time.Duration(q.f("days", 7)*24*float64(time.Hour))), end)
	if err != nil {
		return nil, err
	}
	if len(cs) == 0 {
		return nil, fmt.Errorf("no candles for %s", coin)
	}
	closes := make([]float64, len(cs))
	for i, k := range cs {
		closes[i] = k.Close
	}
	sma20, sma50 := quant.SMA(closes, 20), quant.SMA(closes, 50)
	var bars, vol, s20, s50 []map[string]any
	for i, k := range cs {
		t := k.T / 1000
		bars = append(bars, map[string]any{"time": t, "open": k.Open, "high": k.High, "low": k.Low, "close": k.Close})
		color := "rgba(61,220,151,0.35)"
		if k.Close < k.Open {
			color = "rgba(255,93,108,0.35)"
		}
		vol = append(vol, map[string]any{"time": t, "value": math.Round(k.Volume * k.Close), "color": color})
		if !math.IsNaN(sma20[i]) {
			s20 = append(s20, map[string]any{"time": t, "value": sma20[i]})
		}
		if !math.IsNaN(sma50[i]) {
			s50 = append(s50, map[string]any{"time": t, "value": sma50[i]})
		}
	}
	return map[string]any{
		"title": coin + "-PERP " + iv,
		"series": []map[string]any{
			{"type": "candles", "name": coin, "data": bars, "format": priceFormat(closes[len(closes)-1])},
			{"type": "line", "name": "SMA20", "color": "#ffb547", "data": s20},
			{"type": "line", "name": "SMA50", "color": "#c792ea", "data": s50},
			{"type": "histogram", "name": "Volume $", "scale": "vol", "data": vol},
		},
		"live": map[string]any{"topic": fmt.Sprintf("hl:candle:%s:%s", coin, iv), "mode": "candle", "series": 0, "volume": 3},
	}, nil
}

// pmChart: the outcome's probability, extended live by its trades.
func (s *Server) pmChart(ctx context.Context, q query) (any, error) {
	m, err := s.resolvePM(ctx, q.s("market", ""))
	if err != nil {
		return nil, err
	}
	idx := outcomeIndex(m, q.s("outcome", ""))
	if idx >= len(m.TokenIDs) {
		return nil, fmt.Errorf("no token for outcome")
	}
	pts, err := s.M.PM.History(ctx, m.TokenIDs[idx], q.s("interval", "1w"), 0)
	if err != nil {
		return nil, err
	}
	var data []map[string]any
	last := int64(0)
	for _, p := range pts {
		if p.T <= last { // lightweight-charts needs strictly increasing times
			continue
		}
		last = p.T
		data = append(data, map[string]any{"time": p.T, "value": math.Round(p.P*1000) / 10})
	}
	return map[string]any{
		"title": short(m.Question, 80),
		"series": []map[string]any{{"type": "area", "name": "P(" + m.Outcomes[idx] + ") %", "color": "#6cb6ff", "data": data,
			"format": map[string]any{"type": "price", "precision": 1, "minMove": 0.1}}},
		"live": map[string]any{"topic": "pm:trades:" + m.TokenIDs[idx], "mode": "price", "series": 0, "scale": 100},
	}, nil
}
