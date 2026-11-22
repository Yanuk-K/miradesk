package opps

import (
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/links"
	"github.com/Yanuk-K/miradesk/internal/venues/kalshi"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

func pmMarket(id string, bid, ask float64) *polymarket.Market {
	return &polymarket.Market{ID: id, Question: "Q" + id, Outcomes: []string{"Yes", "No"}, TokenIDs: []string{id + "y", id + "n"}, BestBid: bid, BestAsk: ask,
		EndDate: "2026-12-31T00:00:00Z", Liquidity: 50000}
}

func TestCrossVenueSameQuestion(t *testing.T) {
	now := time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC)
	p := CrossPair{PM: pmMarket("1", 0.40, 0.42), Event: &polymarket.Event{ID: "e"}, K: kalshi.Market{Ticker: "K1", YesBid: 0.50, YesAsk: 0.52, OpenInterest: 10000}}
	lb := links.Label{Relation: links.Same, Confidence: 0.9}
	o := CrossVenue(p, lb, 0.40, 0.42, 0.02, now)
	if o == nil || o.Legs[0].Outcome != "Yes" {
		t.Fatalf("want a YES lead, got %+v", o)
	}
	// 0.50 − 0.42×1.02 = 0.0716
	if d := o.Edge - 0.0716; d > 1e-4 || d < -1e-4 {
		t.Fatalf("edge = %v", o.Edge)
	}
	// Opposite: Kalshi YES 0.50 means this market's YES is ~0.50 too → NO side here.
	p.K = kalshi.Market{Ticker: "K2", YesBid: 0.30, YesAsk: 0.32, OpenInterest: 10000} // our YES ≈ 0.68–0.70
	if o := CrossVenue(p, links.Label{Relation: links.Opposite, Confidence: 0.9}, 0.40, 0.42, 0.02, now); o == nil || o.Legs[0].Outcome != "Yes" {
		t.Fatalf("opposite: want YES (cheap vs 0.68), got %+v", o)
	}
	if CrossVenue(p, links.Label{Relation: links.Same, Confidence: 0.5}, 0.40, 0.42, 0.02, now) != nil {
		t.Fatal("low-confidence labels must not produce leads")
	}
	if CrossVenue(p, links.Label{Relation: links.Unrelated, Confidence: 1}, 0.40, 0.42, 0.02, now) != nil {
		t.Fatal("unrelated pairs must not produce leads")
	}
}

func TestCrossVenueImplicationBounds(t *testing.T) {
	now := time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC)
	// PM ⇒ Kalshi, so P(PM) ≤ Kalshi ask 0.30; PM YES bid 0.45 is too high → buy PM NO.
	p := CrossPair{PM: pmMarket("1", 0.45, 0.47), Event: &polymarket.Event{ID: "e"}, K: kalshi.Market{Ticker: "K", YesBid: 0.28, YesAsk: 0.30, OpenInterest: 5000}}
	o := CrossVenue(p, links.Label{Relation: links.AImpliesB, Confidence: 0.9}, 0.45, 0.47, 0.02, now)
	if o == nil || o.Legs[0].Outcome != "No" {
		t.Fatalf("want NO lead, got %+v", o)
	}
	if o := CrossVenue(p, links.Label{Relation: links.BImpliesA, Confidence: 0.9}, 0.45, 0.47, 0.02, now); o != nil {
		t.Fatalf("Kalshi ⇒ PM is consistent here (0.28 ≤ 0.45), got %+v", o)
	}
}

func TestLogicalArbImplication(t *testing.T) {
	now := time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC)
	A, B := pmMarket("a", 0.60, 0.62), pmMarket("b", 0.48, 0.50) // A ⇒ B but A priced higher
	p := PMPair{A: A, B: B, EA: &polymarket.Event{ID: "ea", Title: "A"}, EB: &polymarket.Event{ID: "eb", Title: "B"}}
	o := LogicalArb(p, links.Label{Relation: links.AImpliesB, Confidence: 0.95}, 0.01, now)
	if o == nil || len(o.Legs) != 2 {
		t.Fatalf("want a 2-leg basket, got %+v", o)
	}
	// YES B 0.50 (fee 3.6%) + NO A 0.40 (fee 4.3%) = 0.9352, edge 0.0648
	if d := o.Edge - 0.0648; d > 1e-3 || d < -1e-3 {
		t.Fatalf("edge = %v", o.Edge)
	}
	if o.Spec == nil {
		t.Fatal("arbitrage needs a basket spec")
	}
	if LogicalArb(p, links.Label{Relation: links.BImpliesA, Confidence: 0.95}, 0.01, now) != nil {
		t.Fatal("B ⇒ A holds at these prices; no basket")
	}
	// Exclusive: NO A 0.40 + NO B 0.52 = 0.92 < 1.
	if o := LogicalArb(p, links.Label{Relation: links.Exclusive, Confidence: 0.9}, 0.01, now); o == nil {
		t.Fatal("exclusive pair priced above 1 should be a basket")
	}
}

func TestMergeKalshiFreshKeepsEventFlags(t *testing.T) {
	fresh := kalshi.Market{Ticker: "KX-1", YesBid: 0.4, YesAsk: 0.5}
	crawl := kalshi.Market{Ticker: "KX-1", EventTicker: "EV", SeriesTicker: "SER", EventTitle: "Event", Category: "Politics", Exclusive: true}
	got := mergeKalshiFresh(fresh, crawl)
	if !got.Exclusive || got.EventTicker != "EV" || got.SeriesTicker != "SER" || got.EventTitle != "Event" || got.Category != "Politics" {
		t.Fatalf("merged = %+v", got)
	}
	if got.YesBid != 0.4 || got.YesAsk != 0.5 {
		t.Fatalf("fresh quotes lost: %+v", got)
	}
}
