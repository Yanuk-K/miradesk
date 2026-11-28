package opps

import "testing"

// rankOpp is a minimal row for ordering tests; testOpp lives in views_test.go.
func rankOpp(id, kind string, score float64) Opportunity {
	return Opportunity{ID: id, Kind: kind, Score: score}
}

func TestEdgeTierEveryKind(t *testing.T) {
	cases := []struct {
		kind  string
		tier  int
		class string
	}{
		{KindSumToOne, 1, "arithmetic"},
		{KindLadder, 1, "arithmetic"},
		{KindLogical, 1, "arithmetic"},
		{KindCarry, 1, "arithmetic"},
		{KindBasis, 1, "arithmetic"},
		{KindFunding, 2, "carry_unhedged"},
		{KindCross, 3, "relative_value"},
		{KindFlow, 3, "relative_value"},
		{KindNewsLag, 3, "relative_value"},
		{KindCatalyst, 3, "relative_value"},
		{KindCrypto, 4, "model_vs_market"},
		{KindLongshot, 4, "model_vs_market"},
	}
	for _, c := range cases {
		tier, class, label := EdgeTier(c.kind)
		if tier != c.tier || class != c.class {
			t.Errorf("EdgeTier(%q) = (%d, %q), want (%d, %q)", c.kind, tier, class, c.tier, c.class)
		}
		if label == "" {
			t.Errorf("EdgeTier(%q) has an empty label", c.kind)
		}
	}
	// Every published kind must be classified; a new kind cannot silently
	// join a tier by omission.
	for _, kind := range Kinds {
		if _, _, label := EdgeTier(kind); label == "" {
			t.Errorf("published kind %q has no tier", kind)
		}
	}
}

func TestEdgeTierUnknownIsUnclassifiedTier4(t *testing.T) {
	for _, kind := range []string{"", "mystery_kind"} {
		tier, class, label := EdgeTier(kind)
		if tier != 4 || class != "unclassified" {
			t.Errorf("EdgeTier(%q) = (%d, %q), want (4, unclassified)", kind, tier, class)
		}
		if label == "" {
			t.Errorf("EdgeTier(%q) has an empty label", kind)
		}
	}
}

func TestRankTierBeatsScore(t *testing.T) {
	// The input is what SQL hands over after its own score ordering: a
	// 92-score catalyst sits above a 7.5-score book contradiction.
	in := []Opportunity{
		rankOpp("cat", KindCatalyst, 92),
		rankOpp("cry", KindCrypto, 35),
		rankOpp("fun", KindFunding, 25),
		rankOpp("bas", KindBasis, 12),
		rankOpp("sum", KindSumToOne, 7.5),
	}
	got := Rank(in)
	want := []string{"bas", "sum", "fun", "cat", "cry"}
	for i := range want {
		if got[i].ID != want[i] {
			t.Fatalf("rank %d = %s, want %s; full = %v", i, got[i].ID, want[i], rankIDs(got))
		}
	}
	// Rank returns a copy: the caller's score-ordered rows stay untouched.
	if in[0].ID != "cat" || in[1].ID != "cry" {
		t.Fatalf("Rank mutated its input: %v", rankIDs(in))
	}
}

func TestRankStableWithinTier(t *testing.T) {
	// crypto_threshold and longshot are both tier 4; unknown is tier 4 too.
	// Equal tiers keep their incoming (score-descending) order.
	in := []Opportunity{
		rankOpp("cry-hi", KindCrypto, 90),
		rankOpp("long", KindLongshot, 80),
		rankOpp("mystery", "mystery_kind", 70),
		rankOpp("cry-lo", KindCrypto, 60),
	}
	got := Rank(in)
	want := []string{"cry-hi", "long", "mystery", "cry-lo"}
	for i := range want {
		if got[i].ID != want[i] {
			t.Fatalf("rank %d = %s, want %s; full = %v", i, got[i].ID, want[i], rankIDs(got))
		}
	}
}

func rankIDs(os []Opportunity) []string {
	out := make([]string, len(os))
	for i, o := range os {
		out[i] = o.ID
	}
	return out
}
