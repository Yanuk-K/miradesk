package opps

import (
	"fmt"
	"testing"
)

func testOpp(id, kind string, score float64) Opportunity {
	return Opportunity{ID: id, Kind: kind, Score: score, Title: id}
}

func kindCounts(os []Opportunity) map[string]int {
	n := map[string]int{}
	for _, o := range os {
		n[o.Kind]++
	}
	return n
}

func TestCapByKindCapsAtShareAndKeepsOtherKinds(t *testing.T) {
	// 10 crypto plus one of five other kinds, ranked by score.
	var rows []Opportunity
	for i := 0; i < 10; i++ {
		rows = append(rows, testOpp(fmt.Sprintf("c%02d", i), KindCrypto, 100-float64(i)))
	}
	others := []string{KindLadder, KindCatalyst, KindFlow, KindFunding, KindBasis}
	for i, k := range others {
		rows = append(rows, testOpp(k, k, 50-float64(i)))
	}

	kept, omitted := CapByKind(rows, 0.4, 15)
	n := kindCounts(kept)
	if got := n[KindCrypto]; got > 6 {
		t.Fatalf("crypto rows = %d, want at most 6", got)
	}
	// The ceiling is a slice of the display budget (15 rows -> 6), not a
	// proportional share of whatever survives: when the other kinds run out of
	// rows, the kept set is smaller than 15 and one kind's share of it is
	// necessarily higher. The alternative -- dropping further to hit 40% of the
	// survivors -- throws away the leads the cap exists to protect.
	if got := n[KindCrypto]; got != 6 {
		t.Fatalf("crypto rows = %d, want the ceiling of 6", got)
	}
	for _, k := range others {
		if n[k] != 1 {
			t.Errorf("%s rows = %d, want its one row kept", k, n[k])
		}
	}
	// Ceiling = floor(0.4 * 15) = 6 slots of the budget for any one kind, so
	// four of the ten crypto rows are held back and the eleven rows that fit
	// are returned.
	if dropped := len(rows) - len(kept); dropped != 4 || omitted[KindCrypto] != 4 {
		t.Fatalf("kept %d, omitted %v; want 4 crypto held back", len(kept), omitted)
	}
}

func TestCapByKindKeepsEachKindsBest(t *testing.T) {
	// Crypto fills the top of the ranking, the other kinds arrive last.
	var rows []Opportunity
	for i := 0; i < 20; i++ {
		rows = append(rows, testOpp(fmt.Sprintf("c%02d", i), KindCrypto, 100-float64(i)))
	}
	rows = append(rows,
		testOpp("flow-best", KindFlow, 10),
		testOpp("catalyst-best", KindCatalyst, 9),
		testOpp("ladder-best", KindLadder, 8))

	kept, _ := CapByKind(rows, 0.4, 0) // no limit: the low-scored kinds are in range
	seen := map[string]Opportunity{}
	for _, o := range kept {
		seen[o.ID] = o
	}
	for _, id := range []string{"c00", "flow-best", "catalyst-best", "ladder-best"} {
		if _, ok := seen[id]; !ok {
			t.Errorf("highest-scored row of its kind %q did not survive: %+v", id, kept)
		}
	}
	if n := kindCounts(kept); n[KindFlow] != 1 || n[KindCatalyst] != 1 || n[KindLadder] != 1 {
		t.Fatalf("other kinds were not each kept: %v", n)
	}
}

func TestCapByKindNeverEmptiesASingleKindInbox(t *testing.T) {
	var rows []Opportunity
	for i := 0; i < 15; i++ {
		rows = append(rows, testOpp(fmt.Sprintf("c%02d", i), KindCrypto, 100-float64(i)))
	}

	kept, omitted := CapByKind(rows, 0.4, 15)
	if len(kept) == 0 {
		t.Fatal("an all-one-kind inbox must still return rows")
	}
	if kept[0].ID != "c00" {
		t.Fatalf("kept %q, want the highest-scored crypto row", kept[0].ID)
	}
	if omitted[KindCrypto] == 0 {
		t.Fatal("the overflow of an all-one-kind inbox must be reported")
	}
	if len(kept)+omitted[KindCrypto] != len(rows) {
		t.Fatalf("kept %d + omitted %d != %d input rows", len(kept), omitted[KindCrypto], len(rows))
	}
}

func TestCapByKindOmittedIsEmptyWhenNothingIsDropped(t *testing.T) {
	rows := []Opportunity{
		testOpp("a", KindCrypto, 90), testOpp("b", KindCrypto, 80),
		testOpp("c", KindFlow, 70), testOpp("d", KindFlow, 60),
		testOpp("e", KindCatalyst, 50), testOpp("f", KindCatalyst, 40),
	}

	kept, omitted := CapByKind(rows, 0.4, 15)
	if len(kept) != len(rows) {
		t.Fatalf("kept %d of %d rows, want all", len(kept), len(rows))
	}
	if len(omitted) != 0 {
		t.Fatalf("omitted = %v, want empty", omitted)
	}
}

func TestCapByKindOmittedCountsMatchDrops(t *testing.T) {
	rows := []Opportunity{
		testOpp("c1", KindCrypto, 90), testOpp("c2", KindCrypto, 80),
		testOpp("c3", KindCrypto, 70), testOpp("c4", KindCrypto, 60),
		testOpp("c5", KindCrypto, 50), testOpp("f1", KindFlow, 40),
	}

	// Six rows in, ceiling floor(0.4*6)=2: two crypto plus the flow row, and
	// the three crypto rows that lost the ceiling are reported.
	kept, omitted := CapByKind(rows, 0.4, 15)
	if len(kept) != 3 || omitted[KindCrypto] != 3 || len(omitted) != 1 {
		t.Fatalf("kept %d, omitted %v; want 3 kept and 3 crypto held back", len(kept), omitted)
	}
}

func TestCapByKindPreservesRanking(t *testing.T) {
	rows := []Opportunity{
		testOpp("a", KindCrypto, 90), testOpp("b", KindFlow, 85),
		testOpp("c", KindCrypto, 80), testOpp("d", KindLadder, 75),
		testOpp("e", KindCrypto, 70), testOpp("f", KindCatalyst, 65),
		testOpp("g", KindCrypto, 60), testOpp("h", KindCrypto, 55),
	}

	kept, _ := CapByKind(rows, 0.4, 15)
	next := 0
	for _, k := range kept {
		for next < len(rows) && rows[next].ID != k.ID {
			next++
		}
		if next == len(rows) {
			t.Fatalf("kept row %q is out of rank order: %+v", k.ID, kept)
		}
		next++
	}
}

// TestCapByKindBackfillsTheInbox pins the ordering rule: the cap runs over the
// whole ranked list before the limit truncates it. Truncating first left a
// short inbox whenever one kind filled the top of the list and the other kinds
// were ranked just below the line -- the reader got eleven rows when fifteen
// were available.
func TestCapByKindBackfillsTheInbox(t *testing.T) {
	var rows []Opportunity
	for i := 0; i < 17; i++ { // crypto fills the top, as a live scan does
		rows = append(rows, testOpp(fmt.Sprintf("c%d", i), "crypto_threshold", 90-float64(i)))
	}
	for i := 0; i < 18; i++ {
		rows = append(rows, testOpp(fmt.Sprintf("o%d", i), "longshot", 40-float64(i)))
	}
	kept, omitted := CapByKind(rows, 0.4, 15)
	// The ceiling is per kind, so with only two kinds in the list an inbox of
	// 15 rows cannot be filled without breaching it: 6 + 6 is what fits, and
	// the rest is reported, not silently packed in.
	if got := kindCounts(kept)["crypto_threshold"]; got != 6 {
		t.Fatalf("crypto %d, want the ceiling of 6", got)
	}
	if got := kindCounts(kept)["longshot"]; got != 6 {
		t.Fatalf("longshot %d, want the ceiling of 6", got)
	}
	if omitted["crypto_threshold"]+omitted["longshot"] != len(rows)-len(kept) {
		t.Fatalf("omitted %v does not account for the %d rows held back", omitted, len(rows)-len(kept))
	}
}

func subjectOpp(id, kind, subject string, score float64) Opportunity {
	return Opportunity{ID: id, Kind: kind, Subject: subject, Score: score, Title: id}
}

func subjectCounts(os []Opportunity) map[string]int {
	n := map[string]int{}
	for _, o := range os {
		n[o.SubjectOrOther()]++
	}
	return n
}

// TestCapBySubjectCapsAtShareAndKeepsOtherSubjects is the live shape: one
// subject fills the top of the ranking and another arrives below it. The
// ceiling is a slice of the display budget (25 rows -> 10), so both subjects
// are returned and only the crypto overflow is held back.
func TestCapBySubjectCapsAtShareAndKeepsOtherSubjects(t *testing.T) {
	var rows []Opportunity
	for i := 0; i < 20; i++ {
		rows = append(rows, subjectOpp(fmt.Sprintf("c%02d", i), KindLongshot, SubjectCrypto, 100-float64(i)))
	}
	for i := 0; i < 5; i++ {
		rows = append(rows, subjectOpp(fmt.Sprintf("p%02d", i), KindCatalyst, SubjectPolitics, 50-float64(i)))
	}

	kept, omitted := CapBySubject(rows, 0.4, 25)
	n := subjectCounts(kept)
	if got := n[SubjectCrypto]; got != 10 {
		t.Fatalf("crypto rows = %d, want the ceiling of 10 (40%% of 25)", got)
	}
	if got := n[SubjectPolitics]; got != 5 {
		t.Fatalf("politics rows = %d, want all 5 kept", got)
	}
	if len(kept) != 15 {
		t.Fatalf("kept %d rows, want 15", len(kept))
	}
	if omitted[SubjectCrypto] != 10 || len(omitted) != 1 {
		t.Fatalf("omitted = %v, want 10 crypto held back and nothing else", omitted)
	}
	if len(kept)+omitted[SubjectCrypto] != len(rows) {
		t.Fatalf("kept %d + omitted %d != %d input rows", len(kept), omitted[SubjectCrypto], len(rows))
	}
}

// TestCapBySubjectNeverEmptiesASingleSubjectInbox: when every row is one
// subject the ceiling still applies, so the row set is short, but the best
// rows survive and the overflow is reported.
func TestCapBySubjectNeverEmptiesASingleSubjectInbox(t *testing.T) {
	var rows []Opportunity
	for i := 0; i < 15; i++ {
		rows = append(rows, subjectOpp(fmt.Sprintf("c%02d", i), KindCrypto, SubjectCrypto, 100-float64(i)))
	}

	kept, omitted := CapBySubject(rows, 0.4, 15)
	if len(kept) != 6 {
		t.Fatalf("kept %d rows, want the ceiling of 6", len(kept))
	}
	if kept[0].ID != "c00" {
		t.Fatalf("kept %q, want the highest-scored row", kept[0].ID)
	}
	if omitted[SubjectCrypto] != 9 {
		t.Fatalf("omitted = %v, want 9 crypto held back", omitted)
	}
	if len(kept)+omitted[SubjectCrypto] != len(rows) {
		t.Fatalf("kept %d + omitted %d != %d input rows", len(kept), omitted[SubjectCrypto], len(rows))
	}
}

func TestCapBySubjectPreservesRanking(t *testing.T) {
	rows := []Opportunity{
		subjectOpp("a", KindCrypto, SubjectCrypto, 90), subjectOpp("b", KindCatalyst, SubjectPolitics, 85),
		subjectOpp("c", KindLongshot, SubjectCrypto, 80), subjectOpp("d", KindBasis, SubjectStocks, 75),
		subjectOpp("e", KindFlow, SubjectCrypto, 70), subjectOpp("f", KindNewsLag, SubjectPolitics, 65),
		subjectOpp("g", KindCrypto, SubjectCrypto, 60), subjectOpp("h", KindFunding, SubjectCrypto, 55),
	}

	kept, _ := CapBySubject(rows, 0.4, 15)
	next := 0
	for _, k := range kept {
		for next < len(rows) && rows[next].ID != k.ID {
			next++
		}
		if next == len(rows) {
			t.Fatalf("kept row %q is out of rank order: %+v", k.ID, kept)
		}
		next++
	}
	// Ceiling floor(0.4*8)=3: the fourth and later crypto rows are skipped,
	// while every lower-ranked row of another subject backfills.
	if got := subjectCounts(kept)[SubjectCrypto]; got != 3 {
		t.Fatalf("crypto rows = %d, want 3", got)
	}
}

// TestCapsCompose pins the order the inbox applies them: the kind cap cannot
// see one subject arriving through several kinds, so the subject cap still
// has to cut after it.
func TestCapsCompose(t *testing.T) {
	var rows []Opportunity
	cryptoKinds := []string{KindLongshot, KindFlow, KindCatalyst, KindCrypto}
	for i := 0; i < 20; i++ {
		rows = append(rows, subjectOpp(fmt.Sprintf("c%02d", i), cryptoKinds[i%len(cryptoKinds)], SubjectCrypto, 100-float64(i)))
	}
	for i := 0; i < 5; i++ {
		rows = append(rows, subjectOpp(fmt.Sprintf("p%02d", i), KindNewsLag, SubjectPolitics, 50-float64(i)))
	}

	afterKind, _ := CapByKind(rows, 0.4, 25)
	if got := subjectCounts(afterKind)[SubjectCrypto]; got != 20 {
		t.Fatalf("kind cap alone left %d crypto rows, want all 20 (the bug)", got)
	}
	kept, omitted := CapBySubject(afterKind, 0.4, 25)
	if got := subjectCounts(kept)[SubjectCrypto]; got != 10 {
		t.Fatalf("crypto rows after both caps = %d, want the ceiling of 10", got)
	}
	if subjectCounts(kept)[SubjectPolitics] != 5 {
		t.Fatalf("politics rows = %d, want all 5", subjectCounts(kept)[SubjectPolitics])
	}
	if omitted[SubjectCrypto] != 10 {
		t.Fatalf("omitted = %v, want 10 crypto held back", omitted)
	}
}

// TestSubjectOf pins one derivation per subject, including the five live
// titles the mapping was checked against.
func TestSubjectOf(t *testing.T) {
	cases := []struct {
		name  string
		title string
		tags  []string
		coin  string
		want  string
	}{
		{"btc price", "What price will Bitcoin hit on November 7? ↓ 75,000", nil, "", SubjectCrypto},
		{"btc title fallback", "Will Bitcoin dip below $60,000?", nil, "", SubjectCrypto},
		{"tokenized stock", "xyz:MU funding -114% APR", nil, "xyz:MU", SubjectStocks},
		{"stock tag", "Will NVDA close above $200?", []string{"stocks"}, "", SubjectStocks},
		{"fed", "Will the Fed cut rates in December?", []string{"economy", "fed"}, "", SubjectEconomy},
		{"oil", "NO on Will WTI Crude Oil hit (HIGH) $115 in November?", []string{"commodities", "oil"}, "", SubjectEconomy},
		{"football", "Will Arsenal beat Chelsea in the Premier League?", []string{"sports", "soccer"}, "", SubjectSports},
		{"politics", "Will Pedro Sánchez be the next Prime Minister of Spain?", []string{"politics"}, "", SubjectPolitics},
		{"geopolitics", "Will the U.S. invade Iran before 2027?", []string{"geopolitics", "iran"}, "", SubjectGeopolitics},
		{"culture", "Will the new movie win the Oscar for Best Picture?", []string{"pop-culture", "movies"}, "", SubjectCulture},
		{"weather", "Will a hurricane hit Miami in September?", []string{"weather"}, "", SubjectWeather},
		{"other", "Will the number of clouds be odd on Tuesday?", nil, "", SubjectOther},
	}
	for _, tc := range cases {
		if got := subjectOf(tc.title, tc.tags, tc.coin); got != tc.want {
			t.Errorf("%s: subjectOf(%q, %v, %q) = %q, want %q", tc.name, tc.title, tc.tags, tc.coin, got, tc.want)
		}
	}
	// A ticker only counts as uppercase; "link" in prose is not LINK.
	if got := subjectOf("Will the missing link be found?", nil, ""); got != SubjectOther {
		t.Errorf("prose 'link' read as a coin: %q", got)
	}
}
