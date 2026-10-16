package thesis

import (
	"strings"
	"testing"
)

func TestScrubOdds(t *testing.T) {
	in := "Polymarket traders give Vance a 34% chance. A new poll shows him at 48% support. CPI rose 3.1% in September. Yes shares trade at 0.34 and someone bought at 35¢."
	out := ScrubOdds(in, false)
	for _, gone := range []string{"34%", "0.34", "35¢"} {
		if strings.Contains(out, gone) {
			t.Errorf("%q should be redacted: %s", gone, out)
		}
	}
	for _, kept := range []string{"48% support", "3.1% in September"} {
		if !strings.Contains(out, kept) {
			t.Errorf("%q should stay: %s", kept, out)
		}
	}
	if o := ScrubOdds("CME FedWatch shows an 87% chance of a hold.", false); strings.Contains(o, "87%") {
		t.Errorf("FedWatch odds should be redacted: %s", o)
	}
	if c := ScrubOdds("loaded up at 62c, this is free money. 3 in 4 it resolves early", true); strings.Contains(c, "62c") || strings.Contains(c, "3 in 4") {
		t.Errorf("comment prices should be redacted: %s", c)
	}
}

func TestPredictionSite(t *testing.T) {
	for u, want := range map[string]bool{"https://polymarket.com/event/x": true, "https://www.kalshi.com/markets/y": true, "https://news.polymarket.com/a": true, "https://www.cmegroup.com/markets/interest-rates/cme-fedwatch-tool.html": true,
		"https://www.reuters.com/world/": false, "not a url": false} {
		if PredictionSite(u) != want {
			t.Errorf("PredictionSite(%q) != %v", u, want)
		}
	}
}
