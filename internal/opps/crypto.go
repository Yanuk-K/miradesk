package opps

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// coinNames maps names used in Polymarket titles to Hyperliquid coins.
var coinNames = []struct{ name, coin string }{
	{"bitcoin", "BTC"}, {"btc", "BTC"}, {"ethereum", "ETH"}, {"eth", "ETH"}, {"solana", "SOL"}, {"sol", "SOL"},
	{"xrp", "XRP"}, {"dogecoin", "DOGE"}, {"doge", "DOGE"}, {"hyperliquid", "HYPE"}, {"hype", "HYPE"}, {"bnb", "BNB"},
}

// CoinOf finds the coin a crypto price event is about.
func CoinOf(title string) string {
	t := " " + strings.ToLower(title) + " "
	for _, c := range coinNames {
		if strings.Contains(t, " "+c.name+" ") || strings.Contains(t, " "+c.name+"'") || strings.Contains(t, " "+c.name+"?") {
			return c.coin
		}
	}
	return ""
}

// CryptoEvents keeps the events that ask where a coin's price will be.
func CryptoEvents(events []polymarket.Event) []polymarket.Event {
	var out []polymarket.Event
	for _, e := range events {
		t := strings.ToLower(e.Title)
		if strings.Contains(t, "up or down") || CoinOf(e.Title) == "" {
			continue
		}
		if hasWord(t, "above", "below", "price", "hit", "reach", "dip") {
			out = append(out, e)
		}
	}
	return out
}

// Prob is a zero-drift lognormal probability for a price question:
// european (above/below at expiry) or barrier (touches the strike before
// expiry, by the reflection principle).
func Prob(kind string, spot, strike, vol, years float64) float64 {
	if spot <= 0 || strike <= 0 || vol <= 0 || years <= 0 {
		return math.NaN()
	}
	s := vol * math.Sqrt(years)
	x := math.Log(strike / spot)
	switch kind {
	case "above":
		return ncdf((-x - 0.5*s*s) / s)
	case "below":
		return 1 - ncdf((-x-0.5*s*s)/s)
	case "touch_up":
		if strike <= spot {
			return 1
		}
		return math.Min(1, 2*ncdf(-x/s))
	case "touch_down":
		if strike >= spot {
			return 1
		}
		return math.Min(1, 2*ncdf(x/s))
	}
	return math.NaN()
}

// sideEdge is the edge per share of buying side at the given P(YES).
func sideEdge(side string, pYes, yesCost, noCost float64) float64 {
	if side == "NO" {
		return (1 - pYes) - noCost
	}
	return pYes - yesCost
}

func ncdf(z float64) float64 { return 0.5 * (1 + math.Erf(z/math.Sqrt2)) }

// yearsUntil is the time to expiry in years, the unit Prob takes.
func yearsUntil(end, now time.Time) float64 { return end.Sub(now).Hours() / (24 * 365) }

// parseStrike finds the price in a threshold question, preferring a dollar
// amount over numbers in dates, and rejects a strike range ("$100-110").
func parseStrike(q string) (strike float64, sign string, ok bool) {
	var best []int
	for _, mm := range numRe.FindAllStringSubmatchIndex(q, -1) {
		start, end := mm[0], mm[1]
		around := q[max(0, start-3):min(len(q), end+2)]
		priced := strings.Contains(around, "$") || strings.Contains(around, ",")
		if best == nil || priced {
			best = mm
		}
		if priced {
			break
		}
	}
	if best == nil {
		return 0, "", false
	}
	if rangeRe.MatchString(q[max(0, best[1]-1):min(len(q), best[1]+8)]) {
		return 0, "", false
	}
	v, err := strconv.ParseFloat(strings.ReplaceAll(q[best[4]:best[5]], ",", ""), 64)
	if err != nil || v <= 0 {
		return 0, "", false
	}
	switch strings.ToLower(q[best[6]:best[7]]) {
	case "k":
		v *= 1e3
	case "m":
		v *= 1e6
	case "b":
		v *= 1e9
	}
	return v, strings.TrimSpace(q[best[2]:best[3]]), true
}

// degenerateBook reports a book that cannot be a live, two-sided market:
// no liquidity, an outcome price pinned at 0 or 1, or a touch at the
// boundary. This is hardening, not a fix for a live-market defect: a row can
// resolve (or start resolving) after it was read, and the book alone is not
// evidence that it still trades.
func degenerateBook(m *polymarket.Market) bool {
	if m.Liquidity <= 0 || m.BestBid >= 0.995 || m.BestAsk >= 0.995 {
		return true
	}
	for _, p := range m.Prices {
		if p <= 0 || p >= 0.995 {
			return true
		}
	}
	return false
}

// Crypto compares Polymarket crypto price markets with the model probability
// from the perp mark and volatility. Touch markets ("hits", "reaches", "dips
// to") are priced from ATR, because they settle on an intrabar wick;
// settlement markets keep close-to-close realized vol. Realized volatility
// understates jump risk, so far-out-of-the-money strikes are where the model
// is weakest.
//
// atr is optional and maps a coin to its ATR as a fraction of spot per day
// (0.0416 = 4.16%/day). Without it a touch market falls back to close vol and
// records vol_source="close".
func Crypto(events []polymarket.Event, spot, vol map[string]float64, fee float64, now time.Time, atr ...map[string]float64) []Opportunity {
	var out []Opportunity
	var atrs map[string]float64
	if len(atr) > 0 {
		atrs = atr[0]
	}
	for i := range events {
		e := &events[i]
		coin := CoinOf(e.Title)
		S, sig := spot[coin], vol[coin]
		atrDaily := atrs[coin]
		if S <= 0 || sig <= 0 && atrDaily <= 0 {
			continue
		}
		for j := range e.Markets {
			m := &e.Markets[j]
			if !tradable(m) || degenerateBook(m) {
				continue
			}
			end, err := time.Parse(time.RFC3339, m.EndDate)
			if err != nil {
				continue
			}
			br, ok := BarrierProb(m.Question, S, sig, atrDaily, end, now)
			if !ok || br.P >= 0.995 {
				continue // already touched, or nothing to price
			}
			p, kind, K := br.P, br.Kind, br.Strike
			years := yearsUntil(end, now)
			mid := (m.BestBid + m.BestAsk) / 2
			// Use the market's own fee schedule when it has one; the scanner's
			// scalar is only the fallback (the builder fee, normally).
			feeY, feeN := fee, fee
			if m.FeeRate > 0 {
				feeY, feeN = m.TakerFee(m.BestAsk)+polymarket.BuilderFeeRate, m.TakerFee(1-m.BestBid)+polymarket.BuilderFeeRate
			}
			yesCost, noCost := m.BestAsk*(1+feeY), (1-m.BestBid)*(1+feeN)
			edgeY, edgeN := p-yesCost, (1-p)-noCost
			side, edge, cost, idx := "YES", edgeY, yesCost, 0
			if edgeN > edgeY {
				side, edge, cost, idx = "NO", edgeN, noCost, 1
			}
			if cost <= 0 {
				continue // a zero cost is a broken book, never a free edge
			}
			if edge < 0.05 || math.Abs(p-mid) < 0.07 {
				continue
			}
			// The vol input is only a guess at future vol, so the edge should
			// survive ±25% vol; the worse of the two is what counts. Stress
			// the sigma actually used (ATR for a touch, close otherwise).
			pLo, pHi := Prob(kind, S, K, br.Vol*0.8, years), Prob(kind, S, K, br.Vol*1.25, years)
			worstEdge := math.Min(sideEdge(side, pLo, yesCost, noCost), sideEdge(side, pHi, yesCost, noCost))
			days := daysLeft(m.EndDate, now)
			volWhy := fmt.Sprintf("%.0f%% annualized realized vol", sig*100)
			if br.VolSource == VolSourceATR {
				volWhy = fmt.Sprintf("%.2f%% ATR/day (%.0f%% annualized)", br.ATRPerDay*100, br.Vol*100)
			}
			o := Opportunity{ID: oppID(KindCrypto, m.ID), Kind: KindCrypto, Venue: "polymarket", EventID: e.ID, EventTitle: e.Title, URL: m.URL,
				MarketID: m.ID, Coin: coin, Underlying: coin, Subject: SubjectCrypto, Edge: round(edge, 4), ReturnPct: round(edge/cost*100, 2), DaysLeft: days, Liquidity: m.Liquidity,
				Title: fmt.Sprintf("%s %s: market %.1f%% vs model %.1f%%, buy %s", short(e.Title, 50), m.GroupItem, mid*100, p*100, side),
				Why: fmt.Sprintf("%s at %s with %s gives %.1f%% for %q by %s; the market says %.1f%%. Edge after fees on %s: %+.3f per share.",
					coin, fmtPrice(S), volWhy, p*100, strings.ReplaceAll(kind, "_", " ")+" "+m.GroupItem, end.UTC().Format("Jan 2 15:04 MST"), mid*100, side, edge),
				Action: "Check the resolution source and any event risk (ETF flows, macro prints) the volatility model can't see, then forecast or trade it.",
				Legs:   []Leg{{MarketID: m.ID, Question: m.Question, Outcome: m.Outcomes[idx], Price: []float64{m.BestAsk, 1 - m.BestBid}[idx]}},
				Details: map[string]any{"p_det": p, "vol": br.Vol, "vol_source": br.VolSource, "vol_note": br.VolNote, "atr_pct_per_day": br.ATRPerDay,
					"p_market": mid, "model_p_yes": round(p, 4), "market_mid": round(mid, 4), "spot": S, "strike": K, "realized_vol": round(sig, 4),
					"kind": kind, "years": round(years, 5), "side": side}}
			o.Details["edge_at_vol_x0.8"], o.Details["edge_at_vol_x1.25"] = round(sideEdge(side, pLo, yesCost, noCost), 4), round(sideEdge(side, pHi, yesCost, noCost), 4)
			o.Score = round(clamp(1000*edge*liqW(m.Liquidity)*0.5/3, 0, 100), 1)
			if worstEdge < 0.02 {
				o.Note = fmt.Sprintf("Fragile: with volatility 25%% off the %s input, the edge shrinks to %+.3f. Implied volatility (options) would settle it.", br.VolSource, worstEdge)
				o.Score = round(o.Score/3, 1)
			}
			out = append(out, o)
		}
	}
	return out
}

func fmtPrice(v float64) string {
	if v >= 100 {
		return fmt.Sprintf("$%.0f", v)
	}
	return fmt.Sprintf("$%.4g", v)
}
