package agent

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/account"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/thesis"
)

// The gate's deadlock is that strategy_runs only grows when runs are posted.
// Resolved theses are measured at zero capital, so they must feed the class
// count and the skill score even when nothing has been posted.
func TestClassCalibrationIncludesResolvedTheses(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().UTC()
	th := &thesis.Thesis{
		Status: thesis.StatusResolved, MarketID: "m1", Question: "Will ETH dip to $3,000 by Friday?",
		Side: "YES", Outcomes: []string{"Yes", "No"}, TokenIDs: []string{"yes", "no"},
		EndDate:    now.Add(5 * 24 * time.Hour).Format(time.RFC3339),
		ForecastAt: now.Add(-24 * time.Hour).Format("2006-01-02 15:04"),
		PBlind:     0.30, PMarket: 0.25, PBlend: 0.30, AskYes: 0.25, AskNo: 0.75, BarrierKind: "touch_down",
		Scores: &thesis.Scores{Outcome: 1, BrierMarket: 0.25, BrierBlend: 0.20},
	}
	if err := (&thesis.Repo{Store: st}).Save(ctx, th); err != nil {
		t.Fatal(err)
	}

	a := New(Deps{Store: st})
	cal := classCalibration(&Call{Ctx: ctx, Run: &Run{A: a}})
	got := cal[account.ClassPolymarketShortTouchLongshot]
	if got.Resolved != 1 || got.Skill != 0.05 {
		t.Fatalf("thesis calibration = %+v, want one resolved leg at +0.05", got)
	}

	leg := account.PostLeg{
		Market: "Will ETH dip to $3,000 by Friday?", MarketID: "m1", EventID: "e1", Venue: "polymarket",
		Outcome: "YES", TokenID: "yes", Outcomes: []string{"Yes", "No"}, TokenIDs: []string{"yes", "no"},
		Prices: []float64{0.25, 0.75}, EndDate: now.Add(5 * 24 * time.Hour).Format(time.RFC3339), IsTouch: true,
	}
	d := account.CheckPolicy([]account.PostLeg{leg}, cal, now)
	if d.Allowed || !strings.Contains(d.Reason, "1 of 20 resolved legs") {
		t.Fatalf("one resolved thesis must still keep the class paused: %+v", d)
	}
}

// A binary market's outcomes need not be "Yes"/"No". The thesis Side is still
// YES/NO, so the book is indexed 0/1 and the sample uses the market's own
// label; otherwise an "Up"/"Down" longshot would be dropped from the class
// count and would not dedupe against a run leg.
func TestThesisSampleUsesOutcomeIndexAndLabel(t *testing.T) {
	now := time.Now().UTC()
	th := &thesis.Thesis{
		MarketID: "m2", Question: "Will ETH close below $3,000?", Side: "NO",
		Outcomes: []string{"Up", "Down"}, TokenIDs: []string{"up-token", "down-token"},
		EndDate: now.Add(5 * 24 * time.Hour).Format(time.RFC3339), ForecastAt: now.Add(-time.Hour).Format("2006-01-02 15:04"),
		PMarket: 0.25, AskNo: 0.20,
		Scores: &thesis.Scores{Outcome: 1, BrierMarket: 0.36, BrierBlend: 0.25},
	}
	s, ok := thesisSample(th)
	if !ok {
		t.Fatal("binary thesis should produce a calibration sample")
	}
	if s.Outcome != "Down" {
		t.Fatalf("outcome = %q, want the market's NO label %q", s.Outcome, "Down")
	}
	if s.Class != account.ClassPolymarketShortTouchLongshot {
		t.Fatalf("class = %q, want the paused class for a 20c NO", s.Class)
	}
	if math.Abs((s.BrierMarket-s.BrierBlend)-0.11) > 1e-9 {
		t.Fatalf("brier pair = %v-%v, want +0.11", s.BrierMarket, s.BrierBlend)
	}
}
