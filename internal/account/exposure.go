package account

import (
	"fmt"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/opps"
)

// MaxOpenPerUnderlying is the desk rule that replaces a dollar cap on one
// view: no more than two open legs on the same asset, however many strikes or
// markets express it. Five BTC NO legs across five strikes is one bet wearing
// five hats.
const MaxOpenPerUnderlying = 2

// EnsureUnderlying derives a position's traded asset from its venue, symbol
// or market title, and records why it failed. Callers that cap exposure must
// refuse an empty key instead of treating it as a new unique underlying.
func (p *Position) EnsureUnderlying() {
	if p.Underlying != "" {
		p.UnderlyingNote = ""
		return
	}
	symbol := ""
	switch p.Venue {
	case "base_stocks", "hyperliquid":
		symbol = p.Market
	}
	p.Underlying, p.UnderlyingNote = opps.UnderlyingOf(p.Market+" "+p.Asset, nil, p.Venue, p.Asset, symbol)
}

// isOpen counts live legs, not resolved or redeemable ones. An empty status
// is treated as open: callers constructing a Position by hand usually mean
// one that is still held.
func (p Position) isOpen() bool { return p.Status == "" || p.Status == "open" }

// ExposureByUnderlying counts open legs per traded asset. Positions whose
// underlying cannot be derived are not counted: an unknown asset is not a
// bucket, and counting it as one would let two unknowns look like two
// different views.
func ExposureByUnderlying(open []Position) map[string]int {
	out := map[string]int{}
	for i := range open {
		p := open[i]
		if !p.isOpen() {
			continue
		}
		p.EnsureUnderlying()
		if p.Underlying != "" {
			out[p.Underlying]++
		}
	}
	return out
}

// ExpiryFamily is the second half of the rule: under one underlying, two
// legs that resolve in the same day/week are the same wager laddered across
// strikes. The key is underlying|ISO-year-week: a weekly window and a daily
// market inside it share a family, so a Friday/Saturday pair cannot slip
// through as two expiries. An empty or unparseable end date returns "" (no
// family to compare).
func ExpiryFamily(underlying, endDate string) string {
	if underlying == "" {
		return ""
	}
	t, ok := parseEnd(endDate)
	if !ok {
		return ""
	}
	y, w := t.UTC().ISOWeek()
	return fmt.Sprintf("%s|%d-W%02d", underlying, y, w)
}

func parseEnd(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05-07:00:00", "2006-01-02 15:04:05-07:00:00",
		"2006-01-02 15:04:05-07:00", "2006-01-02 15:04:05-07", "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// PostLeg is one BUY leg a caller is about to post. Market is only for the
// reason line; Underlying and EndDate drive the exposure rule. UnderlyingNote
// carries the derivation failure so the refusal can say what could not be
// classified.
//
// The Polymarket fields are the metadata the class policy needs. They are
// populated from the venue's own market row; a caller that cannot read them
// sets MetaErr so the policy fails closed instead of guessing.
type PostLeg struct {
	Market         string `json:"market,omitempty"`
	Venue          string `json:"venue,omitempty"`
	Underlying     string `json:"underlying,omitempty"`
	UnderlyingNote string `json:"underlying_note,omitempty"`
	EndDate        string `json:"end_date,omitempty"`

	// Polymarket identity and quote. TokenID is the bought token; Prices and
	// TokenIDs are parallel arrays in the market's own order. The policy
	// resolves the bought outcome by TokenID, never by Prices[0].
	MarketID string    `json:"market_id,omitempty"`
	EventID  string    `json:"event_id,omitempty"`
	Outcome  string    `json:"outcome,omitempty"`
	TokenID  string    `json:"token_id,omitempty"`
	Outcomes []string  `json:"outcomes,omitempty"`
	TokenIDs []string  `json:"token_ids,omitempty"`
	Prices   []float64 `json:"prices,omitempty"`

	// Basket context: Basket is set by CheckPolicy/ClassifyLegs from the
	// whole post, GroupID is the SPLIT_100 decision group a BUY belongs to,
	// and HoldToResolution is the compiled basket marker.
	Basket           bool   `json:"basket,omitempty"`
	GroupID          string `json:"group_id,omitempty"`
	HoldToResolution bool   `json:"hold_to_resolution,omitempty"`
	NegRisk          bool   `json:"neg_risk,omitempty"`

	// IsTouch is the wording's barrier shape (touch_up/touch_down). It is
	// separate from the price test: a cheap favourite-shaped touch is still
	// the paused class.
	IsTouch bool `json:"is_touch,omitempty"`

	// UMA resolution state. UMAProposedIndex is 0-based and -1 when unknown;
	// settlement carry is exempt only when the bought index is the proposed
	// one.
	UMAStatus        string `json:"uma_status,omitempty"`
	UMAProposedIndex int    `json:"uma_proposed_index"`

	// ExposureUnit marks legs that are one exposure unit together: a verified
	// complete-set basket or hedged pair counts once per event, not once per
	// leg. CheckPost and the agent's exposureLegs use it to collapse a 6-rung
	// ladder instead of refusing it at the >2-leg cap.
	ExposureUnit string `json:"exposure_unit,omitempty"`

	// MetaErr is a lookup failure the policy must treat as "class check
	// unavailable", never as "not short-dated".
	MetaErr string `json:"meta_error,omitempty"`
}

// PostLegDecision is what happened to one leg.
type PostLegDecision struct {
	Market       string `json:"market,omitempty"`
	Underlying   string `json:"underlying,omitempty"`
	ExpiryFamily string `json:"expiry_family,omitempty"`
	Allowed      bool   `json:"allowed"`
	Reason       string `json:"reason,omitempty"`
}

// PostDecision is the structured answer to "may this post go out?". A refusal
// is not an error: the caller journals Reason, and Allowed=false is the
// signal not to call the venue.
type PostDecision struct {
	Allowed      bool              `json:"allowed"`
	Reason       string            `json:"reason,omitempty"`
	Underlying   string            `json:"underlying,omitempty"`
	ExpiryFamily string            `json:"expiry_family,omitempty"`
	Open         int               `json:"open,omitempty"`
	Limit        int               `json:"max_per_underlying"`
	Note         string            `json:"note,omitempty"`
	Legs         []PostLegDecision `json:"legs,omitempty"`
}

// ExposureUnits returns the exposure-unit key of each leg. Legs sharing a
// non-empty key are one position for the exposure cap: a verified complete-set
// basket (all legs held to resolution in one event/group) or a hedged pair is
// one unit per event, not one per leg. A leg with no identity has an empty key
// and is counted on its own, as before.
func ExposureUnits(legs []PostLeg) []string {
	out := make([]string, len(legs))
	for i := range legs {
		if u := strings.TrimSpace(legs[i].ExposureUnit); u != "" {
			out[i] = u
		}
	}
	held := func(l PostLeg) bool { return l.HoldToResolution || l.Basket }

	// Held baskets: all legs of one SPLIT_100 basket carried to resolution in
	// one event are one unit. The event key is what collapses a 6-rung CPI
	// ladder that would otherwise trip the >2-leg cap.
	eventCount := map[string]int{}
	groupMembers := map[string][]int{}
	for i, l := range legs {
		if out[i] != "" || !isPolymarketLeg(l) || !held(l) {
			continue
		}
		if ev := strings.TrimSpace(l.EventID); ev != "" {
			eventCount["polymarket|event:"+ev]++
		}
		if g := strings.TrimSpace(l.GroupID); g != "" {
			groupMembers[g] = append(groupMembers[g], i)
		}
	}
	groupUnit := map[string]string{}
	for g, idxs := range groupMembers {
		if len(idxs) < 2 {
			continue
		}
		ev := strings.TrimSpace(legs[idxs[0]].EventID)
		same := true
		for _, i := range idxs[1:] {
			if strings.TrimSpace(legs[i].EventID) != ev {
				same = false
				break
			}
		}
		if !same {
			continue // a split touching several events is not one basket
		}
		if ev != "" {
			groupUnit[g] = "polymarket|event:" + ev
		} else {
			groupUnit[g] = "polymarket|group:" + g
		}
	}
	for i, l := range legs {
		if out[i] != "" || !isPolymarketLeg(l) || !held(l) {
			continue
		}
		if g := strings.TrimSpace(l.GroupID); g != "" {
			if u := groupUnit[g]; u != "" {
				out[i] = u
				continue
			}
		}
		if ev := strings.TrimSpace(l.EventID); ev != "" && eventCount["polymarket|event:"+ev] >= 2 {
			out[i] = "polymarket|event:" + ev
		}
	}

	// Same market/venue is one underlying exposure even without basket
	// metadata (YES and NO on one market, duplicate legs, or a hedged pair).
	for i, l := range legs {
		if out[i] != "" {
			continue
		}
		venue := strings.ToLower(strings.TrimSpace(l.Venue))
		if venue == "" {
			venue = "polymarket"
		}
		id := strings.TrimSpace(l.MarketID)
		if id == "" {
			id = strings.TrimSpace(l.TokenID)
		}
		if id != "" {
			out[i] = venue + "|market:" + id
		}
	}
	return out
}

// CheckPost applies both desk rules to every leg of a would-be post, against
// the open book and against the post's own earlier legs:
//
//   - at most MaxOpenPerUnderlying open legs per underlying;
//   - never two legs of the same expiry family (same underlying + resolution
//     week), the shape that produced five BTC NOs in one night;
//   - an unclassifiable underlying is refused with its reason, never counted
//     as unique.
//
// A verified complete-set basket or hedged pair counts as ONE unit per event
// (see ExposureUnits), so a 6-rung sum-to-one basket is one wager, not six.
//
// The first refusal makes the whole post not allowed; every leg still gets a
// decision, so a caller can see which leg tripped the rule.
func CheckPost(open []Position, legs []PostLeg) PostDecision {
	d := PostDecision{Allowed: true, Limit: MaxOpenPerUnderlying}
	counts := ExposureByUnderlying(open)
	families := map[string]bool{}
	unknown := 0
	for i := range open {
		p := open[i]
		if !p.isOpen() {
			continue
		}
		p.EnsureUnderlying()
		if p.Underlying == "" {
			unknown++
			continue
		}
		if f := ExpiryFamily(p.Underlying, p.EndDate); f != "" {
			families[f] = true
		}
	}
	if unknown > 0 {
		d.Note = fmt.Sprintf("%d open position(s) have no derivable underlying and are not counted", unknown)
	}

	type unitState struct {
		allowed    bool
		reason     string
		underlying string
		family     string
	}
	units := ExposureUnits(legs)
	seenUnits := map[string]unitState{}

	for i, leg := range legs {
		ld := PostLegDecision{Market: leg.Market, Underlying: leg.Underlying, Allowed: true}
		ld.ExpiryFamily = ExpiryFamily(leg.Underlying, leg.EndDate)
		unit := units[i]
		if unit != "" {
			if st, ok := seenUnits[unit]; ok {
				ld.Allowed = st.allowed
				ld.Underlying = st.underlying
				ld.ExpiryFamily = st.family
				if !st.allowed {
					ld.Reason = st.reason
				}
				d.Legs = append(d.Legs, ld)
				continue
			}
		}
		switch {
		case leg.Underlying == "":
			ld.Allowed = false
			ld.Reason = unknownUnderlyingReason(leg)
		case counts[leg.Underlying] >= MaxOpenPerUnderlying:
			ld.Allowed = false
			ld.Reason = fmt.Sprintf("underlying %s already at %d open legs", leg.Underlying, counts[leg.Underlying])
		case ld.ExpiryFamily != "" && families[ld.ExpiryFamily]:
			ld.Allowed = false
			ld.Reason = fmt.Sprintf("underlying %s already has an open leg in expiry family %s", leg.Underlying, familyPart(ld.ExpiryFamily))
		}
		if ld.Allowed {
			counts[leg.Underlying]++
			if ld.ExpiryFamily != "" {
				families[ld.ExpiryFamily] = true
			}
		}
		if unit != "" {
			seenUnits[unit] = unitState{allowed: ld.Allowed, reason: ld.Reason, underlying: ld.Underlying, family: ld.ExpiryFamily}
		}
		if !ld.Allowed && d.Allowed {
			d.Allowed, d.Reason, d.Underlying, d.ExpiryFamily = false, ld.Reason, leg.Underlying, ld.ExpiryFamily
			d.Open = counts[leg.Underlying]
		}
		d.Legs = append(d.Legs, ld)
	}
	return d
}

func unknownUnderlyingReason(leg PostLeg) string {
	what := strings.TrimSpace(leg.Market)
	if what == "" {
		what = "the leg"
	}
	if note := strings.TrimSpace(leg.UnderlyingNote); note != "" {
		return fmt.Sprintf("underlying could not be derived for %q: %s", what, note)
	}
	return fmt.Sprintf("underlying could not be derived for %q: no coin, stock ticker, commodity or index named", what)
}

func familyPart(key string) string {
	if i := strings.LastIndexByte(key, '|'); i >= 0 {
		return key[i+1:]
	}
	return key
}
