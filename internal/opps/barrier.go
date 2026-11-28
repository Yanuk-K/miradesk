package opps

import (
	"math"
	"strings"
	"time"
)

// Vol sources for a barrier probability. A touch market ("hits", "reaches",
// "dips to") settles on an intrabar wick, so its sigma comes from ATR over
// the remaining days. A market that settles on the closing or settlement
// price keeps close-to-close realized vol: the closing print is a close, not
// a wick.
const (
	VolSourceATR   = "atr"
	VolSourceClose = "close"
)

// BarrierResult is one deterministic price probability with the volatility
// input that produced it, so a later reader can tell ATR from close vol.
type BarrierResult struct {
	P         float64 `json:"p"`
	Kind      string  `json:"kind"` // above | below | touch_up | touch_down
	Strike    float64 `json:"strike"`
	Vol       float64 `json:"vol"`        // annualized sigma actually used
	VolSource string  `json:"vol_source"` // atr | close
	VolNote   string  `json:"vol_note,omitempty"`
	ATRPerDay float64 `json:"atr_pct_per_day,omitempty"`
	Years     float64 `json:"years"`
}

// IsTouchKind reports whether a price question needs an intrabar wick.
func IsTouchKind(kind string) bool { return kind == "touch_up" || kind == "touch_down" }

// BarrierKind classifies a question's barrier shape from its wording alone:
// touch_up/touch_down for an intrabar wick, above/below for a settlement
// price, and "" when the wording names neither. It needs no spot or strike, so
// a post policy can decide whether a leg is a touch before it has a price. The
// direction of an ambiguous "hit $X" is resolved as an upward touch; callers
// that only need IsTouchKind care that it is a touch at all.
func BarrierKind(question string) string {
	q := strings.ToLower(question)
	strike, sign, _ := parseStrike(q)
	return barrierKind(q, 0, strike, sign)
}

// BarrierProb prices a threshold question. closeVol is the 30-day annualized
// realized volatility. atrDaily is the ATR as a fraction of spot per day
// (0.0416 = 4.16%/day), computed from daily bars.
//
// A touch market's sigma is atrDaily × √days, which is the same √t
// convention the model already uses (vol × √years in Prob). A settlement
// market always uses closeVol. When a touch market has no ATR, it falls back
// to closeVol and says so in VolSource/VolNote rather than silently changing
// the input.
func BarrierProb(question string, spot, closeVol, atrDaily float64, endDate, now time.Time) (BarrierResult, bool) {
	var r BarrierResult
	if spot <= 0 {
		return r, false
	}
	years := yearsUntil(endDate, now)
	if years < 1.0/(24*365) || years > 1.2 {
		return r, false
	}
	q := strings.ToLower(question)
	strike, sign, ok := parseStrike(q)
	if !ok || strike < spot/5 || strike > spot*5 { // not a price of this coin
		return r, false
	}
	kind := barrierKind(q, spot, strike, sign)
	if kind == "" {
		return r, false
	}
	r.Kind, r.Strike, r.Years = kind, strike, years

	if IsTouchKind(kind) && atrDaily > 0 {
		// Per-day ATR → sigma over the horizon: σ_h = ATR/day × √days.
		// The model takes an annualized vol and multiplies by √years, so
		// translate once here: ATR/day × √365 is the same number.
		r.Vol = atrDaily * math.Sqrt(365)
		r.VolSource = VolSourceATR
	} else {
		if closeVol <= 0 {
			return r, false
		}
		r.Vol = closeVol
		r.VolSource = VolSourceClose
		if IsTouchKind(kind) {
			r.VolNote = "ATR unavailable; fell back to close-to-close volatility"
		}
	}
	if atrDaily > 0 {
		r.ATRPerDay = atrDaily
	}
	p := Prob(kind, spot, strike, r.Vol, years)
	if math.IsNaN(p) {
		return BarrierResult{}, false
	}
	r.P = p
	return r, true
}

// barrierKind classifies a threshold question. Touch verbs lead: "dip to" is
// a touch even though "to" is not a settlement word.
func barrierKind(q string, spot, strike float64, sign string) string {
	down, up := sign == "↓" || strings.Contains(q, "↓"), sign == "↑" || strings.Contains(q, "↑")
	switch {
	case up || down || hasWord(q, "hit", "reach", "dip", "touch", "touches"):
		if down || hasWord(q, "dip", "touch", "touches") || (!up && strike < spot) {
			return "touch_down"
		}
		return "touch_up"
	case hasWord(q, "above", "over"):
		return "above"
	case hasWord(q, "below", "under"):
		return "below"
	case sign == ">" || sign == "≥":
		return "above"
	case sign == "<" || sign == "≤":
		return "below"
	}
	return ""
}

// DetProb parses a threshold question and returns the barrier probability at
// realized vol. ok=false when the question is not a price-threshold question.
// It is the close-vol entry point; BarrierProb is the one that also accepts
// ATR and records its source.
func DetProb(question string, spot, vol float64, endDate, now time.Time) (p float64, kind string, strike float64, ok bool) {
	r, ok := BarrierProb(question, spot, vol, 0, endDate, now)
	if !ok {
		return 0, "", 0, false
	}
	return r.P, r.Kind, r.Strike, true
}
