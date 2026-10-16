package links

import (
	"testing"
	"time"
)

func TestTokensDropStopwordsAndDates(t *testing.T) {
	got := Tokens("Will Lula win the 2026 Brazilian presidential election by October?")
	want := []string{"lula", "brazilian", "presidential", "election"}
	if len(got) != len(want) {
		t.Fatalf("tokens = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("tokens = %v, want %v", got, want)
		}
	}
}

func TestSimilarPrefersSharedRareWords(t *testing.T) {
	ix := NewIndex([]Doc{
		{Key: "k:1", Title: "Brazil presidential election winner: Lula"},
		{Key: "k:2", Title: "Brazil presidential election winner: Bolsonaro"},
		{Key: "k:3", Title: "Fed decision in December: cut 25bps"},
	})
	hits := ix.Similar(Doc{Title: "Will Lula win the Brazilian presidential election?"}, 2, 0.1, nil)
	if len(hits) == 0 || hits[0].Doc.Key != "k:1" {
		t.Fatalf("hits = %+v", hits)
	}
	none := ix.Similar(Doc{Title: "Will Lula win?"}, 2, 0.1, func(d Doc) bool { return d.Key != "k:1" })
	for _, h := range none {
		if h.Doc.Key == "k:1" {
			t.Fatal("filter ignored")
		}
	}
}

func TestCloseDates(t *testing.T) {
	now := time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC)
	a := now.Add(30 * 24 * time.Hour)
	if !CloseDates(a, a.Add(20*24*time.Hour), 31*24*time.Hour, now) || CloseDates(a, a.Add(60*24*time.Hour), 31*24*time.Hour, now) {
		t.Fatal("near-term tolerance wrong")
	}
	far := now.Add(3 * 365 * 24 * time.Hour)
	if !CloseDates(far, far.Add(100*24*time.Hour), 31*24*time.Hour, now) {
		t.Fatal("far-dated questions should get a wider tolerance")
	}
	if !CloseDates(time.Time{}, a, time.Hour, now) {
		t.Fatal("unknown dates are compatible")
	}
}

func TestExtractJSON(t *testing.T) {
	if got := extractJSON("```json\n{\"pairs\":[]}\n```"); got != `{"pairs":[]}` {
		t.Fatalf("got %q", got)
	}
	if got := extractJSON("Sure! {\"a\":1} done"); got != `{"a":1}` {
		t.Fatalf("got %q", got)
	}
}

func TestSynonymsBridgeVenuePhrasing(t *testing.T) {
	ix := NewIndex([]Doc{
		{Key: "k:H0", Title: "Fed decision in Oct 2026? Will the Federal Reserve Hike rates by 0bps at their October 2026 meeting? Fed maintains rate"},
		{Key: "k:C25", Title: "Fed decision in Oct 2026? Will the Federal Reserve Cut rates by 25bps at their October 2026 meeting? Cut 25bps"},
		{Key: "k:x", Title: "Will the S&P 500 close above 7000?"},
	})
	hits := ix.Similar(Doc{Title: "Will there be no change in Fed interest rates after the October 2026 meeting?"}, 2, 0.45, nil)
	if len(hits) == 0 || hits[0].Doc.Key != "k:H0" {
		t.Fatalf("hits = %+v", hits)
	}
}
