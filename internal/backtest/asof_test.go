package backtest

import (
	"strings"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/strategy"
)

func asOfStrategy(t *testing.T) (*strategy.Strategy, time.Time, *Series) {
	t.Helper()
	s := compile(t, strategy.Spec{Name: "asof", PrincipalUSD: 100, Legs: []strategy.LegSpec{{
		Venue: "polymarket", Market: "q", Outcome: "YES",
	}}})
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return s, start, series("yes", "POLYMARKET", start, time.Hour, 0.40, 0.45, 0.50)
}

func TestAsOfRejectsWindowEnd(t *testing.T) {
	s, start, se := asOfStrategy(t)
	asOf := start.Add(2 * time.Hour)
	d := Data{Series: map[string]*Series{"yes": se}}
	p := noCost(start, start.Add(3*time.Hour))
	p.AsOf = asOf
	_, err := Run(s, d, p)
	if err == nil || !strings.Contains(err.Error(), "look_ahead: window end") {
		t.Fatalf("error = %v, want a window-end look-ahead", err)
	}
}

func TestAsOfRejectsSeriesPointAndNamesIt(t *testing.T) {
	s, start, se := asOfStrategy(t)
	// A bar after the cutoff, even though it lies outside the replay window.
	late := start.Add(3 * time.Hour)
	se.T = append(se.T, late.Unix())
	se.Close = append(se.Close, 0.90)
	asOf := start.Add(2 * time.Hour)
	d := Data{Series: map[string]*Series{"yes": se}}
	p := noCost(start, asOf)
	p.AsOf = asOf
	_, err := Run(s, d, p)
	if err == nil || !strings.Contains(err.Error(), "look_ahead: series yes") ||
		!strings.Contains(err.Error(), late.Format(time.RFC3339)) ||
		!strings.Contains(err.Error(), "> as_of "+asOf.Format(time.RFC3339)) {
		t.Fatalf("error = %v, want look_ahead: series yes %s > as_of %s", err, late.Format(time.RFC3339), asOf.Format(time.RFC3339))
	}
}

func TestAsOfRejectsPrintAndFunding(t *testing.T) {
	s, start, se := asOfStrategy(t)
	asOf := start.Add(2 * time.Hour)
	d := Data{Series: map[string]*Series{"yes": se}}
	d.Series["yes"].Prints = []Print{{T: asOf.UnixMilli() + 1, Price: 0.4, Size: 1}}
	p := noCost(start, asOf)
	p.AsOf = asOf
	if _, err := Run(s, d, p); err == nil || !strings.Contains(err.Error(), "look_ahead: print yes") {
		t.Fatalf("print error = %v, want look_ahead: print yes", err)
	}

	fresh := series("yes", "POLYMARKET", start, time.Hour, 0.40, 0.45, 0.50)
	d = Data{Series: map[string]*Series{"yes": fresh}, Funding: map[string][]FundingPoint{"yes": {{T: asOf.Unix() + 1, Rate: 1}}}}
	if _, err := Run(s, d, p); err == nil || !strings.Contains(err.Error(), "look_ahead: funding yes") {
		t.Fatalf("funding error = %v, want look_ahead: funding yes", err)
	}
}

func TestAsOfExplicitRejectsFutureResolution(t *testing.T) {
	s, start, se := asOfStrategy(t)
	asOf := start.Add(2 * time.Hour)
	d := Data{Series: map[string]*Series{"yes": se},
		Meta: map[string]*MarketMeta{"1": {Resolved: true, ResolvedAt: start.Add(24 * time.Hour).Unix(), FinalPrice: map[string]float64{"yes": 1}}}}
	p := noCost(start, asOf)
	p.AsOf = asOf
	if _, err := Run(s, d, p); err == nil || !strings.Contains(err.Error(), "look_ahead: meta 1 resolved_at") {
		t.Fatalf("meta error = %v, want a resolution look-ahead", err)
	}
}

// The legacy zero-AsOf path still ignores a resolution after the window
// (settle only uses ResolvedAt <= bar), so TestRegressionSettleLookahead and
// existing saved runs do not move.
func TestAsOfZeroKeepsLegacySettleBehaviour(t *testing.T) {
	s, start, se := asOfStrategy(t)
	d := Data{Series: map[string]*Series{"yes": se},
		Meta: map[string]*MarketMeta{"1": {Resolved: true, ResolvedAt: start.Add(30 * 24 * time.Hour).Unix(), FinalPrice: map[string]float64{"yes": 1}}}}
	r, err := Run(s, d, noCost(start, start.Add(3*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if r.AsOf != start.Add(3*time.Hour).UTC().Format(time.RFC3339) {
		t.Fatalf("as_of = %q, want the window end", r.AsOf)
	}
	if r.Metrics.FinalEquity >= 200 {
		t.Fatalf("settled at a future resolution: equity %v", r.Metrics.FinalEquity)
	}
}
