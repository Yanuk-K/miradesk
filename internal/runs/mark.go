package runs

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// Quotes prices one open leg now. Implementations must return ok=false when
// there is no usable price: an unpriced leg is never assumed flat.
type Quotes interface {
	PolymarketMid(ctx context.Context, tokenID string) (float64, bool)
	HyperliquidMark(ctx context.Context, coin string) (float64, bool)
}

// RunMark is the mark-to-market view of one run's still-open legs.
type RunMark struct {
	MarkedUSD    float64 `json:"open_pnl_usd"`
	PricedLegs   int     `json:"priced_legs"`
	UnpricedLegs int     `json:"unpriced_legs"`
	State        string  `json:"marks"` // marked | partial | unpriced ("" when nothing is open)
}

// MarkState describes how complete a run's mark is.
func MarkState(priced, unpriced int) string {
	switch {
	case priced+unpriced == 0:
		return ""
	case priced == 0:
		return "unpriced"
	case unpriced > 0:
		return "partial"
	}
	return "marked"
}

// MarkLegs values a run's open legs at current quotes and returns the marked
// P&L (current mid minus entry, before fees), plus how many legs it could and
// could not price. An unpriced leg adds nothing to the total and is counted,
// so a half-priced run never reads as if it were flat.
func MarkLegs(ctx context.Context, a *Analysis, q Quotes) (markedUSD float64, pricedLegs, unpricedLegs int) {
	if a == nil {
		return 0, 0, 0
	}
	var total float64
	for i := range a.Legs {
		l := &a.Legs[i]
		held := openShares(l)
		if held <= 0 {
			continue
		}
		px, ok := quote(ctx, q, l)
		entry := l.EntryPrice
		if entry <= 0 && l.Shares > 0 {
			entry = l.BoughtUSD / l.Shares
		}
		// No quote or no cost basis means no P&L: count it, never zero it.
		if !ok || px <= 0 || entry <= 0 {
			unpricedLegs++
			continue
		}
		total += held * (px - entry)
		pricedLegs++
	}
	return round(total, 4), pricedLegs, unpricedLegs
}

// MarkRuns marks a set of analyses, keyed by strategy id.
func MarkRuns(ctx context.Context, analyses []*Analysis, q Quotes) map[string]RunMark {
	out := make(map[string]RunMark, len(analyses))
	for _, a := range analyses {
		if a == nil {
			continue
		}
		marked, priced, unpriced := MarkLegs(ctx, a, q)
		out[a.StrategyID] = RunMark{MarkedUSD: marked, PricedLegs: priced, UnpricedLegs: unpriced, State: MarkState(priced, unpriced)}
	}
	return out
}

// SumMarks adds the per-run marks of rows.
func SumMarks(rows []Row) RunMark {
	var out RunMark
	for _, r := range rows {
		out.MarkedUSD += r.OpenPnLUSD
		out.PricedLegs += r.PricedLegs
		out.UnpricedLegs += r.UnpricedLegs
	}
	out.MarkedUSD = round(out.MarkedUSD, 4)
	out.State = MarkState(out.PricedLegs, out.UnpricedLegs)
	return out
}

// openShares is the quantity still held on a leg. "sold" with shares left is
// a partial exit; a leg settled by redeem/auto_sell is closed even though its
// bought shares are still on record.
func openShares(l *Leg) float64 {
	if l.Exit != "open" && l.Exit != "sold" {
		return 0
	}
	return heldShares(l)
}

// heldShares is the quantity still held, ignoring the rounding residue a
// fully sold leg leaves behind: Analyze rounds Shares to 6 decimals and not
// the sold shares, which leaves up to 5e-7 whatever the leg's size (a
// fraction of a coin on a perp is far above 1e-5 of it).
func heldShares(l *Leg) float64 {
	held := l.Shares - l.soldShares
	if held <= 0 || held < 1e-6 || held <= l.Shares*1e-5 {
		return 0
	}
	return held
}

func quote(ctx context.Context, q Quotes, l *Leg) (float64, bool) {
	if q == nil {
		return 0, false
	}
	switch l.Venue {
	case "polymarket":
		return q.PolymarketMid(ctx, l.Token)
	case "hyperliquid":
		return q.HyperliquidMark(ctx, strings.TrimPrefix(l.Token, "hl:"))
	}
	return 0, false
}

// HubQuotes prices legs from the same clients the other widgets use.
type HubQuotes struct {
	PM *polymarket.Client
	HL *hyperliquid.Client
}

// PolymarketMid prefers the CLOB book's current mid, then the Gamma market's
// best bid/ask mid, then its current outcome price.
func (h HubQuotes) PolymarketMid(ctx context.Context, tokenID string) (float64, bool) {
	if h.PM == nil || tokenID == "" {
		return 0, false
	}
	if b, err := h.PM.Book(ctx, tokenID); err == nil && b != nil {
		if b.Mid > 0 {
			return b.Mid, true
		}
		if b.BestBid > 0 && b.BestAsk > 0 {
			return (b.BestBid + b.BestAsk) / 2, true
		}
	}
	ms, err := h.PM.MarketsByToken(ctx, []string{tokenID})
	if err != nil {
		return 0, false
	}
	for i := range ms {
		m := &ms[i]
		if m.BestBid > 0 && m.BestAsk > 0 {
			return (m.BestBid + m.BestAsk) / 2, true
		}
		if idx := slices.Index(m.TokenIDs, tokenID); idx >= 0 && idx < len(m.Prices) && m.Prices[idx] > 0 {
			return m.Prices[idx], true
		}
		if m.LastTrade > 0 {
			return m.LastTrade, true
		}
	}
	return 0, false
}

// HyperliquidMark is the perp catalog's mark price.
func (h HubQuotes) HyperliquidMark(ctx context.Context, coin string) (float64, bool) {
	if h.HL == nil || coin == "" {
		return 0, false
	}
	_, p, err := h.HL.NormalizeCoin(ctx, coin)
	if err != nil || p == nil || p.MarkPx <= 0 {
		return 0, false
	}
	return p.MarkPx, true
}

// HistoryQuotes prices a Polymarket token from the last point in its recent
// price history: the same current-market-price source Stats uses for an open
// leg's closing_price. It falls back to another Quotes source (the CLOB mid)
// when history is unavailable.
type HistoryQuotes struct {
	PM       *polymarket.Client
	Fallback Quotes
}

func (h HistoryQuotes) PolymarketMid(ctx context.Context, tokenID string) (float64, bool) {
	if h.PM != nil && tokenID != "" {
		now := time.Now()
		if hist, err := h.PM.HistoryRange(ctx, tokenID, now.Add(-24*time.Hour).Unix(), now.Unix(), 10); err == nil {
			for i := len(hist) - 1; i >= 0; i-- {
				if hist[i].P > 0 {
					return hist[i].P, true
				}
			}
		}
	}
	if h.Fallback != nil {
		return h.Fallback.PolymarketMid(ctx, tokenID)
	}
	return 0, false
}

func (h HistoryQuotes) HyperliquidMark(ctx context.Context, coin string) (float64, bool) {
	if h.Fallback != nil {
		return h.Fallback.HyperliquidMark(ctx, coin)
	}
	return 0, false
}
