// Package edge is the deterministic macro-ladder arbitrage desk: pure-Go
// depth walks, interval checks, opportunity scanning, strategy compilation and
// a SQLite ledger. No LLM is called anywhere in this path.
package edge

import (
	"errors"
	"fmt"
	"math"
	"sort"

	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

const (
	// BuilderFeeRate is Miramarket's builder fee on every Polymarket fill
	// (10 bps of notional), matching the engine's formula.
	BuilderFeeRate = polymarket.BuilderFeeRate
	// MinShares is Polymarket's minimum order size per leg.
	MinShares = 5.0
	// MinOrderUSD is Polymarket's minimum order cost per leg.
	MinOrderUSD = 1.0
	// maxFeeRate mirrors preflight's platform cap: a corrupt schedule above it
	// is clamped, never honoured.
	maxFeeRate = 0.07
)

// LegBook is one leg's full ask book plus its Polymarket fee schedule.
type LegBook struct {
	MarketID    string
	TokenID     string
	Outcome     string
	Label       string
	Asks        []polymarket.Level
	FeeRate     float64
	FeeExponent float64
	FeeKnown    bool
}

// LegFill is the exact book walk for one leg at a set count.
type LegFill struct {
	MarketID      string  `json:"market_id"`
	TokenID       string  `json:"token_id"`
	Outcome       string  `json:"outcome"`
	Label         string  `json:"label,omitempty"`
	Sets          float64 `json:"sets"`
	VWAP          float64 `json:"vwap"`
	BestAsk       float64 `json:"best_ask"`
	WorstAsk      float64 `json:"worst_ask"`
	CostUSD       float64 `json:"cost_usd"`
	MarketFeeUSD  float64 `json:"market_fee_usd"`
	BuilderFeeUSD float64 `json:"builder_fee_usd"`
	FeeUSD        float64 `json:"fee_usd"`
	TotalCostUSD  float64 `json:"total_cost_usd"`
	Available     float64 `json:"available_shares"`
	Unfilled      float64 `json:"unfilled_shares,omitempty"`
	Filled        bool    `json:"filled"`
}

// DepthQuote is a set of legs priced together at a feasible set count.
type DepthQuote struct {
	Sets         float64   `json:"sets"`
	VWAPCostUSD  float64   `json:"vwap_cost_usd"`
	TotalFeeUSD  float64   `json:"total_fee_usd"`
	TotalCostUSD float64   `json:"total_cost_usd"`
	MarginalCost float64   `json:"marginal_cost_usd"`
	FillableSets float64   `json:"fillable_sets"`
	MinSets      float64   `json:"min_sets"`
	DepthRatio   float64   `json:"depth_ratio"`
	Legs         []LegFill `json:"legs"`
	Feasible     bool      `json:"feasible"`
	Reason       string    `json:"reason,omitempty"`
}

// normalizeExponent maps an unset or nonsense exponent to Polymarket's
// linear default (1).
func normalizeExponent(exp float64) float64 {
	if exp <= 0 || math.IsNaN(exp) || math.IsInf(exp, 0) {
		return 1
	}
	return exp
}

// FeePerShare is Polymarket's own taker fee per share at price p:
// rate * (p*(1-p))^exponent. Zero on fee-free markets.
func FeePerShare(price, rate, exp float64) float64 {
	if rate <= 0 || price <= 0 || price >= 1 {
		return 0
	}
	if rate > maxFeeRate {
		rate = maxFeeRate
	}
	return rate * math.Pow(price*(1-price), normalizeExponent(exp))
}

// FeeForFill is the exact fee on a fill of shares at price: Polymarket's
// market fee (shares × rate × (p(1−p))^exp) plus Miramarket's builder fee
// (0.1% of notional, i.e. shares × p × 0.001), the engine's per-leg formula.
func FeeForFill(price, shares, rate, exp float64) (marketFee, builderFee float64) {
	if shares <= 0 || price <= 0 || price >= 1 {
		return 0, 0
	}
	marketFee = shares * FeePerShare(price, rate, exp)
	builderFee = shares * price * BuilderFeeRate
	return marketFee, builderFee
}

type normLevel struct{ px, sz float64 }

// sortedAsks copies and orders the ask side, dropping invalid levels and
// merging duplicate prices so a book is walked best-price first.
func sortedAsks(as []polymarket.Level) ([]normLevel, float64) {
	ls := make([]normLevel, 0, len(as))
	for _, l := range as {
		if l.Price <= 0 || l.Price >= 1 || l.Size <= 0 || math.IsNaN(l.Price) || math.IsNaN(l.Size) {
			continue
		}
		ls = append(ls, normLevel{l.Price, l.Size})
	}
	sort.SliceStable(ls, func(i, j int) bool { return ls[i].px < ls[j].px })
	out := ls[:0]
	var available float64
	for _, l := range ls {
		if n := len(out); n > 0 && math.Abs(out[n-1].px-l.px) < 1e-12 {
			out[n-1].sz += l.sz
		} else {
			out = append(out, l)
		}
	}
	for _, l := range out {
		available += l.sz
	}
	return out, available
}

// walkLeg buys exactly shares across a leg's full ask book. It fails closed
// when the leg's fee schedule is unknown or the book cannot fill the size.
func walkLeg(l LegBook, shares float64) (LegFill, error) {
	f := LegFill{MarketID: l.MarketID, TokenID: l.TokenID, Outcome: l.Outcome, Label: l.Label, Sets: shares}
	if shares <= 0 || math.IsNaN(shares) || math.IsInf(shares, 0) {
		return f, fmt.Errorf("sets must be positive, got %g", shares)
	}
	if !l.FeeKnown {
		return f, fmt.Errorf("market %s: fee schedule unknown", l.MarketID)
	}
	rate, exp := l.FeeRate, l.FeeExponent
	if rate < 0 || math.IsNaN(rate) || math.IsInf(rate, 0) {
		rate = 0
	}
	if rate > maxFeeRate {
		rate = maxFeeRate
	}
	asks, available := sortedAsks(l.Asks)
	f.Available = available
	if len(asks) > 0 {
		f.BestAsk = asks[0].px
	}
	if available+1e-9 < shares {
		f.Unfilled = shares - available
		f.Filled = false
		return f, nil
	}
	left := shares
	for _, lv := range asks {
		if left <= 1e-12 {
			break
		}
		take := math.Min(left, lv.sz)
		if take <= 0 {
			continue
		}
		mf, bf := FeeForFill(lv.px, take, rate, exp)
		f.CostUSD += take * lv.px
		f.MarketFeeUSD += mf
		f.BuilderFeeUSD += bf
		f.FeeUSD += mf + bf
		f.WorstAsk = lv.px
		left -= take
	}
	f.Filled = left <= 1e-9
	f.Unfilled = math.Max(left, 0)
	if shares > 0 {
		f.VWAP = f.CostUSD / shares
	}
	f.TotalCostUSD = f.CostUSD + f.FeeUSD
	return f, nil
}

// marginalLegCost is the all-in (price + fee) cost of the next share after
// `sets` have been bought. At the end of the visible book the last level's
// price is used so the number stays meaningful for a full-depth order.
func marginalLegCost(l LegBook, sets float64) (float64, error) {
	if !l.FeeKnown {
		return 0, fmt.Errorf("market %s: fee schedule unknown", l.MarketID)
	}
	rate, exp := l.FeeRate, l.FeeExponent
	if rate < 0 || math.IsNaN(rate) || math.IsInf(rate, 0) {
		rate = 0
	}
	if rate > maxFeeRate {
		rate = maxFeeRate
	}
	asks, _ := sortedAsks(l.Asks)
	if len(asks) == 0 {
		return 0, errors.New("empty ask book")
	}
	consumed := 0.0
	px := asks[len(asks)-1].px
	for _, lv := range asks {
		if consumed+lv.sz > sets+1e-12 {
			px = lv.px
			break
		}
		consumed += lv.sz
	}
	return px + FeePerShare(px, rate, exp) + BuilderFeeRate*px, nil
}

// availableShares is the total ask size on a leg's book.
func availableShares(asks []polymarket.Level) float64 {
	_, avail := sortedAsks(asks)
	return avail
}

// EvaluateSets prices every leg at exactly sets shares. It does not enforce
// order minimums; SolveSets does.
func EvaluateSets(legs []LegBook, sets float64) (DepthQuote, error) {
	q := DepthQuote{Sets: sets, Legs: make([]LegFill, 0, len(legs))}
	if len(legs) == 0 {
		return q, errors.New("no legs")
	}
	if sets <= 0 || math.IsNaN(sets) || math.IsInf(sets, 0) {
		return q, fmt.Errorf("sets must be positive, got %g", sets)
	}
	var marginal float64
	for _, l := range legs {
		f, err := walkLeg(l, sets)
		if err != nil {
			return q, err
		}
		q.Legs = append(q.Legs, f)
		q.VWAPCostUSD += f.CostUSD
		q.TotalFeeUSD += f.FeeUSD
		if !f.Filled {
			q.Feasible = false
			if q.Reason == "" {
				q.Reason = "book_depth"
			}
			continue
		}
		mc, err := marginalLegCost(l, sets)
		if err != nil {
			return q, err
		}
		marginal += mc
	}
	q.TotalCostUSD = q.VWAPCostUSD + q.TotalFeeUSD
	q.MarginalCost = marginal
	if q.Reason == "" {
		q.Feasible = true
	} else {
		q.Feasible = false
	}
	return q, nil
}

// SolveSets finds the feasible set count for a basket: at least 5 shares and
// $1 per leg, capped by full-book depth and an optional per-basket USD budget
// (well, total cost) and optional target set count. It returns the largest
// feasible set count in [minSets, maxSets], walking every leg's full ask book.
func SolveSets(legs []LegBook, targetSets, unitUSD float64) (DepthQuote, error) {
	q := DepthQuote{Legs: []LegFill{}}
	if len(legs) == 0 {
		return q, errors.New("no legs")
	}
	for _, l := range legs {
		if !l.FeeKnown {
			q.Reason = "fee_unknown"
			return q, nil
		}
	}
	depth := math.Inf(1)
	for _, l := range legs {
		av := availableShares(l.Asks)
		if av < depth {
			depth = av
		}
	}
	if math.IsInf(depth, 1) || depth < 1 {
		q.Reason = "empty_book"
		return q, nil
	}
	depthCap := math.Floor(depth + 1e-9)
	q.FillableSets = depthCap
	if depthCap < MinShares {
		q.Reason = "book_depth"
		return q, nil
	}

	// Minimum feasible sets: >= 5 shares and >= $1 spent on every leg.
	minSets := MinShares
	for _, l := range legs {
		if full, err := walkLeg(l, depthCap); err != nil {
			return q, err
		} else if !full.Filled || full.CostUSD < MinOrderUSD-1e-9 {
			q.MinSets = minSets
			q.Reason = "below_minimum"
			return q, nil
		}
		lo, hi := MinShares, depthCap
		for lo < hi {
			mid := math.Floor((lo + hi) / 2)
			f, err := walkLeg(l, mid)
			if err != nil {
				return q, err
			}
			if f.Filled && f.CostUSD >= MinOrderUSD-1e-9 {
				hi = mid
			} else {
				lo = mid + 1
			}
		}
		if lo > minSets {
			minSets = lo
		}
	}
	q.MinSets = minSets

	capSets := depthCap
	if targetSets > 0 {
		capSets = math.Min(math.Floor(targetSets+1e-9), capSets)
	}
	if capSets < minSets {
		q.Reason = "below_minimum"
		return q, nil
	}

	// Budget cap (all-in cost incl. fees), monotonic in sets.
	if unitUSD > 0 {
		costAt := func(s float64) (float64, error) {
			eq, err := EvaluateSets(legs, s)
			if err != nil {
				return 0, err
			}
			if !eq.Feasible {
				return math.Inf(1), nil
			}
			return eq.TotalCostUSD, nil
		}
		c, err := costAt(1)
		if err != nil {
			return q, err
		}
		if c > unitUSD+1e-9 {
			q.Reason = "unit_budget_below_minimum"
			return q, nil
		}
		lo, hi := 1.0, capSets
		for lo < hi {
			mid := math.Floor((lo + hi + 1) / 2)
			c, err := costAt(mid)
			if err != nil {
				return q, err
			}
			if c <= unitUSD+1e-9 {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		if lo < capSets {
			capSets = lo
		}
		if capSets < minSets {
			q.Reason = "unit_budget_below_minimum"
			return q, nil
		}
	}

	quote, err := EvaluateSets(legs, capSets)
	if err != nil {
		return q, err
	}
	quote.FillableSets = depthCap
	quote.MinSets = minSets
	if capSets > 0 {
		quote.DepthRatio = round(depthCap/capSets, 4)
	}
	return quote, nil
}

// WalkBasket is the compact depth entry point: it solves a feasible set count
// (<= targetSets; zero means cap by depth) and returns
// (sets, vwapCostUsd, totalFeeUsd, marginalCost). It returns an error when no
// feasible set count exists or a leg's fee schedule is unknown.
func WalkBasket(legs []LegBook, targetSets float64) (sets, vwapCostUSD, totalFeeUSD, marginalCost float64, err error) {
	q, err := SolveSets(legs, targetSets, 0)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	if !q.Feasible {
		if q.Reason == "" {
			q.Reason = "infeasible"
		}
		return 0, 0, 0, 0, fmt.Errorf("no feasible sets: %s (min_sets=%g fillable=%g)", q.Reason, q.MinSets, q.FillableSets)
	}
	return q.Sets, q.VWAPCostUSD, q.TotalFeeUSD, q.MarginalCost, nil
}

func round(v float64, places int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	p := math.Pow(10, float64(places))
	return math.Round(v*p) / p
}
