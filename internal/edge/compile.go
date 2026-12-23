package edge

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/Yanuk-K/miradesk/internal/strategy"
)

// ErrMakerUnsupported is returned when --maker asks for a LimitPrice on a
// venue/strategy shape where the compiler cannot express a resting buy.
var ErrMakerUnsupported = errors.New("maker entry not expressible for this venue")

// DefaultMakerExpirySeconds bounds a resting maker entry (GTC limits with no
// expiry linger after the edge disappears).
const DefaultMakerExpirySeconds = 3600

// Compilation is a compiled strategy and its honest shape.
type Compilation struct {
	Spec       *strategy.Spec     `json:"spec"`
	Strategy   *strategy.Strategy `json:"strategy"`
	Shape      strategy.Shape     `json:"shape"`
	Validation strategy.Report    `json:"validation"`
	Warnings   []string           `json:"warnings,omitempty"`
}

// supportsLimitPrice mirrors strategy/compile.go + validate.go: Polymarket and
// Hyperliquid perps can rest LIMIT_PRICE orders; tokenized Base stocks cannot.
func supportsLimitPrice(venue string) bool {
	switch strategy.NormalizeVenue(venue) {
	case strategy.VenuePolymarket, strategy.VenueHyperliquid:
		return true
	}
	return false
}

// BuildSpec maps an opportunity to a compact strategy.Spec: multi-leg buys
// held to resolution, with allocation_pct proportional to each leg's cost
// including fees. With maker=true the legs rest at LimitPrice instead of
// crossing the book (skipped for venues that cannot express LIMIT_PRICE).
func BuildSpec(opp Opportunity, maker bool) (*strategy.Spec, error) {
	if len(opp.Legs) == 0 {
		return nil, errors.New("opportunity has no legs")
	}
	legCosts := make([]float64, len(opp.Legs))
	total := 0.0
	for i, l := range opp.Legs {
		c := l.CostUSD + l.FeeUSD
		if c <= 0 {
			c = l.Ask * l.Shares
		}
		if c <= 0 || math.IsNaN(c) || math.IsInf(c, 0) {
			return nil, fmt.Errorf("leg %d has no cost", i)
		}
		legCosts[i] = c
		total += c
	}
	if total <= 0 {
		return nil, errors.New("opportunity has zero total cost")
	}

	spec := &strategy.Spec{
		Name:         fmt.Sprintf("edge-%s-%s", opp.Kind, opp.EventID),
		PrincipalUSD: math.Ceil(total*100) / 100,
	}
	if spec.PrincipalUSD <= 0 {
		spec.PrincipalUSD = 0.01
	}
	sumPct := 0.0
	for i, l := range opp.Legs {
		pct := legCosts[i] / total * 100
		if i == len(opp.Legs)-1 {
			pct = 100 - sumPct
		} else {
			pct = math.Round(pct*1e4) / 1e4
		}
		sumPct += pct
		ls := strategy.LegSpec{
			Venue:            strategy.VenuePolymarket,
			Market:           l.MarketID,
			Outcome:          strings.ToUpper(strings.TrimSpace(l.Outcome)),
			AllocationPct:    pct,
			HoldToResolution: true,
		}
		if maker && supportsLimitPrice(string(ls.Venue)) {
			// Rest at the leg's top-of-book ask fraction (a valid 0..1 limit
			// price); there is no bid in the ask-only depth walk, so capping
			// at the ask is the conservative maker price for the same edge.
			px := l.Ask
			if px <= 0 || px >= 1 {
				px = l.VWAP
			}
			if px > 0 && px < 1 {
				ls.LimitPrice = round(px, 4)
				ls.LimitExpirySeconds = DefaultMakerExpirySeconds
			}
		}
		spec.Legs = append(spec.Legs, ls)
	}
	return spec, nil
}

// OpportunityResolver resolves a strategy leg from the already-scanned
// opportunity, so compilation does not need another network round trip.
type OpportunityResolver struct{ Opp Opportunity }

func (r OpportunityResolver) ResolveMarket(_ context.Context, venue, market, outcome string) (*strategy.ResolvedMarket, error) {
	want := strategy.NormalizeVenue(venue)
	if want != strategy.VenuePolymarket {
		return nil, fmt.Errorf("edge opportunity %s is Polymarket-only, got venue %q", r.Opp.ID, venue)
	}
	for _, l := range r.Opp.Legs {
		if l.MarketID == market && strings.EqualFold(strings.TrimSpace(l.Outcome), strings.TrimSpace(outcome)) {
			label := l.Question
			if label == "" {
				label = l.MarketID
			}
			price := l.Ask
			if price <= 0 {
				price = l.VWAP
			}
			return &strategy.ResolvedMarket{Venue: strategy.VenuePolymarket, MarketID: l.MarketID, TokenID: l.TokenID,
				Outcome: strings.ToUpper(strings.TrimSpace(l.Outcome)), Label: label, Price: price}, nil
		}
	}
	return nil, fmt.Errorf("opportunity %s has no leg %s/%s", r.Opp.ID, market, outcome)
}

// CompileOpportunity compiles an opportunity to a validated strategy graph and
// reports its shape (arb_basket for a hold-to-resolution complete-set basket).
func CompileOpportunity(ctx context.Context, opp Opportunity, res strategy.Resolver, maker bool) (*Compilation, error) {
	spec, err := BuildSpec(opp, maker)
	if err != nil {
		return nil, err
	}
	if res == nil {
		res = OpportunityResolver{Opp: opp}
	}
	s, _, err := strategy.Compile(ctx, *spec, res)
	if err != nil {
		return nil, err
	}
	rep := strategy.Validate(s)
	if rep.Valid {
		shape := strategy.ClassifyStrategy(s)
		return &Compilation{Spec: spec, Strategy: s, Shape: shape, Validation: rep}, nil
	}
	// strategy.Compile's multi-leg SPLIT_100 path cannot currently nest a
	// per-leg LIMIT_PRICE condition under each BUY; its graph puts the
	// condition nodes into the split's action list and validation refuses it.
	// Skip the unsupported maker legs and compile the same basket as market
	// entries, saying so rather than returning an invalid graph.
	if maker && len(opp.Legs) > 1 {
		fallback, ferr := BuildSpec(opp, false)
		if ferr == nil {
			if fs, _, ferr := strategy.Compile(ctx, *fallback, res); ferr == nil {
				if frep := strategy.Validate(fs); frep.Valid {
					shape := strategy.ClassifyStrategy(fs)
					return &Compilation{Spec: fallback, Strategy: fs, Shape: shape, Validation: frep,
						Warnings: []string{"maker_limit_price_unsupported_for_multi_leg_split_100: compiled market entries (strategy layer cannot nest per-leg LIMIT_PRICE in a SPLIT_100 basket)"}}, nil
				}
			}
		}
	}
	return nil, fmt.Errorf("compiled strategy invalid: %s", strings.Join(rep.Errors, "; "))
}
