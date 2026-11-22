// Package xvenue turns the relations the Kalshi comparison already labels
// (same, opposite, implies, exclusive) into arithmetic that can be violated,
// and prices the violation after fees. A row is a bound_violation, never a
// locked trade: the relation is an LLM's reading of two rulebooks, and a
// bound is only as good as that reading.
package xvenue

import (
	"math"
	"sort"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/links"
	"github.com/Yanuk-K/miradesk/internal/opps"
)

const (
	// DefaultTolerance is the mid-price noise a relation must exceed before
	// it counts as a violation. A same pair 1 cent apart is inside it.
	DefaultTolerance = 0.02
	// DefaultMinConfidence matches the opportunity scanner's link floor.
	DefaultMinConfidence = opps.MinLinkConfidence
)

// Market is one quoted binary question. Mid is the probability used for the
// arithmetic; YesBid/YesAsk are used for the executable basket.
type Market struct {
	Venue     string      `json:"venue"`
	Ref       string      `json:"market"`
	Title     string      `json:"title,omitempty"`
	YesLabel  string      `json:"yes_label,omitempty"`
	YesBid    float64     `json:"yes_bid"`
	YesAsk    float64     `json:"yes_ask"`
	Mid       float64     `json:"mid"`
	URL       string      `json:"url,omitempty"`
	Fee       FeeSchedule `json:"-"`
	Event     string      `json:"-"`
	Exclusive bool        `json:"-"` // the Kalshi event's markets are mutually exclusive
}

// Probability is the YES probability used for the bound check.
func (m Market) Probability() (float64, bool) {
	if m.Mid > 0 && m.Mid < 1 {
		return m.Mid, true
	}
	if m.YesBid > 0 && m.YesAsk > 0 && m.YesAsk >= m.YesBid {
		p := (m.YesBid + m.YesAsk) / 2
		if p > 0 && p < 1 {
			return p, true
		}
	}
	if m.YesBid > 0 && m.YesBid < 1 {
		return m.YesBid, true
	}
	if m.YesAsk > 0 && m.YesAsk < 1 {
		return m.YesAsk, true
	}
	return 0, false
}

func (m Market) ask() float64 {
	if m.YesAsk > 0 && m.YesAsk < 1 {
		return m.YesAsk
	}
	p, _ := m.Probability()
	return p
}

func (m Market) bid() float64 {
	if m.YesBid > 0 && m.YesBid < 1 {
		return m.YesBid
	}
	p, _ := m.Probability()
	return p
}

// Pair is one labelled relation between a Polymarket market (A) and a
// Kalshi market (B).
type Pair struct {
	B          Market
	Relation   string
	Confidence float64
	Reason     string
	LabelAt    time.Time
}

// Input is one Polymarket market and the Kalshi questions the compare path
// matched to it.
type Input struct {
	PM    Market
	Pairs []Pair
}

// Options controls the arithmetic. The zero value is the production default:
// a 2-cent tolerance, 80% label confidence, round-trip taker fees, and no
// minimum net edge beyond breaking even.
type Options struct {
	Tolerance        float64
	MinConfidence    float64
	HoldToSettlement bool // false = round trip (entry + exit), true = one fill
	MinNetCents      float64
	Fees             Fees
	// Now is the scan start, used to label a row's relation cached or
	// fresh. A zero Now means labels are reported as unknown source.
	Now time.Time
}

func (o Options) normalized() Options {
	if o.Tolerance <= 0 {
		o.Tolerance = DefaultTolerance
	}
	if o.MinConfidence <= 0 {
		o.MinConfidence = DefaultMinConfidence
	}
	if o.Fees.Name == "" {
		o.Fees = LiveFees()
	}
	return o
}

func (o Options) fills() int {
	if o.HoldToSettlement {
		return 1
	}
	return 2
}

// Leg is one side of the basket that expresses a violation. Price is the
// executable price of the outcome bought, not a mid.
type Leg struct {
	Venue   string  `json:"venue"`
	Market  string  `json:"market"`
	Title   string  `json:"title,omitempty"`
	Outcome string  `json:"outcome"` // YES or NO
	Price   float64 `json:"price"`
}

// MarketQuote is what a row shows for one of its markets.
type MarketQuote struct {
	Venue    string  `json:"venue"`
	Market   string  `json:"market"`
	Title    string  `json:"title,omitempty"`
	YesLabel string  `json:"yes_label,omitempty"`
	YesBid   float64 `json:"yes_bid"`
	YesAsk   float64 `json:"yes_ask"`
	Mid      float64 `json:"mid"`
	URL      string  `json:"url,omitempty"`
}

// Row is one bound violation. Kind is always "bound_violation"; Status is
// "tradeable" only when the executable basket clears every fee and the
// minimum edge. A non-clearing row is kept and marked not_tradeable.
type Row struct {
	Kind             string        `json:"kind"`
	Status           string        `json:"status"`
	Relation         string        `json:"relation"`
	Assumed          string        `json:"assumed"`
	Rule             string        `json:"rule"`
	Polymarket       MarketQuote   `json:"polymarket"`
	Kalshi           []MarketQuote `json:"kalshi"`
	ViolationCents   float64       `json:"violation_cents"`
	ToleranceCents   float64       `json:"tolerance_cents"`
	BookComplete     bool          `json:"book_complete"`
	Basket           []Leg         `json:"basket"`
	GrossEdgeCents   float64       `json:"gross_edge_cents"`
	Fees             []VenueFee    `json:"fees"`
	FeeTotalCents    float64       `json:"fee_total_cents"`
	CheapestVenue    string        `json:"cheapest_venue,omitempty"`
	CheapestFeeCents float64       `json:"cheapest_fee_cents"`
	NetEdgeCents     float64       `json:"net_edge_cents"`
	ShortfallCents   float64       `json:"shortfall_cents"`
	NotTradeable     []string      `json:"not_tradeable,omitempty"`
	LabelConfidence  float64       `json:"label_confidence"`
	LabelSource      string        `json:"label_source"`
	LabelReason      string        `json:"label_reason,omitempty"`
	Note             string        `json:"note,omitempty"`
}

// Counts is the accounting that keeps a quiet scan honest: how many pairs
// were considered, and why each produced or did not produce a row.
type Counts struct {
	Inputs        int `json:"inputs"`
	Pairs         int `json:"pairs"`
	Constraints   int `json:"constraints"`
	Violations    int `json:"violations"`
	Consistent    int `json:"consistent"`
	Unrelated     int `json:"unrelated"`
	Unlabelled    int `json:"unlabelled"`
	LowConfidence int `json:"low_confidence"`
	Unpriced      int `json:"unpriced"`
}

type exclusiveGroup struct {
	pm         Market
	ks         []Market
	confidence float64
	reason     string
	labelAt    time.Time
	byEvent    bool
}

// Evaluate checks every labelled input and returns the violations, sorted
// by net edge (best first). It never invents a constraint from an unrelated
// or missing label.
func Evaluate(inputs []Input, o Options) ([]Row, Counts) {
	o = o.normalized()
	rows := []Row{}
	var counts Counts
	counts.Inputs = len(inputs)
	for _, in := range inputs {
		pm := in.PM
		if pm.Venue == "" {
			pm.Venue = "polymarket"
		}
		if pm.Fee.Kind == "" {
			pm.Fee = o.Fees.PM(nil)
		}
		_, okPM := pm.Probability()
		groups := map[string]*exclusiveGroup{}
		for _, p := range in.Pairs {
			counts.Pairs++
			rel := strings.ToLower(strings.TrimSpace(p.Relation))
			if rel == "" {
				counts.Unlabelled++
				continue
			}
			if rel == links.Unrelated {
				counts.Unrelated++
				continue
			}
			if p.Confidence < o.MinConfidence {
				counts.LowConfidence++
				continue
			}
			b := p.B
			if b.Venue == "" {
				b.Venue = "kalshi"
			}
			if b.Fee.Kind == "" {
				b.Fee = o.Fees.Kalshi()
			}
			_, okK := b.Probability()
			if !okPM || !okK {
				counts.Unpriced++
				continue
			}
			switch rel {
			case links.Exclusive:
				key := "pair:" + b.Ref
				byEvent := b.Exclusive && b.Event != ""
				if byEvent {
					key = "event:" + b.Event
				}
				g := groups[key]
				if g == nil {
					g = &exclusiveGroup{pm: pm, confidence: p.Confidence, reason: p.Reason, labelAt: p.LabelAt, byEvent: byEvent}
					groups[key] = g
				}
				g.ks = append(g.ks, b)
				if p.Confidence < g.confidence {
					g.confidence = p.Confidence
				}
				if p.LabelAt.After(g.labelAt) {
					g.labelAt = p.LabelAt
				}
			case links.Same, links.Opposite, links.AImpliesB, links.BImpliesA:
				counts.Constraints++
				row, violated := checkPair(rel, pm, b, p, o)
				if !violated {
					counts.Consistent++
					continue
				}
				counts.Violations++
				rows = append(rows, row)
			default:
				counts.Unlabelled++
			}
		}
		keys := make([]string, 0, len(groups))
		for k := range groups {
			keys = append(keys, k)
		}
		sort.Strings(keys) // deterministic row order for tied groups
		for _, key := range keys {
			g := groups[key]
			counts.Constraints++
			row, violated := checkExclusive(g, o)
			if !violated {
				counts.Consistent++
				continue
			}
			counts.Violations++
			rows = append(rows, row)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].NetEdgeCents != rows[j].NetEdgeCents {
			return rows[i].NetEdgeCents > rows[j].NetEdgeCents
		}
		return rows[i].ViolationCents > rows[j].ViolationCents
	})
	counts.Violations = len(rows)
	return rows, counts
}

func checkPair(rel string, pm, k Market, p Pair, o Options) (Row, bool) {
	pPM, _ := pm.Probability()
	pK, _ := k.Probability()
	var violation float64
	var rule, assumed string
	var legs []basketLeg
	var complete bool
	var payout = 1.0
	switch rel {
	case links.Same:
		gap := math.Abs(pPM - pK)
		if within(gap, o.Tolerance) {
			return Row{}, false
		}
		violation = gap * 100
		rule = "same: |P(polymarket) - P(kalshi)| <= tolerance"
		assumed = "same (YES in exactly the same cases)"
		legs, complete = sameLegs(pm, k, pPM, pK)
	case links.Opposite:
		diff := math.Abs(pPM + pK - 1)
		if within(diff, o.Tolerance) {
			return Row{}, false
		}
		violation = diff * 100
		rule = "opposite: P(polymarket) + P(kalshi) = 1"
		assumed = "opposite (A YES exactly when B NO)"
		legs, complete = oppositeLegs(pm, k, pPM, pK)
	case links.AImpliesB:
		gap := pPM - pK
		if within(gap, o.Tolerance) {
			return Row{}, false
		}
		violation = gap * 100
		rule = "a_implies_b: P(polymarket) <= P(kalshi)"
		assumed = "a_implies_b (Polymarket YES implies Kalshi YES)"
		var ok1, ok2 bool
		legs = []basketLeg{makeLeg(pm, "NO", &ok1), makeLeg(k, "YES", &ok2)}
		complete = ok1 && ok2
	case links.BImpliesA:
		gap := pK - pPM
		if within(gap, o.Tolerance) {
			return Row{}, false
		}
		violation = gap * 100
		rule = "b_implies_a: P(kalshi) <= P(polymarket)"
		assumed = "b_implies_a (Kalshi YES implies Polymarket YES)"
		var ok1, ok2 bool
		legs = []basketLeg{makeLeg(pm, "YES", &ok1), makeLeg(k, "NO", &ok2)}
		complete = ok1 && ok2
	default:
		return Row{}, false
	}
	return buildRow(rel, assumed, rule, pm, []Market{k}, violation, o, legs, payout, complete, p.Confidence, p.LabelAt, p.Reason), true
}

func sameLegs(pm, k Market, pPM, pK float64) ([]basketLeg, bool) {
	var ok1, ok2 bool
	if pPM <= pK {
		legs := []basketLeg{makeLeg(pm, "YES", &ok1), makeLeg(k, "NO", &ok2)}
		return legs, ok1 && ok2
	}
	legs := []basketLeg{makeLeg(k, "YES", &ok1), makeLeg(pm, "NO", &ok2)}
	return legs, ok1 && ok2
}

func oppositeLegs(pm, k Market, pPM, pK float64) ([]basketLeg, bool) {
	var ok1, ok2 bool
	if pPM+pK < 1 {
		legs := []basketLeg{makeLeg(pm, "YES", &ok1), makeLeg(k, "YES", &ok2)}
		return legs, ok1 && ok2
	}
	legs := []basketLeg{makeLeg(pm, "NO", &ok1), makeLeg(k, "NO", &ok2)}
	return legs, ok1 && ok2
}

func checkExclusive(g *exclusiveGroup, o Options) (Row, bool) {
	pm := g.pm
	pPM, _ := pm.Probability()
	sum := pPM
	for _, k := range g.ks {
		pK, _ := k.Probability()
		sum += pK
	}
	if within(sum-1, o.Tolerance) {
		return Row{}, false
	}
	legs := make([]basketLeg, 0, len(g.ks)+1)
	complete := true
	var ok bool
	legs = append(legs, makeLeg(pm, "NO", &ok))
	complete = complete && ok
	for _, k := range g.ks {
		legs = append(legs, makeLeg(k, "NO", &ok))
		complete = complete && ok
	}
	// At most one YES among the legs, so buying every NO pays at least n-1.
	payout := float64(len(legs) - 1)
	assumed := "exclusive (pairwise: never both YES)"
	if g.byEvent {
		assumed = "exclusive (same Kalshi event, mutually_exclusive)"
	}
	rule := "exclusive: sum(P) <= 1"
	return buildRow(links.Exclusive, assumed, rule, pm, g.ks, (sum-1)*100, o, legs, payout, complete, g.confidence, g.labelAt, g.reason), true
}

// makeLeg prices an executable side. It reports false when that side has no
// quote, in which case the returned price is only an indicative mid: the row
// stays visible but is never called tradeable.
func makeLeg(m Market, outcome string, ok *bool) basketLeg {
	*ok = true
	var price float64
	switch outcome {
	case "YES":
		price = m.YesAsk
		if price <= 0 || price >= 1 {
			price, *ok = m.ask(), false
		}
	default:
		if m.YesBid > 0 && m.YesBid < 1 {
			price = 1 - m.YesBid
		} else {
			price, *ok = 1-m.bid(), false
		}
	}
	return basketLeg{Leg: Leg{Venue: m.Venue, Market: m.Ref, Title: m.Title, Outcome: outcome, Price: price}, fee: m.Fee}
}

// buildRow prices the basket and decides whether the bound violation clears
// its fees. The gross edge is the executable payoff minus cost, not the mid
// gap: crossing the spread can turn a mid violation into a loss.
func buildRow(rel, assumed, rule string, pm Market, ks []Market, violation float64, o Options, legs []basketLeg, payout float64, complete bool, confidence float64, labelAt time.Time, reason string) Row {
	var cost float64
	for _, l := range legs {
		cost += l.Price
	}
	gross := (payout - cost) * 100
	fees, total, cheapest := feesFor(legs, o.fills())
	cheapestFee := math.Inf(1)
	for _, f := range fees {
		if f.TotalCents < cheapestFee {
			cheapestFee = f.TotalCents
		}
	}
	if math.IsInf(cheapestFee, 1) {
		cheapestFee = 0
	}
	net := gross - total
	status := "tradeable"
	var reasons []string
	addReason := func(r string) {
		for _, x := range reasons {
			if x == r {
				return
			}
		}
		reasons = append(reasons, r)
	}
	if net <= o.MinNetCents+1e-9 {
		status = "not_tradeable"
		addReason("net_below_min")
	}
	for _, f := range fees {
		if !f.Known {
			status = "not_tradeable"
			addReason(f.Venue + "_fee_unknown")
		}
	}
	if !complete {
		status = "not_tradeable"
		addReason("one_sided_book")
	}
	if gross <= 0 {
		status = "not_tradeable"
		addReason("spread_exceeds_bound")
	}
	shortfall := math.Max(0, o.MinNetCents-net)
	if shortfall == 0 && net <= o.MinNetCents+1e-9 {
		// A row that fails the net test by less than a cent still has a
		// shortfall worth showing.
		shortfall = 0.01
	}
	row := Row{
		Kind:             "bound_violation",
		Status:           status,
		Relation:         rel,
		Assumed:          assumed,
		Rule:             rule,
		Polymarket:       quote(pm),
		Kalshi:           quotes(ks),
		ViolationCents:   round2(violation),
		ToleranceCents:   round2(o.Tolerance * 100),
		BookComplete:     complete,
		Basket:           legList(legs),
		GrossEdgeCents:   round2(gross),
		Fees:             fees,
		FeeTotalCents:    round2(total),
		CheapestVenue:    cheapest,
		CheapestFeeCents: round2(cheapestFee),
		NetEdgeCents:     round2(net),
		ShortfallCents:   round2(shortfall),
		NotTradeable:     reasons,
		LabelConfidence:  confidence,
		LabelReason:      reason,
		Note:             "Assumed relation; an LLM label can be wrong. Confirm both rulebooks. This is a bound_violation, not a locked trade.",
	}
	row.LabelSource = labelSource(labelAt, o.Now)
	return row
}

func labelSource(at, now time.Time) string {
	if at.IsZero() || now.IsZero() {
		return "unknown"
	}
	if at.After(now) {
		return "fresh"
	}
	return "cached"
}

func quote(m Market) MarketQuote {
	return MarketQuote{Venue: m.Venue, Market: m.Ref, Title: m.Title, YesLabel: m.YesLabel,
		YesBid: m.YesBid, YesAsk: m.YesAsk, Mid: round4(m.Mid), URL: m.URL}
}

func quotes(ms []Market) []MarketQuote {
	out := make([]MarketQuote, 0, len(ms))
	for _, m := range ms {
		out = append(out, quote(m))
	}
	return out
}

func legList(legs []basketLeg) []Leg {
	out := make([]Leg, 0, len(legs))
	for _, l := range legs {
		out = append(out, l.Leg)
	}
	return out
}

func round4(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*10000) / 10000
}

// within treats an exact-boundary float (2.0000000000000018 cents) as
// inside the tolerance. The arithmetic is in probability units, so 1e-9 is
// far below a tick and far above representation noise.
func within(x, tol float64) bool {
	return x <= tol+1e-9
}
