package xvenue

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// A cross-venue bound violation is only interesting if the gap survives the
// cost of holding both legs. Fees are read where a live schedule exists and
// otherwise stated as an assumption; they are never silently zero.
//
// Fee conventions:
//   - Polymarket: its own taker fee is rate × (p(1−p))^exponent per share
//     (zero on a fee-free market), plus Miramarket's 10 bps builder fee.
//   - Kalshi: the published 7% × p(1−p) taker fee. Kalshi has no maker
//     rebate in this model.
//   - flat:<rate>: a synthetic taker schedule used by tests and by anyone
//     who wants to stress a rule at a fixed cost. Rate is charged on the $1
//     payout per fill, so flat:0.02 is 2 cents per contract per fill. That
//     is deliberately conservative for low-probability contracts.
//
// Round-trip (the default) counts an entry and an exit fill on every leg.
// Hold-to-settlement counts one fill per leg. The output states which was
// used, and reports the maker rebate without crediting it: these rows assume
// a taker crosses the book.

// FeeKind is the shape of a venue's taker schedule.
type FeeKind string

const (
	// FeeProduct is rate × (p(1−p))^exponent, the prediction-market shape.
	FeeProduct FeeKind = "p(1-p)"
	// FeeFlatPayout is a flat charge per $1 of maximum payout.
	FeeFlatPayout FeeKind = "flat_payout"
	// FeeFlatNotional is a flat percentage of the quoted price.
	FeeFlatNotional FeeKind = "flat_notional"
)

// FeeSchedule is one venue's per-share taker cost plus whatever the venue
// says about maker treatment. A zero-value schedule means "unknown", not
// "free"; use Known to distinguish them.
type FeeSchedule struct {
	Kind           FeeKind `json:"kind,omitempty"`
	Rate           float64 `json:"rate,omitempty"`
	Exponent       float64 `json:"exponent,omitempty"`
	BuilderRate    float64 `json:"builder_rate,omitempty"` // Polymarket only, of notional
	TakerOnly      bool    `json:"taker_only,omitempty"`
	TakerOnlyKnown bool    `json:"taker_only_known,omitempty"`
	MakerRebate    float64 `json:"maker_rebate,omitempty"` // reported, never credited
	RebateKnown    bool    `json:"rebate_known,omitempty"`
	RoundUpCents   bool    `json:"round_up_cents,omitempty"` // venue rounds each order's fee up to a cent
	Known          bool    `json:"known,omitempty"`
	Basis          string  `json:"basis,omitempty"`
}

// TakerPerShare is the venue's own taker fee for one share bought at p.
func (f FeeSchedule) TakerPerShare(p float64) float64 {
	if f.Rate <= 0 || p <= 0 || p >= 1 {
		return 0
	}
	switch f.Kind {
	case FeeFlatPayout:
		return f.Rate
	case FeeFlatNotional:
		return f.Rate * p
	default:
		exp := f.Exponent
		if exp <= 0 {
			exp = 1
		}
		return f.Rate * math.Pow(p*(1-p), exp)
	}
}

// EntryCost is the taker fee plus the builder fee for one share at p.
func (f FeeSchedule) EntryCost(p float64) (taker, builder float64) {
	if p <= 0 || p >= 1 {
		return 0, 0
	}
	taker = f.TakerPerShare(p)
	if f.RoundUpCents && taker > 0 {
		// Kalshi rounds an order's fee up to a whole cent. With one
		// contract as the unit, rounding the per-share fee up is the
		// conservative reading.
		taker = math.Ceil(taker*100-1e-9) / 100
	}
	return taker, f.BuilderRate * p
}

// Fees describes the schedule set for a scan.
type Fees struct {
	// Name is "live" or "flat".
	Name string `json:"name"`
	// FlatRate > 0 selects the synthetic flat-payout schedule for both
	// venues instead of the live schedules.
	FlatRate float64 `json:"flat_rate,omitempty"`
	// DefaultPMRate is used only when Gamma did not report a Polymarket
	// schedule; the resulting row is marked fee-unknown and not tradeable.
	DefaultPMRate float64 `json:"default_polymarket_rate,omitempty"`
}

// LiveFees asks each venue for its real schedule.
func LiveFees() Fees {
	return Fees{Name: "live", DefaultPMRate: 0.04}
}

// FlatFees is the synthetic schedule used by tests: rate per $1 of payout,
// per fill, on both venues.
func FlatFees(rate float64) Fees {
	return Fees{Name: "flat", FlatRate: rate}
}

// ParseFees accepts "live", "flat:<rate>" and the bare rate after "flat:".
func ParseFees(s string) (Fees, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" || s == "live" {
		return LiveFees(), nil
	}
	if strings.HasPrefix(s, "flat:") {
		rate, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(s, "flat:")), 64)
		if err != nil || rate <= 0 || rate >= 1 {
			return Fees{}, fmt.Errorf("fees %q: want flat:<rate> with 0 < rate < 1", s)
		}
		return FlatFees(rate), nil
	}
	return Fees{}, fmt.Errorf("fees %q: want live or flat:<rate>", s)
}

// PM returns the Polymarket schedule for a market. An unreported schedule is
// assumed at DefaultPMRate but marked unknown, so a violation priced with it
// is not_tradeable rather than falsely confident.
func (f Fees) PM(m *polymarket.Market) FeeSchedule {
	if f.FlatRate > 0 {
		return FeeSchedule{Kind: FeeFlatPayout, Rate: f.FlatRate, TakerOnly: true, TakerOnlyKnown: true,
			MakerRebate: 0, RebateKnown: true, Known: true, Basis: "flat_payout"}
	}
	s := FeeSchedule{Kind: FeeProduct, Rate: 0, Exponent: 1, BuilderRate: polymarket.BuilderFeeRate,
		TakerOnly: true, Basis: "polymarket_schedule", Known: true}
	if m == nil {
		rate := f.DefaultPMRate
		if rate <= 0 {
			rate = 0.04
		}
		s.Rate, s.Known, s.Basis = rate, false, "polymarket_fee_unknown_assumed"
		return s
	}
	switch {
	case m.FeeKnown:
		s.Rate, s.Exponent = m.FeeRate, m.FeeExponent
		if s.Exponent <= 0 {
			s.Exponent = 1
		}
		if s.Rate <= 0 {
			s.Basis = "polymarket_schedule_fee_free"
		}
	default:
		rate := f.DefaultPMRate
		if rate <= 0 {
			rate = 0.04
		}
		s.Rate, s.Exponent, s.Known = rate, 1, false
		s.Basis = "polymarket_fee_unknown_assumed"
	}
	if m.TakerOnlyKnown {
		s.TakerOnly, s.TakerOnlyKnown = m.TakerOnly, true
	}
	if m.RebateKnown {
		s.MakerRebate, s.RebateKnown = m.MakerRebate, true
	}
	return s
}

// Kalshi returns Kalshi's published taker schedule. It is read-only from
// Miramarket, but pricing the leg keeps the fee arithmetic honest.
func (f Fees) Kalshi() FeeSchedule {
	if f.FlatRate > 0 {
		return FeeSchedule{Kind: FeeFlatPayout, Rate: f.FlatRate, TakerOnly: true, TakerOnlyKnown: true,
			MakerRebate: 0, RebateKnown: true, Known: true, Basis: "flat_payout"}
	}
	return FeeSchedule{Kind: FeeProduct, Rate: 0.07, Exponent: 1, TakerOnly: true, TakerOnlyKnown: true,
		MakerRebate: 0, RebateKnown: true, RoundUpCents: true, Known: true, Basis: "kalshi_published"}
}

// FeeModel is the report-level description of how fees were priced.
type FeeModel struct {
	Name        string  `json:"name"`
	FlatRate    float64 `json:"flat_rate,omitempty"`
	RoundTrip   bool    `json:"round_trip"`
	FillsPerLeg int     `json:"fills_per_leg"`
	Polymarket  string  `json:"polymarket"`
	Kalshi      string  `json:"kalshi"`
	Note        string  `json:"note,omitempty"`
}

func (f Fees) Model(roundTrip bool) FeeModel {
	fills := 2
	m := FeeModel{Name: f.Name, RoundTrip: roundTrip, FillsPerLeg: fills}
	if !roundTrip {
		m.FillsPerLeg = 1
	}
	if f.FlatRate > 0 {
		m.FlatRate = f.FlatRate
		m.Polymarket = "flat payout per fill"
		m.Kalshi = "flat payout per fill"
		m.Note = "Synthetic flat schedule: rate per $1 of payout on each fill, on both venues."
		return m
	}
	m.Polymarket = "Gamma feeSchedule, rate × p(1−p) per share + 10 bps builder"
	m.Kalshi = "published 7% × p(1−p) taker fee, rounded up to a cent per fill"
	m.Note = "Round-trip charges an entry and an exit taker fill on every leg; the basket payoff assumes resolution, so the exit fee is a conservative allowance for unwinding early. Maker rebates are reported but not credited."
	return m
}

// VenueFee is the fee cost a violation's basket pays on one venue.
type VenueFee struct {
	Venue             string  `json:"venue"`
	Legs              int     `json:"legs"`
	Fills             int     `json:"fills"` // per leg
	TakerEntryCents   float64 `json:"taker_entry_cents"`
	BuilderEntryCents float64 `json:"builder_entry_cents"`
	EntryCents        float64 `json:"entry_cents"`
	TotalCents        float64 `json:"total_cents"`
	TakerOnly         bool    `json:"taker_only"`
	TakerOnlyKnown    bool    `json:"taker_only_known"`
	MakerRebate       float64 `json:"maker_rebate"`
	RebateKnown       bool    `json:"rebate_known"`
	Known             bool    `json:"known"`
	Basis             string  `json:"basis"`
}

type basketLeg struct {
	Leg
	fee FeeSchedule
}

// feesFor aggregates the basket's per-leg schedules by venue. It returns the
// venue rows, the total fee in cents across every leg, and the venue with
// the lower fee total (the "cheapest venue"). total is the number used for
// net edge: a two-venue bound needs both legs, so subtracting only the
// cheaper side would overstate the edge.
func feesFor(legs []basketLeg, fills int) ([]VenueFee, float64, string) {
	if fills <= 0 {
		fills = 1
	}
	var order []string
	byVenue := map[string]*VenueFee{}
	for _, l := range legs {
		vf := byVenue[l.Venue]
		if vf == nil {
			vf = &VenueFee{Venue: l.Venue, Fills: fills, Known: true, TakerOnly: l.fee.TakerOnly,
				TakerOnlyKnown: l.fee.TakerOnlyKnown, MakerRebate: l.fee.MakerRebate,
				RebateKnown: l.fee.RebateKnown, Basis: l.fee.Basis}
			byVenue[l.Venue] = vf
			order = append(order, l.Venue)
		}
		taker, builder := l.fee.EntryCost(l.Price)
		vf.Legs++
		vf.TakerEntryCents += taker * 100
		vf.BuilderEntryCents += builder * 100
		vf.EntryCents += (taker + builder) * 100
		vf.TotalCents += (taker + builder) * 100 * float64(fills)
		vf.Known = vf.Known && l.fee.Known
		vf.TakerOnly = vf.TakerOnly && l.fee.TakerOnly
		vf.TakerOnlyKnown = vf.TakerOnlyKnown && l.fee.TakerOnlyKnown
		vf.RebateKnown = vf.RebateKnown && l.fee.RebateKnown
	}
	out := make([]VenueFee, 0, len(order))
	var total float64
	cheapest := ""
	var cheapestFee float64
	for _, venue := range order {
		vf := byVenue[venue]
		rawTotal := vf.TotalCents
		vf.TakerEntryCents = round2(vf.TakerEntryCents)
		vf.BuilderEntryCents = round2(vf.BuilderEntryCents)
		vf.EntryCents = round2(vf.EntryCents)
		vf.TotalCents = round2(vf.TotalCents)
		out = append(out, *vf)
		// Sum the unrounded per-venue cost: rounding each venue first can
		// turn a sub-cent loss into a cent of apparent profit.
		total += rawTotal
		if cheapest == "" || rawTotal < cheapestFee {
			cheapest, cheapestFee = venue, rawTotal
		} else if rawTotal == cheapestFee {
			cheapest = "tie"
		}
	}
	return out, total, cheapest
}

func round2(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*100) / 100
}
