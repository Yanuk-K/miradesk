package thesis

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// ScreenResult is a mechanically priced candidate: no LLM, no evidence
// gathering, no framing. It answers one question - "what does the barrier model
// say this threshold is worth, net of the fee this side would actually pay?" -
// so a hundred candidates can be priced in the time one forecast takes.
//
// It is deliberately NOT a Thesis. A screen cannot see the rulebook, the news or
// the base rate; it must never be presented as a forecast, and its `Kind` is
// "screen" so a reader cannot confuse the two.
type ScreenResult struct {
	MarketID   string  `json:"market_id"`
	Question   string  `json:"question"`
	Venue      string  `json:"venue"`
	DaysLeft   float64 `json:"days_left"`
	PDet       float64 `json:"p_det"`
	PMarket    float64 `json:"p_market"`
	AskYes     float64 `json:"ask_yes"`
	AskNo      float64 `json:"ask_no"`
	FeeYes     float64 `json:"fee_yes"`
	FeeNo      float64 `json:"fee_no"`
	Vol        float64 `json:"vol"`
	VolSource  string  `json:"vol_source,omitempty"`
	Liquidity  float64 `json:"liquidity"`
	Volume24h  float64 `json:"volume_24h"`
	Side       string  `json:"side"`
	EdgeCents  float64 `json:"edge_cents"`
	EdgeROI    float64 `json:"edge_roi"`
	Annualized float64 `json:"annualized_pct"`
	GateNote   string  `json:"gate_note,omitempty"`
	Kind       string  `json:"kind"`
	Anchored   bool    `json:"anchored"`
}

// Screen prices one market with the deterministic anchor only. ok=false means
// the market has no objective threshold model (no barrier, no perp, no vol), so
// screening cannot price it and the caller should fall back to a full forecast.
func (p *Pipeline) Screen(ctx context.Context, m *polymarket.Market, o Options) (ScreenResult, bool) {
	res := ScreenResult{MarketID: m.ID, Question: m.Question, Venue: "polymarket",
		PMarket: m.Prices[0], AskYes: m.BestAsk, Liquidity: m.Liquidity, Volume24h: m.Volume24h,
		Kind: "screen"}
	if len(m.Prices) < 2 {
		return res, false
	}
	end, err := time.Parse(time.RFC3339, m.EndDate)
	if err != nil {
		return res, false
	}
	now := time.Now
	if p.Now != nil {
		now = p.Now
	}
	res.DaysLeft = round(end.Sub(now().UTC()).Hours()/24, 2)
	if res.DaysLeft <= 0 {
		return res, false
	}
	if p.Anchor == nil {
		return res, false
	}
	v, ok := p.Anchor(ctx, m.Question, end)
	if !ok || math.IsNaN(v.P) || v.P <= 0 {
		return res, false
	}
	res.PDet, res.Vol, res.VolSource, res.Anchored = round(v.P, 4), round(v.Vol, 4), v.Source, true

	askYes := m.BestAsk
	if askYes <= 0 {
		askYes = m.Prices[0]
	}
	askNo := 1 - m.Prices[0]
	if m.BestBid > 0 {
		askNo = 1 - m.BestBid
	}
	res.AskYes, res.AskNo = askYes, askNo
	if m.BestBid > 0 && m.BestAsk > 0 {
		res.PMarket = round((m.BestBid+m.BestAsk)/2, 4)
	} else {
		res.PMarket = round(m.Prices[0], 4)
	}

	feeYes, feeNo := feeFractions(m, askYes, askNo)
	res.FeeYes, res.FeeNo = round(feeYes, 5), round(feeNo, 5)

	pr := PriceWithSidesFees(res.PDet, askYes, askNo, feeYes, feeNo, res.DaysLeft,
		Gate{MinEdgeCents: o.MinEdgeCents, MinEdgeROI: o.MinEdgeROI, MinAnnualizedPct: o.MinAnnualizedPct})
	res.Side, res.EdgeCents, res.EdgeROI, res.GateNote = pr.Side, round(pr.EdgeCents, 2), round(pr.EdgeROI, 4), pr.GateNote
	res.Annualized = round(pr.AnnualizedPct, 1)
	return res, true
}

// feeFractions is the per-side taker cost as a fraction of the spend, from the
// market's own schedule when it has one, else the builder fee alone.
func feeFractions(m *polymarket.Market, askYes, askNo float64) (float64, float64) {
	yes, no := polymarket.BuilderFeeRate, polymarket.BuilderFeeRate
	if m.FeeRate > 0 && askYes > 0 && askNo > 0 {
		exp := 1.0
		if m.FeeExponent > 0 {
			exp = m.FeeExponent
		}
		yes += m.FeeRate * math.Pow(askYes*(1-askYes), exp) / askYes
		no += m.FeeRate * math.Pow(askNo*(1-askNo), exp) / askNo
	}
	return yes, no
}

// ScreenNote describes what a screen result is not, for anything that prints it.
func ScreenNote() string {
	return fmt.Sprintf("screen %s: mechanical barrier only - no evidence, no base rate, no rulebook; a screen is not a forecast", time.Now().UTC().Format("2006-01-02"))
}
