package account

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/opps"
)

// LegClass is the shape of a BUY leg for the desk's class calibration. The
// paused class is cheap, short-dated Polymarket touch/longshot exposure: the
// trades where a model claiming a large edge over the market is most likely
// to be the one that is wrong.
type LegClass string

const (
	ClassPolymarketShortTouchLongshot LegClass = "polymarket_short_touch_longshot"
	ClassArbBasket                    LegClass = "arb_basket"
	ClassSettlementCarry              LegClass = "settlement_carry"
	ClassDirectionalOther             LegClass = "directional_other"
)

const (
	// ShortDatedMaxDays is the horizon that makes a Polymarket leg short-dated
	// for the paused class.
	ShortDatedMaxDays = 14
	// LongshotMaxPrice is the bought-token price at or below which a short-dated
	// leg is a longshot, even when the wording is not a touch.
	LongshotMaxPrice = 0.35
	// RequiredResolved is how many resolved legs the class needs before it can
	// be posted again.
	RequiredResolved = 20
)

// ClassCalibration is one class's measured record. Resolved is deduped by
// (market_id, outcome); Skill is BrierMarket - BrierBlend over the resolved
// forecasts that carry a model probability, so > 0 means the blend beat the
// market.
type ClassCalibration struct {
	Resolved int     `json:"resolved"`
	Skill    float64 `json:"skill"`
}

// LegDecision is what happened to one leg of a post.
type LegDecision struct {
	Market   string   `json:"market,omitempty"`
	MarketID string   `json:"market_id,omitempty"`
	Outcome  string   `json:"outcome,omitempty"`
	Class    LegClass `json:"class,omitempty"`
	Allowed  bool     `json:"allowed"`
	Reason   string   `json:"reason,omitempty"`
	Price    float64  `json:"price,omitempty"`
	DaysLeft float64  `json:"days_left,omitempty"`
}

// PolicyDecision is the structured answer to "may this class go out?". A
// refusal is not an error: the caller journals Reason and Gate, and
// Allowed=false is the signal not to call the venue.
type PolicyDecision struct {
	Allowed  bool          `json:"allowed"`
	Gate     string        `json:"gate,omitempty"`
	Reason   string        `json:"reason,omitempty"`
	Class    LegClass      `json:"class,omitempty"`
	Resolved int           `json:"resolved"`
	Required int           `json:"required"`
	Skill    float64       `json:"skill"`
	Legs     []LegDecision `json:"legs,omitempty"`
}

// ClassifyLeg classifies one BUY leg. It is pure and table-driven. Basket is
// post-level context: CheckPolicy computes it from the whole post and
// overwrites it before calling here, so a caller cannot exempt a single leg by
// setting the flag.
//
// A leg is in the paused class only when the market is short-dated, the
// bought side is not the UMA-proposed side, and either the question is a
// touch or the bought token is cheap. The bought token's price is resolved by
// TokenID against TokenIDs; Prices[0] is never used as a stand-in.
func ClassifyLeg(l PostLeg, now time.Time) LegClass {
	if !isPolymarketLeg(l) {
		return ClassDirectionalOther
	}
	if l.Basket {
		return ClassArbBasket
	}
	if strings.EqualFold(strings.TrimSpace(l.UMAStatus), "proposed") && l.UMAProposedIndex >= 0 {
		if idx, ok := l.boughtIndex(); ok && idx == l.UMAProposedIndex {
			return ClassSettlementCarry
		}
	}
	days, ok := daysUntil(l.EndDate, now)
	if !ok || days <= 0 || days > ShortDatedMaxDays {
		return ClassDirectionalOther
	}
	price, ok := l.boughtPrice()
	if !ok {
		return ClassDirectionalOther
	}
	if l.IsTouch || opps.IsTouchKind(opps.BarrierKind(l.Market)) || price <= LongshotMaxPrice {
		return ClassPolymarketShortTouchLongshot
	}
	return ClassDirectionalOther
}

// ClassifyLegs classifies a post's legs together, computing the post-level
// basket shapes first. It is also the entry point the calibration builder uses
// to classify a historical run's legs as one unit.
func ClassifyLegs(legs []PostLeg, now time.Time) []LegDecision {
	baskets := basketSet(legs)
	out := make([]LegDecision, len(legs))
	for i := range legs {
		l := legs[i]
		l.Basket = baskets[i]
		d := LegDecision{Market: l.Market, MarketID: l.MarketID, Outcome: l.Outcome, Allowed: true, Class: ClassifyLeg(l, now)}
		if p, ok := l.boughtPrice(); ok {
			d.Price = round4(p)
		}
		if days, ok := daysUntil(l.EndDate, now); ok {
			d.DaysLeft = round4(days)
		}
		out[i] = d
	}
	return out
}

// CheckPolicy refuses the paused class until its calibration is earned. Every
// Polymarket leg must carry enough metadata to classify it; a lookup error is
// a refusal, not a silent pass, because the one post that slips through during
// a Gamma blip is exactly the bet this gate exists to stop.
func CheckPolicy(legs []PostLeg, cal map[LegClass]ClassCalibration, now time.Time) PolicyDecision {
	d := PolicyDecision{Allowed: true, Required: RequiredResolved}
	decisions := ClassifyLegs(legs, now)
	for i := range legs {
		ld := &decisions[i]
		if problem := legs[i].metaProblem(now); problem != "" {
			ld.Allowed = false
			ld.Reason = "class check unavailable: " + strings.TrimPrefix(problem, "class check unavailable: ")
			if d.Allowed {
				c := cal[ClassPolymarketShortTouchLongshot]
				d.Allowed, d.Gate, d.Reason = false, "class_calibration", ld.Reason
				d.Class, d.Resolved, d.Skill = ClassPolymarketShortTouchLongshot, c.Resolved, c.Skill
			}
			continue
		}
		if ld.Class != ClassPolymarketShortTouchLongshot {
			continue
		}
		c := cal[ld.Class]
		if c.Resolved >= RequiredResolved && c.Skill > 0 {
			continue
		}
		ld.Allowed = false
		ld.Reason = pausedReason(ld.Class, c)
		if d.Allowed {
			d.Allowed, d.Gate, d.Reason = false, "class_calibration", ld.Reason
			d.Class, d.Resolved, d.Required, d.Skill = ld.Class, c.Resolved, RequiredResolved, c.Skill
		}
	}
	d.Legs = decisions
	return d
}

// CalibrationSample is one resolved leg or thesis forecast, already assigned
// to a class. MarketID+Outcome identify it for the union with the run history;
// Scored is false when only the market side is known (a run leg records no
// model probability, so it can count toward Resolved but cannot prove skill).
type CalibrationSample struct {
	MarketID    string
	Outcome     string
	Class       LegClass
	BrierMarket float64
	BrierBlend  float64
	Scored      bool
}

// BuildCalibration aggregates resolved samples into per-class calibration.
// Samples are deduped by (market_id, outcome) across the thesis and run
// sources, preferring a scored thesis sample over an unscored run leg: the
// thesis is the zero-capital measurement, the run leg only adds a resolved
// outcome.
func BuildCalibration(samples []CalibrationSample) map[LegClass]ClassCalibration {
	best := map[string]CalibrationSample{}
	for _, s := range samples {
		if strings.TrimSpace(s.MarketID) == "" {
			continue
		}
		key := strings.TrimSpace(s.MarketID) + "|" + strings.ToLower(strings.TrimSpace(s.Outcome))
		old, ok := best[key]
		if !ok || (!old.Scored && s.Scored) {
			best[key] = s
		}
	}
	type acc struct {
		n, scored int
		bm, bb    float64
	}
	accs := map[LegClass]*acc{}
	for _, s := range best {
		a := accs[s.Class]
		if a == nil {
			a = &acc{}
			accs[s.Class] = a
		}
		a.n++
		if s.Scored && !math.IsNaN(s.BrierMarket) && !math.IsNaN(s.BrierBlend) {
			a.scored++
			a.bm += s.BrierMarket
			a.bb += s.BrierBlend
		}
	}
	out := map[LegClass]ClassCalibration{}
	for class, a := range accs {
		c := ClassCalibration{Resolved: a.n}
		if a.scored > 0 {
			c.Skill = round4(a.bm/float64(a.scored) - a.bb/float64(a.scored))
		}
		out[class] = c
	}
	return out
}

func pausedReason(class LegClass, c ClassCalibration) string {
	reason := fmt.Sprintf("class %s is paused: %d of %d resolved legs", class, c.Resolved, RequiredResolved)
	if c.Skill > 0 {
		return fmt.Sprintf("%s, skill %+.2f", reason, c.Skill)
	}
	return reason + ", skill not yet positive"
}

// boughtIndex resolves which outcome the leg bought. TokenID is authoritative;
// the outcome label is only the fallback when no token id is carried. A token
// id that is not in TokenIDs is a mismatch, not a reason to guess index 0.
func (l PostLeg) boughtIndex() (int, bool) {
	if tok := strings.TrimSpace(l.TokenID); tok != "" {
		for i, t := range l.TokenIDs {
			if strings.TrimSpace(t) == tok {
				return i, true
			}
		}
		return -1, false
	}
	if out := strings.TrimSpace(l.Outcome); out != "" {
		for i, o := range l.Outcomes {
			if strings.EqualFold(strings.TrimSpace(o), out) {
				return i, true
			}
		}
	}
	return -1, false
}

// boughtPrice is the bought outcome's price, in token order. It never reads
// Prices[0] unless index 0 is the token actually bought.
func (l PostLeg) boughtPrice() (float64, bool) {
	i, ok := l.boughtIndex()
	if !ok || i < 0 || i >= len(l.Prices) {
		return 0, false
	}
	p := l.Prices[i]
	if math.IsNaN(p) || math.IsInf(p, 0) || p <= 0 || p >= 1 {
		return 0, false
	}
	return p, true
}

func daysUntil(end string, now time.Time) (float64, bool) {
	t, ok := parseEnd(end)
	if !ok {
		return 0, false
	}
	return t.Sub(now).Hours() / 24, true
}

// metaProblem reports why a Polymarket leg cannot be classified. Any missing
// piece refuses the post: treating an empty end date as "not short-dated"
// would bypass the gate during a Gamma blip, and treating daysLeft == 0 as
// short-dated would block every post.
func (l PostLeg) metaProblem(now time.Time) string {
	if !isPolymarketLeg(l) {
		return ""
	}
	if strings.TrimSpace(l.MetaErr) != "" {
		return strings.TrimSpace(l.MetaErr)
	}
	if strings.TrimSpace(l.MarketID) == "" {
		return "missing Polymarket market id"
	}
	if _, ok := l.boughtIndex(); !ok {
		return fmt.Sprintf("bought outcome %q is not in market %s's token list", l.Outcome, l.MarketID)
	}
	if _, ok := l.boughtPrice(); !ok {
		return fmt.Sprintf("no tradeable price for the bought outcome in market %s", l.MarketID)
	}
	if _, ok := daysUntil(l.EndDate, now); !ok {
		return fmt.Sprintf("missing or unparseable end date for market %s", l.MarketID)
	}
	if strings.EqualFold(strings.TrimSpace(l.UMAStatus), "proposed") && l.UMAProposedIndex < 0 {
		return fmt.Sprintf("UMA proposed outcome is unknown for market %s", l.MarketID)
	}
	return ""
}

// basketSet marks the legs that are part of a basket, ladder or opposing pair
// in this post. A blanket NegRisk flag is deliberately not enough: a single
// longshot inside a neg-risk event is the class being paused.
func basketSet(legs []PostLeg) map[int]bool {
	out := map[int]bool{}
	var buys []int
	for i := range legs {
		if isPolymarketLeg(legs[i]) {
			buys = append(buys, i)
		}
	}
	if len(buys) < 2 {
		return out
	}

	// A SPLIT_100 group of Polymarket BUYs is a basket only when every leg is
	// carried to resolution: same event, same polarity. A group whose legs
	// have their own exits is a set of directional bets, not a hedge.
	groups := map[string][]int{}
	for _, i := range buys {
		if g := strings.TrimSpace(legs[i].GroupID); g != "" {
			groups[g] = append(groups[g], i)
		}
	}
	for _, idxs := range groups {
		if len(idxs) >= 2 && sameEventAndPolarity(legs, idxs) && allHoldToResolution(legs, idxs) {
			markBasket(out, idxs)
		}
	}

	// An opposing-outcome pair in one event is a ladder/arbitrage only when it
	// is actually held to resolution. Two racing branches that buy opposite
	// sides are not simultaneous, and must not exempt each other.
	byEvent := map[string][]int{}
	for _, i := range buys {
		if e := strings.TrimSpace(legs[i].EventID); e != "" {
			byEvent[e] = append(byEvent[e], i)
		}
	}
	for _, idxs := range byEvent {
		if len(idxs) < 2 {
			continue
		}
		yes, no := false, false
		for _, i := range idxs {
			switch outcomePolarity(legs[i].Outcome) {
			case 1:
				yes = true
			case -1:
				no = true
			}
		}
		if yes && no && allHoldToResolution(legs, idxs) {
			markBasket(out, idxs)
		}
	}

	// A multi-leg basket explicitly carried to resolution: every leg holds and
	// they share a SPLIT_100 decision group. A same-event pair without a group
	// is already covered above when it is a real ladder; two independent
	// hold-to-resolution directionals are not a basket.
	if len(buys) >= 2 && allHoldToResolution(legs, buys) {
		group := strings.TrimSpace(legs[buys[0]].GroupID)
		sameGroup := group != ""
		for _, i := range buys[1:] {
			if strings.TrimSpace(legs[i].GroupID) != group {
				sameGroup = false
				break
			}
		}
		if sameGroup {
			markBasket(out, buys)
		}
	}
	return out
}

func sameEventAndPolarity(legs []PostLeg, idxs []int) bool {
	event := strings.TrimSpace(legs[idxs[0]].EventID)
	pol := outcomePolarity(legs[idxs[0]].Outcome)
	if event == "" || pol == 0 {
		return false
	}
	for _, i := range idxs[1:] {
		if strings.TrimSpace(legs[i].EventID) != event || outcomePolarity(legs[i].Outcome) != pol {
			return false
		}
	}
	return true
}

func allHoldToResolution(legs []PostLeg, idxs []int) bool {
	for _, i := range idxs {
		if !legs[i].HoldToResolution {
			return false
		}
	}
	return true
}

func markBasket(out map[int]bool, idxs []int) {
	for _, i := range idxs {
		out[i] = true
	}
}

func outcomePolarity(outcome string) int {
	switch strings.ToUpper(strings.TrimSpace(outcome)) {
	case "YES", "Y", "TRUE", "1":
		return 1
	case "NO", "N", "FALSE", "0":
		return -1
	}
	return 0
}

func isPolymarketLeg(l PostLeg) bool {
	switch strings.ToLower(strings.TrimSpace(l.Venue)) {
	case "", "polymarket", "pm", "poly":
		return true
	}
	return false
}

func round4(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*1e4) / 1e4
}
