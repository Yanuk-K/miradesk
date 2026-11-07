package opps

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// newsEvent builds a board of n eligible markets in one category, with market
// i's 24h volume at vol+i so the per-category order is unambiguous.
func newsEvent(prefix, title, tag string, n int, vol float64) polymarket.Event {
	e := polymarket.Event{ID: "ev-" + prefix, Title: title, Tags: []string{tag}}
	for i := range n {
		m := mkt(fmt.Sprintf("%s-%02d", prefix, i), fmt.Sprintf("%s market %d?", prefix, i), "", 0.40, 0.42, end)
		m.Volume24h = vol + float64(i)
		e.Markets = append(e.Markets, m)
	}
	return e
}

func newsIDs(ms []polymarket.Market) []string {
	ids := make([]string, len(ms))
	for i := range ms {
		ids[i] = ms[i].ID
	}
	return ids
}

func TestNewsCandidatesCoversThinCategory(t *testing.T) {
	// One subject has twenty high-volume markets, another two low-volume
	// ones. Both subjects must reach the sweep: volume alone would have
	// spent every slot on politics and missed culture entirely.
	board := []polymarket.Event{
		newsEvent("pol", "Will the election happen?", "politics", 20, 1_000_000),
		newsEvent("cul", "Which movie wins?", "pop-culture", 2, 1),
	}
	ms := NewsCandidates(board, now, nil, 0)
	if len(ms) != newsPerCategory+2 {
		t.Fatalf("want %d markets (%d politics + 2 culture), got %d: %v", newsPerCategory+2, newsPerCategory, len(ms), newsIDs(ms))
	}
	var pol, cul int
	for _, m := range ms {
		switch {
		case strings.HasPrefix(m.ID, "pol-"):
			pol++
		case strings.HasPrefix(m.ID, "cul-"):
			cul++
		}
	}
	if pol != newsPerCategory || cul != 2 {
		t.Fatalf("want %d politics and 2 culture, got %d and %d: %v", newsPerCategory, pol, cul, newsIDs(ms))
	}
	// Culture's two markets are present even though twenty politics markets
	// outrank them on volume.
	got := map[string]bool{}
	for _, m := range ms {
		got[m.ID] = true
	}
	for _, id := range []string{"cul-00", "cul-01"} {
		if !got[id] {
			t.Fatalf("%s missing: %v", id, newsIDs(ms))
		}
	}
}

func TestNewsCandidatesNeverExceedsMax(t *testing.T) {
	board := []polymarket.Event{
		newsEvent("pol", "Will the election happen?", "politics", 10, 600_000),
		newsEvent("geo", "Will the ceasefire hold?", "geopolitics", 10, 500_000),
		newsEvent("eco", "Will the Fed cut rates?", "economy", 10, 400_000),
		newsEvent("spo", "Who wins the game?", "sports", 10, 300_000),
		newsEvent("cry", "Will Bitcoin hit a new high?", "crypto", 10, 200_000),
		newsEvent("cul", "Which movie wins?", "pop-culture", 10, 100_000),
	}
	const budget = 7
	ms := NewsCandidates(board, now, nil, budget)
	if len(ms) != budget {
		t.Fatalf("want the budget of %d markets, got %d: %v", budget, len(ms), newsIDs(ms))
	}
	for i := 1; i < len(ms); i++ {
		if ms[i-1].Volume24h < ms[i].Volume24h {
			t.Fatalf("categorical picks are not volume-ordered: %v", newsIDs(ms))
		}
	}
	// The default budget is a ceiling too, and no market may repeat.
	all := NewsCandidates(board, now, nil, 0)
	if len(all) > newsCandidatesMax {
		t.Fatalf("%d candidates exceeds the max of %d", len(all), newsCandidatesMax)
	}
	seen := map[string]bool{}
	for _, m := range all {
		if seen[m.ID] {
			t.Fatalf("%s returned twice", m.ID)
		}
		seen[m.ID] = true
	}
}

func TestNewsCandidatesCatalystFirstAndCapped(t *testing.T) {
	// Ten catalyst leads in one politics event, all low-volume, plus four
	// high-volume ordinary politics markets. The leads are all eligible, so
	// only the boost cap can keep the last two out. The first lead is in a
	// weather event, which is outside the six categories: a catalyst there
	// must still be swept first.
	cat := newsEvent("cat", "Scheduled event market", "politics", 10, 100)
	ord := newsEvent("ord", "Ordinary politics market", "politics", 4, 1_000_000)
	unclassified := newsEvent("wx", "Highest temperature in Ankara?", "weather", 1, 50)
	catalyst := []string{"wx-00"}
	for i := range cat.Markets {
		catalyst = append(catalyst, cat.Markets[i].ID)
	}

	ms := NewsCandidates([]polymarket.Event{cat, ord, unclassified}, now, catalyst, 0)
	if len(ms) != newsCatalystBoost+4 {
		t.Fatalf("want %d boosted + 4 categorical, got %d: %v", newsCatalystBoost, len(ms), newsIDs(ms))
	}
	for i := range newsCatalystBoost {
		if ms[i].ID != catalyst[i] {
			t.Fatalf("catalyst %d: want %s first, got %v", i, catalyst[i], newsIDs(ms))
		}
	}
	got := map[string]bool{}
	for _, m := range ms {
		got[m.ID] = true
	}
	for _, id := range catalyst[newsCatalystBoost:] {
		if got[id] {
			t.Fatalf("catalyst lead %s past the cap of %d was swept: %v", id, newsCatalystBoost, newsIDs(ms))
		}
	}
}

func TestNewsCandidatesDeterministic(t *testing.T) {
	board := []polymarket.Event{
		newsEvent("pol", "Will the election happen?", "politics", 12, 900_000),
		newsEvent("cry", "Will Bitcoin hit a new high?", "crypto", 9, 800_000),
		newsEvent("cul", "Which movie wins?", "pop-culture", 5, 700_000),
	}
	// Equal volumes inside a category would otherwise let the map iteration
	// order decide; the id breaks the tie.
	for i := range board[0].Markets {
		board[0].Markets[i].Volume24h = 500_000
	}
	first := NewsCandidates(board, now, []string{"pol-03", "cry-02"}, 0)
	second := NewsCandidates(board, now, []string{"pol-03", "cry-02"}, 0)
	if !slices.Equal(newsIDs(first), newsIDs(second)) {
		t.Fatalf("same board, different sweep:\n%v\n%v", newsIDs(first), newsIDs(second))
	}
}

func TestNewsCandidatesReturnsSmallBoard(t *testing.T) {
	board := []polymarket.Event{
		newsEvent("pol", "Will the election happen?", "politics", 2, 900_000),
		newsEvent("spo", "Who wins the game?", "sports", 1, 800_000),
		newsEvent("cry", "Will Bitcoin hit a new high?", "crypto", 1, 700_000),
		newsEvent("cul", "Which movie wins?", "pop-culture", 1, 600_000),
	}
	ms := NewsCandidates(board, now, nil, 0)
	if len(ms) != 5 {
		t.Fatalf("a board of 5 under the budget must return all 5, got %d: %v", len(ms), newsIDs(ms))
	}
}

func TestNewsCategoryOf(t *testing.T) {
	cases := []struct {
		tags  []string
		title string
		want  string
	}{
		{[]string{"sports", "nba", "games", "basketball"}, "Nets vs. Hawks", "sports"},
		{[]string{"crypto-prices", "ethereum"}, "What price will Ethereum hit in 2026?", "crypto"},
		{[]string{"finance", "stocks", "equities"}, "Will NVIDIA close above ___?", "economy"},
		{[]string{"politics", "elections"}, "Next Prime Minister of New Zealand?", "politics"},
		{[]string{"geopolitics", "iran", "middle-east"}, "Iran full airspace closure by...?", "geopolitics"},
		{[]string{"pop-culture", "celebrities", "movies"}, "Next James Bond actor?", "culture"},
		{[]string{"weather", "recurring"}, "Highest temperature in Ankara on November 7?", ""},
		// No matching tag: fall back to the title.
		{nil, "Will Bitcoin hit $100,000?", "crypto"},
		// A tag wins over a title word from another subject.
		{[]string{"economy"}, "Will the Fed cut rates after the election?", "economy"},
	}
	for _, c := range cases {
		e := polymarket.Event{Title: c.title, Tags: c.tags}
		if got := newsCategoryOf(&e); got != c.want {
			t.Errorf("tags %v title %q: want %q, got %q", c.tags, c.title, c.want, got)
		}
	}
}
