package agent

import (
	"strings"
	"testing"
)

func TestSuggestionFilterSplitsAcrossDeltas(t *testing.T) {
	f := &suggestionFilter{}
	var out strings.Builder
	for _, d := range []string{"ETH funding is ", "high.\n\n<sugg", "estions><suggestion>Backtest a short", "</suggestion><suggestion>Compare HYPE</suggestion></suggestions>"} {
		out.WriteString(f.Feed(d))
	}
	rest, sug := f.Finish()
	out.WriteString(rest)
	if got := out.String(); got != "ETH funding is high.\n\n" {
		t.Fatalf("visible text = %q", got)
	}
	if len(sug) != 2 || sug[0] != "Backtest a short" || sug[1] != "Compare HYPE" {
		t.Fatalf("suggestions = %v", sug)
	}
	// A '<' that is not a suggestions tag is released at the end.
	f = &suggestionFilter{}
	a := f.Feed("price < 3000 and <su")
	rest, sug = f.Finish()
	if a+rest != "price < 3000 and <su" || sug != nil {
		t.Fatalf("got %q %q %v", a, rest, sug)
	}
	if stripSuggestions("Answer.<suggestions><suggestion>x</suggestion></suggestions>") != "Answer." {
		t.Fatal("strip failed")
	}
}
