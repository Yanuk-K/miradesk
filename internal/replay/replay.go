// Package replay backtests a strategy over the exact window of one of its
// live (or demo) Miramarket runs and diffs the two node by node: which
// conditions and actions fired in both, only live or only in the replay,
// how far apart in time, at what fill, and what that did to PnL. The replay
// fills at the market price with the fee rate the account actually pays, so
// a fill gap on a node that fired in both is execution (slippage, latency)
// and the rest of the PnL gap is logic (different fires or timing).
package replay

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/backtest"
	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/runs"
	"github.com/Yanuk-K/miradesk/internal/strategy"
)

type Node struct {
	Node       string   `json:"node"`
	Type       string   `json:"type"`            // CONDITION | ACTION
	Token      string   `json:"token,omitempty"` // BUY target
	What       string   `json:"what"`
	Status     string   `json:"status"` // both | live_only | replay_only | neither
	LiveAt     string   `json:"live_at,omitempty"`
	ReplayAt   string   `json:"replay_at,omitempty"`
	DeltaS     *float64 `json:"delta_s,omitempty"` // live − replay, seconds
	LiveFill   float64  `json:"live_fill,omitempty"`
	ReplayFill float64  `json:"replay_fill,omitempty"`
	FillBps    *float64 `json:"fill_delta_bps,omitempty"` // + = live filled worse
	ExecUSD    float64  `json:"execution_usd,omitempty"`  // cost of the fill gap (− = cost)
	Note       string   `json:"note,omitempty"`
	liveMs     int64
	replayT    int64
}

type Leg struct {
	Leg         string  `json:"leg"`
	Venue       string  `json:"venue"`
	LivePnL     float64 `json:"live_pnl_usd"`
	ReplayPnL   float64 `json:"replay_pnl_usd"`
	DeltaUSD    float64 `json:"delta_usd"` // live − replay
	LiveEntry   float64 `json:"live_entry,omitempty"`
	ReplayEntry float64 `json:"replay_entry,omitempty"`
	LiveExit    float64 `json:"live_exit,omitempty"`
	ReplayExit  float64 `json:"replay_exit,omitempty"`
}

type Result struct {
	StrategyID   string             `json:"strategy_id"`
	Name         string             `json:"name"`
	RunID        string             `json:"run_id"`
	Mode         string             `json:"mode"`
	Start        string             `json:"start"`
	End          string             `json:"end"`
	PrincipalUSD float64            `json:"principal_usd"`
	LivePnL      float64            `json:"live_pnl_usd"`
	ReplayPnL    float64            `json:"replay_pnl_usd"`
	GapUSD       float64            `json:"gap_usd"`           // live − replay
	ExecutionUSD float64            `json:"execution_gap_usd"` // fills on nodes that fired in both
	LogicUSD     float64            `json:"logic_gap_usd"`     // the rest
	Nodes        []Node             `json:"nodes"`
	Legs         []Leg              `json:"legs"`
	Slippage     []runs.SlipObs     `json:"slippage"`
	Findings     []string           `json:"findings"`
	Metrics      backtest.Metrics   `json:"replay_metrics"`
	FeeBps       map[string]float64 `json:"replay_fee_bps"`
	Notes        []string           `json:"notes"`
}

type Input struct {
	Strategy *strategy.Strategy
	Labels   map[string]string
	Analysis *runs.Analysis
	Markets  *markets.Hub
	// FeeBps per venue (strategy venue names) to charge in the replay;
	// missing venues use the backtest defaults.
	FeeBps map[string]float64
	Now    time.Time
}

const layout = "2006-01-02 15:04:05"

func Run(ctx context.Context, in Input) (*Result, error) {
	an, s := in.Analysis, in.Strategy
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	start, err := time.Parse(layout, an.StartedAt)
	if err != nil {
		return nil, fmt.Errorf("run %s has no start time", an.RunID)
	}
	end := now.UTC()
	if t, err := time.Parse(layout, an.EndedAt); err == nil {
		end = t
	}
	// Pad the end so a node the live run fired on its last tick has a bar.
	pad := max(5*time.Minute, end.Sub(start)/10)
	replayEnd := end.Add(pad)
	if replayEnd.After(now) {
		replayEnd = now
	}
	res := &Result{StrategyID: an.StrategyID, Name: an.Name, RunID: an.RunID, Mode: an.Mode, Start: start.Format(layout), End: end.Format(layout),
		PrincipalUSD: s.PrincipalUSD, LivePnL: round(an.PnLUSD, 4), Nodes: []Node{}, Legs: []Leg{}, Findings: []string{}}

	// Load history from a little before the start so every series has a
	// price when the run starts.
	data, notes, err := in.Markets.LoadBacktestData(ctx, s, markets.LoadOptions{Start: start.Add(-30 * time.Minute), End: replayEnd})
	if err != nil {
		return nil, fmt.Errorf("load history for the run window: %w", err)
	}
	p := backtest.DefaultParams()
	p.Start, p.End = start, replayEnd
	for v := range p.SlippageBps {
		p.SlippageBps[v] = 0 // fill at the market: fill gaps are execution
	}
	for v, bps := range in.FeeBps {
		p.FeeBps[v] = bps
	}
	res.FeeBps = p.FeeBps
	bt, err := backtest.Run(s, data, p)
	if err != nil {
		return nil, fmt.Errorf("replay: %w", err)
	}
	res.Metrics = bt.Metrics
	res.ReplayPnL = round(bt.Metrics.FinalEquity-s.PrincipalUSD, 4)
	res.GapUSD = round(res.LivePnL-res.ReplayPnL, 4)
	res.Notes = append(notes, bt.Notes...)

	// Live: per node, the first decision time and the average completed fill.
	type liveNode struct {
		firstMs        int64
		shares, value  float64
		failed, filled int
		side           string
		autosell       bool
	}
	lives := map[string]*liveNode{}
	for _, t := range an.Trades {
		key := strings.TrimSuffix(t.Node, "__autosell")
		ln := lives[key]
		if ln == nil {
			ln = &liveNode{}
			lives[key] = ln
		}
		if strings.HasSuffix(t.Node, "__autosell") {
			ln.autosell = true
			continue // the funding sale; the node's own fill is the buy
		}
		intent := t.AtMs - int64(t.LatencyS*1000)
		if ln.firstMs == 0 || intent < ln.firstMs {
			ln.firstMs = intent
		}
		ln.side = t.Side
		if t.Status == "completed" && t.Price > 0 && t.Shares > 0 {
			ln.shares += t.Shares
			ln.value += t.Price * t.Shares
			ln.filled++
		} else if t.Status != "completed" {
			ln.failed++
		}
	}
	// Replay: per action node, its first BUY/CLOSE; per condition, when it fired.
	replayAct := map[string]backtest.Trade{}
	for _, t := range bt.Trades {
		if _, ok := replayAct[t.Node]; !ok {
			replayAct[t.Node] = t
		}
	}
	replayCond := map[string]int64{}
	for _, e := range bt.Events {
		if strings.HasPrefix(e.Text, "condition met") {
			if t, err := time.Parse("2006-01-02 15:04", e.Time); err == nil {
				if _, ok := replayCond[e.Node]; !ok {
					replayCond[e.Node] = t.Unix()
				}
			}
		}
	}
	// A condition fired live when one of its group's actions traded.
	liveCond := map[string]int64{}
	for _, g := range s.DecisionGroups {
		for _, aid := range g.ActionNodeIDs {
			if ln := lives[aid]; ln != nil && ln.firstMs > 0 && (liveCond[g.ConditionNodeID] == 0 || ln.firstMs < liveCond[g.ConditionNodeID]) {
				liveCond[g.ConditionNodeID] = ln.firstMs
			}
		}
		// The replay logs condition events per bar; prefer its action time.
		for _, aid := range g.ActionNodeIDs {
			if t, ok := replayAct[aid]; ok && (replayCond[g.ConditionNodeID] == 0 || t.T < replayCond[g.ConditionNodeID]) {
				replayCond[g.ConditionNodeID] = t.T
			}
		}
	}

	for _, n := range orderNodes(s) {
		nd := Node{Node: n.NodeID, Type: n.Type, What: describe(n, in.Labels)}
		if n.Action != nil && n.Action.Target.Market != nil {
			nd.Token = n.Action.Target.Market.TokenID
		}
		var liveMs, replayT int64
		switch n.Type {
		case "CONDITION":
			liveMs, replayT = liveCond[n.NodeID], replayCond[n.NodeID]
		default:
			if ln := lives[n.NodeID]; ln != nil {
				liveMs = ln.firstMs
				if ln.shares > 0 {
					nd.LiveFill = round(ln.value/ln.shares, 6)
				}
				switch {
				case ln.filled == 0 && ln.failed > 0:
					nd.Note = "live order failed or never confirmed"
				case ln.autosell:
					nd.Note = "funded by auto-selling the upstream position"
				}
			}
			if t, ok := replayAct[n.NodeID]; ok {
				replayT = t.T
				nd.ReplayFill = t.Price
			}
		}
		nd.liveMs, nd.replayT = liveMs, replayT
		if liveMs > 0 {
			nd.LiveAt = time.UnixMilli(liveMs).UTC().Format(layout)
		}
		if replayT > 0 {
			nd.ReplayAt = time.Unix(replayT, 0).UTC().Format(layout)
		}
		switch {
		case liveMs > 0 && replayT > 0:
			nd.Status = "both"
			d := round(float64(liveMs)/1000-float64(replayT), 0)
			nd.DeltaS = &d
		case liveMs > 0:
			nd.Status = "live_only"
		case replayT > 0:
			nd.Status = "replay_only"
			if time.Unix(replayT, 0).After(end) {
				nd.Note = strings.TrimSpace(nd.Note + " fired after the live run had ended")
			}
		default:
			nd.Status = "neither"
		}
		if nd.Status == "both" && nd.LiveFill > 0 && nd.ReplayFill > 0 && n.Action != nil {
			sign := 1.0 // buys: paying more is worse
			if ln := lives[n.NodeID]; ln != nil && ln.side == "sell" {
				sign = -1
			}
			if n.Action.Target.Market != nil && strings.EqualFold(n.Action.Target.Market.OutcomeToken, "SHORT") {
				sign = -sign
			}
			bps := round(sign*(nd.LiveFill/nd.ReplayFill-1)*1e4, 1)
			nd.FillBps = &bps
			if ln := lives[n.NodeID]; ln != nil {
				nd.ExecUSD = round(-sign*(nd.LiveFill-nd.ReplayFill)*ln.shares, 4)
				res.ExecutionUSD += nd.ExecUSD
			}
		}
		res.Nodes = append(res.Nodes, nd)
	}
	res.ExecutionUSD = round(res.ExecutionUSD, 4)
	res.LogicUSD = round(res.GapUSD-res.ExecutionUSD, 4)
	res.Legs = legDiffs(an, bt, data)

	// Execution quality of the live fills against the replay's prices.
	res.Slippage = runs.Observe(ctx, an, func(_ context.Context, venue, token string, at time.Time) (float64, bool) {
		if se := data.Series[token]; se != nil {
			return se.PriceAt(at.Unix())
		}
		return 0, false
	})
	res.Findings = findings(res, an, bt)
	return res, nil
}

// orderNodes lists nodes from the root outwards (breadth first), then any
// unreachable ones.
func orderNodes(s *strategy.Strategy) []*strategy.Node {
	nodes := s.NodeMap()
	seen := map[string]bool{}
	var out []*strategy.Node
	queue := []string{s.RootNodeID}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if seen[id] || nodes[id] == nil {
			continue
		}
		seen[id] = true
		n := nodes[id]
		out = append(out, n)
		if n.Type == "CONDITION" {
			if g := s.GroupFor(id); g != nil {
				queue = append(queue, g.ActionNodeIDs...)
			}
		} else {
			queue = append(queue, s.Next(id)...)
		}
	}
	for i := range s.Nodes {
		if !seen[s.Nodes[i].NodeID] {
			out = append(out, &s.Nodes[i])
		}
	}
	return out
}

func describe(n *strategy.Node, labels map[string]string) string {
	lbl := func(venue, market string) string {
		if l := labels[venue+"|"+market]; l != "" {
			return short(l, 48)
		}
		return short(market, 24)
	}
	if c := n.Condition; c != nil {
		op := ">"
		if c.Trigger == "CROSS_BELOW" {
			op = "<"
		}
		switch c.Signal {
		case strategy.SigTime:
			if c.Timing != nil && c.Timing.Mode == "ABSOLUTE_TIME" {
				return "at " + c.Timing.AbsoluteTimeISO
			}
			if c.Timing != nil {
				return fmt.Sprintf("%s before close of %s", time.Duration(c.Timing.SecondsBeforeClose)*time.Second, lbl(c.Watch.Venue, c.Watch.MarketID))
			}
			return "time"
		case strategy.SigResolution:
			return "on resolution of " + lbl(c.Watch.Venue, c.Watch.MarketID)
		}
		return fmt.Sprintf("%s %s %s %g", lbl(c.Watch.Venue, c.Watch.MarketID), strings.ToLower(c.Watch.OutcomeToken), op, c.Threshold)
	}
	if a := n.Action; a != nil {
		switch a.ActionType {
		case strategy.ActBuy:
			if a.Target.Market != nil {
				lev := ""
				if a.Target.Leverage > 1 {
					lev = fmt.Sprintf(" %dx", a.Target.Leverage)
				}
				return fmt.Sprintf("BUY %s%s %s (%.0f%%)", a.Target.Market.OutcomeToken, lev, lbl(a.Target.Venue, a.Target.Market.MarketID), a.Alloc())
			}
		case strategy.ActToWallet, strategy.ActSell:
			return fmt.Sprintf("close %.0f%%", a.Alloc())
		case strategy.ActHold:
			return fmt.Sprintf("hold %.0f%%", a.Alloc())
		}
		return a.ActionType
	}
	return n.Type
}

// legDiffs compares PnL per instrument. Replay PnL per instrument is its
// closed trades plus open quantity marked at the window's last price.
func legDiffs(an *runs.Analysis, bt *backtest.Result, data backtest.Data) []Leg {
	type agg struct {
		pnl, buyQty, buyVal, closeQty, closeVal float64
		short                                   bool
	}
	byLabel := map[string]*agg{}
	for _, t := range bt.Trades {
		a := byLabel[t.Market]
		if a == nil {
			a = &agg{}
			byLabel[t.Market] = a
		}
		switch {
		case strings.HasPrefix(t.Side, "BUY"):
			a.buyQty += t.Qty
			a.buyVal += t.Qty * t.Price
			a.pnl -= t.Fee
			a.short = strings.HasSuffix(t.Side, "SHORT")
		default:
			a.closeQty += t.Qty
			a.closeVal += t.Qty * t.Price
			a.pnl += t.PnL
		}
	}
	tokenLabel := map[string]string{}
	for tok, se := range data.Series {
		tokenLabel[tok] = se.Label
	}
	end := int64(0)
	if len(bt.Equity) > 0 {
		end = bt.Equity[len(bt.Equity)-1].T
	}
	var out []Leg
	used := map[string]bool{}
	for _, l := range an.Legs {
		lg := Leg{Leg: l.Label, Venue: l.Venue, LivePnL: round(l.PnLUSD, 4), LiveEntry: l.EntryPrice, LiveExit: l.ExitPrice}
		lbl := tokenLabel[l.Token]
		if a := byLabel[lbl]; a != nil {
			used[lbl] = true
			pnl := a.pnl
			if open := a.buyQty - a.closeQty; open > 1e-9 && a.buyQty > 0 {
				if se := data.Series[l.Token]; se != nil {
					if px, ok := se.PriceAt(end); ok {
						entry := a.buyVal / a.buyQty
						dir := 1.0
						if a.short {
							dir = -1
						}
						pnl += dir * open * (px - entry)
					}
				}
			}
			lg.ReplayPnL = round(pnl, 4)
			if a.buyQty > 0 {
				lg.ReplayEntry = round(a.buyVal/a.buyQty, 6)
			}
			if a.closeQty > 0 {
				lg.ReplayExit = round(a.closeVal/a.closeQty, 6)
			}
		}
		lg.DeltaUSD = round(lg.LivePnL-lg.ReplayPnL, 4)
		out = append(out, lg)
	}
	labels := make([]string, 0, len(byLabel))
	for k := range byLabel {
		labels = append(labels, k)
	}
	sort.Strings(labels)
	for _, k := range labels {
		if !used[k] && k != "" {
			a := byLabel[k]
			out = append(out, Leg{Leg: k, ReplayPnL: round(a.pnl, 4), DeltaUSD: round(-a.pnl, 4), ReplayEntry: round(safeDiv(a.buyVal, a.buyQty), 6)})
		}
	}
	return out
}

func findings(res *Result, an *runs.Analysis, bt *backtest.Result) []string {
	var out []string
	usd := func(v float64) string {
		if math.Abs(v) < 1 {
			return fmt.Sprintf("%+.3f USD", v)
		}
		return fmt.Sprintf("%+.2f USD", v)
	}
	out = append(out, fmt.Sprintf("Live %s vs replay %s: a gap of %s, of which %s is fill prices on nodes that fired in both (execution) and %s is everything else (logic, timing, fills the replay did not make).",
		usd(res.LivePnL), usd(res.ReplayPnL), usd(res.GapUSD), usd(res.ExecutionUSD), usd(res.LogicUSD)))
	var liveOnly, replayOnly []string
	var lags []float64
	for _, n := range res.Nodes {
		switch n.Status {
		case "live_only":
			liveOnly = append(liveOnly, n.Node)
		case "replay_only":
			replayOnly = append(replayOnly, n.Node)
		case "both":
			if n.DeltaS != nil {
				lags = append(lags, *n.DeltaS)
			}
		}
	}
	if len(liveOnly) > 0 {
		out = append(out, fmt.Sprintf("Fired live but not in the replay: %s. Live saw a price the history doesn't show (intrabar spike, a different price source) or the replay's data starts too late.", strings.Join(liveOnly, ", ")))
	}
	if len(replayOnly) > 0 {
		out = append(out, fmt.Sprintf("Fired in the replay but not live: %s. Either the live run stopped first, an order failed, or live prices never crossed the level the history shows.", strings.Join(replayOnly, ", ")))
	}
	if len(lags) > 0 {
		sort.Float64s(lags)
		med := lags[len(lags)/2]
		if math.Abs(med) >= 60 {
			out = append(out, fmt.Sprintf("Matching nodes fired a median %.0f s apart (live − replay); the replay has bar-level timing (1-minute bars at best).", med))
		}
	}
	if len(res.Slippage) > 0 {
		var bps []float64
		for _, o := range res.Slippage {
			bps = append(bps, o.Bps)
		}
		sort.Float64s(bps)
		out = append(out, fmt.Sprintf("Live fills were a median %+.0f bps from the market price at intent (%d fills).", bps[len(bps)/2], len(bps)))
	}
	for _, l := range an.Legs {
		if (l.Exit == "auto_sell" || l.Exit == "redeem") && bt.Metrics.OpenAtEnd > 0 {
			out = append(out, fmt.Sprintf("When the run ended Miramarket settled %s by %s (fees and spread included); the replay marks still-open positions to market instead, so that exit cost lands in the logic gap.",
				l.Label, strings.ReplaceAll(l.Exit, "_", "-")))
			break
		}
	}
	for _, l := range an.Legs {
		if l.Venue == "base_stocks" {
			out = append(out, "Stock legs are replayed on hourly prices (pool or the underlying), so their timing and fill comparisons are rough for short runs.")
			break
		}
	}
	if bt.Metrics.SkippedBuys > 0 {
		out = append(out, fmt.Sprintf("The replay skipped %d buy(s) below venue minimums.", bt.Metrics.SkippedBuys))
	}
	if an.Mode == "demo" {
		out = append(out, "Demo run: its fills are simulated by Miramarket from live quotes, so the execution gap measures the simulator, not a real order book.")
	}
	return out
}

func safeDiv(a, b float64) float64 {
	if b == 0 {
		return 0
	}
	return a / b
}

func round(v float64, p int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	m := math.Pow(10, float64(p))
	return math.Round(v*m) / m
}

func short(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}
