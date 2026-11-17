package relations

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// VenueCost is what one expression of the view costs right now. Percentages
// are percentages of notional, so a probability contract and a perp can be
// compared on the same axis.
type VenueCost struct {
	Venue            string   `json:"venue"`
	Symbol           string   `json:"symbol,omitempty"`
	Price            float64  `json:"price"`
	FeeRate          float64  `json:"fee_rate,omitempty"`     // Gamma's rate for a Polymarket schedule
	FeeExponent      float64  `json:"fee_exponent,omitempty"` // Gamma's exponent
	TakerFeePerShare float64  `json:"taker_fee_per_share,omitempty"`
	TakerFeePct      float64  `json:"taker_fee_pct"`
	BuilderFeePct    float64  `json:"builder_fee_pct,omitempty"`
	TotalCostPct     float64  `json:"total_cost_pct"`
	TakerOnly        *bool    `json:"taker_only,omitempty"`
	MakerRebate      *float64 `json:"maker_rebate,omitempty"`
	FeeKnown         bool     `json:"fee_known"`
	FeeSource        string   `json:"fee_source"`
	Note             string   `json:"note,omitempty"`
}

// CostOfExpression prices both legs of the view. Polymarket's side reads the
// live Gamma feeSchedule (rate, exponent, takerOnly, rebateRate) of the
// signal market; the instrument side reads the live perp's base taker fee.
type CostOfExpression struct {
	Signal     *VenueCost `json:"signal,omitempty"`
	Instrument *VenueCost `json:"instrument,omitempty"`
	Cheapest   string     `json:"cheapest,omitempty"`
}

// CostOfExpression reads live fees and prices. It does not hardcode 0.04:
// Gamma currently reports 0.04 on most markets, but the schedule can be
// fee-free or a different rate, and that is what is returned.
func (f *Fetcher) CostOfExpression(ctx context.Context, signalMarketID, signalTokenID, venue, symbol string) (*CostOfExpression, error) {
	if f == nil || f.PM == nil || f.HL == nil {
		return nil, fmt.Errorf("relations: venue clients are not configured")
	}
	out := &CostOfExpression{}
	ref := strings.TrimSpace(signalMarketID)
	if ref == "" {
		ref = strings.TrimSpace(signalTokenID)
	}
	if ref != "" {
		cost, err := f.polymarketCost(ctx, ref, signalTokenID)
		if err != nil {
			return nil, err
		}
		out.Signal = cost
	}
	inst, err := f.instrumentCost(ctx, venue, symbol)
	if err != nil {
		return nil, err
	}
	out.Instrument = inst
	switch {
	case out.Signal == nil:
		out.Cheapest = inst.Venue
	case math.Abs(out.Signal.TotalCostPct-inst.TotalCostPct) < 1e-9:
		out.Cheapest = "tie"
	case out.Signal.TotalCostPct < inst.TotalCostPct:
		out.Cheapest = out.Signal.Venue
	default:
		out.Cheapest = inst.Venue
	}
	return out, nil
}

func (f *Fetcher) polymarketCost(ctx context.Context, ref, tokenID string) (*VenueCost, error) {
	// The token id identifies the exact outcome whose fee schedule and ask
	// matter. A market id can point at a sibling outcome, so try the token
	// first and fall back to the caller's reference.
	var m *polymarket.Market
	if tokenID != "" {
		if got, err := f.PM.Resolve(ctx, tokenID); err == nil {
			m = got
		}
	}
	if m == nil {
		var err error
		m, err = f.PM.Resolve(ctx, ref)
		if err != nil {
			return nil, fmt.Errorf("polymarket fee schedule: %w", err)
		}
	}
	price := 0.0
	idx := -1
	for i, t := range m.TokenIDs {
		if tokenID != "" && t == tokenID {
			idx = i
			break
		}
	}
	if idx >= 0 && idx < len(m.Prices) {
		price = m.Prices[idx]
	} else if m.YesPrice > 0 {
		price = m.YesPrice
	}
	// A taker pays the ask; fall back to the market's quoted price.
	if tokenID != "" {
		if b, err := f.PM.Book(ctx, tokenID); err == nil && b.BestAsk > 0 && b.BestAsk < 1 {
			price = b.BestAsk
		}
	}
	if price <= 0 || price >= 1 {
		return nil, fmt.Errorf("polymarket fee schedule: no live price for %s", ref)
	}
	perShare := m.TakerFeePerShare(price)
	takerPct := perShare / price * 100
	builderPct := polymarket.BuilderFeeRate * 100
	cost := &VenueCost{
		Venue: "polymarket", Price: price, FeeRate: m.FeeRate, FeeExponent: m.FeeExponent,
		TakerFeePerShare: roundF(perShare, 6), TakerFeePct: roundF(takerPct, 4), BuilderFeePct: roundF(builderPct, 4),
		TotalCostPct: roundF(takerPct+builderPct, 4), FeeKnown: m.FeeKnown,
		FeeSource: "gamma feeSchedule (live)",
	}
	if m.TakerOnlyKnown {
		cost.TakerOnly = boolPtr(m.TakerOnly)
	}
	if m.RebateKnown {
		cost.MakerRebate = floatPtr(m.MakerRebate)
	}
	switch {
	case !m.FeeKnown:
		cost.Note = "Gamma did not report a fee schedule for this market"
	case m.FeeRate <= 0:
		cost.Note = "Gamma reports this market fee-free; Miramarket's builder fee remains"
	}
	return cost, nil
}

func (f *Fetcher) instrumentCost(ctx context.Context, venue, symbol string) (*VenueCost, error) {
	switch strings.ToLower(strings.TrimSpace(venue)) {
	case "hyperliquid":
		coin, perp, err := f.HL.NormalizeCoin(ctx, symbol)
		if err != nil {
			return nil, err
		}
		price := perp.MidPx
		if price <= 0 {
			price = perp.MarkPx
		}
		takerPct := roundF(perp.TakerFeeBps/100, 4) // bps -> percent of notional
		takerOnly := false
		return &VenueCost{
			Venue: "hyperliquid", Symbol: coin, Price: price, TakerFeePct: takerPct, TotalCostPct: takerPct,
			TakerOnly: &takerOnly, FeeKnown: perp.TakerFeeBps > 0,
			FeeSource: "hyperliquid metaAndAssetCtxs (live base tier)",
			Note:      "makers are not charged the taker fee; maker rebates are tier-dependent and not in public perp metadata",
		}, nil
	case "base_stocks", "basestocks":
		return nil, fmt.Errorf("relations: base_stocks has no live execution fee schedule")
	default:
		return nil, fmt.Errorf("relations: unsupported instrument venue %q (want hyperliquid)", venue)
	}
}

func boolPtr(v bool) *bool        { return &v }
func floatPtr(v float64) *float64 { return &v }

func roundF(v float64, places int) float64 {
	m := math.Pow(10, float64(places))
	return math.Round(v*m) / m
}
