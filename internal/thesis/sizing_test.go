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
			// the ask. Without the shrink this would have been sized, so the
			// skip proves the shrink is applied.
			name: "shrink removes an edge the spread already ate",
			thesis: Thesis{MarketID: "100", Side: "YES", PBlend: 0.65, PMarket: 0.425,
				AskYes: 0.55, AskNo: 0.50, Liquidity: 100_000},
			bankroll: 100_000, wantUSD: 0, wantSkip: true, wantPUsed: 0.5375,
			wantPrice: 0.55, wantKelly: (0.5375 - 0.55) / 0.45,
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
