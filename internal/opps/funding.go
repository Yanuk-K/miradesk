package opps

import (
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
)

// FundingCandidates are perps big enough to matter (≥ $10M open interest).
func FundingCandidates(perps []hyperliquid.Perp, n int) []hyperliquid.Perp {
	var out []hyperliquid.Perp
	for _, p := range perps {
		if p.OIUSD >= 10e6 {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].OIUSD > out[j].OIUSD })
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// Funding flags perps whose current funding is far from its 30-day norm
// (|z| ≥ 2.5 and |APR| ≥ 20%): one side is crowded and paying for it. The
// receiving side collects carry while it lasts; the price risk is unhedged.
func Funding(perps []hyperliquid.Perp, hist map[string][]hyperliquid.Funding, now time.Time) []Opportunity {
	var out []Opportunity
	for _, p := range perps {
		h := hist[p.Coin]
		if len(h) < 72 {
			continue
		}
		var sum, sq float64
		for _, f := range h {
			sum += f.Rate
		}
		mean := sum / float64(len(h))
		for _, f := range h {
			sq += (f.Rate - mean) * (f.Rate - mean)
		}
		sd := math.Sqrt(sq / float64(len(h)-1))
		if sd == 0 {
			continue
		}
		z := (p.FundingHourly - mean) / sd
		if math.Abs(z) < 2.5 || math.Abs(p.FundingAPR) < 20 {
			continue
		}
		payer, receiver, side := "longs", "shorts", "SHORT"
		if p.FundingHourly < 0 {
			payer, receiver, side = "shorts", "longs", "LONG"
		}
		carry7 := math.Abs(p.FundingHourly) * 24 * 7
		o := Opportunity{ID: oppID(KindFunding, p.Coin), Kind: KindFunding, Venue: "hyperliquid", Coin: p.Coin,
			Subject: subjectOfPerp(p.Coin, p.Category), Liquidity: p.OIUSD,
			Edge: round(carry7, 5), ReturnPct: round(carry7*100, 3),
			Title: fmt.Sprintf("%s funding %+.0f%% APR, %.1fσ from its 30-day mean", p.Coin, p.FundingAPR, z),
			Why: fmt.Sprintf("%s are paying %s %+.0f%% APR (30-day mean %+.0f%%). Open interest is $%.0fM and the price moved %+.1f%% in 24h. Crowded positioning tends to unwind; a %s collects about %.2f%% a week while funding stays here.",
				payer, receiver, p.FundingAPR, mean*24*365*100, p.OIUSD/1e6, p.Change24hPct, side, carry7*100),
			Action: fmt.Sprintf("Check the price and positioning context (hyperliquid_funding, hyperliquid_chart). A %s perp leg is a directional bet with carry, not a hedge.", side),
			Details: map[string]any{"z": round(z, 2), "funding_apr_pct": round(p.FundingAPR, 1), "mean_apr_pct": round(mean*24*365*100, 1),
				"oi_usd": round(p.OIUSD, 0), "change_24h_pct": p.Change24hPct, "receiving_side": side}}
		o.Score = round(clamp(100*math.Min(1, math.Abs(z)/5)*liqW(p.OIUSD/10)*0.4, 0, 100), 1)
		out = append(out, o)
	}
	return out
}
