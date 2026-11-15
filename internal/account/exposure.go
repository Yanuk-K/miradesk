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
	for _, layout := range []string{time.RFC3339, time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// PostLeg is one BUY leg a caller is about to post. Market is only for the
// reason line; Underlying and EndDate drive the rule. UnderlyingNote carries
// the derivation failure so the refusal can say what could not be classified.
type PostLeg struct {
	Market         string `json:"market,omitempty"`
	Venue          string `json:"venue,omitempty"`
	Underlying     string `json:"underlying,omitempty"`
	UnderlyingNote string `json:"underlying_note,omitempty"`
	EndDate        string `json:"end_date,omitempty"`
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

// CheckPost applies both desk rules to every leg of a would-be post, against
// the open book and against the post's own earlier legs:
//
//   - at most MaxOpenPerUnderlying open legs per underlying;
//   - never two legs of the same expiry family (same underlying + resolution
//     week), the shape that produced five BTC NOs in one night;
//   - an unclassifiable underlying is refused with its reason, never counted
//     as unique.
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

	for _, leg := range legs {
		ld := PostLegDecision{Market: leg.Market, Underlying: leg.Underlying, Allowed: true}
		ld.ExpiryFamily = ExpiryFamily(leg.Underlying, leg.EndDate)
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
		} else if d.Allowed {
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
