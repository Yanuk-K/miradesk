package opps

import (
	"fmt"
	"math"
	"time"

	"github.com/Yanuk-K/miradesk/internal/markets"
)

// Basis carry: hold the tokenized stock on Base and short the same ticker's
// HIP-3 perp. The price move cancels between the legs, so the position
// collects the perp funding. It only works while funding is positive (perp
// longs pay shorts) and large enough to clear both legs' costs within the
// month the trade is quoted over.

const (
	// basisMinOIUSD: $5M of open interest is the least depth that lets a
	// position get out of the perp leg without walking the book.
	basisMinOIUSD = 5e6
	// basisMinVolumeUSD: $1M traded in 24h means the perp actually has a
	// market; below it the exit is not reliably there.
	basisMinVolumeUSD = 1e6
	// basisMinFundingAPR: 15% annualised is the floor at which the carry
	// clears the round trip inside a 30-day hold.
	basisMinFundingAPR = 15.0
	// basisHLTakerBps: Hyperliquid's taker fee, 4.5 bps per side, paid on
	// the perp entry and again on the exit.
	basisHLTakerBps = 4.5
	// basisTokenBps: ASSUMPTION — Miramarket's fee on the Base token plus
	// pool slippage, 10 bps per side. It is a cost estimate, not a quote.
	basisTokenBps = 10.0
	// basisRoundTripBps: both legs in and out: 2*(4.5+10) = 29 bps.
	basisRoundTripBps = 2 * (basisHLTakerBps + basisTokenBps)
	// basisWideBps: a token-vs-perp gap above 100 bps is a dislocation,
	// not noise. The row is still emitted (a wide basis is information),
	// but the entry waits for it to close.
	basisWideBps = 100.0
	// basisHorizonDays: the carry is quoted over one month.
	basisHorizonDays = 30.0
	// basisScoreScalePct: the exponential score's scale, chosen so a 30-day
	// net of 10% scores ~60 and 25% scores ~90; no finite carry hits 100.
	basisScoreScalePct = 11.0
)

// Basis turns the stock-vs-perp board into delta-neutral carry opportunities.
func Basis(rows []markets.BasisRow, now time.Time) []Opportunity {
	var out []Opportunity
	for _, r := range rows {
		// A carry needs both legs: a perp to short, and a token that can be
		// priced. A row with no pool quote (token$ 0.00) cannot be entered,
		// and hedging a price nobody can buy at is not a trade.
		if r.Perp == "" || r.Token == "" || r.TokenPrice <= 0 {
			continue
		}
		// Depth to exit: thin OI or volume means the hedge cannot be sized
		// or unwound at the quoted mark.
		if r.PerpOIUSD < basisMinOIUSD || r.PerpVolumeUSD < basisMinVolumeUSD {
			continue
		}
		// Only positive funding is feasible here: longs pay shorts, so the
		// desk goes long the token and short the perp. A negative-funding
		// row would need a short stock leg, which the product does not offer.
		if r.FundingAPR <= 0 {
			continue
		}
		if r.FundingAPR < basisMinFundingAPR {
			continue
		}

		// The entry basis is a cost: opening the token leg at a premium and
		// closing it at the same gap pays the dislocation on the round trip.
		// The cost uses the magnitude: the gap you pay on the way in is paid
		// again on the way out, whichever side of fair the token sits. The
		// signed value is kept in Details, because a token trading CHEAP to
		// its perp is a different trade from one trading rich.
		basisBps, signedBps := 0.0, 0.0
		if r.TokenVsPerp != nil {
			signedBps = *r.TokenVsPerp
			basisBps = math.Abs(signedBps)
		}
		roundTripPct := (basisRoundTripBps + basisBps) / 100

		carryPct30 := r.FundingAPR / 100 * basisHorizonDays / 365 * 100
		net30 := carryPct30 - roundTripPct
		// A carry that cannot clear its own cost in a month is not a lead.
		if net30 <= 0 {
			continue
		}
		dailyPct := r.FundingAPR / 100 / 365 * 100
		if dailyPct <= 0 {
			continue
		}
		breakEvenDays := roundTripPct / dailyPct

		wide := r.TokenVsPerp != nil && math.Abs(*r.TokenVsPerp) > basisWideBps
		title := fmt.Sprintf("%s: own the Base token, short %s — %.1f%% funding APR, breaks even in %.1f days",
			r.Symbol, r.Perp, r.FundingAPR, breakEvenDays)
		why := fmt.Sprintf("%s pays %+.1f%% funding APR; the round trip costs %.0f bps (%.1f bps Hyperliquid taker and %.1f bps token legs per side, the token leg assumed), so 30 days net %+.2f%% and the entry breaks even in %.1f days.",
			r.Perp, r.FundingAPR, roundTripPct*100, basisHLTakerBps, basisTokenBps, net30, breakEvenDays)
		if wide {
			why += fmt.Sprintf(" The token trades %+.0f bps against the perp: the two legs are dislocated, so the entry waits for the basis to close.",
				*r.TokenVsPerp)
		}
		action := fmt.Sprintf("Open both legs together for the same notional: buy the Base token and short %s. Close both when funding falls below the break-even rate for a 30-day hold, or when the token-versus-perp basis inverts.", r.Perp)

		o := Opportunity{
			ID: oppID(KindBasis, r.Symbol), Kind: KindBasis, Status: StatusNew,
			Venue: "BASE+HYPERLIQUID", Coin: r.Perp, Subject: SubjectStocks,
			Title: title, Why: why, Action: action,
			ReturnPct: net30, DaysLeft: breakEvenDays,
			Liquidity: r.PerpOIUSD, Edge: net30 / 100,
			Details: map[string]any{
				"symbol":            r.Symbol,
				"perp":              r.Perp,
				"funding_apr_pct":   round(r.FundingAPR, 1),
				"round_trip_pct":    round(roundTripPct, 2),
				"break_even_days":   round(breakEvenDays, 2),
				"net_30d_pct":       round(net30, 2),
				"token_vs_perp_bps": round(signedBps, 1),
				"oi_usd":            round(r.PerpOIUSD, 0),
				"volume_24h_usd":    round(r.PerpVolumeUSD, 0),
				"horizon_days":      basisHorizonDays,
			},
		}
		// Monotonic in the 30-day net: 0 → 0, ~10% → ~60, 25%+ → ~90.
		o.Score = round(clamp(100*(1-math.Exp(-net30/basisScoreScalePct)), 0, 100), 1)
		out = append(out, o)
	}
	return out
}
