package quant

import (
	"math"
	"testing"
)

func TestInverseNormal(t *testing.T) {
	for _, c := range []struct{ p, want float64 }{
		{0.975, 1.959964}, {0.5, 0}, {0.025, -1.959964}, {0.99, 2.326348},
	} {
		if got := inverseNormal(c.p); math.Abs(got-c.want) > 1e-4 {
			t.Errorf("inverseNormal(%v) = %v, want %v", c.p, got, c.want)
		}
	}
}

// A series that drifts up with little noise has a Sharpe far from zero and a
// t-statistic that grows with the sample.
func TestSummarizeFindsASignal(t *testing.T) {
	var r []float64
	for i := 0; i < 60; i++ {
		r = append(r, 0.01+0.001*math.Sin(float64(i)))
	}
	h := Summarize(r, 1)
	if h.Sharpe < 5 || h.TStat < 30 {
		t.Fatalf("a steady drift read as Sharpe %v t %v", h.Sharpe, h.TStat)
	}
	if h.PSR < 0.99 {
		t.Fatalf("PSR %v on a clean drift", h.PSR)
	}
	if !h.Enough {
		t.Fatal("60 periods should be enough")
	}
}

// The deflated Sharpe is what a desk with many ideas must use: the same series
// looks far less convincing after 100 trials than after 1.
func TestManyTrialsDeflateTheResult(t *testing.T) {
	var r []float64
	for i := 0; i < 40; i++ {
		// A modest drift a single idea could claim, with noise.
		r = append(r, 0.002+0.01*math.Sin(float64(i)*2.1))
	}
	one := Summarize(r, 1)
	many := Summarize(r, 100)
	if !(many.Deflated < one.Deflated) {
		t.Fatalf("100 trials (%v) was not less convincing than 1 (%v)", many.Deflated, one.Deflated)
	}
	if many.BenchmarkSR <= one.BenchmarkSR {
		t.Fatalf("benchmark did not rise with trials: %v vs %v", one.BenchmarkSR, many.BenchmarkSR)
	}
}

// A flat sample cannot support a verdict, and says so.
func TestSummarizeRefusesAShortSample(t *testing.T) {
	h := Summarize([]float64{0.01, -0.02, 0.0, 0.03}, 1)
	if h.Enough {
		t.Fatal("four periods were called enough")
	}
	if h.Note == "" {
		t.Fatal("no note explaining why")
	}
}

func TestExpectedShortfallIsTheTailMean(t *testing.T) {
	r := []float64{-0.10, -0.05, 0.0, 0.01, 0.02, 0.03, 0.04, 0.05, 0.06, 0.07,
		-0.20, 0.01, 0.02, 0.03, 0.04, 0.05, 0.06, 0.07, 0.08, 0.09}
	got := expectedShortfall(r, 0.9) // worst 10% = worst two: -0.20 and -0.10
	if math.Abs(got-(-0.15)) > 1e-9 {
		t.Fatalf("ES = %v, want -0.15", got)
	}
}

func TestTimeUnderWater(t *testing.T) {
	if got := timeUnderWater([]float64{1, 1.1, 1.2, 1.3}); got != 0 {
		t.Fatalf("a series at its high is under water %v of the time", got)
	}
	// Peak at index 1, then four observations below it: 4/6 of the sample.
	got := timeUnderWater([]float64{1.0, 1.2, 1.1, 1.15, 1.18, 1.19})
	if math.Abs(got-4.0/6.0) > 1e-9 {
		t.Fatalf("time under water = %v, want 4/6", got)
	}
}

func TestWilsonLowerRefusesToBelieveAPerfectRecord(t *testing.T) {
	// 21 of 21: the point estimate is 1.0, the bound is not.
	got := WilsonLower(21, 21, 1.96)
	if got > 0.87 || got < 0.80 {
		t.Fatalf("Wilson lower bound on 21/21 = %v, want ~0.84", got)
	}
	// The bound tightens with the sample.
	if WilsonLower(210, 210, 1.96) <= got {
		t.Fatal("a ten times larger perfect sample did not raise the bound")
	}
	if WilsonLower(0, 10, 1.96) != 0 {
		t.Fatal("no wins should bound at zero")
	}
}
