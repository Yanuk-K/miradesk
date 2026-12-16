// Package opps scans the venues for trade ideas and keeps them in an inbox:
//
//   - sum_to_one: mutually exclusive outcomes whose YES asks sum below $1
//     (buy every YES), or whose YES bids sum above $1 (buy every NO).
//   - ladder: logically nested markets priced out of order ("by June" above
//     "by December", "above 110k" above "above 100k").
//   - crypto_threshold: Polymarket crypto price markets against the
//     probability implied by the perp price and realized volatility.
//   - longshot: cheap YES near the deadline where NO pays a high yield if the
//     status quo holds (the favourite–longshot bias); verify with a thesis.
//   - funding: Hyperliquid funding far from its 30-day norm (crowding).
//   - basis: long the Base stock token, short the same ticker's HIP-3 perp,
//     collecting positive funding while the price move cancels (basis.go).
//   - news_lag: a burst of fresh news on a liquid market whose price is flat.
//   - catalyst: a liquid market that resolves just after an important
//     scheduled event without having moved for it (catalyst.go).
//   - flow: an unusual large trade (fresh or concentrated wallet, big share
//     of the day's volume) on a non-sports market.
//   - logical: markets in different events whose LLM-labelled relation
//     (implies, exclusive, same, opposite) the books violate.
//   - cross_venue: a Polymarket side priced cheaper than the same (or a
//     logically linked) question on Kalshi implies.
//   - settlement_carry: an outcome is proposed to UMA and still trades under
//     0.99 while the dispute window runs out (carry.go).
//
// The arbitrage kinds (sum_to_one, ladder, logical) are priced from the
// order books after fees and come with a basket strategy spec; the others
// are leads for thesis_forecast.
package opps

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/strategy"
)

const (
	KindSumToOne = "sum_to_one"
	KindLadder   = "ladder"
	KindCrypto   = "crypto_threshold"
	KindLongshot = "longshot"
	KindFunding  = "funding"
	KindBasis    = "basis"
	KindNewsLag  = "news_lag"
	KindCatalyst = "catalyst"
	KindFlow     = "flow"
	KindCross    = "cross_venue"
	KindLogical  = "logical"
	KindCarry    = "settlement_carry"

	StatusNew       = "new"
	StatusDismissed = "dismissed"
	StatusForecast  = "forecast" // a thesis was made from it
	StatusExpired   = "expired"  // the last scan didn't find it again
)

var Kinds = []string{KindSumToOne, KindLadder, KindLogical, KindCarry, KindCrypto, KindLongshot, KindFunding, KindBasis, KindNewsLag, KindCatalyst, KindFlow, KindCross}

var KindLabels = map[string]string{
	KindSumToOne: "Sum-to-one arbitrage", KindLadder: "Ladder mispricing", KindCrypto: "Crypto price vs perp model",
	KindLongshot: "Longshot NO yield", KindFunding: "Funding extreme", KindBasis: "Stock vs perp carry",
	KindNewsLag: "News without a price move", KindCatalyst: "Scheduled-event catalyst", KindFlow: "Unusual flow",
	KindCross: "Polymarket vs Kalshi", KindLogical: "Linked-market arbitrage", KindCarry: "Settlement carry",
}

// Leg is one side of a basket.
type Leg struct {
	MarketID string  `json:"market_id"`
	Question string  `json:"question"`
	Outcome  string  `json:"outcome"`         // Yes | No (or the market's label)
	Price    float64 `json:"price"`           // ask paid, before fees
	Shares   float64 `json:"shares_at_price"` // depth at that price (0 = unknown)
	// Polymarket's own taker-fee schedule for this market, carried on the leg
	// so a re-price from a fresh book (scanner.verifyArbs builds a synthetic
	// event with no Markets) and a saved row keep it. FeeKnown separates a
	// genuinely fee-free market (true, rate 0) from an unread schedule
	// (false), which falls back to PolymarketFeeRate.
	FeeRate     float64 `json:"fee_rate,omitempty"`
	FeeExponent float64 `json:"fee_exponent,omitempty"`
	FeeKnown    bool    `json:"fee_known,omitempty"`
	TokenID     string  `json:"-"`
}

type Opportunity struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Status     string `json:"status"`
	Title      string `json:"title"`
	Why        string `json:"why"`
	Action     string `json:"action"`
	Venue      string `json:"venue"`
	EventID    string `json:"event_id,omitempty"`
	EventTitle string `json:"event_title,omitempty"`
	URL        string `json:"url,omitempty"`
	MarketID   string `json:"market_id,omitempty"` // the market to forecast
	Coin       string `json:"coin,omitempty"`
	Subject    string `json:"subject,omitempty"` // what the market is about: crypto, stocks, politics, ... (never "")
	// Underlying is the traded asset (BTC, ETH, WTI, SPX, AAPL, …). It is the
	// axis exposure is capped on: five BTC strikes are one bet. UnderlyingNote
	// says why it could not be derived, so an unclassifiable row is never
	// silently counted as a new underlying.
	Underlying     string         `json:"underlying,omitempty"`
	UnderlyingNote string         `json:"underlying_note,omitempty"`
	Score          float64        `json:"score"`      // 0–100, for ranking
	Edge           float64        `json:"edge"`       // $ per $1 payout (or carry), after fees
	ReturnPct      float64        `json:"return_pct"` // edge / cost
	DaysLeft       float64        `json:"days_left"`
	Liquidity      float64        `json:"liquidity_usd"`
	Legs           []Leg          `json:"legs,omitempty"`
	MaxSets        float64        `json:"max_sets,omitempty"` // baskets fillable at the quoted prices
	MinUSD         float64        `json:"min_principal_usd,omitempty"`
	Details        map[string]any `json:"details,omitempty"`
	Spec           *strategy.Spec `json:"suggested_spec,omitempty"`
	ThesisID       string         `json:"thesis_id,omitempty"`
	// Conflicting marks a hit whose side a fresh thesis contradicted; the
	// note says which way each surface leans.
	Conflicting  bool   `json:"conflicting,omitempty"`
	ConflictNote string `json:"conflict_note,omitempty"`
	Note         string `json:"note,omitempty"`
	FoundAt      string `json:"found_at,omitempty"`
	UpdatedAt    string `json:"updated_at,omitempty"`
}

func oppID(kind string, keys ...string) string {
	k := append([]string(nil), keys...)
	sort.Strings(k)
	return kind + ":" + strings.Join(k, "+")
}

// ---- repository ----

type Repo struct{ Store *store.Store }

func (r *Repo) Save(ctx context.Context, o *Opportunity) error {
	row, err := r.rowForSave(ctx, o)
	if err != nil {
		return err
	}
	return r.Store.UpsertOpportunity(ctx, row)
}

func (r *Repo) rowForSave(ctx context.Context, o *Opportunity) (*store.OpportunityRow, error) {
	if o.Status == "" {
		o.Status = StatusNew
	}
	if old, err := r.Get(ctx, o.ID); err == nil { // a re-scan keeps what people added
		if o.Note == "" {
			o.Note = old.Note
		}
		if o.ThesisID == "" {
			o.ThesisID = old.ThesisID
		}
		if o.Subject == "" {
			o.Subject = old.Subject
		}
	}
	o.ensureSubject()
	o.ensureUnderlying()
	js, err := json.Marshal(o)
	if err != nil {
		return nil, err
	}
	return &store.OpportunityRow{ID: o.ID, Kind: o.Kind, Status: o.Status, Score: o.Score, JSON: js}, nil
}

func fromRow(row store.OpportunityRow) (*Opportunity, error) {
	var o Opportunity
	if err := json.Unmarshal(row.JSON, &o); err != nil {
		return nil, err
	}
	o.Status, o.Score = row.Status, row.Score
	o.FoundAt, o.UpdatedAt = row.FoundAt.Format("2006-01-02 15:04"), row.UpdatedAt.Format("2006-01-02 15:04")
	o.ensureSubject()    // rows written before subjects existed still get one
	o.ensureUnderlying() // and so do underlying and its note
	return &o, nil
}

func (r *Repo) Get(ctx context.Context, id string) (*Opportunity, error) {
	row, err := r.Store.GetOpportunity(ctx, strings.TrimSpace(id))
	if err != nil {
		return nil, err
	}
	return fromRow(*row)
}

func (r *Repo) List(ctx context.Context, statuses, kinds []string, limit int) ([]Opportunity, error) {
	rows, err := r.Store.ListOpportunities(ctx, statuses, kinds, limit)
	if err != nil {
		return nil, err
	}
	out := make([]Opportunity, 0, len(rows))
	for _, row := range rows {
		if o, err := fromRow(row); err == nil {
			out = append(out, *o)
		}
	}
	// The store already orders by tier before LIMIT (the enforcement point);
	// Rank keeps this call path consistent for any store or caller that
	// hands back rows in another order. It is a stable no-op when they agree.
	return Rank(out), nil
}

func (r *Repo) SetStatus(ctx context.Context, id, status, note string) error {
	o, err := r.Get(ctx, id)
	if err != nil {
		return err
	}
	o.Status = status
	if note != "" {
		o.Note = note
	}
	js, _ := json.Marshal(o)
	return r.Store.SetOpportunityStatus(ctx, o.ID, status, js)
}

// LinkThesis records that a thesis was forecast from an opportunity.
func (r *Repo) LinkThesis(ctx context.Context, id, thesisID string) error {
	o, err := r.Get(ctx, id)
	if err != nil {
		return err
	}
	o.ThesisID, o.Status = thesisID, StatusForecast
	js, _ := json.Marshal(o)
	return r.Store.SetOpportunityStatus(ctx, o.ID, StatusForecast, js)
}

// ---- shared math ----

// liqW weights by liquidity: $1M → 1, $10k → 0.67, ≤ $100 → 0.33.
func liqW(liq float64) float64 { return clamp(math.Log10(math.Max(liq, 1))/6, 0.33, 1) }

// sizeW weights an arbitrage by the dollars it can absorb: $10k → 1, $100 → 0.5.
func sizeW(usd float64) float64 { return clamp(math.Log10(math.Max(usd, 1))/4, 0.1, 1) }

func clamp(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }

func round(v float64, p int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	m := math.Pow(10, float64(p))
	return math.Round(v*m) / m
}

func daysLeft(end string, now time.Time) float64 {
	t, err := time.Parse(time.RFC3339, end)
	if err != nil {
		return 0
	}
	return round(t.Sub(now).Hours()/24, 1)
}

func annualize(ret, days float64) float64 {
	if days < 1 || ret <= -1 {
		return 0
	}
	return (math.Pow(1+ret, 365/days) - 1) * 100
}

func short(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func usd(v float64) string {
	if v >= 1000 {
		return fmt.Sprintf("$%.0f", v)
	}
	return fmt.Sprintf("$%.2f", v)
}

// basketSpec drafts a strategy that buys every leg in proportion to its cost.
func basketSpec(name string, legs []Leg, principal float64) *strategy.Spec {
	total := 0.0
	for _, l := range legs {
		total += l.Price
	}
	if total <= 0 || len(legs) == 0 {
		return nil
	}
	spec := &strategy.Spec{Name: short(name, 70), PrincipalUSD: math.Ceil(principal)}
	left := 100.0
	for i, l := range legs {
		pct := round(l.Price/total*100, 2)
		if i == len(legs)-1 {
			pct = round(left, 2)
		}
		left -= pct
		// A multi-leg basket is one hedged position: closing a leg early
		// unhedges the trade and pays an exit spread that wipes a 1–3% edge,
		// so the legs settle instead of taking profit. A single-leg carry is
		// still directional and keeps the default take-profit; its high entry
		// is handled by the compiler's headroom rule.
		spec.Legs = append(spec.Legs, strategy.LegSpec{Venue: "polymarket", Market: l.MarketID, Outcome: l.Outcome,
			AllocationPct: pct, HoldToResolution: len(legs) > 1})
	}
	return spec
}

// minSets is the smallest number of baskets that meets Polymarket's per-order
// minimums ($1 and 5 shares) on every leg.
func minSets(legs []Leg) float64 {
	s := 5.0
	for _, l := range legs {
		if l.Price > 0 {
			s = math.Max(s, 1/l.Price)
		}
	}
	return math.Ceil(s)
}
