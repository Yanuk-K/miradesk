package widgets

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
	"github.com/Yanuk-K/miradesk/internal/viz"
)

// Market maps: treemaps of where the money and the moves are. Clicking a
// tile sets the linked market / coin.

func (s *Server) mapDefs() []*Def {
	return []*Def{
		{ID: "mm_pm_map", Name: "Polymarket — Market Map", Description: "Open events grouped by category, sized by 24h volume, coloured by the 1-day move of each event's busiest market (points). Click a tile to load that market in linked widgets.",
			Category: "Miramarket", SubCategory: "Polymarket", Type: "chart", Endpoint: "widgets/pm/map", GridData: grid(24, 18), Source: []string{"Polymarket"},
			Params:  []Param{{Name: "events", Value: 150, Label: "Events", Type: "number"}, {Name: "sports", Value: false, Label: "Include sports", Type: "boolean"}, groupParam("market", "")},
			Refetch: 120000, handler: s.pmMap},
		{ID: "mm_hl_map", Name: "Hyperliquid — Perps Map", Description: "Perps sized by open interest, coloured by 24h return or funding APR. Click a tile to load that coin in linked widgets.",
			Category: "Miramarket", SubCategory: "Hyperliquid", Type: "chart", Endpoint: "widgets/hl/map", GridData: grid(16, 18), Source: []string{"Hyperliquid"},
			Params: []Param{{Name: "color", Value: "change", Label: "Colour by", Type: "text", Options: opts("24h return %=change", "Funding APR %=funding")},
				{Name: "top", Value: 80, Label: "Perps", Type: "number"}, dexParam(), groupParam("coin", "")},
			Refetch: 60000, handler: s.hlMap},
	}
}

// pmCategory buckets an event by its tags.
func pmCategory(tags []string) string {
	order := []struct {
		label string
		tags  []string
	}{
		{"Sports", []string{"sports", "soccer", "nba", "nfl", "mlb", "nhl", "tennis", "cfb", "esports", "games", "basketball", "football"}},
		{"Crypto", []string{"crypto", "bitcoin", "ethereum", "solana", "crypto-prices", "xrp"}},
		{"Economy & markets", []string{"economy", "fed", "fomc", "finance", "stocks", "business", "inflation", "interest-rates", "commodities"}},
		{"Elections & politics", []string{"politics", "elections", "us-presidential-election", "midterms", "senate-elections", "world-elections", "trump"}},
		{"Geopolitics", []string{"geopolitics", "iran", "israel", "military", "middle-east", "ukraine", "russia", "china", "world"}},
		{"Tech & AI", []string{"tech", "ai", "openai", "compute"}},
		{"Culture", []string{"pop-culture", "culture", "tweets-markets", "movies", "music", "awards"}},
		{"Weather & science", []string{"weather", "science", "climate", "space"}},
	}
	set := map[string]bool{}
	for _, t := range tags {
		set[strings.ToLower(t)] = true
	}
	for _, o := range order {
		for _, t := range o.tags {
			if set[t] {
				return o.label
			}
		}
	}
	return "Other"
}

func (s *Server) pmMap(ctx context.Context, q query) (any, error) {
	evs, err := s.M.PM.Events(ctx, q.i("events", 150))
	if err != nil {
		return nil, err
	}
	sports := q.b("sports", false)
	var rows []viz.Row
	for _, e := range evs {
		cat := pmCategory(e.Tags)
		if (cat == "Sports" && !sports) || len(e.Markets) == 0 || e.Volume24h <= 0 {
			continue
		}
		top := e.Markets[0]
		for _, m := range e.Markets {
			if !m.Closed && m.Volume24h > top.Volume24h {
				top = m
			}
		}
		yes := top.YesPrice
		label := top.Question
		if len(e.Markets) > 1 && top.GroupItem != "" {
			label = top.GroupItem
		}
		rows = append(rows, viz.Row{"event": short(e.Title, 48), "category": cat, "volume": math.Round(e.Volume24h), "move_pts": math.Round(top.Change1d*1000) / 10,
			"market": top.ID, "info": fmt.Sprintf("%s: %.1f%% (%+.1f pts 24h)", short(label, 60), yes*100, top.Change1d*100)})
	}
	if len(rows) == 0 {
		return emptyFig(q.theme, "No events"), nil
	}
	res, err := viz.Compile(viz.Spec{Type: "treemap", Data: rows, X: "event", Group: "category", Y: []string{"volume"}, Z: "move_pts", Ref: "market",
		Text: "info", ClickParam: "market"}, nil)
	if err != nil {
		return nil, err
	}
	return res.Figure, nil
}

func (s *Server) hlMap(ctx context.Context, q query) (any, error) {
	perps, err := s.M.HL.Perps(ctx)
	if err != nil {
		return nil, err
	}
	perps = hyperliquid.FilterDex(perps, q.s("dex", "all"))
	sort.Slice(perps, func(i, j int) bool { return perps[i].OIUSD > perps[j].OIUSD })
	if n := q.i("top", 80); len(perps) > n {
		perps = perps[:n]
	}
	colour, zName := q.s("color", "change"), "change_24h_pct"
	if colour == "funding" {
		zName = "funding_apr_pct"
	}
	var rows []viz.Row
	for _, p := range perps {
		if p.OIUSD <= 0 {
			continue
		}
		rows = append(rows, viz.Row{"coin": p.Coin, "oi_usd": math.Round(p.OIUSD), "change_24h_pct": math.Round(p.Change24hPct*100) / 100,
			"funding_apr_pct": math.Round(p.FundingAPR*10) / 10,
			"info":            fmt.Sprintf("mark %.6g · 24h %+.2f%% · funding %+.1f%% APR · vol $%.1fM", p.MarkPx, p.Change24hPct, p.FundingAPR, p.Volume24hUSD/1e6)})
	}
	res, err := viz.Compile(viz.Spec{Type: "treemap", Data: rows, X: "coin", Y: []string{"oi_usd"}, Z: zName, Ref: "coin", Text: "info", ClickParam: "coin"}, nil)
	if err != nil {
		return nil, err
	}
	return res.Figure, nil
}
