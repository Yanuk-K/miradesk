package thesis

import (
	"math"
	"strings"
	"testing"
)

// sizingCase is one row of the sizing table. The thesis is built inline so
// every case states exactly which numbers the arithmetic sees.
type sizingCase struct {
	name       string
	thesis     Thesis
	bankroll   float64
	wantUSD    float64
	wantSide   string
	wantPrice  float64
	wantPUsed  float64
	wantKelly  float64
	wantCapped string
	wantSkip   bool
	wantReason string // substring; empty means no reason at all
}

func TestSizing(t *testing.T) {
	// A strong edge: model 0.60, market 0.40, YES ask 0.40. Shrunk to 0.50,
	// full Kelly (0.50-0.40)/0.60 = 1/6, quarter Kelly = 1/24. On $960 that
	// is exactly $40, so the doubling case below is exact despite rounding.
	strong := Thesis{MarketID: "100", Side: "YES", PBlend: 0.60, PMarket: 0.40,
		AskYes: 0.40, AskNo: 0.60, Liquidity: 100_000, DaysLeft: 30}

	// The mirror: same economics on the NO side.
	noMirror := Thesis{MarketID: "100", Side: "NO", PBlend: 0.40, PMarket: 0.60,
		AskYes: 0.60, AskNo: 0.40, Liquidity: 100_000, DaysLeft: 30}

	cases := []sizingCase{
		{
			name: "strong edge sizes positive", thesis: strong, bankroll: 960,
			wantUSD: 40, wantSide: "YES", wantPrice: 0.40, wantPUsed: 0.50,
			wantKelly: 1.0 / 6.0, wantCapped: CappedNone,
		},
		{
			name: "size above 10% of bankroll is clamped",
			// Shrunk p 0.55 at ask 0.20: f = 0.35/0.80 = 0.4375, quarter
			// Kelly = 10.9% of the book, just over the 10% cap.
			thesis: Thesis{MarketID: "100", Side: "YES", PBlend: 0.90, PMarket: 0.20,
				AskYes: 0.20, AskNo: 0.80, Liquidity: 100_000},
			bankroll: 1000, wantUSD: 100, wantSide: "YES", wantPrice: 0.20,
			wantPUsed: 0.55, wantKelly: 0.4375, wantCapped: CappedBankroll,
			wantReason: "10% of the $1000 bankroll",
		},
		{
			name: "size above 10% of liquidity is clamped",
			// Same strong edge on $2000: $83.33 of quarter Kelly, but a $500
			// market can only absorb $50.
			thesis: func() Thesis {
				th := strong
				th.Liquidity = 500
				return th
			}(),
			bankroll: 2000,
			wantUSD:  50, wantSide: "YES", wantPrice: 0.40, wantPUsed: 0.50,
			wantKelly: 1.0 / 6.0, wantCapped: CappedLiquidity,
			wantReason: "10% of the market's $500 liquidity",
		},
		{
			name: "no liquidity skips the capacity clamp and says so",
			thesis: func() Thesis {
				th := strong
				th.Liquidity = 0
				return th
			}(),
			bankroll: 960, wantUSD: 40, wantSide: "YES", wantPrice: 0.40,
			wantPUsed: 0.50, wantKelly: 1.0 / 6.0, wantCapped: CappedNone,
			wantReason: "no market liquidity",
		},
		{
			name: "edge too small for the $25 minimum is skipped, not rounded up",
			// Model 0.42 vs market 0.40 shrinks to 0.41, f = 1/60, quarter
			// Kelly on $250 is $1.04: far under the minimum.
			thesis: Thesis{MarketID: "100", Side: "YES", PBlend: 0.42, PMarket: 0.40,
				AskYes: 0.40, AskNo: 0.60, Liquidity: 100_000},
			bankroll: 250, wantUSD: 0, wantSkip: true, wantPUsed: 0.41,
			wantPrice: 0.40, wantKelly: 1.0 / 60.0,
			wantReason: "does not justify even the minimum",
		},
		{
			name: "zero edge is skipped",
			thesis: Thesis{MarketID: "100", Side: "YES", PBlend: 0.40, PMarket: 0.40,
				AskYes: 0.40, AskNo: 0.60, Liquidity: 100_000},
			bankroll: 1000, wantUSD: 0, wantSkip: true, wantPUsed: 0.40,
			wantPrice: 0.40, wantKelly: 0, wantReason: "zero or negative",
		},
		{
			name: "negative edge is skipped",
			thesis: Thesis{MarketID: "100", Side: "YES", PBlend: 0.35, PMarket: 0.40,
				AskYes: 0.40, AskNo: 0.60, Liquidity: 100_000},
			bankroll: 1000, wantUSD: 0, wantSkip: true, wantPUsed: 0.375,
			wantPrice: 0.40, wantKelly: -0.025 / 0.60, wantReason: "zero or negative",
		},
		{
			name: "NO side mirrors YES when the odds are mirrored", thesis: noMirror, bankroll: 960,
			wantUSD: 40, wantSide: "NO", wantPrice: 0.40, wantPUsed: 0.50,
			wantKelly: 1.0 / 6.0, wantCapped: CappedNone,
		},
		{
			// p is pinned to the market (the shrink=0 limit): with the ask at
			// the market there is no edge, so it always skips.
			name: "shrink pinned to market leaves no edge",
			thesis: Thesis{MarketID: "100", Side: "YES", PBlend: 0.40, PMarket: 0.40,
				AskYes: 0.40, AskNo: 0.60, Liquidity: 100_000},
			bankroll: 100_000, wantUSD: 0, wantSkip: true, wantPUsed: 0.40,
			wantPrice: 0.40, wantKelly: 0, wantReason: "zero or negative",
		},
		{
			// The model says 0.65 against a 0.55 ask (raw edge 0.10), but the
			// wide market mid is 0.425 and shrinking pulls p to 0.5375, below
			// the ask before fees; the 5c spread (half charged) and the ask
			// leave a negative net edge. Without the shrink/spread charges
			// this would have been sized, so the skip proves both apply.
			name: "shrink removes an edge the spread already ate",
			thesis: Thesis{MarketID: "100", Side: "YES", PBlend: 0.65, PMarket: 0.425,
				AskYes: 0.55, AskNo: 0.50, Liquidity: 100_000},
			bankroll: 100_000, wantUSD: 0, wantSkip: true, wantPUsed: 0.5375,
			wantPrice: 0.55, wantKelly: (0.5375 - 0.575) / 0.425,
			wantReason: "zero or negative",
		},
		{
			// Perp theses carry the "hl:" market prefix and a $10 minimum.
			name: "hyperliquid minimum is $10",
			thesis: Thesis{MarketID: "hl:ETH", Side: "YES", PBlend: 0.60, PMarket: 0.40,
				AskYes: 0.40, AskNo: 0.60, Liquidity: 100_000},
			bankroll: 480, wantUSD: 20, wantSide: "YES", wantPrice: 0.40,
			wantPUsed: 0.50, wantKelly: 1.0 / 6.0, wantCapped: CappedNone,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Recommend(&c.thesis, c.bankroll)
			if got.KellyDivisor != QuarterKellyDivisor {
				t.Errorf("KellyDivisor = %v, want %v", got.KellyDivisor, QuarterKellyDivisor)
			}
			if got.Shrink != ShrinkWeight {
				t.Errorf("Shrink = %v, want %v", got.Shrink, ShrinkWeight)
			}
			if got.Skipped != c.wantSkip {
				t.Errorf("Skipped = %v, want %v (reason %q)", got.Skipped, c.wantSkip, got.Reason)
			}
			if !near(got.USD, c.wantUSD, 1e-9) {
				t.Errorf("USD = %v, want %v (reason %q)", got.USD, c.wantUSD, got.Reason)
			}
			if c.wantSide != "" && got.Side != c.wantSide {
				t.Errorf("Side = %q, want %q", got.Side, c.wantSide)
			}
			if c.wantPrice != 0 && !near(got.SidePrice, c.wantPrice, 1e-9) {
				t.Errorf("SidePrice = %v, want %v", got.SidePrice, c.wantPrice)
			}
			if !near(got.PUsed, c.wantPUsed, 1e-9) {
				t.Errorf("PUsed = %v, want %v", got.PUsed, c.wantPUsed)
			}
			if !near(got.Kelly, c.wantKelly, 1e-9) {
				t.Errorf("Kelly = %v, want %v", got.Kelly, c.wantKelly)
			}
			if c.wantCapped != "" && got.CappedBy != c.wantCapped {
				t.Errorf("CappedBy = %q, want %q", got.CappedBy, c.wantCapped)
			}
			if c.wantReason == "" {
				if got.Reason != "" {
					t.Errorf("Reason = %q, want empty", got.Reason)
				}
			} else if !strings.Contains(got.Reason, c.wantReason) {
				t.Errorf("Reason = %q, want it to contain %q", got.Reason, c.wantReason)
			}
		})
	}
}

// Doubling the bankroll doubles the size while both are below the bankroll
// cap: $960 -> $40 and $1920 -> $80 on the strong-edge thesis.
func TestSizingBankrollDoubles(t *testing.T) {
	th := Thesis{MarketID: "100", Side: "YES", PBlend: 0.60, PMarket: 0.40,
		AskYes: 0.40, AskNo: 0.60, Liquidity: 100_000}
	one, two := Recommend(&th, 960), Recommend(&th, 1920)
	if one.Skipped || two.Skipped || one.CappedBy != CappedNone || two.CappedBy != CappedNone {
		t.Fatalf("expected uncapped sizes, got %+v and %+v", one, two)
	}
	if !near(two.USD, 2*one.USD, 1e-9) || !near(one.USD, 40, 1e-9) {
		t.Fatalf("USD = %v then %v, want 40 then 80", one.USD, two.USD)
	}
	if one.Kelly != two.Kelly || one.PUsed != two.PUsed || one.Shrink != two.Shrink {
		t.Fatalf("sizing inputs changed with the bankroll: %+v vs %+v", one, two)
	}
}

// A non-positive bankroll, a missing thesis and a PASS side must skip rather
// than guess a book.
func TestSizingRefusesToGuess(t *testing.T) {
	th := Thesis{MarketID: "100", Side: "YES", PBlend: 0.60, PMarket: 0.40, AskYes: 0.40, AskNo: 0.60, Liquidity: 100_000}
	if got := Recommend(nil, 1000); !got.Skipped || got.USD != 0 || got.Reason != ReasonNoThesis {
		t.Fatalf("nil thesis: %+v", got)
	}
	if got := Recommend(&th, 0); !got.Skipped || got.USD != 0 || got.Reason != ReasonNoBankroll {
		t.Fatalf("no bankroll: %+v", got)
	}
	pass := th
	pass.Side = "PASS"
	if got := Recommend(&pass, 1000); !got.Skipped || got.USD != 0 || got.Reason != ReasonNoSide {
		t.Fatalf("PASS side: %+v", got)
	}
}

// Rounding is to whole dollars and never turns a sub-minimum size into a
// ticket: $24.99 still skips.
func TestSizingNeverRoundsUpToMinimum(t *testing.T) {
	// The floor is the venue's, not a made-up $25: five shares at the ask
	// ($2.00 on a 40c contract). A quarter-Kelly size below that is skipped,
	// never rounded up, because rounding up turns a marginal edge into a bet
	// the desk did not measure.
	th := Thesis{MarketID: "100", Side: "YES", PBlend: 0.60, PMarket: 0.40,
		AskYes: 0.40, AskNo: 0.60, Liquidity: 100_000}
	got := Recommend(&th, 8) // $8 book: quarter Kelly lands under $2
	if !got.Skipped || got.USD != 0 {
		t.Fatalf("expected a skip under the venue minimum, got %+v", got)
	}
	if math.IsNaN(got.Kelly) || got.Kelly <= 0 {
		t.Fatalf("edge should be positive before the floor: %+v", got)
	}
	if !strings.Contains(got.Reason, "minimum") {
		t.Fatalf("reason should name the minimum: %q", got.Reason)
	}
	// The same edge on a book that can afford even one minimum order posts:
	// a flat $25 floor used to forbid sizes the desk can actually afford.
	if bigger := Recommend(&th, 100); bigger.Skipped || bigger.USD <= 0 {
		t.Fatalf("a $100 book should post this edge: %+v", bigger)
	}
}

// The quarter-Kelly edge is net of the chosen side's fee and half the spread.
// A gross edge that does not survive those costs is skipped, not sized.
func TestSizingFeeNetKellyAndSpread(t *testing.T) {
	// pYes 0.50, ask 0.40, 2% fee per side and a 2c spread: effective cost
	// 0.40*1.02 + 0.01 = 0.418, net edge 0.082, Kelly 0.082/0.582.
	th := Thesis{MarketID: "100", Side: "YES", PBlend: 0.60, PMarket: 0.40,
		AskYes: 0.40, AskNo: 0.60, FeeYes: 0.02, Spread: 0.02, Liquidity: 100_000}
	got := Recommend(&th, 1000)
	wantCost := 0.40*1.02 + 0.01
	wantKelly := (0.50 - wantCost) / (1 - wantCost)
	if got.Skipped || !near(got.Kelly, wantKelly, 1e-9) || !near(got.NetEdge, 0.50-wantCost, 1e-9) {
		t.Fatalf("fee/spread Kelly = %+v, want kelly %v net edge %v", got, wantKelly, 0.50-wantCost)
	}
	if got.FeeRate != 0.02 || got.Spread != 0.02 {
		t.Fatalf("fee/spread accounting not reported: %+v", got)
	}
	// The NO side reads FeeNo, not the YES side's rate.
	no := Thesis{MarketID: "100", Side: "NO", PBlend: 0.40, PMarket: 0.60,
		AskYes: 0.60, AskNo: 0.40, FeeYes: 0.20, FeeNo: 0.01, Spread: 0.02, Liquidity: 100_000}
	noGot := Recommend(&no, 1000)
	if noGot.FeeRate != 0.01 || noGot.Skipped {
		t.Fatalf("NO side must use its own fee: %+v", noGot)
	}

	// Gross edge 7.5c, but a 15% fee and 4c spread turn it negative at the ask.
	thin := Thesis{MarketID: "100", Side: "YES", PBlend: 0.55, PMarket: 0.40,
		AskYes: 0.40, AskNo: 0.60, FeeYes: 0.15, Spread: 0.04, Liquidity: 100_000}
	if got := Recommend(&thin, 1000); !got.Skipped || got.USD != 0 || got.Reason != ReasonNoEdge {
		t.Fatalf("a gross edge eaten by fee + spread must skip: %+v", got)
	}
	// Without the fee and spread the same thesis has a positive Kelly.
	noCosts := thin
	noCosts.FeeYes, noCosts.Spread = 0, 0
	if got := Recommend(&noCosts, 1000); got.Skipped {
		t.Fatalf("the control without costs should size: %+v", got)
	}
}

// While the desk has fewer than 20 resolved theses, one paper stake is capped
// at $100; from 20 resolved onward the ordinary bankroll cap applies.
func TestSizingUncalibratedCapBoundary(t *testing.T) {
	th := Thesis{MarketID: "100", Side: "YES", PBlend: 0.90, PMarket: 0.20,
		AskYes: 0.20, AskNo: 0.80, Liquidity: 100_000, ResolvedTheses: 19}
	// $10,000 bankroll, quarter-Kelly 0.4375/4 = 10.9% would be $1,093.75.
	got := Recommend(&th, 10_000)
	if got.USD != UncalibratedStakeCapUSD || got.CappedBy != CappedUncalibrated {
		t.Fatalf("19 resolved must cap at $%.0f: %+v", UncalibratedStakeCapUSD, got)
	}
	if !strings.Contains(got.Reason, "uncalibrated") || !strings.Contains(got.Reason, "19 of 20") {
		t.Fatalf("cap reason should name the calibration count: %q", got.Reason)
	}
	th.ResolvedTheses = 20
	got = Recommend(&th, 10_000)
	if got.USD != 1000 || got.CappedBy != CappedBankroll {
		t.Fatalf("20 resolved must use the bankroll cap, not the uncalibrated one: %+v", got)
	}
	// A smaller bankroll's 10% cap still binds before the $100 cap.
	th.ResolvedTheses = 19
	small := Recommend(&th, 500)
	if small.USD != 50 || small.CappedBy != CappedBankroll {
		t.Fatalf("a $500 bankroll is capped at $50 by the 10%% bankroll rule: %+v", small)
	}
}

func TestSizingStabilityBlockIsReported(t *testing.T) {
	th := Thesis{MarketID: "100", Side: "YES", PBlend: 0.60, PMarket: 0.40,
		AskYes: 0.40, AskNo: 0.60, Liquidity: 100_000, SizingBlocked: "sizing blocked: forecast IQR 0.30 exceeds 0.15"}
	got := Recommend(&th, 1000)
	if !got.Skipped || got.USD != 0 || got.Reason != th.SizingBlocked {
		t.Fatalf("stability block must skip with its reason: %+v", got)
	}
}

// Replay the Huang and Anthropic failure-case forecasts from the 2026-12-20
// review logs. Both old sizings ($116/$102 and $388/$397) exceeded $100 while
// the desk was uncalibrated; the capped, fee/spread-aware sizing must return
// $0 or at most $100 for each.
func TestSizingReplaysHuangAnthropicFailureCases(t *testing.T) {
	cases := []struct {
		name    string
		thesis  Thesis
		oldSize float64
	}{
		{
			name: "Anthropic $2.25T r300 NO (old $116)",
			thesis: Thesis{MarketID: "6072056", Side: "NO", PBlend: 0.4131, PMarket: 0.4585,
				AskYes: 0.46, AskNo: 0.543, FeeNo: 0.028, Spread: 0.003, Liquidity: 1_000_000},
			oldSize: 116,
		},
		{
			name: "Anthropic $2.25T r310 YES (old $102)",
			thesis: Thesis{MarketID: "6072056", Side: "YES", PBlend: 0.437, PMarket: 0.385,
				AskYes: 0.386, AskNo: 0.616, FeeYes: 0.0317, Spread: 0.002, Liquidity: 1_000_000},
			oldSize: 102,
		},
		{
			name: "Huang 4-affairs YES 13290 (old $388)",
			thesis: Thesis{MarketID: "6999516", Side: "YES", PBlend: 0.624, PMarket: 0.43,
				AskYes: 0.44, AskNo: 0.58, FeeYes: 0.0066, Spread: 0.02, Liquidity: 1_000_000},
			oldSize: 388,
		},
		{
			name: "Huang 5-affairs NO 23367 (old $397)",
			thesis: Thesis{MarketID: "6999517", Side: "NO", PBlend: 0.3063, PMarket: 0.4725,
				AskYes: 0.48, AskNo: 0.537, FeeNo: 0.0056, Spread: 0.02, Liquidity: 1_000_000},
			oldSize: 397,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Recommend(&c.thesis, 10_000)
			if got.USD > UncalibratedStakeCapUSD+1e-9 {
				t.Fatalf("sizing.usd = $%.2f exceeds the $%.0f uncalibrated cap (old was $%.0f): %+v",
					got.USD, UncalibratedStakeCapUSD, c.oldSize, got)
			}
			if got.Skipped && got.USD != 0 {
				t.Fatalf("a skipped sizing must be $0: %+v", got)
			}
		})
	}
}
