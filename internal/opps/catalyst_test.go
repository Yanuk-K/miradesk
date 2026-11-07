package opps

import (
	"math"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/calendar"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

var catNow = time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)

func catEvent(title string, at time.Time, importance int) calendar.Event {
	return calendar.Event{Time: at, Kind: calendar.KindMacro, Title: title, Importance: importance,
		Detail: "Moves: Fed and inflation markets, crypto, stocks"}
}

func catMarket(id, question, end string) polymarket.Market {
	return polymarket.Market{
		ID: id, Question: question, EventID: "ev-" + id, EventTitle: "CPI event",
		Active: true, Volume24h: 800_000, BestBid: 0.31, BestAsk: 0.33,
		Change1w: 0, EndDate: end, URL: "https://polymarket.com/event/" + id,
	}
}

func catDetails(o Opportunity, key string) any { return o.Details[key] }

func TestCatalyst(t *testing.T) {
	ev := catEvent("CPI", catNow.Add(50*time.Hour), 3) // Nov 8 14:00 UTC
	market := catMarket("m1", "Will inflation stay above 3% in November?", "2026-11-08T23:00:00Z")

	tests := []struct {
		name   string
		events []calendar.Event
		ms     []polymarket.Market
		want   int
		check  func(t *testing.T, got []Opportunity)
	}{
		{
			name: "quiet market closing 9h after CPI", events: []calendar.Event{ev}, ms: []polymarket.Market{market}, want: 1,
			check: func(t *testing.T, got []Opportunity) {
				o := got[0]
				if o.ID != "catalyst:m1" || o.Kind != KindCatalyst || o.Venue != "POLYMARKET" || o.MarketID != "m1" || o.EventID != "ev-m1" {
					t.Errorf("identity: %+v", o)
				}
				if math.Abs(o.DaysLeft-2.1) > 1e-9 {
					t.Errorf("DaysLeft = %v, want 2.1", o.DaysLeft)
				}
				want := map[string]any{
					"event": "CPI", "event_kind": calendar.KindMacro, "event_importance": 3,
					"event_time": "2026-11-08T14:00:00Z", "hours_to_event": 50.0, "hours_to_resolution": 9.0,
					"change_1w": 0.0, "yes_price": 0.32, "volume_24h": 800_000.0, "link": "named",
				}
				for k, v := range want {
					if catDetails(o, k) != v {
						t.Errorf("Details[%q] = %#v, want %#v", k, catDetails(o, k), v)
					}
				}
				if len(o.Details) != len(want) {
					t.Errorf("Details has %d keys, want %d: %v", len(o.Details), len(want), o.Details)
				}
				if o.Title != "CPI in 2.1 days, closes 9h later: YES 32%, flat for a week" {
					t.Errorf("Title = %q", o.Title)
				}
				if o.Action == "" || o.Why == "" {
					t.Error("Why/Action empty")
				}
			},
		},
		{
			name: "already moved 6 points in a week", events: []calendar.Event{ev},
			ms: func() []polymarket.Market {
				m := market
				m.Change1w = -0.06
				return []polymarket.Market{m}
			}(), want: 0,
		},
		{
			name: "closes 4 days after the event", events: []calendar.Event{ev},
			ms: func() []polymarket.Market {
				m := market
				m.EndDate = "2026-11-12T15:00:00Z" // 96h later
				return []polymarket.Market{m}
			}(), want: 0,
		},
		{
			name: "closes before the event", events: []calendar.Event{ev},
			ms: func() []polymarket.Market {
				m := market
				m.EndDate = "2026-11-08T14:00:00Z"
				return []polymarket.Market{m}
			}(), want: 0,
		},
		{
			name: "thin volume", events: []calendar.Event{ev},
			ms: func() []polymarket.Market {
				m := market
				m.Volume24h = 499_999
				return []polymarket.Market{m}
			}(), want: 0,
		},
		{
			name: "importance 1 is not a catalyst", events: []calendar.Event{catEvent("Retail sales", catNow.Add(50*time.Hour), 1)},
			ms: []polymarket.Market{market}, want: 0,
		},
		{
			name: "two events in the window emit one row, the nearer one",
			events: []calendar.Event{
				catEvent("Second release", catNow.Add(58*time.Hour), 3),
				catEvent("First release", catNow.Add(48*time.Hour), 3),
			},
			ms: func() []polymarket.Market {
				m := market
				m.EndDate = "2026-11-09T12:00:00Z" // 3 days out, after both
				return []polymarket.Market{m}
			}(), want: 1,
			check: func(t *testing.T, got []Opportunity) {
				if got[0].Details["event"] != "First release" {
					t.Errorf("matched %v, want the nearer event", got[0].Details["event"])
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Catalyst(tc.events, tc.ms, catNow)
			if len(got) != tc.want {
				t.Fatalf("got %d opportunities, want %d: %+v", len(got), tc.want, got)
			}
			if tc.check != nil {
				tc.check(t, got)
			}
		})
	}
}

func TestCatalystNamedLinkScoresHigher(t *testing.T) {
	ev := catEvent("CPI", catNow.Add(50*time.Hour), 3)
	named := catMarket("named", "Will inflation stay above 3%?", "2026-11-09T00:00:00Z")
	unconfirmed := catMarket("unconfirmed", "Will Bitcoin close above $100k?", "2026-11-09T00:00:00Z")
	got := Catalyst([]calendar.Event{ev}, []polymarket.Market{named, unconfirmed}, catNow)
	if len(got) != 2 {
		t.Fatalf("got %d opportunities, want 2", len(got))
	}
	byID := map[string]Opportunity{}
	for _, o := range got {
		byID[o.MarketID] = o
	}
	n, u := byID["named"], byID["unconfirmed"]
	if n.Details["link"] != "named" || u.Details["link"] != "unconfirmed" {
		t.Fatalf("links = %v / %v", n.Details["link"], u.Details["link"])
	}
	if diff := n.Score - u.Score; math.Abs(diff-catalystNamedBoost) > 1e-9 {
		t.Errorf("named score %.1f - unconfirmed %.1f = %.1f, want %.1f", n.Score, u.Score, diff, catalystNamedBoost)
	}
}

func TestCatalystScoresMonotone(t *testing.T) {
	same := catMarket("m", "Will inflation stay above 3%?", "2026-11-09T12:00:00Z")
	scoreFor := func(ev calendar.Event) float64 {
		got := Catalyst([]calendar.Event{ev}, []polymarket.Market{same}, catNow)
		if len(got) != 1 {
			t.Fatalf("got %d opportunities, want 1", len(got))
		}
		if got[0].Score < 0 || got[0].Score > 100 {
			t.Fatalf("score %.1f out of range", got[0].Score)
		}
		return got[0].Score
	}

	// Importance: 2 → 3 adds one full importance step.
	if lo, hi := scoreFor(catEvent("event", catNow.Add(24*time.Hour), 2)), scoreFor(catEvent("event", catNow.Add(24*time.Hour), 3)); hi <= lo {
		t.Errorf("importance 3 score %.1f is not above importance 2 %.1f", hi, lo)
	}

	// Quietness: the flatter the week, the higher the score.
	quiet := same
	quietScores := []float64{}
	for _, ch := range []float64{0, 0.005, 0.01, 0.015, catalystQuietPts} {
		quiet.Change1w = ch
		got := Catalyst([]calendar.Event{catEvent("event", catNow.Add(24*time.Hour), 3)}, []polymarket.Market{quiet}, catNow)
		if len(got) != 1 {
			t.Fatalf("change %.3f: got %d opportunities", ch, len(got))
		}
		quietScores = append(quietScores, got[0].Score)
	}
	for i := 1; i < len(quietScores); i++ {
		if quietScores[i] > quietScores[i-1] {
			t.Errorf("quietness not monotone at %d: %.1f after %.1f", i, quietScores[i], quietScores[i-1])
		}
	}
	if quietScores[len(quietScores)-1] != quietScores[0]-catalystQuietScore {
		t.Errorf("quietness spread = %.1f, want %.1f", quietScores[0]-quietScores[len(quietScores)-1], catalystQuietScore)
	}

	// Proximity: the nearer event scores higher.
	near := catEvent("near", catNow.Add(24*time.Hour), 3)
	far := catEvent("far", catNow.Add(5*24*time.Hour), 3)
	nearM, farM := same, same
	nearM.EndDate = near.Time.Add(9 * time.Hour).Format(time.RFC3339)
	farM.EndDate = far.Time.Add(9 * time.Hour).Format(time.RFC3339)
	gotNear := Catalyst([]calendar.Event{near}, []polymarket.Market{nearM}, catNow)
	gotFar := Catalyst([]calendar.Event{far}, []polymarket.Market{farM}, catNow)
	if len(gotNear) != 1 || len(gotFar) != 1 {
		t.Fatalf("proximity rows: near %d, far %d", len(gotNear), len(gotFar))
	}
	if gotNear[0].Score <= gotFar[0].Score {
		t.Errorf("near score %.1f is not above far %.1f", gotNear[0].Score, gotFar[0].Score)
	}
}

// TestCatalystIgnoresDeskInternalEvents pins the pool the kind may draw from:
// the calendar also carries a thesis's own deadline and a market's own
// resolution, and matching a market to its own deadline put "Deadline: ...
// blockade" at the top of the first live scan. That is the desk talking to
// itself, not news.
func TestCatalystIgnoresDeskInternalEvents(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	m := catMarket("6753556", "Will the naval blockade end by November 15?", now.Add(48*time.Hour).Format(time.RFC3339))
	for _, kind := range []string{calendar.KindThesis, calendar.KindResolution, calendar.KindFunding, "deadline"} {
		ev := calendar.Event{Time: now.Add(24 * time.Hour), Kind: kind, Title: "Deadline: blockade", Importance: 3, Detail: "Invalidates: the blockade ends"}
		if got := Catalyst([]calendar.Event{ev}, []polymarket.Market{m}, now); len(got) != 0 {
			t.Errorf("kind %q produced %d leads, want 0", kind, len(got))
		}
	}
	// And a real release still works with the same market: the guard must not
	// have quietly disabled the scanner.
	ev := calendar.Event{Time: now.Add(24 * time.Hour), Kind: calendar.KindMacro, Title: "CPI", Importance: 3, Detail: "Moves: Fed and inflation markets"}
	if got := Catalyst([]calendar.Event{ev}, []polymarket.Market{m}, now); len(got) != 1 {
		t.Errorf("macro release produced %d leads, want 1", len(got))
	}
}
