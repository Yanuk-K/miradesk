package backtest

import (
	"fmt"
	"sort"
	"time"
)

// LookAheadError is the single spelling of a point-in-time violation. It
// names the offending data and timestamp instead of silently truncating, so
// a result cannot be mistaken for one that respected the cutoff.
func LookAheadError(what string, when, asOf time.Time) error {
	return fmt.Errorf("look_ahead: %s %s > as_of %s",
		what, when.UTC().Format(time.RFC3339Nano), asOf.UTC().Format(time.RFC3339))
}

// ValidateDataAsOf rejects any bar, print or funding point dated after asOf.
// It is the engine-side guard for callers that construct Data directly; the
// loaders apply the same rule before returning data.
func ValidateDataAsOf(d Data, asOf time.Time) error {
	if asOf.IsZero() {
		return nil
	}
	sec, ms := asOf.Unix(), asOf.UnixMilli()
	tokens := make([]string, 0, len(d.Series))
	for tok := range d.Series {
		tokens = append(tokens, tok)
	}
	sort.Strings(tokens)
	for _, tok := range tokens {
		se := d.Series[tok]
		if se == nil {
			continue
		}
		for _, t := range se.T {
			if t > sec {
				return LookAheadError("series "+tok, time.Unix(t, 0), asOf)
			}
		}
		for _, pr := range se.Prints {
			if pr.T > ms {
				return LookAheadError("print "+tok, time.UnixMilli(pr.T), asOf)
			}
		}
	}
	ftokens := make([]string, 0, len(d.Funding))
	for tok := range d.Funding {
		ftokens = append(ftokens, tok)
	}
	sort.Strings(ftokens)
	for _, tok := range ftokens {
		for _, f := range d.Funding[tok] {
			if f.T > sec {
				return LookAheadError("funding "+tok, time.Unix(f.T, 0), asOf)
			}
		}
	}
	return nil
}
