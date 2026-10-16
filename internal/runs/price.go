package runs

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/viz"
)

// PriceWithFills charts the main leg's price around the run with its fills
// marked (Polymarket and perps; stock pools are too coarse for short runs).
//
// extra adds markers for the chosen leg's token (e.g. a replay's fills).
func PriceWithFills(ctx context.Context, hub *markets.Hub, an *Analysis, extra ...func(token string) []viz.Marker) (*viz.Figure, []map[string]any) {
	start, err1 := time.Parse("2006-01-02 15:04:05", an.StartedAt)
	end, err2 := time.Parse("2006-01-02 15:04:05", an.EndedAt)
	if err1 != nil || err2 != nil || len(an.Legs) == 0 {
		return nil, nil
	}
	// The largest leg with intraday history (Polymarket, perps).
	var main *Leg
	for i, l := range an.Legs {
		if (l.Venue == "polymarket" || l.Venue == "hyperliquid") && (main == nil || l.BoughtUSD > main.BoughtUSD) {
			main = &an.Legs[i]
		}
	}
	if main == nil {
		return nil, nil
	}
	span := end.Sub(start)
	pad := max(span/2, 30*time.Minute)
	from, to := start.Add(-pad), end.Add(pad)
	if to.After(time.Now()) {
		to = time.Now()
	}
	var rows []map[string]any
	if hub == nil {
		return nil, nil
	}
	switch main.Venue {
	case "polymarket":
		fid := max(1, int(to.Sub(from).Minutes()/300))
		pts, err := hub.PM.HistoryRange(ctx, main.Token, from.Unix(), to.Unix(), fid)
		if err != nil {
			return nil, nil
		}
		for _, p := range pts {
			if p.T < from.Unix() || p.T > to.Unix() { // the API appends the latest point
				continue
			}
			rows = append(rows, map[string]any{"time": time.Unix(p.T, 0).UTC().Format("2006-01-02 15:04:05"), "price": p.P})
		}
	case "hyperliquid":
		iv := "1m"
		if to.Sub(from) > 24*time.Hour {
			iv = "15m"
		}
		if to.Sub(from) > 10*24*time.Hour {
			iv = "4h"
		}
		coin, _, err := hub.HL.NormalizeCoin(ctx, strings.TrimPrefix(main.Token, "hl:"))
		if err != nil {
			return nil, nil
		}
		cs, err := hub.HL.Candles(ctx, coin, iv, from, to)
		if err != nil {
			return nil, nil
		}
		for _, k := range cs {
			rows = append(rows, map[string]any{"time": time.UnixMilli(k.T).UTC().Format("2006-01-02 15:04:05"), "price": k.Close})
		}
	default:
		return nil, nil // stock pool history isn't fine-grained enough for minute-long runs
	}
	if len(rows) < 2 {
		return nil, nil
	}
	var marks []viz.Marker
	for _, t := range an.Trades {
		if t.Leg != main.Label || t.Status != "completed" || t.Price == 0 {
			continue
		}
		y := t.Price
		kind := "buy"
		if t.Side == "sell" {
			kind = "sell"
		}
		marks = append(marks, viz.Marker{X: t.At, Y: &y, Kind: kind, Label: fmt.Sprintf("%s %.4g × %.4g ($%.2f)", t.Side, t.Shares, t.Price, t.USD)})
	}
	for _, f := range extra {
		marks = append(marks, f(main.Token)...)
	}
	spec := viz.Spec{Title: main.Label, Type: "line", Data: rows, X: "time", Y: []string{"price"}, Markers: marks,
		VLines: []viz.Ref{{Value: start.Format(time.RFC3339), Label: "run start"}, {Value: end.Format(time.RFC3339), Label: "run end"}}}
	res, err := viz.Compile(spec, nil)
	if err != nil {
		return nil, nil
	}
	return res.Figure, rows
}
