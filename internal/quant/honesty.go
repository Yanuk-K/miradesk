package quant

import (
	"math"
	"sort"
)

// Honesty is the part of the statistics that asks whether a result could have
// come from luck. The desk tries many ideas; without this, the best of fifty
// looks like skill.
//
// The formulas are the standard ones and are cited so they can be checked
// against the sources rather than trusted because they are in this file:
//
//   - Sharpe: mean/σ of per-period returns, optionally annualised.
//   - Its t-statistic: t = SR·√n (Lo 2002, "The Statistics of Sharpe Ratios"),
//     which is the i.i.d. case; returns are not i.i.d. in practice, so treat it
//     as an upper bound on significance rather than a p-value.
//   - PSR (probabilistic Sharpe): Bailey & López de Prado (2012), which adjusts
//     for skew and kurtosis and answers "what is the chance the true SR exceeds
//     a benchmark?"
//   - Deflated SR: Bailey & López de Prado (2014), the same test against the
//     expected maximum of N independent trials. This is the one that matters
//     for a desk that posts ideas in a loop.
type Honesty struct {
	Periods           int     `json:"periods"`
	Sharpe            float64 `json:"sharpe"`
	SharpeAnnual      float64 `json:"sharpe_annualized"`
	TStat             float64 `json:"t_stat"`
	PSR               float64 `json:"psr"`          // P(true SR > 0)
	Deflated          float64 `json:"deflated_sr"`  // P(true SR > E[max of N trials])
	BenchmarkSR       float64 `json:"benchmark_sr"` // E[max] used by Deflated
	Trials            int     `json:"trials"`
	ExpectedShortfall float64 `json:"expected_shortfall"`
	TimeUnderWater    float64 `json:"time_under_water"`
	MaxDrawdown       float64 `json:"max_drawdown"`
	// Enough is false when the sample cannot support a verdict: fewer than 30
	// periods, or fewer than the 30 closed trades the desk requires. A number
	// printed from a sample this small is arithmetic on noise.
	Enough bool   `json:"enough"`
	Note   string `json:"note,omitempty"`
}

// Summarize computes the honesty statistics of a per-period return series.
// `trials` is how many strategies (or parameter settings) were tried before
// this one was picked; passing 1 means "this was the only idea".
func Summarize(returns []float64, trials int) Honesty {
	h := Honesty{Periods: len(returns), Trials: max(trials, 1)}
	if len(returns) < 2 {
		h.Note = "fewer than two periods: nothing to test"
		return h
	}
	mean, sd := MeanStd(returns)
	if sd == 0 {
		h.Note = "no variance in returns"
		return h
	}
	h.Sharpe = mean / sd
	h.SharpeAnnual = h.Sharpe * math.Sqrt(252)
	h.TStat = h.Sharpe * math.Sqrt(float64(len(returns)))

	skew, kurt := moments(returns, mean, sd)
	h.PSR = psr(h.Sharpe, len(returns), skew, kurt, 0)
	h.BenchmarkSR = expectedMaxSharpe(h.Trials, float64(len(returns)))
	h.Deflated = psr(h.Sharpe, len(returns), skew, kurt, h.BenchmarkSR)

	equity := equityCurve(returns)
	h.MaxDrawdown = MaxDrawdown(equity)
	h.TimeUnderWater = timeUnderWater(equity)
	h.ExpectedShortfall = expectedShortfall(returns, 0.95)

	h.Enough = len(returns) >= 30
	if !h.Enough {
		h.Note = "fewer than 30 periods: a Sharpe or a PSR here is arithmetic on noise"
	}
	return h
}

// psr is the probabilistic Sharpe ratio: the chance the true Sharpe exceeds
// `benchmark`, adjusted for the sample's skew and kurtosis.
func psr(sr float64, n int, skew, kurt, benchmark float64) float64 {
	den := 1 - skew*sr + (kurt-1)/4*sr*sr
	if den <= 0 || n < 2 {
		return math.NaN()
	}
	z := (sr - benchmark) * math.Sqrt(float64(n-1)) / math.Sqrt(den)
	return normalCDF(z)
}

// expectedMaxSharpe is the expected maximum of `trials` independent Sharpe
// ratios drawn under the null, returned in Sharpe units by scaling the
// expectation in standard errors by the Sharpe's own standard error
// (1/sqrt(n-1) when the true Sharpe is zero). It is the benchmark a deflated
// Sharpe is measured against: with many tries, the best-looking result is
// expected to look good by chance.
func expectedMaxSharpe(trials int, n float64) float64 {
	if trials <= 1 || n <= 1 {
		return 0
	}
	const euler = 0.5772156649015329
	nn := float64(trials)
	z1 := inverseNormal(1 - 1/nn)
	z2 := inverseNormal(1 - 1/(nn*math.E))
	return ((1-euler)*z1 + euler*z2) / math.Sqrt(n-1)
}

func normalCDF(z float64) float64 { return 0.5 * math.Erfc(-z/math.Sqrt2) }

// inverseNormal is the Acklam approximation of the standard normal quantile:
// accurate to ~1e-9 across the range used here, and no dependency.
func inverseNormal(p float64) float64 {
	if p <= 0 {
		return math.Inf(-1)
	}
	if p >= 1 {
		return math.Inf(1)
	}
	a := []float64{-3.969683028665376e+01, 2.209460984245205e+02, -2.759285104469687e+02, 1.383577518672690e+02, -3.066479806614716e+01, 2.506628277459239e+00}
	b := []float64{-5.447609879822406e+01, 1.615858368580409e+02, -1.556989798598866e+02, 6.680131188771972e+01, -1.328068155288572e+01}
	c := []float64{-7.784894002430293e-03, -3.223964580411365e-01, -2.400758277161838e+00, -2.549732539343734e+00, 4.374664141464968e+00, 2.938163982698783e+00}
	d := []float64{7.784695709041462e-03, 3.224671290700398e-01, 2.445134137142996e+00, 3.754408661907416e+00}
	const plow, phigh = 0.02425, 1 - 0.02425
	switch {
	case p < plow:
		q := math.Sqrt(-2 * math.Log(p))
		return (((((c[0]*q+c[1])*q+c[2])*q+c[3])*q+c[4])*q + c[5]) / ((((d[0]*q+d[1])*q+d[2])*q+d[3])*q + 1)
	case p > phigh:
		q := math.Sqrt(-2 * math.Log(1-p))
		return -(((((c[0]*q+c[1])*q+c[2])*q+c[3])*q+c[4])*q + c[5]) / ((((d[0]*q+d[1])*q+d[2])*q+d[3])*q + 1)
	}
	q := p - 0.5
	r := q * q
	return (((((a[0]*r+a[1])*r+a[2])*r+a[3])*r+a[4])*r + a[5]) * q / (((((b[0]*r+b[1])*r+b[2])*r+b[3])*r+b[4])*r + 1)
}

func moments(x []float64, mean, sd float64) (skew, kurt float64) {
	n := float64(len(x))
	for _, v := range x {
		z := (v - mean) / sd
		skew += z * z * z
		kurt += z * z * z * z
	}
	return skew / n, kurt / n
}

func equityCurve(returns []float64) []float64 {
	out := make([]float64, len(returns))
	eq := 1.0
	for i, r := range returns {
		eq *= 1 + r
		out[i] = eq
	}
	return out
}

// timeUnderWater is the longest run, as a fraction of the sample, in which the
// equity was below its previous peak. It answers a different question from max
// drawdown: not how deep the hole was, but how long the strategy was wrong.
func timeUnderWater(equity []float64) float64 {
	if len(equity) == 0 {
		return 0
	}
	peak, longest, run := equity[0], 0, 0
	for i, v := range equity {
		if i == 0 {
			continue // the first observation is the peak it starts from
		}
		if v > peak {
			peak = v
			run = 0
			continue
		}
		run++
		if run > longest {
			longest = run
		}
	}
	return float64(longest) / float64(len(equity))
}

// expectedShortfall is the mean of the worst (1-level) of returns: the average
// loss on a bad day, which is what a tail actually costs.
func expectedShortfall(returns []float64, level float64) float64 {
	if len(returns) == 0 {
		return 0
	}
	sorted := append([]float64(nil), returns...)
	sort.Float64s(sorted)
	// Round rather than floor: 1-0.9 is 0.09999999999999998 in binary, and
	// flooring would take one observation where the caller asked for ten per
	// cent of the sample.
	cut := int(math.Round(float64(len(sorted)) * (1 - level)))
	if cut < 1 {
		cut = 1
	}
	sum := 0.0
	for _, v := range sorted[:cut] {
		sum += v
	}
	return sum / float64(cut)
}

// WilsonLower is the lower bound of the Wilson score interval for a win rate
// observed as `wins` out of `n`. It is the honest number for a binary payoff:
// 21 wins out of 21 does not mean a 100% win rate, it means the rate is above
// the bound and no sharper than that. z = 1.96 gives a 95% one-sided bound.
//
// Prefer this to a Sharpe ratio whenever the outcome is all-or-nothing, because
// a single loss at 0.97 erases 33 wins: the Gaussian machinery that makes a
// Sharpe interpretable assumes a symmetry binary payoffs do not have.
func WilsonLower(wins, n int, z float64) float64 {
	if n <= 0 {
		return 0
	}
	p := float64(wins) / float64(n)
	nn := float64(n)
	den := 1 + z*z/nn
	centre := p + z*z/(2*nn)
	margin := z * math.Sqrt(p*(1-p)/nn+z*z/(4*nn*nn))
	return math.Max(0, (centre-margin)/den)
}
