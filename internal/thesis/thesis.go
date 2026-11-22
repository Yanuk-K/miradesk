// Package thesis turns research on a Polymarket market into a tracked,
// scoreable thesis: resolution framing, evidence with odds scrubbed out,
// several blind forecasts (price withheld), a blend with the market price
// done in code, edge net of fees, quarter-Kelly sizing, red-team
// invalidations that compile into strategy exits, and a Brier post-mortem
// once the market resolves.
//
// Evidence base: LLM forecasters improve most from retrieval and from
// aggregating several samples (Halawi et al. 2024; AIA Forecaster 2025). On
// liquid markets they lose to the crowd alone but beat it blended with it,
// and blending in code beats showing the model the price (Schoenegger et al.
// 2024). Hence: the price never reaches the forecasters, and p_blend is what
// edge and sizing use.
package thesis

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/strategy"
)

const (
	StatusForecast    = "forecast"    // forecast made, no strategy yet
	StatusDrafted     = "drafted"     // linked to a strategy draft
	StatusLive        = "live"        // the linked strategy is running on Miramarket
	StatusInvalidated = "invalidated" // an invalidation triggered before any strategy
	StatusKilled      = "killed"      // closed by the user
	StatusResolved    = "resolved"    // market resolved and scored
)

// Open statuses are watched by the monitor.
var Open = []string{StatusForecast, StatusDrafted, StatusLive, StatusInvalidated}

// VolInput is a deterministic barrier probability and the volatility that
// produced it: Source is "atr" for a touch market priced off ATR, or "close"
// when close-to-close realized vol was the input (a settlement market, or a
// touch market with no ATR available).
type VolInput struct {
	P      float64 `json:"p_det"`
	Vol    float64 `json:"realized_vol"`
	Source string  `json:"vol_source"`
	Note   string  `json:"vol_note,omitempty"`
}

type Resolution struct {
	Criteria  string   `json:"criteria"`
	Source    string   `json:"source,omitempty"`
	Deadline  string   `json:"deadline,omitempty"`
	EdgeCases []string `json:"edge_cases,omitempty"`
	StatusQuo string   `json:"status_quo,omitempty"` // what happens if nothing changes
}

type Evidence struct {
	Title     string `json:"title"`
	URL       string `json:"url,omitempty"`
	Source    string `json:"source,omitempty"`
	Published string `json:"published,omitempty"`
	Snippet   string `json:"snippet,omitempty"`
	BaseRate  bool   `json:"base_rate,omitempty"` // found by the reference-class search
}

type Sample struct {
	Model      string   `json:"model"`
	View       string   `json:"view"` // outside | inside | jev
	P          float64  `json:"p"`
	Rationale  string   `json:"rationale,omitempty"`
	KeyFactors []string `json:"key_factors,omitempty"`
	Err        string   `json:"error,omitempty"`
}

// Invalidation is a condition that breaks the thesis. Price and date kinds
// compile into strategy exits; news kinds are watched only.
type Invalidation struct {
	Kind        string  `json:"kind"` // price | date | news
	Description string  `json:"description"`
	Venue       string  `json:"venue,omitempty"` // polymarket | hyperliquid | base_stocks
	Market      string  `json:"market,omitempty"`
	MarketID    string  `json:"market_id,omitempty"` // resolved Polymarket id
	Label       string  `json:"label,omitempty"`
	Outcome     string  `json:"outcome,omitempty"`
	Op          string  `json:"op,omitempty"` // above | below
	Threshold   float64 `json:"threshold,omitempty"`
	Date        string  `json:"date,omitempty"` // YYYY-MM-DD
	CoveredBy   string  `json:"covered_by,omitempty"`
	Triggered   string  `json:"triggered_at,omitempty"`
	Unresolved  bool    `json:"unresolved,omitempty"` // market could not be found: watched as news
}

type Catalyst struct {
	Date   string `json:"date"`
	Event  string `json:"event"`
	Passed bool   `json:"passed,omitempty"`
}

type Scores struct {
	Outcome     float64  `json:"outcome"` // 1 = YES
	BrierBlind  float64  `json:"brier_blind"`
	BrierExt    float64  `json:"brier_extremized"`
	BrierMarket float64  `json:"brier_market"`
	BrierBlend  float64  `json:"brier_blend"`
	PnLUSD      *float64 `json:"pnl_usd,omitempty"` // from the linked run, when known
}

type Note struct {
	At   string `json:"at"`
	Text string `json:"text"`
}

type Thesis struct {
	ID         string   `json:"id"`
	ParentID   string   `json:"parent_id,omitempty"`
	Status     string   `json:"status"`
	Claim      string   `json:"claim"`
	MarketID   string   `json:"market_id"`
	Question   string   `json:"question"`
	EventID    string   `json:"event_id,omitempty"`
	EventTitle string   `json:"event_title,omitempty"`
	URL        string   `json:"url,omitempty"`
	Outcomes   []string `json:"outcomes"`
	TokenIDs   []string `json:"token_ids,omitempty"`
	EndDate    string   `json:"end_date,omitempty"`

	Resolution     Resolution `json:"resolution"`
	ReferenceClass string     `json:"reference_class,omitempty"`
	BaseRate       *float64   `json:"base_rate,omitempty"`
	SubQuestions   []string   `json:"sub_questions,omitempty"`
	Evidence       []Evidence `json:"evidence"`
	Lessons        []string   `json:"lessons_used,omitempty"`

	Samples []Sample `json:"samples"`
	PBlind  float64  `json:"p_blind"`         // median of samples after the barrier clamp, P(YES)
	PLLMRaw float64  `json:"p_llm_raw"`       // median before the barrier clamp
	PDet    float64  `json:"p_det,omitempty"` // deterministic barrier probability
	// Vol is the annualized sigma the barrier model used. VolSource says
	// which input produced it: ATR for a touch market, close-to-close
	// realized vol for a settlement market (or a touch with no ATR).
	Vol       float64 `json:"realized_vol,omitempty"`
	VolSource string  `json:"vol_source,omitempty"` // atr | close
	VolNote   string  `json:"vol_note,omitempty"`
	Anchor    string  `json:"anchor"`            // barrier | none
	Clamped   bool    `json:"clamped,omitempty"` // the LLM median was outside the barrier range
	// FeeSide is the per-side cost used for pricing, as a fraction of notional;
	// FeeSource says where it came from (market | observed).
	FeeSide   float64 `json:"fee_per_side,omitempty"`
	FeeYes    float64 `json:"fee_yes,omitempty"`
	FeeNo     float64 `json:"fee_no,omitempty"`
	FeeSource string  `json:"fee_source,omitempty"`
	PExt      float64 `json:"p_extremized"` // log-odds × √3, kept for calibration
	IQR       float64 `json:"samples_iqr"`

	PMarket     float64 `json:"p_market"` // YES mid at forecast time
	AskYes      float64 `json:"ask_yes"`
	AskNo       float64 `json:"ask_no"`
	Liquidity   float64 `json:"liquidity_usd"`
	Volume24h   float64 `json:"volume_24h_usd"`
	DaysLeft    float64 `json:"days_left"`
	BlendWeight float64 `json:"blend_weight"` // weight on the model
	PBlend      float64 `json:"p_blend"`
	FeeRate     float64 `json:"fee_rate"` // per side, as a fraction of notional

	Side          string   `json:"side"` // YES | NO | PASS
	EdgeYes       float64  `json:"edge_yes"`
	EdgeNo        float64  `json:"edge_no"`
	Edge          float64  `json:"edge"`           // chosen side, per $1 share, net of fees
	EdgeCents     float64  `json:"edge_cents"`     // chosen side's edge in cents per share
	EdgeROI       float64  `json:"edge_roi"`       // chosen side's edge / ask (fraction of capital)
	MinEdgeCents  float64  `json:"min_edge_cents"` // absolute per-share floor (USD) in force
	MinEdgeROI    float64  `json:"min_edge_roi"`   // return-on-capital bar in force (fraction)
	ReturnPct     float64  `json:"return_pct"`     // edge / cost, if held to resolution
	AnnualizedPct float64  `json:"annualized_pct"` // compounding over days left
	Kelly         float64  `json:"kelly_fraction"` // quarter Kelly, share of bankroll
	BankrollUSD   float64  `json:"bankroll_usd,omitempty"`
	SizeUSD       float64  `json:"size_usd,omitempty"`
	Flags         []string `json:"flags,omitempty"`

	Risks         []string       `json:"risks,omitempty"`
	KillCriteria  string         `json:"kill_criteria,omitempty"`
	Invalidations []Invalidation `json:"invalidations,omitempty"`
	Catalysts     []Catalyst     `json:"catalysts,omitempty"`

	StrategyID    string         `json:"strategy_id,omitempty"`   // local draft
	MiramarketID  string         `json:"miramarket_id,omitempty"` // posted strategy
	SuggestedSpec *strategy.Spec `json:"suggested_spec,omitempty"`

	Scores     *Scores  `json:"scores,omitempty"`
	Lesson     string   `json:"lesson,omitempty"`
	Notes      []Note   `json:"notes,omitempty"`
	Models     []string `json:"models,omitempty"`
	ForecastAt string   `json:"forecast_at"`
	ResolvedAt string   `json:"resolved_at,omitempty"`
	CreatedAt  string   `json:"created_at,omitempty"`
}

func (t *Thesis) AddNote(text string) {
	t.Notes = append(t.Notes, Note{At: time.Now().UTC().Format("2006-01-02 15:04"), Text: text})
	if len(t.Notes) > 50 {
		t.Notes = t.Notes[len(t.Notes)-50:]
	}
}

// OutcomeLabel is the market's label for a side ("Yes"/"No" or the two
// outcome names of a binary market).
func (t *Thesis) OutcomeLabel(side string) string {
	i := 0
	if side == "NO" {
		i = 1
	}
	if i < len(t.Outcomes) {
		return t.Outcomes[i]
	}
	return map[string]string{"YES": "Yes", "NO": "No"}[side]
}

// ---- aggregation & pricing (all in code, never in the model) ----

// Aggregate takes the median of valid samples, their interquartile range and
// the extremized median (log-odds × d, d = √3 per the AIA Forecaster).
func Aggregate(samples []Sample) (median, iqr, ext float64, n int) {
	var ps []float64
	for _, s := range samples {
		if s.Err == "" && s.P > 0 && s.P < 1 {
			ps = append(ps, s.P)
		}
	}
	if len(ps) == 0 {
		return math.NaN(), 0, math.NaN(), 0
	}
	sort.Float64s(ps)
	median = quantile(ps, 0.5)
	iqr = quantile(ps, 0.75) - quantile(ps, 0.25)
	return median, iqr, Extremize(median, math.Sqrt(3)), len(ps)
}

func quantile(sorted []float64, q float64) float64 {
	if len(sorted) == 1 {
		return sorted[0]
	}
	pos := q * float64(len(sorted)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	return sorted[lo] + (sorted[hi]-sorted[lo])*(pos-float64(lo))
}

func Extremize(p, d float64) float64 {
	p = clamp(p, 0.001, 0.999)
	return 1 / (1 + math.Exp(-d*math.Log(p/(1-p))))
}

// BlendWeight is the weight on the model: about a third on liquid markets
// (where the crowd beats the model alone), more on thin ones, less at the
// extremes where LLM forecasters are weakest.
func BlendWeight(liquidity, pMarket float64) float64 {
	w := 0.5
	switch {
	case liquidity >= 100_000:
		w = 0.3
	case liquidity >= 10_000:
		w = 0.4
	}
	if pMarket < 0.05 || pMarket > 0.95 {
		w = math.Min(w, 0.2)
	}
	return w
}

// Pricing computes edges, side, return and quarter-Kelly for a blended
// probability against the asks, net of a per-side fee, held to resolution.
type Pricing struct {
	EdgeYes, EdgeNo, Edge, ReturnPct, AnnualizedPct, Kelly float64
	// EdgeCents and EdgeROI describe the best side even when the gate rejects
	// it, so a reader can see which bar failed. EdgeCents is per share (cents);
	// EdgeROI is the edge as a share of the ask (fraction), so it compares
	// directly with Gate.MinEdgeROI.
	EdgeCents, EdgeROI float64
	BestSide           string
	Side               string
	// GateNote says why a best side with positive edge was still a PASS.
	GateNote string
}

// Gate is the profitability bar. Both an absolute per-share floor (so a
// dust-price contract cannot qualify on a meaningless ROI) and a return on
// the capital actually committed must pass. A zero field disables that bar;
// that is how the legacy cents-only override keeps working.
type Gate struct {
	MinEdgeCents float64 // USD per share; must be strictly above
	MinEdgeROI   float64 // fraction of the ask (0.08 = 8%)
	// LegacyCents restores the old inclusive cents comparison (edge >= the
	// bar) for an explicit min_edge override. The new floor is strict, so a
	// 1c edge does not qualify against a 1c dust floor.
	LegacyCents bool
	// MinAnnualizedPct is the OTHER way to clear the return bar, and it is the
	// one that matters for short-dated markets: a 5.7% return over nine days is
	// a ~200% annualized trade, and a flat 8% ROI bar refuses it for being
	// short. Zero disables the alternative (0.08 = 8% is then the only path).
	MinAnnualizedPct float64
}

// Price is the legacy cents-only gate, kept for callers and tests that want a
// single threshold. New code should use PriceWithGate.
func Price(pBlend, askYes, askNo, fee, daysLeft, minEdge float64) Pricing {
	return PriceWithGate(pBlend, askYes, askNo, fee, daysLeft, Gate{MinEdgeCents: minEdge, LegacyCents: true})
}

// PriceWithGate prices both sides and takes the better one only when it
// clears every enabled gate. The ROI is measured on the capital committed:
// (p − ask − fees) / ask, where fees are fee × ask per share.
//
// One fee for both sides is the crude form; PriceWithSidesFees is the accurate
// one, because Polymarket's schedule charges rate×p(1−p) per share and that is
// a very different fraction of the spend on a 0.13 ask than on a 0.88 ask.
func PriceWithGate(pBlend, askYes, askNo, fee, daysLeft float64, g Gate) Pricing {
	return PriceWithSidesFees(pBlend, askYes, askNo, fee, fee, daysLeft, g)
}

// PriceWithSidesFees prices each side with its own fee fraction. Charging the
// dearer side's rate to both was overstating the cost of every NO trade: at
// YES 0.335 the two sides cost 4.65% and 2.35% of the spend, so a NO entry was
// priced at twice the fee it would actually pay, and the desk refused trades
// that clear their real cost.
func PriceWithSidesFees(pBlend, askYes, askNo, feeYes, feeNo, daysLeft float64, g Gate) Pricing {
	var pr Pricing
	costY, costN := askYes*(1+feeYes), askNo*(1+feeNo)
	pr.EdgeYes = pBlend - costY
	pr.EdgeNo = (1 - pBlend) - costN
	bestSide, bestEdge, bestAsk, bestCost, bestP := "", 0.0, 0.0, 0.0, 0.0
	take := func(side string, edge, ask, cost, p float64) {
		if ask <= 0 {
			return
		}
		if bestSide == "" || edge > bestEdge {
			bestSide, bestEdge, bestAsk, bestCost, bestP = side, edge, ask, cost, p
		}
	}
	take("YES", pr.EdgeYes, askYes, costY, pBlend)
	take("NO", pr.EdgeNo, askNo, costN, 1-pBlend)
	pr.BestSide = bestSide
	if bestSide == "" {
		pr.Side = "PASS"
		pr.GateNote = "no ask to price on either side"
		return pr
	}
	pr.Edge = bestEdge
	pr.EdgeCents = bestEdge * 100
	pr.EdgeROI = bestEdge / bestAsk
	pr.Side = "PASS"
	centsOK := g.MinEdgeCents <= 0 || bestEdge > g.MinEdgeCents || g.LegacyCents && bestEdge >= g.MinEdgeCents
	roiOK := g.MinEdgeROI <= 0 || bestEdge/bestAsk >= g.MinEdgeROI
	// A short-dated trade can clear the same economic bar with a smaller
	// headline return: judge it on the return it earns per unit of time.
	if !roiOK && g.MinAnnualizedPct > 0 && daysLeft >= 0.5 {
		ann := (math.Pow(1+bestEdge/bestCost, 365/daysLeft) - 1) * 100
		if ann >= g.MinAnnualizedPct {
			roiOK = true
		}
	}
	switch {
	case bestEdge < 0:
		pr.GateNote = fmt.Sprintf("no side clears the fees: best is %s at %+.2f c (%+.1f%% on capital)", bestSide, pr.EdgeCents, pr.EdgeROI*100)
		return pr
	case !centsOK && !roiOK:
		pr.GateNote = fmt.Sprintf("%s fails both bars: edge %+.2f c (floor %.2f c) and ROI %+.1f%% (bar %.0f%%)", bestSide, pr.EdgeCents, g.MinEdgeCents*100, pr.EdgeROI*100, g.MinEdgeROI*100)
		return pr
	case !centsOK:
		pr.GateNote = fmt.Sprintf("%s edge %+.2f c is at or below the %.2f c absolute floor even though ROI is %+.1f%%", bestSide, pr.EdgeCents, g.MinEdgeCents*100, pr.EdgeROI*100)
		return pr
	case !roiOK:
		pr.GateNote = fmt.Sprintf("%s ROI %+.1f%% is under the %.0f%% return-on-capital bar even though edge %+.2f c clears the %.2f c floor", bestSide, pr.EdgeROI*100, g.MinEdgeROI*100, pr.EdgeCents, g.MinEdgeCents*100)
		return pr
	}
	cost, p := bestCost, bestP
	pr.Side, pr.Edge = bestSide, bestEdge
	if cost > 0 && cost < 1 {
		pr.ReturnPct = pr.Edge / cost * 100
		if daysLeft >= 1 {
			pr.AnnualizedPct = (math.Pow(1+pr.Edge/cost, 365/daysLeft) - 1) * 100
		}
		// Kelly for a contract paying 1 at cost c with win probability p.
		pr.Kelly = math.Max(0, (p-cost)/(1-cost)) / 4
	}
	return pr
}

// Conflict reports whether the deterministic barrier model and the blended
// forecast imply opposite trade sides at this market's quotes. The published
// surface must not show two directions on the same market silently.
func (t *Thesis) Conflict() (bool, string) {
	if t.Anchor != "barrier" || t.Side == "PASS" || math.Abs(t.PBlend-t.PDet) <= 0.05 {
		return false, ""
	}
	det := Price(t.PDet, t.AskYes, t.AskNo, t.FeeRate, t.DaysLeft, 0)
	if det.Side == "PASS" || det.Side == t.Side {
		return false, ""
	}
	return true, fmt.Sprintf("barrier model %.1f%% implies buy %s but the blend %.1f%% implies buy %s", t.PDet*100, det.Side, t.PBlend*100, t.Side)
}

// Size turns the Kelly fraction into dollars, capped at 2% of the book's
// liquidity and checked against Polymarket's minimums ($1 and 5 shares).
func Size(kelly, bankroll, liquidity, cost float64) (usd float64, note string) {
	if bankroll <= 0 || kelly <= 0 {
		return 0, ""
	}
	usd = bankroll * kelly
	if liquidity > 0 && usd > liquidity*0.02 {
		usd, note = liquidity*0.02, "capped at 2% of the market's liquidity"
	}
	if min := math.Max(1, 5*cost); usd < min {
		return 0, fmt.Sprintf("Kelly size $%.2f is below the Polymarket minimum of $%.2f (5 shares, $1); skip or accept a larger-than-Kelly stake", usd, min)
	}
	return usd, note
}

// Flags explain why a forecast deserves less trust.
func Flags(t *Thesis, resolvedTheses int) []string {
	var f []string
	if n := len(t.Evidence); n < 5 {
		f = append(f, fmt.Sprintf("thin evidence (%d items): the edge may be mechanical", n))
	}
	if t.PMarket < 0.05 || t.PMarket > 0.95 {
		f = append(f, "extreme market price: LLM forecasts are least reliable below 5% and above 95%")
	}
	if t.IQR > 0.15 {
		f = append(f, fmt.Sprintf("forecasts disagree (IQR %.2f): consider one targeted search on the disputed point", t.IQR))
	}
	if t.Clamped {
		lo, hi := math.Max(t.PDet*0.5, 0.005), math.Min(t.PDet*2, 0.995)
		vol := fmt.Sprintf("%.0f%% realized vol", t.Vol*100)
		if t.VolSource == "atr" {
			vol = fmt.Sprintf("%.2f%% ATR/day (%.0f%% annualized)", t.Vol/math.Sqrt(365)*100, t.Vol*100)
		}
		f = append(f, fmt.Sprintf("LLM median %.2f clamped to the barrier model's %.0f%% (range %.2f–%.2f at %s)", t.PLLMRaw, t.PDet*100, lo, hi, vol))
	}
	if math.Abs(t.PBlind-t.PMarket) > 0.25 {
		f = append(f, "the blind forecast is far from the market: check for missed news or a misread of the resolution rules before trusting it")
	}
	if t.Liquidity > 0 && t.Liquidity < 5000 {
		f = append(f, "illiquid market (< $5k): fills will move the price")
	}
	if t.DaysLeft > 0 && t.DaysLeft < 2 {
		f = append(f, "resolves within 2 days")
	}
	if resolvedTheses < 30 {
		f = append(f, fmt.Sprintf("uncalibrated: only %d resolved theses so far, so don't treat this edge as proven", resolvedTheses))
	}
	return f
}

// ---- strategy linkage ----

// SuggestSpec drafts a strategy for the thesis: buy the chosen side, take
// profit when the market reaches the blended fair value, the floor-rule stop,
// and exits for every price/date invalidation that names a resolved market.
func SuggestSpec(t *Thesis, principal float64) *strategy.Spec {
	if t.Side != "YES" && t.Side != "NO" {
		return nil
	}
	if principal <= 0 {
		principal = 10
	}
	fair := t.PBlend
	if t.Side == "NO" {
		fair = 1 - t.PBlend
	}
	leg := strategy.LegSpec{Venue: "polymarket", Market: t.MarketID, Outcome: t.OutcomeLabel(t.Side), AllocationPct: 100,
		StopLoss: &strategy.ExitSpec{Threshold: 0}} // 0 = floor rule p/2
	if fair < 0.97 {
		leg.TakeProfits = []strategy.ExitSpec{{Threshold: round(fair, 2)}}
	}
	var earliest string
	for _, inv := range t.Invalidations {
		switch inv.Kind {
		case "price":
			if c, ok := invCond(inv); ok {
				leg.ExitWhen = append(leg.ExitWhen, c)
			}
		case "date":
			if inv.Date != "" && (earliest == "" || inv.Date < earliest) {
				earliest = inv.Date
			}
		}
	}
	if earliest != "" {
		leg.TimeExit = &strategy.CondSpec{Venue: "polymarket", Market: t.MarketID, Signal: "at_time", At: earliest + "T00:00:00Z"}
	}
	return &strategy.Spec{Name: "Thesis: " + short(t.Question, 60), PrincipalUSD: round(principal, 2), Legs: []strategy.LegSpec{leg}}
}

func invCond(inv Invalidation) (strategy.CondSpec, bool) {
	if inv.Op != "above" && inv.Op != "below" || inv.Threshold <= 0 {
		return strategy.CondSpec{}, false
	}
	switch inv.Venue {
	case "polymarket", "":
		if inv.MarketID == "" {
			return strategy.CondSpec{}, false
		}
		out := inv.Outcome
		if out == "" {
			out = "Yes"
		}
		return strategy.CondSpec{Venue: "polymarket", Market: inv.MarketID, Outcome: out, Signal: "probability", Op: inv.Op, Threshold: inv.Threshold}, true
	case "hyperliquid", "base_stocks":
		if inv.Market == "" {
			return strategy.CondSpec{}, false
		}
		return strategy.CondSpec{Venue: inv.Venue, Market: inv.Market, Signal: "price", Op: inv.Op, Threshold: inv.Threshold}, true
	}
	return strategy.CondSpec{}, false
}

// Coverage marks which invalidations the strategy exits on and returns the
// ones it misses. Price invalidations need a condition on the same market in
// the same direction with a threshold within 0.03 (probabilities) or 3%
// (prices); date invalidations need an absolute-time trigger no later than
// a day after the date. News invalidations are watched, not compiled.
func Coverage(t *Thesis, s *strategy.Strategy) (missing []Invalidation) {
	for i := range t.Invalidations {
		inv := &t.Invalidations[i]
		inv.CoveredBy = ""
		for _, n := range s.Nodes {
			c := n.Condition
			if n.Type != "CONDITION" || c == nil {
				continue
			}
			switch inv.Kind {
			case "price":
				id := inv.MarketID
				if id == "" {
					id = inv.Market
				}
				if id == "" || !strings.EqualFold(c.Watch.MarketID, id) && !strings.EqualFold(strings.TrimPrefix(c.Watch.MarketID, "hl:"), id) {
					continue
				}
				if inv.Outcome != "" && c.Watch.OutcomeToken != "" && !strings.EqualFold(c.Watch.OutcomeToken, inv.Outcome) {
					continue // the other side of the market
				}
				want := map[string]string{"above": "CROSS_ABOVE", "below": "CROSS_BELOW"}[inv.Op]
				tol := 0.03
				if inv.Threshold > 1 {
					tol = inv.Threshold * 0.03
				}
				if c.Trigger == want && math.Abs(c.Threshold-inv.Threshold) <= tol {
					inv.CoveredBy = n.NodeID
				}
			case "date":
				if c.Timing == nil || c.Timing.Mode != "ABSOLUTE_TIME" || inv.Date == "" {
					continue
				}
				at, err1 := time.Parse(time.RFC3339, c.Timing.AbsoluteTimeISO)
				d, err2 := time.Parse("2006-01-02", inv.Date)
				if err1 == nil && err2 == nil && !at.After(d.Add(24*time.Hour)) {
					inv.CoveredBy = n.NodeID
				}
			}
			if inv.CoveredBy != "" {
				break
			}
		}
		if inv.CoveredBy == "" && inv.Kind != "news" {
			missing = append(missing, *inv)
		}
	}
	return missing
}

// ---- scoring & calibration ----

func Score(t *Thesis, outcome float64) *Scores {
	sq := func(p float64) float64 { return round((p-outcome)*(p-outcome), 4) }
	return &Scores{Outcome: outcome, BrierBlind: sq(t.PBlind), BrierExt: sq(t.PExt), BrierMarket: sq(t.PMarket), BrierBlend: sq(t.PBlend)}
}

type Bucket struct {
	Range     string  `json:"range"`
	N         int     `json:"n"`
	MeanBlind float64 `json:"mean_p_blind"`
	MeanBlend float64 `json:"mean_p_blend"`
	MeanMkt   float64 `json:"mean_p_market"`
	HitRate   float64 `json:"hit_rate"`
}

type Calibration struct {
	Resolved    int      `json:"resolved"`
	BrierBlind  float64  `json:"brier_blind"`
	BrierExt    float64  `json:"brier_extremized"`
	BrierMarket float64  `json:"brier_market"`
	BrierBlend  float64  `json:"brier_blend"`
	SkillBlend  float64  `json:"skill_blend_vs_market"` // 1 - BS_blend/BS_market
	Buckets     []Bucket `json:"buckets"`
	Traded      int      `json:"traded"`
	WinRatePct  float64  `json:"traded_win_rate_pct,omitempty"`
	Note        string   `json:"note,omitempty"`
}

// Calibrate scores resolved theses: Brier per forecast type and a 5-bucket
// reliability table on the blind forecast.
func Calibrate(ts []Thesis) Calibration {
	var c Calibration
	type acc struct{ n, hits, sb, sbl, sm float64 }
	buckets := make([]acc, 5)
	wins := 0
	for _, t := range ts {
		if t.Scores == nil {
			continue
		}
		s := t.Scores
		c.Resolved++
		c.BrierBlind += s.BrierBlind
		c.BrierExt += s.BrierExt
		c.BrierMarket += s.BrierMarket
		c.BrierBlend += s.BrierBlend
		i := min(int(t.PBlind*5), 4)
		buckets[i].n++
		buckets[i].hits += s.Outcome
		buckets[i].sb += t.PBlind
		buckets[i].sbl += t.PBlend
		buckets[i].sm += t.PMarket
		if t.Side == "YES" || t.Side == "NO" {
			c.Traded++
			if (t.Side == "YES") == (s.Outcome >= 0.5) {
				wins++
			}
		}
	}
	if c.Resolved == 0 {
		c.Note = "No resolved theses yet."
		return c
	}
	n := float64(c.Resolved)
	c.BrierBlind, c.BrierExt, c.BrierMarket, c.BrierBlend = round(c.BrierBlind/n, 4), round(c.BrierExt/n, 4), round(c.BrierMarket/n, 4), round(c.BrierBlend/n, 4)
	if c.BrierMarket > 0 {
		c.SkillBlend = round(1-c.BrierBlend/c.BrierMarket, 3)
	}
	if c.Traded > 0 {
		c.WinRatePct = round(float64(wins)/float64(c.Traded)*100, 1)
	}
	for i, b := range buckets {
		if b.n == 0 {
			continue
		}
		c.Buckets = append(c.Buckets, Bucket{Range: fmt.Sprintf("%d–%d%%", i*20, i*20+20), N: int(b.n), MeanBlind: round(b.sb/b.n, 3),
			MeanBlend: round(b.sbl/b.n, 3), MeanMkt: round(b.sm/b.n, 3), HitRate: round(b.hits/b.n, 3)})
	}
	if c.Resolved < 30 {
		c.Note = fmt.Sprintf("Only %d resolved theses: these scores are noise until about 30.", c.Resolved)
	}
	return c
}

func clamp(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }

func round(v float64, p int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	m := math.Pow(10, float64(p))
	return math.Round(v*m) / m
}

func short(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
