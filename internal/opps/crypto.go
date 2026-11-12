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

// DetProb parses a threshold question and returns the barrier probability at
// realized vol. ok=false when the question is not a price-threshold question.
func DetProb(question string, spot, vol float64, endDate, now time.Time) (p float64, kind string, strike float64, ok bool) {
	if spot <= 0 || vol <= 0 {
		return 0, "", 0, false
	}
	years := yearsUntil(endDate, now)
	if years < 1.0/(24*365) || years > 1.2 {
		return 0, "", 0, false
	}
	q := strings.ToLower(question)
	strike, sign, ok := parseStrike(q)
	if !ok || strike < spot/5 || strike > spot*5 { // not a price of this coin
		return 0, "", 0, false
	}
	down, up := sign == "↓" || strings.Contains(q, "↓"), sign == "↑" || strings.Contains(q, "↑")
	switch {
	case up || down || hasWord(q, "hit", "reach", "dip"):
		kind = "touch_up"
		if down || hasWord(q, "dip") || (!up && strike < spot) {
			kind = "touch_down"
		}
	case hasWord(q, "above", "over"):
		kind = "above"
	case hasWord(q, "below", "under"):
		kind = "below"
	case sign == ">" || sign == "≥":
		kind = "above"
	case sign == "<" || sign == "≤":
		kind = "below"
	default:
		return 0, "", 0, false
	}
	p = Prob(kind, spot, strike, vol, years)
	if math.IsNaN(p) {
		return 0, "", 0, false
	}
	return p, kind, strike, true
}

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

// Crypto compares Polymarket crypto price markets with the model probability
// from the perp mark and realized volatility. Realized volatility understates
// jump risk, so far-out-of-the-money strikes are where the model is weakest.
func Crypto(events []polymarket.Event, spot, vol map[string]float64, fee float64, now time.Time) []Opportunity {
	var out []Opportunity
	for i := range events {
		e := &events[i]
		coin := CoinOf(e.Title)
		S, sig := spot[coin], vol[coin]
		if S <= 0 || sig <= 0 {
			continue
		}
		for j := range e.Markets {
			m := &e.Markets[j]
			if !tradable(m) {
				continue
			}
			end, err := time.Parse(time.RFC3339, m.EndDate)
			if err != nil {
				continue
			}
			p, kind, K, ok := DetProb(m.Question, S, sig, end, now)
			if !ok || p >= 0.995 {
				continue // already touched, or nothing to price
			}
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
			if edge < 0.05 || math.Abs(p-mid) < 0.07 {
				continue
			}
			// Realized vol is only a guess at future vol, so the edge should
			// survive ±25% vol; the worse of the two is what counts.
			pLo, pHi := Prob(kind, S, K, sig*0.8, years), Prob(kind, S, K, sig*1.25, years)
			worstEdge := math.Min(sideEdge(side, pLo, yesCost, noCost), sideEdge(side, pHi, yesCost, noCost))
			days := daysLeft(m.EndDate, now)
			o := Opportunity{ID: oppID(KindCrypto, m.ID), Kind: KindCrypto, Venue: "polymarket", EventID: e.ID, EventTitle: e.Title, URL: m.URL,
				MarketID: m.ID, Coin: coin, Subject: SubjectCrypto, Edge: round(edge, 4), ReturnPct: round(edge/cost*100, 2), DaysLeft: days, Liquidity: m.Liquidity,
				Title: fmt.Sprintf("%s %s: market %.1f%% vs model %.1f%%, buy %s", short(e.Title, 50), m.GroupItem, mid*100, p*100, side),
				Why: fmt.Sprintf("%s at %s with %.0f%% annualized realized vol gives %.1f%% for %q by %s; the market says %.1f%%. Edge after fees on %s: %+.3f per share.",
					coin, fmtPrice(S), sig*100, p*100, strings.ReplaceAll(kind, "_", " ")+" "+m.GroupItem, end.UTC().Format("Jan 2 15:04 MST"), mid*100, side, edge),
				Action: "Check the resolution source and any event risk (ETF flows, macro prints) the volatility model can't see, then forecast or trade it.",
				Legs:   []Leg{{MarketID: m.ID, Question: m.Question, Outcome: m.Outcomes[idx], Price: []float64{m.BestAsk, 1 - m.BestBid}[idx]}},
				Details: map[string]any{"p_det": p, "vol": sig, "p_market": mid, "model_p_yes": round(p, 4), "market_mid": round(mid, 4), "spot": S, "strike": K, "realized_vol": round(sig, 4),
					"kind": kind, "years": round(years, 5), "side": side}}
			o.Details["edge_at_vol_x0.8"], o.Details["edge_at_vol_x1.25"] = round(sideEdge(side, pLo, yesCost, noCost), 4), round(sideEdge(side, pHi, yesCost, noCost), 4)
			o.Score = round(clamp(1000*edge*liqW(m.Liquidity)*0.5/3, 0, 100), 1)
			if worstEdge < 0.02 {
				o.Note = fmt.Sprintf("Fragile: with volatility 25%% off the realized %.0f%%, the edge shrinks to %+.3f. Implied volatility (options) would settle it.", sig*100, worstEdge)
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
