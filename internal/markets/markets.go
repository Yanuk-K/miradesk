// Package markets is the cross-venue façade: it resolves user/agent market
// references into Miramarket ids (strategy.Resolver) and loads aligned
// history for backtests.
package markets

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/backtest"
	"github.com/Yanuk-K/miradesk/internal/strategy"
	"github.com/Yanuk-K/miradesk/internal/typesafe"
	"github.com/Yanuk-K/miradesk/internal/venues/basestocks"
	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

type Hub struct {
	PM  *polymarket.Client
	HL  *hyperliquid.Client
	BS  *basestocks.Client
	Jev *typesafe.Client // optional: ranks free-text market references
}

// ResolveContext carries the user's own words so free-text market
// references can be judged against the full request.
type resolveCtxKey struct{}

func WithRequest(ctx context.Context, userRequest string) context.Context {
	return context.WithValue(ctx, resolveCtxKey{}, userRequest)
}

// FindPolymarket resolves a market reference: ids/slugs/URLs directly, free
// text via search + Jev ranking (falling back to relevance/liquidity order).
func (h *Hub) FindPolymarket(ctx context.Context, ref string) (*polymarket.Market, string, error) {
	if looksLikeID(ref) {
		if m, err := h.PM.Resolve(ctx, ref); err == nil {
			return m, "id", nil
		}
	}
	cands, err := h.PM.Search(ctx, ref, 8, false)
	if err != nil {
		return nil, "", err
	}
	if len(cands) == 0 {
		return nil, "", fmt.Errorf("no open Polymarket market matches %q", ref)
	}
	if h.Jev.Enabled() {
		request, _ := ctx.Value(resolveCtxKey{}).(string)
		if request == "" {
			request = ref
		}
		if ranked, err := h.RankWithJev(ctx, request, ref, cands, true); err == nil && len(ranked) > 0 {
			if ranked[0].Match < MatchFloor {
				return nil, "", fmt.Errorf("no Polymarket market clearly matches %q (best: %q, jev match %.2f); search with polymarket_search and pass a market id", ref, ranked[0].Question, ranked[0].Match)
			}
			m := ranked[0].Market
			return &m, fmt.Sprintf("jev (match %.2f)", ranked[0].Match), nil
		}
	}
	return &cands[0], "search", nil
}

// ResolveMarket implements strategy.Resolver.
func (h *Hub) ResolveMarket(ctx context.Context, venue, market, outcome string) (*strategy.ResolvedMarket, error) {
	switch strategy.NormalizeVenue(venue) {
	case strategy.VenuePolymarket:
		m, _, err := h.FindPolymarket(ctx, market)
		if err != nil {
			return nil, err
		}
		if len(m.TokenIDs) == 0 {
			return nil, fmt.Errorf("polymarket market %s has no CLOB tokens", m.ID)
		}
		idx := 0
		if outcome != "" {
			idx = -1
			for i, o := range m.Outcomes {
				if strings.EqualFold(o, outcome) {
					idx = i
				}
			}
			if idx < 0 {
				return nil, fmt.Errorf("outcome %q not in %v for %q", outcome, m.Outcomes, m.Question)
			}
		}
		if m.Closed {
			return nil, fmt.Errorf("polymarket market %q is closed", m.Question)
		}
		price := 0.0
		if idx < len(m.Prices) {
			price = m.Prices[idx]
		}
		label := m.Question
		if m.GroupItem != "" && m.EventTitle != "" {
			label = m.EventTitle + " — " + m.GroupItem
		}
		return &strategy.ResolvedMarket{Venue: strategy.VenuePolymarket, MarketID: m.ID, TokenID: m.TokenIDs[idx],
			Outcome: strings.ToUpper(m.Outcomes[idx]), Label: label, Price: price, EndDate: m.EndDate}, nil
	case strategy.VenueHyperliquid:
		coin, p, err := h.HL.NormalizeCoin(ctx, market)
		if err != nil {
			return nil, err
		}
		side := strings.ToUpper(outcome)
		if side == "" || side == "YES" || side == "BUY" {
			side = "LONG"
		}
		if side == "SELL" {
			side = "SHORT"
		}
		if side != "LONG" && side != "SHORT" {
			return nil, fmt.Errorf("perp outcome must be LONG or SHORT")
		}
		return &strategy.ResolvedMarket{Venue: strategy.VenueHyperliquid, MarketID: "hl:" + coin, TokenID: "hl:" + coin,
			Outcome: side, Label: coin, Price: p.MidPx, MaxLeverage: p.MaxLeverage}, nil
	case strategy.VenueBaseStocks:
		t, ok := basestocks.Lookup(market)
		if !ok {
			return nil, fmt.Errorf("unknown tokenized stock %q; supported: %s", market, StockList())
		}
		if t.Pool == "" {
			return nil, fmt.Errorf("%s is listed but not tradable on Miramarket (no Aerodrome pool)", t.Symbol)
		}
		price := 0.0
		if qs, err := h.BS.Quotes(ctx); err == nil {
			for _, q := range qs {
				if q.Symbol == t.Symbol {
					price = q.TokenPrice
				}
			}
		}
		return &strategy.ResolvedMarket{Venue: strategy.VenueBaseStocks, MarketID: t.Address, TokenID: t.Address,
			Outcome: "LONG", Label: t.Symbol, Price: price}, nil
	}
	return nil, fmt.Errorf("unsupported venue %q (polymarket | hyperliquid | base_stocks)", venue)
}

func StockList() string {
	var xs []string
	for _, t := range basestocks.Catalog {
		if t.Pool != "" {
			xs = append(xs, t.Symbol)
		}
	}
	return strings.Join(xs, ", ")
}

// LoadOptions controls history granularity for backtests.
type LoadOptions struct {
	Start, End time.Time
	// AsOf is the causal cutoff. When zero it defaults to End. A window that
	// ends after AsOf is rejected rather than silently truncated.
	AsOf time.Time
	// NeedTape asks for the venue's tick tape so a maker fill model can match
	// queue consumption. Only Polymarket exposes a usable recent tape here.
	NeedTape bool
	// StockSource: "token" (on-chain pool OHLCV, short history) or
	// "underlying" (Yahoo daily/hourly of the real equity, longer history).
	StockSource string
}

// LoadBacktestData fetches every token a strategy watches or trades.
func (h *Hub) LoadBacktestData(ctx context.Context, s *strategy.Strategy, o LoadOptions) (backtest.Data, []string, error) {
	asOf := o.AsOf.UTC()
	if asOf.IsZero() {
		asOf = o.End.UTC()
	}
	if !o.End.IsZero() && o.End.After(asOf) {
		return backtest.Data{}, nil, backtest.LookAheadError("window end", o.End, asOf)
	}
	if !o.Start.IsZero() && o.Start.After(asOf) {
		return backtest.Data{}, nil, backtest.LookAheadError("window start", o.Start, asOf)
	}
	type ref struct{ venue, token, market string }
	refs := map[string]ref{}
	for _, n := range s.Nodes {
		if n.Condition != nil {
			w := n.Condition.Watch
			if w.TokenID != "" {
				refs[w.TokenID] = ref{w.Venue, w.TokenID, w.MarketID}
			}
			if w.Venue == strategy.VenuePolymarket && w.MarketID != "" && w.TokenID == "" {
				refs["meta:"+w.MarketID] = ref{w.Venue, "", w.MarketID}
			}
		}
		if n.Action != nil && n.Action.Target.Market != nil {
			m := n.Action.Target.Market
			refs[m.TokenID] = ref{n.Action.Target.Venue, m.TokenID, m.MarketID}
		}
	}
	d := backtest.Data{Series: map[string]*backtest.Series{}, Funding: map[string][]backtest.FundingPoint{}, Meta: map[string]*backtest.MarketMeta{}}
	var notes []string
	var mu sync.Mutex
	var wg sync.WaitGroup
	errs := make(chan error, len(refs))
	span := o.End.Sub(o.Start)
	for _, r := range refs {
		wg.Add(1)
		go func(r ref) {
			defer wg.Done()
			switch r.venue {
			case strategy.VenuePolymarket:
				var se *backtest.Series
				if r.token != "" {
					fid := max(int(span.Minutes()/1500), 1)
					pts, err := h.PM.HistoryRange(ctx, r.token, o.Start.Unix(), o.End.Unix(), fid)
					if err != nil {
						errs <- fmt.Errorf("polymarket history %s: %w", r.token, err)
						return
					}
					se = &backtest.Series{Venue: r.venue, Token: r.token, Source: "Polymarket data-api prices-history"}
					for _, p := range pts {
						se.T = append(se.T, p.T)
						se.Close = append(se.Close, p.P)
					}
				}
				meta := &backtest.MarketMeta{FinalPrice: map[string]float64{}}
				if m, err := h.PM.Resolve(ctx, r.market); err == nil {
					// The market's own taker schedule (0 = fee-free).
					meta.FeeRate, meta.FeeExp, meta.FeeKnown = m.FeeRate, m.FeeExponent, true
					if se != nil {
						se.Label = shortLabel(m.Question)
						for i, tok := range m.TokenIDs {
							if tok == r.token && i < len(m.Outcomes) {
								se.Label += " [" + m.Outcomes[i] + "]"
							}
						}
					}
					if t, err := time.Parse(time.RFC3339, m.EndDate); err == nil {
						meta.EndTime = t.Unix()
					}
					if m.Closed {
						for i, tok := range m.TokenIDs {
							if i < len(m.Prices) && (m.Prices[i] <= 0.001 || m.Prices[i] >= 0.999) {
								meta.Resolved = true
								meta.FinalPrice[tok] = m.Prices[i]
							}
						}
						meta.ResolvedAt = meta.EndTime
						if t, ok := polymarket.ParseTime(m.ResolvedAt); ok {
							meta.ResolvedAt = t.Unix() // markets often resolve before (or after) their end date
						}
						// A resolution after AsOf was not known then. Do not
						// hand the outcome to a point-in-time backtest.
						if meta.ResolvedAt > asOf.Unix() {
							meta.Resolved = false
							meta.ResolvedAt = 0
							meta.FinalPrice = map[string]float64{}
							mu.Lock()
							notes = append(notes, fmt.Sprintf("%s resolved after as_of %s; its outcome was not used.", shortLabel(m.Question), asOf.Format(time.RFC3339)))
							mu.Unlock()
						}
					}
					if o.NeedTape && se != nil && m.ConditionID != "" {
						// One page of 500 covers hours on a busy market and almost
						// nothing of a quiet one -- the exact case a maker model
						// needs -- so walk cursor pages back to the window's start.
						trades, pages, terr := h.PM.TapeSince(ctx, polymarket.TapeFilter{ConditionID: m.ConditionID, Limit: 500}, o.Start, 10)
						if terr != nil {
							mu.Lock()
							notes = append(notes, fmt.Sprintf("Polymarket tape unavailable for %s (%v); maker entries cannot fill.", shortLabel(m.Question), terr))
							mu.Unlock()
						} else {
							var skipped, complement int
							// Build the tape in our token's frame first: a print on
							// the other side of the same market is the same trade seen
							// from across the book (our token traded at 1-p, same size,
							// same time), and dropping those threw away most of a
							// two-sided tape on any real market.
							mapped := make([]polymarket.FlowTrade, 0, len(trades)*2)
							for _, tr := range trades {
								if tr.Price <= 0 || tr.Price > 1 || tr.Size <= 0 {
									continue
								}
								if tr.Asset == r.token {
									mapped = append(mapped, tr)
									continue
								}
								complement++
								// Side is left unknown: a BUY on the complement is a
								// SELL on ours, and an unknown side is the
								// conservative choice for a queue model.
								mapped = append(mapped, polymarket.FlowTrade{
									Time: tr.Time, Asset: r.token, Price: 1 - tr.Price, Size: tr.Size, Wallet: tr.Wallet,
								})
							}
							for _, tr := range mapped {
								if tr.Time*1000 > asOf.UnixMilli() {
									skipped++
									continue
								}
								side := backtest.Side("")
								switch strings.ToUpper(tr.Side) {
								case "SELL":
									side = backtest.SideSell
								case "BUY":
									side = backtest.SideBuy
								}
								se.Prints = append(se.Prints, backtest.Print{T: tr.Time * 1000, Price: tr.Price, Size: tr.Size, Side: side})
							}
							sort.Slice(se.Prints, func(i, j int) bool { return se.Prints[i].T < se.Prints[j].T })
							mu.Lock()
							if len(se.Prints) > 0 {
								notes = append(notes, fmt.Sprintf("Polymarket tape for %s: %d print(s) from %s to %s, %d page(s) walked (%d mirrored from the complement token).",
									shortLabel(m.Question), len(se.Prints),
									time.UnixMilli(se.Prints[0].T).UTC().Format("2006-01-02 15:04"),
									time.UnixMilli(se.Prints[len(se.Prints)-1].T).UTC().Format("2006-01-02 15:04"),
									pages, complement))
							} else {
								notes = append(notes, fmt.Sprintf("Polymarket tape for %s has no prints inside the window; maker entries cannot fill.", shortLabel(m.Question)))
							}
							if skipped > 0 {
								notes = append(notes, fmt.Sprintf("%d Polymarket print(s) after as_of were excluded.", skipped))
							}
							// Complement prints are converted now (see the tape note above); a
							// second note saying they were dropped would contradict it.
							mu.Unlock()
						}
					}
				}
				mu.Lock()
				if se != nil {
					d.Series[r.token] = se
				}
				if old := d.Meta[r.market]; old != nil {
					for k, v := range meta.FinalPrice {
						old.FinalPrice[k] = v
					}
				} else {
					d.Meta[r.market] = meta
				}
				mu.Unlock()
			case strategy.VenueHyperliquid:
				coin := strings.TrimPrefix(r.token, "hl:")
				iv := perpInterval(span)
				cs, err := h.HL.Candles(ctx, coin, iv, o.Start, o.End)
				if err != nil {
					errs <- fmt.Errorf("hyperliquid candles %s: %w", coin, err)
					return
				}
				se := &backtest.Series{Venue: r.venue, Token: r.token, Label: coin + "-PERP", Source: "Hyperliquid candleSnapshot " + iv}
				for _, c := range cs {
					// candle t is the open; index by close time
					se.T = append(se.T, c.T/1000+int64(intervalSeconds(iv)))
					se.Open = append(se.Open, c.Open)
					se.High = append(se.High, c.High)
					se.Low = append(se.Low, c.Low)
					se.Close = append(se.Close, c.Close)
				}
				fund, _ := h.HL.FundingHistory(ctx, coin, o.Start)
				var fps []backtest.FundingPoint
				for _, f := range fund {
					fps = append(fps, backtest.FundingPoint{T: f.Time / 1000, Rate: f.Rate})
				}
				meta := &backtest.MarketMeta{}
				if _, p, err := h.HL.NormalizeCoin(ctx, coin); err == nil {
					if p.MaxLeverage > 0 {
						meta.MaintMarginFr = 1 / (2 * float64(p.MaxLeverage))
					}
					meta.FeeScale = p.FeeScale()
					if p.Dex != "" {
						mu.Lock()
						notes = append(notes, fmt.Sprintf("%s is a HIP-3 perp on the %s dex: isolated margin, taker fee %.2g bps (%.2gx the main dex's). It trades 24/7, so bars outside the underlying's trading hours come from the perp's own book.",
							coin, p.Dex, p.TakerFeeBps, p.FeeScale()))
						mu.Unlock()
					}
				}
				mu.Lock()
				d.Series[r.token], d.Funding[r.token], d.Meta[r.token] = se, fps, meta
				if len(fps) == 0 {
					notes = append(notes, "No funding history loaded for "+coin+"; funding costs omitted.")
				}
				mu.Unlock()
			case strategy.VenueBaseStocks:
				t, ok := basestocks.Lookup(r.token)
				if !ok {
					errs <- fmt.Errorf("unknown stock token %s", r.token)
					return
				}
				se := &backtest.Series{Venue: r.venue, Token: r.token, Label: t.Symbol}
				useToken := o.StockSource != "underlying" && t.Pool != "" && span <= 40*24*time.Hour
				if useToken {
					bars, err := h.BS.TokenHistory(ctx, t, "hour", 1, int(span.Hours())+2)
					if err == nil && len(bars) > 10 {
						se.Source = "GeckoTerminal Aerodrome pool OHLCV (hourly)"
						fillBars(se, bars, 3600)
					} else {
						useToken = false
					}
				}
				if !useToken {
					rng, iv := yahooRange(span)
					_, bars, err := h.BS.Equity(ctx, t.Underlying, rng, iv)
					if err != nil {
						errs <- fmt.Errorf("underlying history %s: %w", t.Underlying, err)
						return
					}
					sec := int64(86400)
					if iv == "1h" {
						sec = 3600
					}
					se.Source = "Yahoo Finance " + t.Underlying + " (" + iv + ") as proxy for " + t.Symbol
					fillBars(se, bars, sec)
					mu.Lock()
					notes = append(notes, fmt.Sprintf("%s priced from the underlying %s (Yahoo); the token can trade at a premium/discount to it, especially outside US market hours.", t.Symbol, t.Underlying))
					mu.Unlock()
				}
				mu.Lock()
				d.Series[r.token] = se
				mu.Unlock()
			}
		}(r)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			return d, notes, err
		}
	}
	clipDataToWindow(d, o.End)
	if err := backtest.ValidateDataAsOf(d, asOf); err != nil {
		return d, notes, err
	}
	for tok, se := range d.Series {
		if len(se.T) == 0 {
			return d, notes, fmt.Errorf("no price history for %s in the window (market may be newer than the start date)", tok)
		}
		notes = append(notes, fmt.Sprintf("%s: %d bars from %s.", se.Label, len(se.T), se.Source))
		if o.NeedTape && len(se.Prints) == 0 {
			notes = append(notes, fmt.Sprintf("%s: no tick tape loaded for %s; maker entries cannot fill on this venue.", se.Label, se.Venue))
		}
	}
	return d, notes, nil
}

// clipDataToWindow keeps the loader honest about [Start, End]: a venue can
// return the bar containing End (or funding after it), and those points are
// outside the requested replay window even when they are before AsOf.
func clipDataToWindow(d backtest.Data, end time.Time) {
	if end.IsZero() {
		return
	}
	sec, ms := end.Unix(), end.UnixMilli()
	for _, se := range d.Series {
		if se == nil {
			continue
		}
		if n := len(se.T); n > 0 {
			se.T = se.T[:sort.Search(n, func(i int) bool { return se.T[i] > sec })]
		}
		if n := len(se.Prints); n > 0 {
			se.Prints = se.Prints[:sort.Search(n, func(i int) bool { return se.Prints[i].T > ms })]
		}
	}
	for tok, fps := range d.Funding {
		kept := fps[:0]
		for _, f := range fps {
			if f.T <= sec {
				kept = append(kept, f)
			}
		}
		d.Funding[tok] = kept
	}
}

func fillBars(se *backtest.Series, bars []basestocks.Bar, barSec int64) {
	for _, b := range bars {
		se.T = append(se.T, b.T+barSec)
		se.Open = append(se.Open, b.Open)
		se.High = append(se.High, b.High)
		se.Low = append(se.Low, b.Low)
		se.Close = append(se.Close, b.Close)
	}
}

func perpInterval(span time.Duration) string {
	switch {
	case span <= 6*time.Hour: // replays of short live runs
		return "1m"
	case span <= 3*24*time.Hour:
		return "5m"
	case span <= 14*24*time.Hour:
		return "15m"
	case span <= 60*24*time.Hour:
		return "1h"
	case span <= 200*24*time.Hour:
		return "4h"
	}
	return "1d"
}

func intervalSeconds(iv string) int {
	return map[string]int{"1m": 60, "5m": 300, "15m": 900, "30m": 1800, "1h": 3600, "4h": 14400, "1d": 86400}[iv]
}

func yahooRange(span time.Duration) (string, string) {
	switch {
	case span <= 55*24*time.Hour:
		return "3mo", "1h"
	case span <= 365*24*time.Hour:
		return "1y", "1d"
	}
	return "5y", "1d"
}

func shortLabel(s string) string {
	if len(s) > 60 {
		return s[:57] + "…"
	}
	return s
}
