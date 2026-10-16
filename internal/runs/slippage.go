package runs

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/miramarket"
)

// Slippage calibration: each completed live fill is compared with the
// market price when the order was decided (intent time), so backtests can
// default to the slippage and fees the account actually gets.

// SlipObs is one live fill against the price at its intent.
type SlipObs struct {
	Venue    string  `json:"venue"`
	Leg      string  `json:"leg"`
	Node     string  `json:"node"`
	Side     string  `json:"side"`
	IntentMs int64   `json:"intent_ms"`
	Ref      float64 `json:"ref_price"`
	Fill     float64 `json:"fill_price"`
	Bps      float64 `json:"slippage_bps"` // + = worse than the reference
	LatencyS float64 `json:"latency_s"`
	USD      float64 `json:"usd"`
}

// PriceSource answers "what was the price of token at t" for a venue; the
// replay passes its loaded series, calibration fetches history.
type PriceSource func(ctx context.Context, venue, token string, at time.Time) (float64, bool)

// HistoryPrices is a PriceSource backed by venue history (1-minute bars).
func HistoryPrices(h *markets.Hub) PriceSource {
	return func(ctx context.Context, venue, token string, at time.Time) (float64, bool) {
		switch venue {
		case "polymarket":
			pts, err := h.PM.HistoryRange(ctx, token, at.Add(-20*time.Minute).Unix(), at.Add(time.Minute).Unix(), 1)
			if err != nil {
				return 0, false
			}
			px, ok := 0.0, false
			for _, p := range pts {
				if p.T <= at.Unix() {
					px, ok = p.P, true
				}
			}
			return px, ok
		case "hyperliquid":
			coin := strings.TrimPrefix(token, "hl:")
			cs, err := h.HL.Candles(ctx, coin, "1m", at.Add(-10*time.Minute), at.Add(time.Minute))
			if err != nil {
				return 0, false
			}
			px, ok := 0.0, false
			for _, k := range cs {
				// the minute containing the intent: its open is the last
				// price known before the decision.
				if k.T <= at.UnixMilli() {
					px, ok = k.Open, true
				}
			}
			return px, ok
		}
		return 0, false
	}
}

// Observe measures every completed fill of a run with a known price.
func Observe(ctx context.Context, an *Analysis, prices PriceSource) []SlipObs {
	tokenOf := map[string]string{}
	for _, l := range an.Legs {
		tokenOf[l.Label] = l.Token
	}
	var out []SlipObs
	for _, t := range an.Trades {
		if t.Status != "completed" || t.Price <= 0 || (t.Venue != "polymarket" && t.Venue != "hyperliquid") {
			continue
		}
		tok := tokenOf[t.Leg]
		if tok == "" {
			continue
		}
		intent := t.AtMs - int64(t.LatencyS*1000)
		ref, ok := prices(ctx, t.Venue, tok, time.UnixMilli(intent))
		if !ok || ref <= 0 {
			continue
		}
		sign := 1.0
		if t.Side == "sell" {
			sign = -1
		}
		out = append(out, SlipObs{Venue: t.Venue, Leg: t.Leg, Node: t.Node, Side: t.Side, IntentMs: intent, Ref: ref, Fill: t.Price,
			Bps: round(sign*(t.Price/ref-1)*1e4, 1), LatencyS: t.LatencyS, USD: t.USD})
	}
	return out
}

type VenueCal struct {
	Venue          string  `json:"venue"`
	Fills          int     `json:"fills"`
	MedianBps      float64 `json:"median_slippage_bps"`
	MeanBps        float64 `json:"mean_slippage_bps"`
	P75Bps         float64 `json:"p75_slippage_bps"`
	MedianLatencyS float64 `json:"median_latency_s"`
	FeeRate        float64 `json:"fee_rate_per_side"`
	FeeLegs        int     `json:"fee_legs"`
}

type Calibration struct {
	At     time.Time  `json:"at"`
	Runs   int        `json:"runs"`
	Venues []VenueCal `json:"venues"`
	Obs    []SlipObs  `json:"observations,omitempty"`
	Note   string     `json:"note,omitempty"`
}

// Venue returns the calibration for one venue (zero value when none).
func (c *Calibration) Venue(v string) VenueCal {
	if c != nil {
		for _, x := range c.Venues {
			if x.Venue == v {
				return x
			}
		}
	}
	return VenueCal{Venue: v}
}

var calMu sync.Mutex

func slipKey(runID string) string { return "mm_slip:" + runID }

// Calibration measures slippage on the account's live runs (the most recent
// 40 with fills; demo fills are simulated and skipped). Observations of
// finished runs are cached per run.
func (b *Book) Calibration(ctx context.Context, h *markets.Hub, refresh bool) (*Calibration, error) {
	calMu.Lock()
	defer calMu.Unlock()
	if !refresh && b.cal != nil && time.Since(b.cal.At) < 10*time.Minute {
		return b.cal, nil
	}
	items, err := b.strategies(ctx, false)
	if err != nil {
		return nil, err
	}
	prices := HistoryPrices(h)
	cal := &Calibration{At: time.Now()}
	n := 0
	for _, it := range items {
		if it.LiveMode != "live" || it.RunID == "" || !miramarket.Terminal(it.RunStatus) {
			continue
		}
		if n >= 40 {
			break
		}
		var obs []SlipObs
		raw, err := b.Store.Get(ctx, slipKey(it.RunID))
		if err != nil || raw == "" || json.Unmarshal([]byte(raw), &obs) != nil {
			a := b.cachedAnalysis(ctx, it)
			if a == nil {
				continue // not synced yet
			}
			obs = Observe(ctx, a, prices)
			if js, err := json.Marshal(obs); err == nil {
				_ = b.Store.Put(ctx, slipKey(it.RunID), string(js))
			}
		}
		if len(obs) > 0 {
			n++
			cal.Obs = append(cal.Obs, obs...)
		}
	}
	cal.Runs = n
	byVenue := map[string][]SlipObs{}
	for _, o := range cal.Obs {
		byVenue[o.Venue] = append(byVenue[o.Venue], o)
	}
	for _, v := range []string{"polymarket", "hyperliquid", "base_stocks"} {
		vc := VenueCal{Venue: v}
		vc.FeeRate, vc.FeeLegs = b.FeeRate(ctx, v)
		vc.FeeRate = round(vc.FeeRate, 5)
		if os := byVenue[v]; len(os) > 0 {
			var bps, lat []float64
			sum := 0.0
			for _, o := range os {
				bps = append(bps, o.Bps)
				sum += o.Bps
				if o.LatencyS > 0 {
					lat = append(lat, o.LatencyS)
				}
			}
			vc.Fills = len(os)
			vc.MedianBps, vc.P75Bps = round(quantile(bps, 0.5), 1), round(quantile(bps, 0.75), 1)
			vc.MeanBps = round(sum/float64(len(os)), 1)
			vc.MedianLatencyS = round(quantile(lat, 0.5), 1)
		}
		if vc.Fills > 0 || vc.FeeLegs > 0 {
			cal.Venues = append(cal.Venues, vc)
		}
	}
	if len(cal.Obs) < 10 {
		cal.Note = fmt.Sprintf("Only %d measured live fills; treat the calibration as rough.", len(cal.Obs))
	}
	b.cal = cal
	return cal, nil
}

func quantile(xs []float64, q float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	pos := q * float64(len(s)-1)
	lo := int(math.Floor(pos))
	hi := min(lo+1, len(s)-1)
	return s[lo] + (s[hi]-s[lo])*(pos-float64(lo))
}
