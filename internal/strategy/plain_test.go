package strategy

import (
	"context"
	"strings"
	"testing"
)

func plainOf(t *testing.T, spec Spec) string {
	t.Helper()
	s := mustCompile(t, spec)
	_, resolved, _ := Compile(context.Background(), spec, fakeResolver{})
	out := Plain(s, MarketLabels(resolved))
	if testing.Verbose() {
		t.Logf("%s:\n%s", spec.Name, out)
	}
	return out
}

func wantAll(t *testing.T, out string, phrases ...string) {
	t.Helper()
	for _, p := range phrases {
		if !strings.Contains(out, p) {
			t.Errorf("missing %q in:\n%s", p, out)
		}
	}
}

func TestPlainShapes(t *testing.T) {
	// Immediate buy with a take-profit and a stop: build-time price, both exits racing.
	out := plainOf(t, Spec{Name: "tp sl", PrincipalUSD: 50, Legs: []LegSpec{{
		Venue: "polymarket", Market: "x", Outcome: "YES",
		TakeProfits: []ExitSpec{{Threshold: 0.6}}, StopLoss: &ExitSpec{Threshold: 0.35},
	}}})
	wantAll(t, out, "**Budget:** $50 of real money.",
		"Right away, it buys $50 of **Yes** on “Will X happen?” at about 42¢ a share",
		"roughly 119 shares",
		"first of these happens",
		"**Take profit:** sells everything when **Yes** rises to 60¢.",
		"**Stop loss:** sells everything if **Yes** falls below 35¢.",
		"it holds until the market resolves",
		"crowd's odds")
	if strings.Contains(out, "No stop-loss") || strings.Contains(out, "Waiting steps") {
		t.Errorf("no gate and a stop: no such notes expected:\n%s", out)
	}

	// Gate on another venue, short perp with a take-profit ladder and a stop.
	out = plainOf(t, Spec{Name: "gated short", PrincipalUSD: 200,
		EntryConditions: []CondSpec{{Venue: "polymarket", Market: "x", Outcome: "YES", Signal: "probability", Op: "above", Threshold: 0.7}},
		Legs: []LegSpec{{Venue: "hl", Market: "ETH", Outcome: "SHORT", Leverage: 4,
			TakeProfits: []ExitSpec{{Threshold: 2800, ClosePct: 50}, {Threshold: 2600}},
			StopLoss:    &ExitSpec{Threshold: 3200}}},
	})
	wantAll(t, out, "- It waits until **Yes** on “Will X happen?” rises above 70¢.",
		"- Then it opens a $200 **short** on the ETH perp (it gains when ETH goes down) at 4x leverage, about $800 of exposure.",
		"**Take profit:** sells 50% when ETH falls to $2,800, then the rest at $2,600.",
		"**Stop loss:** sells whatever is left if ETH rises above $3,200.",
		"**ETH at 4x leverage:**", "about 25% wipes it out",
		"**Waiting steps can fire at once:**")
	if strings.Count(out, "Stop loss") != 1 {
		t.Errorf("the stop repeats at each ladder stage in the graph but should be described once:\n%s", out)
	}
	if strings.Contains(out, "42¢ a share") {
		t.Errorf("a gated buy must not quote the build-time price:\n%s", out)
	}

	// Entry ladder on a perp, one stop per tier.
	out = plainOf(t, Spec{Name: "dip ladder", PrincipalUSD: 300, Legs: []LegSpec{{
		Venue: "hl", Market: "ETH", Outcome: "LONG",
		EntryTiers: []EntryTier{{Op: "below", Threshold: 2900, Pct: 50}, {Op: "below", Threshold: 2700, Pct: 50}},
		StopLoss:   &ExitSpec{Threshold: 2300},
	}}})
	wantAll(t, out, "- It waits until ETH falls below $2,900.",
		"- Then it opens a $150 **long** on the ETH perp",
		"- Keeps $150 for the next step:",
		"  - It waits until ETH falls below $2,700.",
		"**Stop loss:** sells everything if ETH falls below $2,300.")

	// Either/or branches; the hedge leg has no exits at all.
	out = plainOf(t, Spec{Name: "either", PrincipalUSD: 100, Branches: []Branch{
		{When: CondSpec{Venue: "polymarket", Market: "x", Outcome: "YES", Signal: "probability", Op: "above", Threshold: 0.6}, Legs: []LegSpec{{Venue: "polymarket", Market: "x", Outcome: "YES"}}},
		{When: CondSpec{Venue: "polymarket", Market: "x", Outcome: "YES", Signal: "probability", Op: "below", Threshold: 0.3}, Legs: []LegSpec{{Venue: "hl", Market: "ETH", Outcome: "SHORT"}}},
	}})
	// Neither leg names an exit, so the compiler injects its default ROI
	// take-profit (+25% on Polymarket, +20% on perps).
	wantAll(t, out, "- It waits for whichever of these happens first (the others are then cancelled):",
		"  - If **Yes** on “Will X happen?” rises above 60¢:",
		"    - Buys $100 of **Yes** on “Will X happen?”.",
		"**Take profit:** sells everything when the position is up 25%.",
		"If that doesn't happen, it holds until the market resolves (each share then pays $1 if **Yes** happens, $0 if not).",
		"**Take profit:** sells everything when the position is up 20%.",
		"**No stop-loss** on the ETH short: a rising price never triggers a sale on its own.")

	// Basket split right away, with a thesis-break exit and a time limit.
	out = plainOf(t, Spec{Name: "basket", PrincipalUSD: 90, Legs: []LegSpec{
		{Venue: "polymarket", Market: "x", Outcome: "NO", AllocationPct: 60,
			ExitWhen: []CondSpec{{Venue: "hl", Market: "ETH", Signal: "price", Op: "below", Threshold: 2000}},
			TimeExit: &CondSpec{Venue: "polymarket", Market: "x", Outcome: "NO", Signal: "before_close", SecondsBeforeClose: 2 * 86400}},
		{Venue: "base_stocks", Market: "TSLA", Outcome: "LONG", AllocationPct: 40, StopLoss: &ExitSpec{Threshold: 350.5}},
	}})
	wantAll(t, out, "- Right away, it splits the money:",
		"  - Buys $54 of **No** on “Will X happen?”",
		"**Exit signal:** sells everything if ETH falls below $2,000.",
		"**Time limit:** sells everything when it's 2 days before the market closes.",
		"  - Buys $36 of TSLAc (tokenized Tesla Inc. stock on Base).",
		"**Stop loss:** sells everything if TSLAc falls below $350.5.")
}

func TestPlainLadderRemainderRides(t *testing.T) {
	out := plainOf(t, Spec{Name: "ride", PrincipalUSD: 40, Demo: true, Legs: []LegSpec{{
		Venue: "polymarket", Market: "x", Outcome: "YES",
		TakeProfits: []ExitSpec{{Threshold: 0.6, ClosePct: 50}, {Threshold: 0.8, ClosePct: 50}},
	}}})
	wantAll(t, out, "paper money",
		"It sells on one condition:",
		"**Take profit:** sells 50% when **Yes** rises to 60¢, then another 25% at 80¢.",
		"The last 25% stays open until the market resolves",
		"**No stop-loss** on **Yes** on “Will X happen?”:")
}

func TestPlainNumbers(t *testing.T) {
	for in, want := range map[float64]string{50: "$50", 1234.5: "$1,234.50", 1e6: "$1,000,000", 0.5: "$0.50"} {
		if got := USD(in); got != want {
			t.Errorf("USD(%v) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[float64]string{70000: "$70,000", 0.000123: "$0.000123", 3.25: "$3.25"} {
		if got := price(in); got != want {
			t.Errorf("price(%v) = %q, want %q", in, got, want)
		}
	}
	if got := cents(0.625); got != "62.5¢" {
		t.Errorf("cents = %q", got)
	}
}
