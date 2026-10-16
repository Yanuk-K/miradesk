package replay

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/miramarket"
	"github.com/Yanuk-K/miradesk/internal/runs"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/strategy"
)

// version bumps when the replay logic changes, invalidating cached results.
const version = 4 // 4: Polymarket legs settle at the real resolution time; HIP-3 fees

type cached struct {
	Version int     `json:"version"`
	Result  *Result `json:"result"`
}

// ForRun replays a strategy's latest Miramarket run (ref: strategy id, run
// id or part of the name): it pulls the graph that ran, charges the fee rate
// the account's live fills paid, and caches finished runs' replays.
func ForRun(ctx context.Context, book *runs.Book, st *store.Store, hub *markets.Hub, ref string, refresh bool) (*Result, error) {
	an, err := book.Analysis(ctx, ref)
	if err != nil {
		return nil, err
	}
	key := "mm_replay:" + an.RunID
	if !refresh && st != nil {
		if raw, err := st.Get(ctx, key); err == nil && raw != "" {
			var c cached
			if json.Unmarshal([]byte(raw), &c) == nil && c.Version == version && c.Result != nil {
				return c.Result, nil
			}
		}
	}
	raw, err := book.Graph(ctx, an)
	if err != nil {
		return nil, err
	}
	s, err := strategy.Parse(raw)
	if err != nil {
		return nil, err
	}
	fees := map[string]float64{}
	for v, k := range map[string]string{strategy.VenuePolymarket: "polymarket", strategy.VenueHyperliquid: "hyperliquid", strategy.VenueBaseStocks: "base_stocks"} {
		if r, n := book.FeeRate(ctx, k); n > 0 {
			fees[v] = r * 1e4
		}
	}
	res, err := Run(ctx, Input{Strategy: s, Labels: labelsOf(s, an), Analysis: an, Markets: hub, FeeBps: fees})
	if err != nil {
		return nil, err
	}
	if st != nil && miramarket.Terminal(an.RunStatus) {
		if js, err := json.Marshal(cached{Version: version, Result: res}); err == nil {
			_ = st.Put(ctx, key, string(js))
		}
	}
	return res, nil
}

// labelsOf names the graph's markets after the run's legs.
func labelsOf(s *strategy.Strategy, an *runs.Analysis) map[string]string {
	byToken := map[string]string{}
	for _, l := range an.Legs {
		lbl := l.Label
		if i := strings.LastIndex(lbl, " · "); i > 0 {
			lbl = lbl[:i]
		}
		byToken[l.Token] = lbl
	}
	out := map[string]string{}
	add := func(venue, market, token string) {
		if l := byToken[token]; l != "" && market != "" {
			out[venue+"|"+market] = l
		}
	}
	for _, n := range s.Nodes {
		if c := n.Condition; c != nil {
			add(c.Watch.Venue, c.Watch.MarketID, c.Watch.TokenID)
		}
		if a := n.Action; a != nil && a.Target.Market != nil {
			add(a.Target.Venue, a.Target.Market.MarketID, a.Target.Market.TokenID)
		}
	}
	return out
}
