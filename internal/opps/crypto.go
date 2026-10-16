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
		title := strings.ToLower(e.Title)
		for j := range e.Markets {
			m := &e.Markets[j]
			if !tradable(m) || m.GroupItem == "" || rangeRe.MatchString(m.GroupItem) {
				continue
			}
			mm := numRe.FindStringSubmatch(m.GroupItem)
			if mm == nil {
				continue
			}
			K, err := strconv.ParseFloat(strings.ReplaceAll(mm[2], ",", ""), 64)
			if err != nil || K <= 0 {
				continue
			}
			if strings.ToLower(mm[3]) == "k" {
				K *= 1000
			}
			if K < S/5 || K > S*5 { // not a price of this coin
				continue
			}
			kind := ""
			switch {
			case mm[1] == "↑" || mm[1] == "↓" || hasWord(title, "hit", "reach", "dip"):
				kind = "touch_up"
				if mm[1] == "↓" || (mm[1] == "" && K < S) {
					kind = "touch_down"
				}
			case hasWord(title, "above", "over"):
				kind = "above"
			case hasWord(title, "below", "under"):
				kind = "below"
			default:
				continue
			}
			end, err := time.Parse(time.RFC3339, m.EndDate)
			if err != nil {
				continue
			}
			years := end.Sub(now).Hours() / (24 * 365)
			if years < 1.0/(24*365) || years > 1.2 {
				continue
			}
			p := Prob(kind, S, K, sig, years)
			if math.IsNaN(p) || p >= 0.995 {
				continue // already touched, or nothing to price
			}
			mid := (m.BestBid + m.BestAsk) / 2
			yesCost, noCost := m.BestAsk*(1+fee), (1-m.BestBid)*(1+fee)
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
				MarketID: m.ID, Coin: coin, Edge: round(edge, 4), ReturnPct: round(edge/cost*100, 2), DaysLeft: days, Liquidity: m.Liquidity,
				Title: fmt.Sprintf("%s %s: market %.1f%% vs model %.1f%%, buy %s", short(e.Title, 50), m.GroupItem, mid*100, p*100, side),
				Why: fmt.Sprintf("%s at %s with %.0f%% annualized realized vol gives %.1f%% for %q by %s; the market says %.1f%%. Edge after fees on %s: %+.3f per share.",
					coin, fmtPrice(S), sig*100, p*100, strings.ReplaceAll(kind, "_", " ")+" "+m.GroupItem, end.UTC().Format("Jan 2 15:04 MST"), mid*100, side, edge),
				Action: "Check the resolution source and any event risk (ETF flows, macro prints) the volatility model can't see, then forecast or trade it.",
				Legs:   []Leg{{MarketID: m.ID, Question: m.Question, Outcome: m.Outcomes[idx], Price: []float64{m.BestAsk, 1 - m.BestBid}[idx]}},
				Details: map[string]any{"model_p_yes": round(p, 4), "market_mid": round(mid, 4), "spot": S, "strike": K, "realized_vol": round(sig, 4),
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
