package runs

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/miramarket"
	"github.com/Yanuk-K/miradesk/internal/strategy"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// Post-trade metrics, phase 2: per-leg excursions (MAE/MFE) from price
// history, closing-line value on Polymarket legs, funding actually paid and
// liquidation distance on perps; and across the track record, Brier score,
// realized edge and a reliability table over resolved Polymarket legs, and
// Sharpe/Sortino once there are enough daily points.

type LegStats struct {
	Leg      string  `json:"leg"`
	Venue    string  `json:"venue"`
	Token    string  `json:"token"`
	Side     string  `json:"side"` // long | short
	Entry    float64 `json:"entry"`
	HoldFrom string  `json:"hold_from"`
	HoldTo   string  `json:"hold_to"`
	// Worst and best move of the position while held, % of entry
	// (MAE ≤ 0 ≤ MFE).
	MAEPct *float64 `json:"mae_pct,omitempty"`
	MFEPct *float64 `json:"mfe_pct,omitempty"`
	// Closing-line value (Polymarket): the last price before resolution (or
	// the current price while open) minus the entry, in points.
	Close     float64  `json:"closing_price,omitempty"`
	CloseKind string   `json:"closing_kind,omitempty"` // pre-resolution | current
	CLVPts    *float64 `json:"clv_pts,omitempty"`
	Resolved  *float64 `json:"resolved,omitempty"`
	// Perps.
	Leverage      float64  `json:"leverage,omitempty"`
	FundingUSD    *float64 `json:"funding_usd,omitempty"` // received (+) / paid (−) during the hold
	LiqDistPct    *float64 `json:"liq_distance_at_entry_pct,omitempty"`
	MinLiqDistPct *float64 `json:"closest_to_liq_pct,omitempty"`
	Note          string   `json:"note,omitempty"`
}

type RunStats struct {
	Version int        `json:"version"`
	RunID   string     `json:"run_id"`
	Legs    []LegStats `json:"legs"`
	At      time.Time  `json:"at"`
}

// Extras are optional sources the run history doesn't hold itself.
type Extras struct {
	// Funding sums the account's funding payments for a coin in a window
	// (received +, paid −); ok=false when unknown.
	Funding func(ctx context.Context, coin string, from, to time.Time) (float64, bool)
	// Graph returns the strategy graph behind a run (for perp side and
	// leverage); nil skips it.
	Graph func(ctx context.Context, an *Analysis) (*strategy.Strategy, error)
}

const statsVersion = 5 // 5: resolved legs end at the real resolution time

func statsKey(runID string) string { return "mm_stats:" + runID }

// Stats computes (or loads) per-leg metrics for a run.
func (b *Book) Stats(ctx context.Context, h *markets.Hub, an *Analysis, ex Extras) (*RunStats, error) {
	terminal := miramarket.Terminal(an.RunStatus)
	if terminal && b.Store != nil {
		if raw, err := b.Store.Get(ctx, statsKey(an.RunID)); err == nil && raw != "" {
			var rs RunStats
			if json.Unmarshal([]byte(raw), &rs) == nil && rs.Version == statsVersion {
				return &rs, nil
			}
		}
	}
	rs := &RunStats{Version: statsVersion, RunID: an.RunID, Legs: []LegStats{}, At: time.Now()}
	end := time.Now().UTC()
	if t, err := time.Parse("2006-01-02 15:04:05", an.EndedAt); err == nil {
		end = t
	}
	var graph *strategy.Strategy
	for _, l := range an.Legs {
		if l.Venue == "hyperliquid" && ex.Graph != nil {
			graph, _ = ex.Graph(ctx, an)
			break
		}
	}
	for _, l := range an.Legs {
		if l.firstAt == 0 || l.EntryPrice <= 0 || (l.Venue != "polymarket" && l.Venue != "hyperliquid") {
			continue
		}
		from := time.UnixMilli(l.firstAt).UTC()
		to := end
		if l.Exit == "sold" || l.Exit == "rotated" {
			if l.lastAt > l.firstAt {
				to = time.UnixMilli(l.lastAt).UTC()
			}
		}
		if l.Exit == "open" {
			to = time.Now().UTC()
		}
		ls := LegStats{Leg: l.Label, Venue: l.Venue, Token: l.Token, Side: "long", Entry: l.EntryPrice, Resolved: l.Resolved,
			HoldFrom: from.Format("2006-01-02 15:04"), HoldTo: to.Format("2006-01-02 15:04")}
		switch l.Venue {
		case "polymarket":
			pmLeg(ctx, h, &ls, from, to)
		case "hyperliquid":
			hlLeg(ctx, h, &ls, graph, from, to, ex)
		}
		rs.Legs = append(rs.Legs, ls)
	}
	if terminal && b.Store != nil {
		if js, err := json.Marshal(rs); err == nil {
			_ = b.Store.Put(ctx, statsKey(an.RunID), string(js))
		}
	}
	return rs, nil
}

func excursions(ls *LegStats, lo, hi float64) {
	if ls.Entry <= 0 || lo <= 0 || hi <= 0 {
		return
	}
	mae, mfe := (lo/ls.Entry-1)*100, (hi/ls.Entry-1)*100
	if ls.Side == "short" {
		mae, mfe = -(hi/ls.Entry-1)*100, -(lo/ls.Entry-1)*100
	}
	mae, mfe = round(math.Min(mae, 0), 2), round(math.Max(mfe, 0), 2)
	ls.MAEPct, ls.MFEPct = &mae, &mfe
}

func pmLeg(ctx context.Context, h *markets.Hub, ls *LegStats, from, to time.Time) {
	// A resolved market's position ends at resolution, not today: when the
	// market closed (Gamma closedTime), else up to 4 days past its end date.
	var end time.Time
	known := false
	if ls.Resolved != nil {
		end = to
		if ms, err := h.PM.MarketsByToken(ctx, []string{ls.Token}); err == nil && len(ms) > 0 {
			if t, ok := polymarket.ParseTime(ms[0].ResolvedAt); ok {
				end, known = t, true
			} else if t, err := time.Parse(time.RFC3339, ms[0].EndDate); err == nil {
				end = t
			}
		}
		slack := 4 * 24 * time.Hour
		if known {
			slack = time.Hour
		}
		if cap := end.Add(slack); to.After(cap) && cap.After(from) {
			to = cap
			ls.HoldTo = to.Format("2006-01-02 15:04")
		}
	}
	span := to.Sub(from)
	fid := max(1, int(span.Minutes()/300))
	pts, err := h.PM.HistoryRange(ctx, ls.Token, from.Unix(), to.Add(time.Minute).Unix(), fid)
	if err == nil {
		lo, hi := math.Inf(1), math.Inf(-1)
		for _, p := range pts {
			if p.T < from.Unix() || p.T > to.Unix()+60 {
				continue
			}
			lo, hi = math.Min(lo, p.P), math.Max(hi, p.P)
		}
		if !math.IsInf(lo, 0) {
			// include the fill itself, so a one-point window still has a range
			excursions(ls, math.Min(lo, ls.Entry), math.Max(hi, ls.Entry))
		}
	}
	// Closing line: the last price before the resolution jump (searched
	// around the market's end date), or the current price while it is open.
	now := time.Now()
	if ls.Resolved != nil {
		lo := max(end.Add(-10*24*time.Hour).Unix(), from.Unix())
		hi := min(end.Add(4*24*time.Hour).Unix(), now.Unix())
		if known {
			hi = min(end.Unix(), now.Unix())
		}
		hist, err := h.PM.HistoryRange(ctx, ls.Token, lo, hi, 60)
		if err != nil {
			return
		}
		for i := len(hist) - 1; i >= 0; i-- {
			if p := hist[i].P; p > 0.02 && p < 0.98 {
				ls.Close, ls.CloseKind = p, "pre-resolution"
				break
			}
		}
	} else {
		hist, err := h.PM.HistoryRange(ctx, ls.Token, now.Add(-24*time.Hour).Unix(), now.Unix(), 10)
		if err != nil || len(hist) == 0 {
			return
		}
		ls.Close, ls.CloseKind = hist[len(hist)-1].P, "current"
	}
	if ls.Close > 0 {
		clv := round((ls.Close-ls.Entry)*100, 2)
		ls.CLVPts = &clv
	}
}

func hlLeg(ctx context.Context, h *markets.Hub, ls *LegStats, g *strategy.Strategy, from, to time.Time, ex Extras) {
	coin := strings.TrimPrefix(ls.Token, "hl:")
	if g != nil {
		for _, n := range g.Nodes {
			if a := n.Action; a != nil && a.ActionType == strategy.ActBuy && a.Target.Market != nil && a.Target.Market.TokenID == ls.Token {
				ls.Leverage = float64(max(a.Target.Leverage, 1))
				if strings.EqualFold(a.Target.Market.OutcomeToken, "SHORT") {
					ls.Side = "short"
				}
				break
			}
		}
	} else {
		ls.Note = "side and leverage unknown (strategy graph unavailable); assumed long"
	}
	iv := "1m"
	switch span := to.Sub(from); {
	case span > 14*24*time.Hour:
		iv = "1h"
	case span > 3*24*time.Hour:
		iv = "15m"
	case span > 6*time.Hour:
		iv = "5m"
	}
	if cs, err := h.HL.Candles(ctx, coin, iv, from.Add(-time.Minute), to.Add(time.Minute)); err == nil && len(cs) > 0 {
		lo, hi := math.Inf(1), math.Inf(-1)
		for _, k := range cs {
			lo, hi = math.Min(lo, k.Low), math.Max(hi, k.High)
		}
		excursions(ls, lo, hi)
	}
	if ls.Leverage > 0 {
		maxLev := 0
		if _, p, err := h.HL.NormalizeCoin(ctx, coin); err == nil && p != nil {
			maxLev = p.MaxLeverage
		}
		mmr := 0.025
		if maxLev > 0 {
			mmr = 0.5 / float64(maxLev)
		}
		d := round((1/ls.Leverage-mmr)*100, 2)
		ls.LiqDistPct = &d
		if ls.MAEPct != nil {
			m := round(d+*ls.MAEPct, 2)
			ls.MinLiqDistPct = &m
		}
	}
	if ex.Funding != nil {
		if f, ok := ex.Funding(ctx, coin, from, to); ok {
			f = round(f, 4)
			ls.FundingUSD = &f
		}
	}
}

// ---- track-record quality ----

type ReliabilityBucket struct {
	Range    string  `json:"range"`
	N        int     `json:"n"`
	AvgEntry float64 `json:"avg_entry"`
	WinRate  float64 `json:"win_rate"`
}

type Quality struct {
	Mode         string              `json:"mode"`
	ResolvedLegs int                 `json:"resolved_polymarket_legs"`
	Brier        *float64            `json:"brier,omitempty"`    // entry price as the forecast
	EdgePts      *float64            `json:"edge_pts,omitempty"` // mean(outcome − entry) × 100
	Reliability  []ReliabilityBucket `json:"reliability"`
	CLVLegs      int                 `json:"clv_legs"`
	AvgCLVPts    *float64            `json:"avg_clv_pts,omitempty"`
	BeatClosePct *float64            `json:"beat_close_pct,omitempty"`
	AvgMAEPct    *float64            `json:"avg_mae_pct,omitempty"`
	AvgMFEPct    *float64            `json:"avg_mfe_pct,omitempty"`
	FundingUSD   *float64            `json:"perp_funding_usd,omitempty"`
	DailyPoints  int                 `json:"daily_points"`
	Sharpe       *float64            `json:"sharpe_annualized,omitempty"`
	Sortino      *float64            `json:"sortino_annualized,omitempty"`
	Measured     int                 `json:"runs_measured"`
	Pending      int                 `json:"runs_pending"`
	Legs         []LegStats          `json:"-"`
	Notes        []string            `json:"notes"`
}

// Quality aggregates over the loaded runs of a mode ("live", "demo", or all).
// Per-run price metrics are computed for at most budget uncached runs per
// call (they are cached once done); the rest are counted as pending.
func (b *Book) Quality(ctx context.Context, h *markets.Hub, mode string, ex Extras, budget int) (*Quality, error) {
	items, err := b.strategies(ctx, false)
	if err != nil {
		return nil, err
	}
	q := &Quality{Mode: mode, Reliability: []ReliabilityBucket{}, Notes: []string{}}
	type res struct{ p, o float64 }
	var resolved []res
	var clv, mae, mfe []float64
	funding, fundingN := 0.0, 0
	daily := map[string][2]float64{} // date -> pnl, principal
	for _, it := range items {
		if it.RunID == "" || (mode == "live" || mode == "demo") && it.LiveMode != mode {
			continue
		}
		an := b.cachedAnalysis(ctx, it)
		if an == nil {
			continue
		}
		if an.EndedAt != "" && len(an.Trades) > 0 {
			d := an.EndedAt[:10]
			v := daily[d]
			daily[d] = [2]float64{v[0] + an.PnLUSD, v[1] + an.PrincipalUSD}
		}
		for _, l := range an.Legs {
			if l.Venue == "polymarket" && l.Resolved != nil && l.EntryPrice > 0 && l.EntryPrice < 1 {
				resolved = append(resolved, res{l.EntryPrice, *l.Resolved})
			}
		}
		hasPath := false
		for _, l := range an.Legs {
			if l.Venue == "polymarket" || l.Venue == "hyperliquid" {
				hasPath = true
			}
		}
		if !hasPath {
			continue
		}
		cachedOnly := budget <= 0
		if !cachedOnly && miramarket.Terminal(an.RunStatus) {
			if raw, _ := b.Store.Get(ctx, statsKey(an.RunID)); raw == "" {
				budget--
			}
		}
		var rs *RunStats
		if cachedOnly {
			if raw, err := b.Store.Get(ctx, statsKey(an.RunID)); err == nil && raw != "" {
				var x RunStats
				if json.Unmarshal([]byte(raw), &x) == nil && x.Version == statsVersion {
					rs = &x
				}
			}
			if rs == nil {
				q.Pending++
				continue
			}
		} else if rs, err = b.Stats(ctx, h, an, ex); err != nil {
			q.Pending++
			continue
		}
		q.Measured++
		for _, ls := range rs.Legs {
			q.Legs = append(q.Legs, ls)
			if ls.CLVPts != nil && ls.CloseKind == "pre-resolution" {
				clv = append(clv, *ls.CLVPts)
			}
			if ls.MAEPct != nil {
				mae = append(mae, *ls.MAEPct)
				mfe = append(mfe, *ls.MFEPct)
			}
			if ls.FundingUSD != nil {
				funding += *ls.FundingUSD
				fundingN++
			}
		}
		if ctx.Err() != nil {
			break
		}
	}

	q.ResolvedLegs = len(resolved)
	if n := len(resolved); n > 0 {
		var bs, edge float64
		buckets := make([]struct{ n, p, w float64 }, 10)
		for _, r := range resolved {
			bs += (r.p - r.o) * (r.p - r.o)
			edge += r.o - r.p
			i := min(int(r.p*10), 9)
			buckets[i].n++
			buckets[i].p += r.p
			buckets[i].w += r.o
		}
		br, ed := round(bs/float64(n), 4), round(edge/float64(n)*100, 2)
		q.Brier, q.EdgePts = &br, &ed
		for i, bk := range buckets {
			if bk.n == 0 {
				continue
			}
			q.Reliability = append(q.Reliability, ReliabilityBucket{Range: fmt.Sprintf("%.1f–%.1f", float64(i)/10, float64(i+1)/10), N: int(bk.n),
				AvgEntry: round(bk.p/bk.n, 3), WinRate: round(bk.w/bk.n, 3)})
		}
		if n < 20 {
			q.Notes = append(q.Notes, fmt.Sprintf("Only %d resolved Polymarket legs: Brier, edge and the reliability table are noisy until there are dozens.", n))
		}
	}
	if len(clv) > 0 {
		q.CLVLegs = len(clv)
		avg, beat := mean(clv), 0
		for _, c := range clv {
			if c > 0 {
				beat++
			}
		}
		a, bp := round(avg, 2), round(float64(beat)/float64(len(clv))*100, 1)
		q.AvgCLVPts, q.BeatClosePct = &a, &bp
	}
	if len(mae) > 0 {
		a, f := round(mean(mae), 2), round(mean(mfe), 2)
		q.AvgMAEPct, q.AvgMFEPct = &a, &f
	}
	if fundingN > 0 {
		f := round(funding, 4)
		q.FundingUSD = &f
	}
	// Sharpe / Sortino on daily returns (PnL ÷ principal of runs ending
	// that day), only with at least 30 days.
	var rets []float64
	for _, v := range daily {
		if v[1] > 0 {
			rets = append(rets, v[0]/v[1])
		}
	}
	q.DailyPoints = len(rets)
	if len(rets) >= 30 {
		m, sd := mean(rets), stdev(rets)
		var down []float64
		for _, r := range rets {
			down = append(down, math.Min(r, 0))
		}
		dd := math.Sqrt(meanSq(down))
		if sd > 0 {
			s := round(m/sd*math.Sqrt(365), 2)
			q.Sharpe = &s
		}
		if dd > 0 {
			s := round(m/dd*math.Sqrt(365), 2)
			q.Sortino = &s
		}
	} else {
		q.Notes = append(q.Notes, fmt.Sprintf("Sharpe and Sortino need at least 30 days with finished runs (have %d).", len(rets)))
	}
	if q.Pending > 0 {
		q.Notes = append(q.Notes, fmt.Sprintf("%d run(s) still to measure (price history is fetched a few runs at a time).", q.Pending))
	}
	sort.SliceStable(q.Legs, func(i, j int) bool { return q.Legs[i].HoldFrom > q.Legs[j].HoldFrom })
	return q, nil
}

func mean(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := 0.0
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}

func meanSq(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := 0.0
	for _, x := range xs {
		s += x * x
	}
	return s / float64(len(xs))
}

func stdev(xs []float64) float64 {
	if len(xs) < 2 {
		return 0
	}
	m := mean(xs)
	s := 0.0
	for _, x := range xs {
		s += (x - m) * (x - m)
	}
	return math.Sqrt(s / float64(len(xs)-1))
}

// Extras returns the sources the Book itself can supply (the pulled graph)
// plus an optional funding source.
func (b *Book) Extras(funding func(ctx context.Context, coin string, from, to time.Time) (float64, bool)) Extras {
	return Extras{Funding: funding, Graph: func(ctx context.Context, an *Analysis) (*strategy.Strategy, error) {
		raw, err := b.Graph(ctx, an)
		if err != nil {
			return nil, err
		}
		return strategy.Parse(raw)
	}}
}
