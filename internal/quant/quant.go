// Package quant has the small set of indicators and statistics the agent
// uses to summarize series without shipping raw data to the LLM.
package quant

import (
	"math"
	"sort"
)

func SMA(x []float64, n int) []float64 {
	out := make([]float64, len(x))
	var sum float64
	for i, v := range x {
		sum += v
		if i >= n {
			sum -= x[i-n]
		}
		if i >= n-1 {
			out[i] = sum / float64(n)
		} else {
			out[i] = math.NaN()
		}
	}
	return out
}

func EMA(x []float64, n int) []float64 {
	out := make([]float64, len(x))
	k := 2 / float64(n+1)
	for i, v := range x {
		if i == 0 {
			out[i] = v
			continue
		}
		out[i] = v*k + out[i-1]*(1-k)
	}
	return out
}

// RSI (Wilder) of period n.
func RSI(x []float64, n int) []float64 {
	out := make([]float64, len(x))
	for i := range out {
		out[i] = math.NaN()
	}
	if len(x) <= n {
		return out
	}
	var gain, loss float64
	for i := 1; i <= n; i++ {
		d := x[i] - x[i-1]
		if d > 0 {
			gain += d
		} else {
			loss -= d
		}
	}
	gain /= float64(n)
	loss /= float64(n)
	rsi := func() float64 {
		if loss == 0 {
			return 100
		}
		return 100 - 100/(1+gain/loss)
	}
	out[n] = rsi()
	for i := n + 1; i < len(x); i++ {
		d := x[i] - x[i-1]
		g, l := math.Max(d, 0), math.Max(-d, 0)
		gain = (gain*float64(n-1) + g) / float64(n)
		loss = (loss*float64(n-1) + l) / float64(n)
		out[i] = rsi()
	}
	return out
}

// ATR (Wilder) of period n.
func ATR(high, low, close []float64, n int) []float64 {
	out := make([]float64, len(close))
	var atr float64
	for i := range close {
		tr := high[i] - low[i]
		if i > 0 {
			tr = math.Max(tr, math.Max(math.Abs(high[i]-close[i-1]), math.Abs(low[i]-close[i-1])))
		}
		switch {
		case i < n:
			atr += tr / float64(n)
			out[i] = math.NaN()
			if i == n-1 {
				out[i] = atr
			}
		default:
			atr = (atr*float64(n-1) + tr) / float64(n)
			out[i] = atr
		}
	}
	return out
}

func LogReturns(x []float64) []float64 {
	var out []float64
	for i := 1; i < len(x); i++ {
		if x[i-1] > 0 && x[i] > 0 {
			out = append(out, math.Log(x[i]/x[i-1]))
		}
	}
	return out
}

func MeanStd(x []float64) (float64, float64) {
	if len(x) == 0 {
		return 0, 0
	}
	var s float64
	for _, v := range x {
		s += v
	}
	m := s / float64(len(x))
	if len(x) < 2 {
		return m, 0
	}
	var v float64
	for _, a := range x {
		v += (a - m) * (a - m)
	}
	return m, math.Sqrt(v / float64(len(x)-1))
}

// AnnualizedVol from log returns sampled every barSeconds.
func AnnualizedVol(closes []float64, barSeconds float64) float64 {
	_, sd := MeanStd(LogReturns(closes))
	if barSeconds <= 0 {
		return 0
	}
	return sd * math.Sqrt(365*24*3600/barSeconds)
}

func MaxDrawdown(x []float64) float64 {
	peak, mdd := math.Inf(-1), 0.0
	for _, v := range x {
		peak = math.Max(peak, v)
		if peak > 0 {
			mdd = math.Min(mdd, v/peak-1)
		}
	}
	return mdd
}

// Pearson correlation of two equal-length series.
func Corr(a, b []float64) float64 {
	n := min(len(a), len(b))
	if n < 3 {
		return math.NaN()
	}
	ma, sa := MeanStd(a[:n])
	mb, sb := MeanStd(b[:n])
	if sa == 0 || sb == 0 {
		return math.NaN()
	}
	var c float64
	for i := 0; i < n; i++ {
		c += (a[i] - ma) * (b[i] - mb)
	}
	return c / float64(n-1) / (sa * sb)
}

// Align resamples several (t, v) series onto a common grid of step seconds
// using last-observation-carried-forward; grid starts at the latest first
// timestamp so every series has data.
func Align(ts [][]int64, vs [][]float64, step int64) ([]int64, [][]float64) {
	if len(ts) == 0 || step <= 0 {
		return nil, nil
	}
	var start, end int64 = math.MinInt64, math.MaxInt64
	for _, t := range ts {
		if len(t) == 0 {
			return nil, nil
		}
		start = max(start, t[0])
		end = min(end, t[len(t)-1])
	}
	if end <= start {
		return nil, nil
	}
	start = start / step * step
	var grid []int64
	for t := start; t <= end; t += step {
		grid = append(grid, t)
	}
	out := make([][]float64, len(ts))
	for k := range ts {
		out[k] = make([]float64, len(grid))
		j := 0
		for i, g := range grid {
			for j+1 < len(ts[k]) && ts[k][j+1] <= g {
				j++
			}
			out[k][i] = vs[k][j]
		}
	}
	return grid, out
}

// Downsample keeps at most n evenly spaced indexes (always including the last).
func Downsample(length, n int) []int {
	if length <= n || n <= 0 {
		idx := make([]int, length)
		for i := range idx {
			idx[i] = i
		}
		return idx
	}
	step := float64(length-1) / float64(n-1)
	seen := map[int]bool{}
	var idx []int
	for i := 0; i < n; i++ {
		k := int(math.Round(float64(i) * step))
		if !seen[k] {
			seen[k] = true
			idx = append(idx, k)
		}
	}
	sort.Ints(idx)
	return idx
}

func Last(x []float64) float64 {
	for i := len(x) - 1; i >= 0; i-- {
		if !math.IsNaN(x[i]) {
			return x[i]
		}
	}
	return math.NaN()
}

func Round(f float64, p int) float64 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	m := math.Pow(10, float64(p))
	return math.Round(f*m) / m
}
