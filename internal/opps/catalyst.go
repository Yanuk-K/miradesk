package opps

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Yanuk-K/miradesk/internal/calendar"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// Catalyst is different from the other scanners: it does not ask what
// the price is doing, it asks what is about to happen. A market that resolves
// just after an important scheduled event and has not moved for it is the
// desk's edge in its purest form: news → the market prices it → a rule acts.
// The scanner only flags the setup; the agent judges whether the event moves
// the question with thesis_forecast. There is deliberately no keyword filter:
// matching "CPI" to a market question is a guess dressed as a filter.

const (
	// catalystEventHorizonDays is how far ahead scheduled events count: one
	// week, the window in which a resolution can trade on the print.
	catalystEventHorizonDays = 7
	// catalystMinImportance drops the releases the desk doesn't trade on:
	// importance 1 (retail sales, JOLTS) is not a catalyst, 2 and 3 are.
	catalystMinImportance = 2
	// catalystMaxHoursAfterEvent is the longest gap from the event to the
	// market's resolution; beyond 72 hours the print has time to be absorbed
	// by other news, so the setup is no longer specific to the event.
	catalystMaxHoursAfterEvent = 72.0
	// catalystMinVolumeUSD is the least 24-hour volume a market needs for the
	// quote to be a market rather than a placeholder: $500k.
	catalystMinVolumeUSD = 500_000.0
	// catalystQuietPts is the flatness threshold: 2.0 price points in a week,
	// expressed as a fraction because Change1w is a fraction (0.02 = 2 pts).
	catalystQuietPts = 0.02
	// catalystNamedBoost rewards an event whose detail shares a content word
	// with the question. It boosts a lead; it never filters one.
	catalystNamedBoost = 10.0
	// catalystImportanceStep is the score per importance level above 1:
	// importance 1/2/3 scores 0/20/40.
	catalystImportanceStep = 20.0
	// catalystQuietScore is the score at a dead-flat week, falling linearly
	// to 0 at the catalystQuietPts threshold.
	catalystQuietScore = 30.0
	// catalystProximityScore is the score for an event due now, falling
	// linearly to 0 at the horizon's edge.
	catalystProximityScore = 20.0
	// catalystMinWordLen ignores short words in the named-link matcher;
	// "Fed", "CPI" and "GDP" are acronyms, not question words.
	catalystMinWordLen = 4
	// catalystExternalKinds are the only event kinds a market can be said to
	// be ignoring: a scheduled release the whole market sees coming. The
	// calendar also carries resolutions (a market's own end date), theses
	// (the desk's own tracked deadlines) and funding (every eight hours), and
	// none of them is news -- matching a market to its own deadline is the
	// desk talking to itself. Enforced here as well as at the caller, so a
	// future caller cannot reintroduce it.
	catalystExternalKinds = "|" + calendar.KindMacro + "|" + calendar.KindFOMC + "|" + calendar.KindEarnings + "|"
)

// catalystStopWords are words too common to establish a link between a
// release's "Moves" line and a market question.
var catalystStopWords = map[string]bool{
	"will": true, "would": true, "what": true, "when": true, "which": true,
	"this": true, "that": true, "with": true, "from": true, "have": true,
	"has": true, "does": true, "than": true, "then": true, "there": true,
	"their": true, "into": true, "over": true, "under": true, "above": true,
	"below": true, "more": true, "less": true, "next": true, "week": true,
	"month": true, "year": true, "market": true, "markets": true,
	"price": true, "prices": true, "close": true, "closes": true,
	"before": true, "after": true, "reach": true, "exceed": true,
	"between": true, "moves": true,
}

// Catalyst flags markets that resolve just after a scheduled event without
// having moved for it: the price is not yet pricing the news.
func Catalyst(events []calendar.Event, ms []polymarket.Market, now time.Time) []Opportunity {
	evs := catalystEvents(events, now)
	if len(evs) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []Opportunity
	for i := range ms {
		m := &ms[i]
		if !catalystMarket(m) || seen[m.ID] {
			continue
		}
		// A market already repricing for the event is not a lead.
		if math.Abs(m.Change1w) > catalystQuietPts {
			continue
		}
		end, err := time.Parse(time.RFC3339, m.EndDate)
		if err != nil {
			continue
		}
		// One row per market: the first qualifying event in time order is
		// the nearest one to now, since evs is sorted.
		var ev calendar.Event
		ok := false
		for _, cand := range evs {
			if !end.After(cand.Time) || end.Sub(cand.Time).Hours() > catalystMaxHoursAfterEvent {
				continue
			}
			ev, ok = cand, true
			break
		}
		if !ok {
			continue
		}
		seen[m.ID] = true

		hoursToEvent := ev.Time.Sub(now).Hours()
		hoursToResolution := end.Sub(ev.Time).Hours()
		daysToEvent := round(hoursToEvent/24, 1)
		mid := (m.BestBid + m.BestAsk) / 2
		named := catalystNamed(ev.Detail, m.Question)
		link := "unconfirmed"
		if named {
			link = "named"
		}

		title := fmt.Sprintf("%s in %.1f days, closes %.0fh later: YES %.0f%%, flat for a week",
			ev.Title, hoursToEvent/24, hoursToResolution, mid*100)
		why := fmt.Sprintf("%s is scheduled for %s, %.1f days from now. The market resolves %s, %.0f hours after the event. YES moved %+.1f points in the last week on $%.0f of 24h volume: a scheduled, important event is close and the price has not repriced for it.",
			ev.Title, ev.Time.UTC().Format("2006-01-02 15:04 UTC"), hoursToEvent/24,
			end.UTC().Format("2006-01-02 15:04 UTC"), hoursToResolution, m.Change1w*100, m.Volume24h)
		if !named {
			why += " The event's detail shares no word with the question: the link is structural, unconfirmed."
		}

		o := Opportunity{
			ID: "catalyst:" + m.ID, Kind: KindCatalyst, Venue: "POLYMARKET",
			MarketID: m.ID, EventID: m.EventID, EventTitle: m.EventTitle, URL: m.URL,
			Subject: subjectOf(m.Question+" "+m.EventTitle, m.Tags, ""),
			Title:   title, Why: why,
			Action:   "Research the event's likely outcome with thesis_forecast before the print; if the market is still flat after the release, that is the entry.",
			DaysLeft: daysToEvent, Liquidity: m.Volume24h,
			Details: map[string]any{
				"event":               ev.Title,
				"event_kind":          ev.Kind,
				"event_importance":    ev.Importance,
				"event_time":          ev.Time.UTC().Format(time.RFC3339),
				"hours_to_event":      round(hoursToEvent, 1),
				"hours_to_resolution": round(hoursToResolution, 1),
				"change_1w":           m.Change1w,
				"yes_price":           round(mid, 4),
				"volume_24h":          m.Volume24h,
				"link":                link,
			},
		}
		o.Score = round(catalystScore(ev.Importance, m.Change1w, hoursToEvent, named), 1)
		out = append(out, o)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// catalystEvents keeps the future, important events inside the horizon and
// orders them by time, so the first match for a market is the nearest one.
func catalystEvents(events []calendar.Event, now time.Time) []calendar.Event {
	horizon := now.Add(catalystEventHorizonDays * 24 * time.Hour)
	var out []calendar.Event
	for _, ev := range events {
		if !strings.Contains(catalystExternalKinds, "|"+ev.Kind+"|") {
			continue
		}
		if !ev.Time.After(now) || ev.Time.After(horizon) || ev.Importance < catalystMinImportance {
			continue
		}
		out = append(out, ev)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	return out
}

// catalystMarket requires an open, liquid, two-sided market whose EndDate the
// caller can parse.
func catalystMarket(m *polymarket.Market) bool {
	return m.Active && !m.Closed && m.Volume24h >= catalystMinVolumeUSD &&
		m.BestAsk > 0 && m.BestBid > 0 && m.EndDate != ""
}

// catalystScore is the 0–100 rank: importance 1/2/3 → 0/20/40, quietness
// 30 at flat down to 0 at 2 points, proximity 20 at the event down to 0 at
// seven days, plus 10 when the event's detail names a word in the question.
// Every component is monotonic: more important, quieter and nearer never
// scores lower.
func catalystScore(importance int, change1w, hoursToEvent float64, named bool) float64 {
	score := float64(importance-1) * catalystImportanceStep
	score += catalystQuietScore * (1 - clamp(math.Abs(change1w)/catalystQuietPts, 0, 1))
	score += catalystProximityScore * (1 - clamp(hoursToEvent/(catalystEventHorizonDays*24), 0, 1))
	if named {
		score += catalystNamedBoost
	}
	return clamp(score, 0, 100)
}

// catalystNamed reports whether the release's "Moves" line shares a content
// word with the question. It is a trivial token match, not a relevance test.
func catalystNamed(detail, question string) bool {
	words := catalystWords(detail)
	for w := range catalystWords(question) {
		if words[w] {
			return true
		}
	}
	return false
}

// catalystWords lowercases and splits on non-letters, dropping short words
// and the stoplist.
func catalystWords(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) }) {
		if utf8.RuneCountInString(w) < catalystMinWordLen || catalystStopWords[w] {
			continue
		}
		out[w] = true
	}
	return out
}
