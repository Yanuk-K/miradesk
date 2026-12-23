package edge

import (
	"context"
	"fmt"
	"time"

	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// FixtureMarket is one synthetic binary rung in an offline fixture ladder.
type FixtureMarket struct {
	ID          string
	Label       string
	Outcome     string // market question/outcome description
	YesToken    string
	NoToken     string
	YesAsk      float64
	NoAsk       float64
	Depth       float64
	FeeRate     float64
	FeeExponent float64
	Closed      bool
	UMA         string
	FeeUnknown  bool
}

// FixtureEvent builds a polymarket.Event from synthetic rungs.
func FixtureEvent(eventID, title string, negRisk, augmented bool, end time.Time, rungs []FixtureMarket) polymarket.Event {
	ev := polymarket.Event{ID: eventID, Title: title, Slug: "fixture-" + eventID, EndDate: end.UTC().Format(time.RFC3339),
		NegRisk: negRisk, Augmented: augmented, Tags: []string{"cpi", "economy", "macro-indicators"},
		Series: []string{"fixture-cpi"}, URL: "https://polymarket.com/event/fixture-" + eventID}
	for _, r := range rungs {
		q := r.Outcome
		if q == "" {
			q = title + " " + r.Label
		}
		fk := !r.FeeUnknown
		ev.Markets = append(ev.Markets, polymarket.Market{
			ID: r.ID, Question: q, GroupItem: r.Label,
			Outcomes: []string{"Yes", "No"}, TokenIDs: []string{r.YesToken, r.NoToken},
			Prices: []float64{0.5, 0.5}, Active: true, Closed: r.Closed, NegRisk: true,
			EndDate: end.UTC().Format(time.RFC3339), UMAStatus: r.UMA,
			FeeRate: r.FeeRate, FeeExponent: r.FeeExponent, FeeKnown: fk,
		})
	}
	return ev
}

// FixtureBooks builds full ask books for the fixture's token ids: each leg gets
// a single clean top-of-book level of Depth shares.
func FixtureBooks(rungs []FixtureMarket) map[string][]polymarket.Level {
	books := map[string][]polymarket.Level{}
	for _, r := range rungs {
		depth := r.Depth
		if depth <= 0 {
			depth = 500
		}
		if r.YesToken != "" {
			books[r.YesToken] = []polymarket.Level{{Price: r.YesAsk, Size: depth}}
		}
		if r.NoToken != "" {
			books[r.NoToken] = []polymarket.Level{{Price: r.NoAsk, Size: depth}}
		}
	}
	return books
}

// MapBook adapts a fixture token->ask levels map to a BookFunc.
func MapBook(books map[string][]polymarket.Level) BookFunc {
	return func(_ context.Context, tokenID string) ([]polymarket.Level, error) {
		ls, ok := books[tokenID]
		if !ok {
			return nil, fmt.Errorf("fixture has no book for token %s", tokenID)
		}
		return ls, nil
	}
}

// OfflineFixture is the deterministic 6-rung CPI ladder used by `edge smoke`
// and tests: YES asks sum to $0.88 (gross edge 12%), NO asks sum above $5
// (no NO edge), fees 0.01 × p(1−p) + 0.1% builder.
func OfflineFixture(now time.Time) ([]polymarket.Event, map[string][]polymarket.Level) {
	end := now.Add(30 * 24 * time.Hour)
	rungs := []FixtureMarket{
		{ID: "1001", Label: "≤2.7%", Outcome: "Will US CPI YoY be 2.7% or less?", YesToken: "y1001", NoToken: "n1001", YesAsk: 0.05, NoAsk: 0.85, Depth: 500, FeeRate: 0.01, FeeExponent: 1},
		{ID: "1002", Label: "2.8%", Outcome: "Will US CPI YoY be 2.8%?", YesToken: "y1002", NoToken: "n1002", YesAsk: 0.08, NoAsk: 0.85, Depth: 500, FeeRate: 0.01, FeeExponent: 1},
		{ID: "1003", Label: "2.9%", Outcome: "Will US CPI YoY be 2.9%?", YesToken: "y1003", NoToken: "n1003", YesAsk: 0.12, NoAsk: 0.85, Depth: 500, FeeRate: 0.01, FeeExponent: 1},
		{ID: "1004", Label: "3.0%", Outcome: "Will US CPI YoY be 3.0%?", YesToken: "y1004", NoToken: "n1004", YesAsk: 0.16, NoAsk: 0.85, Depth: 500, FeeRate: 0.01, FeeExponent: 1},
		{ID: "1005", Label: "3.1%", Outcome: "Will US CPI YoY be 3.1%?", YesToken: "y1005", NoToken: "n1005", YesAsk: 0.22, NoAsk: 0.85, Depth: 500, FeeRate: 0.01, FeeExponent: 1},
		{ID: "1006", Label: "≥3.2%", Outcome: "Will US CPI YoY be 3.2% or higher?", YesToken: "y1006", NoToken: "n1006", YesAsk: 0.25, NoAsk: 0.85, Depth: 500, FeeRate: 0.01, FeeExponent: 1},
	}
	ev := FixtureEvent("900001", "US CPI YoY - Fixture Ladder", true, false, end, rungs)
	return []polymarket.Event{ev}, FixtureBooks(rungs)
}
