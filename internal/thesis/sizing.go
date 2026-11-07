package thesis

import (
	"fmt"
	"math"
	"strings"
)

// Sizing is one position's recommendation: quarter Kelly on a probability
// shrunk toward the market, capped by the book and by what the market can
// absorb. USD is 0 when Skipped is true. It is pure arithmetic on a thesis,
// so the same forecast always sizes the same way.
type Sizing struct {
	USD          float64 `json:"usd"`                 // the size to post, 0 when skipped
	Side         string  `json:"side"`                // YES | NO
	SidePrice    float64 `json:"side_price"`          // the ask of that side
	PUsed        float64 `json:"p_used"`              // the shrunk probability of that side winning
	Kelly        float64 `json:"kelly"`               // full-Kelly fraction before the divisor
	KellyDivisor float64 `json:"kelly_divisor"`       // 4 = quarter Kelly
	Shrink       float64 `json:"shrink"`              // how far p was pulled toward the market
	CappedBy     string  `json:"capped_by,omitempty"` // bankroll_cap | liquidity_cap | none
	Skipped      bool    `json:"skipped"`
	Reason       string  `json:"reason,omitempty"` // why it is 0 or clipped
}

const (
	// ShrinkWeight pulls the model probability halfway to the market's implied
	// probability. The desk has one resolved leg, so its probability has no
	// measured skill; full Kelly on an uncalibrated p systematically overbets
	// (the forecast is noisier than the price it is blended with). Raise this
	// toward 1.0 as the resolved sample grows and the blend's Brier score beats
	// the market's; 0.5 is the starting point, not a permanent choice.
	ShrinkWeight = 0.5

	// QuarterKellyDivisor is the fraction of full Kelly we stake. Full Kelly
	// assumes p is exactly right; quarter Kelly keeps the drawdown tolerable
	// while the forecast is still uncalibrated.
	QuarterKellyDivisor = 4.0

	// BankrollCapPct stops one idea from becoming the book: no position may
	// exceed a tenth of the bankroll, however large its Kelly fraction.
	BankrollCapPct = 0.10

	// LiquidityCapPct stops the desk from being the market: at most a tenth of
	// the reported liquidity, so the order can fill near the quoted ask.
	LiquidityCapPct = 0.10

	// MinPolymarketShares is Polymarket's contract minimum: five shares. The
	// dollar floor that follows from it depends on the price, so it is
	// computed (see polymarketMinimum) rather than fixed: a flat $25 floor is
	// 10% of a $250 book, which would silently forbid every fractional-Kelly
	// size the desk can actually afford.
	MinPolymarketShares = 5.0

	// MinPolymarketUSD is Polymarket's absolute dollar minimum, whatever the
	// price.
	MinPolymarketUSD = 1.0

	// MinHyperliquidUSD is Hyperliquid's perp notional minimum.
	MinHyperliquidUSD = 10.0

	CappedNone      = "none"
	CappedBankroll  = "bankroll_cap"
	CappedLiquidity = "liquidity_cap"
)

const (
	ReasonNoThesis    = "no thesis to size"
	ReasonNoBankroll  = "no bankroll: cannot size a position"
	ReasonNoSide      = "the pipeline chose no side (PASS): no edge to size"
	ReasonBadModel    = "no usable model probability (p_blend)"
	ReasonBadMarket   = "no usable market probability (p_market)"
	ReasonBadPrice    = "no usable ask for the chosen side"
	ReasonNoEdge      = "no edge on the chosen side at its ask: Kelly is zero or negative"
	ReasonNoLiquidity = "no market liquidity reported: the liquidity cap was skipped"
)

// Recommend sizes the side the pipeline already chose. It never invents a
// side: if the pipeline passed, or the chosen side has no edge at its own ask,
// it returns a skip rather than a minimum bet.
func Recommend(t *Thesis, bankrollUSD float64) Sizing {
	sz := Sizing{KellyDivisor: QuarterKellyDivisor, Shrink: ShrinkWeight, CappedBy: CappedNone}
	if t == nil {
		return skip(sz, ReasonNoThesis)
	}
	if bankrollUSD <= 0 || math.IsNaN(bankrollUSD) || math.IsInf(bankrollUSD, 0) {
		return skip(sz, ReasonNoBankroll)
	}
	if t.Side != "YES" && t.Side != "NO" {
		return skip(sz, ReasonNoSide)
	}
	if !(t.PBlend > 0 && t.PBlend < 1) {
		return skip(sz, ReasonBadModel)
	}
	if !(t.PMarket > 0 && t.PMarket < 1) {
		return skip(sz, ReasonBadMarket)
	}

	// Shrink the model toward the market's implied probability for YES. Doing
	// it once on the YES side also gives the NO side the right answer: 1-p is
	// the mirror of the same shrink, because q(NO) = 1-q(YES).
	pYes := t.PMarket + ShrinkWeight*(t.PBlend-t.PMarket)
	sz.Shrink = ShrinkWeight

	// The chosen side wins with pYes (YES) or 1-pYes (NO); buy it at its own
	// ask, not at the mid or the other side's price.
	pSide := pYes
	if t.Side == "NO" {
		pSide = 1 - pYes
	}
	price := t.AskYes
	if t.Side == "NO" {
		price = t.AskNo
	}
	sz.Side, sz.SidePrice, sz.PUsed = t.Side, price, pSide
	if !(price > 0 && price < 1) {
		return skip(sz, ReasonBadPrice)
	}

	// Kelly for a contract that pays $1 if the side wins and costs s:
	// f = (pSide - s) / (1 - s). A non-positive f means there is no edge on
	// the side the pipeline chose; never round it up to a minimum bet.
	sz.Kelly = (pSide - price) / (1 - price)
	if sz.Kelly <= 0 {
		return skip(sz, ReasonNoEdge)
	}

	// Quarter Kelly: bet a quarter of the full-Kelly fraction.
	size := bankrollUSD * sz.Kelly / QuarterKellyDivisor

	var notes []string

	// Clamp 1: no single position above 10% of the bankroll.
	if capUSD := bankrollUSD * BankrollCapPct; size > capUSD {
		size = capUSD
		sz.CappedBy = CappedBankroll
		notes = append(notes, fmt.Sprintf("capped at %.0f%% of the $%.0f bankroll ($%.0f)", BankrollCapPct*100, bankrollUSD, capUSD))
	}

	// Clamp 2: no position above 10% of what the market reports as liquidity.
	// Without a liquidity figure we cannot bound the fill, so say the clamp was
	// skipped rather than pretending the order is safe.
	if t.Liquidity > 0 {
		if capUSD := t.Liquidity * LiquidityCapPct; size > capUSD {
			size = capUSD
			sz.CappedBy = CappedLiquidity
			notes = append(notes, fmt.Sprintf("capped at %.0f%% of the market's $%.0f liquidity ($%.0f)", LiquidityCapPct*100, t.Liquidity, capUSD))
		}
	} else {
		notes = append(notes, ReasonNoLiquidity)
	}

	// Floor: below the venue minimum the edge does not justify the smallest
	// order the venue accepts. Skip; do not round up to the minimum.
	venue, minUSD := venueMinimum(t, sz.SidePrice)
	if size < minUSD {
		sz.Skipped, sz.USD = true, 0
		notes = append(notes, fmt.Sprintf("quarter-Kelly size $%.2f is under the %s minimum of $%.0f: the edge does not justify even the minimum", size, venue, minUSD))
		sz.Reason = strings.Join(notes, "; ")
		return sz
	}

	// Whole dollars: the venue tickets are dollar-sized, and rounding here
	// happens only after every clamp and the minimum check.
	sz.USD = math.Round(size)
	sz.Reason = strings.Join(notes, "; ")
	return sz
}

func skip(sz Sizing, reason string) Sizing {
	sz.Skipped, sz.USD, sz.Reason = true, 0, reason
	return sz
}

// venueMinimum is the venue of the thesis's market and its order minimum.
// Thesis.MarketID is a Polymarket id today; a perp thesis is marked with the
// same "hl:" prefix invalidations use, and that venue's minimum is $10.
func venueMinimum(t *Thesis, sidePrice float64) (venue string, minUSD float64) {
	if strings.HasPrefix(strings.ToLower(t.MarketID), "hl:") {
		return "Hyperliquid", MinHyperliquidUSD
	}
	// Five shares at this price, but never under a dollar: on a 16c contract
	// the minimum is 80c, and imposing a flat $25 would refuse a size that is
	// both affordable and correct.
	if shares := MinPolymarketShares * sidePrice; shares > MinPolymarketUSD {
		return "Polymarket", shares
	}
	return "Polymarket", MinPolymarketUSD
}
