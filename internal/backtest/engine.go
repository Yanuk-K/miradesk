// Package backtest replays a Miramarket ConditionalActionStrategy over
// historical prices with the same execution semantics as Miramarket's
// interpreter: sibling conditions race winner-takes-all, CROSS_* triggers
// fire immediately when already true at arm time, a BUY forwards $0 to its
// next stage (a BUY below it sells its share of that position to fund
// itself), HOLD re-slices the upstream position and MOVE_TO_WALLET closes
// its allocation share of it. Perps carry leverage, funding and a simple
// maintenance-margin liquidation.
package backtest

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/strategy"
)

// Series is a price path for one token. T is unix seconds ascending. High /
// Low / Open are optional (nil for close-only data such as Polymarket).
// Prints is an optional tick tape (unix milliseconds ascending); the maker
// fill model needs it, and absent prints mean a resting order cannot fill.
type Series struct {
	Venue  string
	Token  string
	Label  string
	Source string
	T      []int64
	Close  []float64
	High   []float64
	Low    []float64
	Open   []float64
	Prints []Print
}

func (s *Series) idxAt(t int64) int {
	// last index with T <= t, or -1
	i := sort.Search(len(s.T), func(i int) bool { return s.T[i] > t })
	return i - 1
}

func (s *Series) PriceAt(t int64) (float64, bool) {
	i := s.idxAt(t)
	if i < 0 {
		return 0, false
	}
	return s.Close[i], true
}

type FundingPoint struct {
	T    int64
	Rate float64 // hourly rate
}

// MarketMeta carries Polymarket lifecycle info for TIME / resolution triggers.
type MarketMeta struct {
	EndTime       int64              // unix seconds, 0 = unknown
	Resolved      bool               // closed with final prices
	ResolvedAt    int64              // when it settled (Gamma closedTime), else the end time
	FinalPrice    map[string]float64 // token -> settlement price (0 or 1)
	MaintMarginFr float64            // perps: maintenance margin fraction (default 1/(2*maxLev))
	FeeScale      float64            // perps: the asset's taker fee ÷ the main dex's (HIP-3 differs); 0 = 1
	// Polymarket's own taker schedule for THIS market: shares × rate × p(1−p).
	// Markets vary — many are fee-free — so the rate must come from the market,
	// not from a global default. FeeKnown separates "fee-free" from "unknown".
	FeeRate  float64
	FeeExp   float64 // fee exponent from the market's schedule (0 = 1)
	FeeKnown bool
}

type Data struct {
	Series  map[string]*Series // by token id
	Funding map[string][]FundingPoint
	Meta    map[string]*MarketMeta // by market id (Polymarket) or token (perp)
}

type Params struct {
	Start, End  time.Time
	AsOf        time.Time          // causal cutoff; when zero the window end is used
	FeeBps      map[string]float64 // venue -> taker fee bps
	SlippageBps map[string]float64 // venue -> slippage bps
	// FillModel selects execution realism. Nil or TakerFillModel keeps the
	// historical touch fill; MakerFillModel rests BUY entries at the touch
	// behind MakerQueueAhead shares and fills them from the tick tape.
	FillModel       FillModel
	MakerQueueAhead float64
	// PolymarketFeeRate is Polymarket's platform taker rate. When > 0 the
	// Polymarket leg is charged the real schedule — shares × rate × p(1−p),
	// i.e. rate × (1 − p) of the spend — plus Miramarket's builder fee,
	// instead of the flat FeeBps entry. Zero keeps the legacy flat
	// behaviour, so a caller that explicitly sets FeeBps is never surprised.
	PolymarketFeeRate float64
	// TimeOrigin is the wall-clock "now" that ABSOLUTE_TIME conditions were
	// authored against; they are replayed relative to Start.
	TimeOrigin time.Time
}

func DefaultParams() Params {
	return Params{
		FeeBps:            map[string]float64{strategy.VenuePolymarket: 0, strategy.VenueHyperliquid: 4.5, strategy.VenueBaseStocks: 5},
		SlippageBps:       map[string]float64{strategy.VenuePolymarket: 50, strategy.VenueHyperliquid: 5, strategy.VenueBaseStocks: 30},
		PolymarketFeeRate: PolymarketFeeRate,
		FillModel:         TakerFillModel{},
	}
}

// PolymarketFeeRate is Polymarket's platform taker fee rate: it charges
// rate × p(1−p) per share, which is rate × (1 − p) of every dollar spent
// (3.5% of the spend at p = 0.5, 0.7% at p = 0.9) — not zero.
const PolymarketFeeRate = 0.07

// PolymarketBuilderFeeRate is Miramarket's own fee on every Polymarket fill,
// 10 bps of notional, charged on top of the platform fee.
const PolymarketBuilderFeeRate = 0.001

type Trade struct {
	Time         string  `json:"time"`
	T            int64   `json:"t"`
	Node         string  `json:"node"`
	Action       string  `json:"action"`
	Venue        string  `json:"venue"`
	Market       string  `json:"market"`
	Side         string  `json:"side"`
	Price        float64 `json:"price"`
	Qty          float64 `json:"qty"`
	RequestedQty float64 `json:"requested_qty,omitempty"`
	RemainingQty float64 `json:"remaining_qty,omitempty"`
	Partial      bool    `json:"partial,omitempty"`
	Notional     float64 `json:"notional_usd"`
	Fee          float64 `json:"fee_usd"`
	PnL          float64 `json:"pnl_usd,omitempty"`
	Reason       string  `json:"reason,omitempty"`
}

type Event struct {
	Time string `json:"time"`
	Node string `json:"node"`
	Text string `json:"text"`
}

type Point struct {
	T        int64   `json:"t"`
	Time     string  `json:"time"`
	Equity   float64 `json:"equity"`
	Invested float64 `json:"invested"`
	Drawdown float64 `json:"drawdown_pct"`
}

type Metrics struct {
	Principal       float64 `json:"principal_usd"`
	FinalEquity     float64 `json:"final_equity_usd"`
	TotalReturnPct  float64 `json:"total_return_pct"`
	// RealizedPnLUSD is the money from positions that were actually closed
	// (an exit, a settlement, or a liquidation). TotalReturnPct includes open
	// positions marked to the last print, which is not money yet: a run with no
	// closed round trip has a realized result of zero whatever the mark says.
	RealizedPnLUSD  float64 `json:"realized_pnl_usd"`
	// MarkToMarketUSD is the part of the unrealized result carried at the end.
	MarkToMarketUSD float64 `json:"mark_to_market_usd"`
	MaxDrawdownPct  float64 `json:"max_drawdown_pct"`
	Sharpe          float64 `json:"sharpe_annualized"`
	Trades          int     `json:"trades"`
	ClosedTrades    int     `json:"closed_trades"`
	WinRatePct      float64 `json:"win_rate_pct"`
	FeesUSD         float64 `json:"fees_usd"`
	FundingUSD      float64 `json:"funding_usd"`
	ExposurePct     float64 `json:"time_in_market_pct"`
	BenchmarkPct    float64 `json:"buy_and_hold_pct"`
	BenchmarkLabel  string  `json:"buy_and_hold_market"`
	Liquidations    int     `json:"liquidations"`
	SkippedBuys     int     `json:"skipped_buys"`
	// UnverifiedFills counts taker entries filled at the bar price because the
	// tape had no print at or better around the decision. Those prices are an
	// assumption, not a trade, and the count is reported so they cannot pass as
	// evidence.
	UnverifiedFills int `json:"unverified_fills"`
	// FeeAssumed counts fills charged the platform's default rate because the
	// market's own schedule could not be read. Polymarket markets vary from
	// fee-free to the cap, so a default is a guess, and a guess must be visible.
	FeeAssumed int `json:"fee_assumed_fills"`
	OpenAtEnd       int     `json:"positions_open_at_end"`
	ConditionsFired int     `json:"conditions_fired"`
	ConditionsArmed int     `json:"conditions_armed_at_end"`
	StartTime       string  `json:"start"`
	EndTime         string  `json:"end"`
	Bars            int     `json:"bars"`
	AsOf            string  `json:"as_of"`
	Fills           string  `json:"fills"`
}

type Result struct {
	AsOf    string   `json:"as_of"`
	Fills   string   `json:"fills"`
	Metrics Metrics  `json:"metrics"`
	Equity  []Point  `json:"equity"`
	Trades  []Trade  `json:"trades"`
	Events  []Event  `json:"events"`
	Notes   []string `json:"notes"`
}

// ---- simulation state ----

type position struct {
	venue   string
	token   string
	label   string
	short   bool
	qty     float64
	entry   float64
	margin  float64 // capital committed (Hyperliquid: margin after the fee; Polymarket: the cash spend, fee included)
	lev     float64
	funding float64
	// entryFee is the taker fee paid on entry. It is part of the cost basis
	// ROI_PCT measures (margin + entryFee on Hyperliquid); Polymarket's fee is
	// already inside margin, so it stays 0 there and the cost is margin.
	entryFee  float64
	closed    bool
	liquid    bool
	parent    *position
	opened    int64 // time of the entry fill; earlier intrabar moves never apply
	openedBar int64 // bar the entry filled in: ROI_PCT never fires on that bar
	// size snapshot taken when a decision group fires, so sibling actions
	// partition the same base (SPLIT_100 of 50/50 = two equal halves)
	snapQty, snapMargin, snapFunding, snapEntryFee float64
}

// costBasis is what the position cost: the margin plus the entry fee that
// margin does not already include.
func (p *position) costBasis() float64 { return p.margin + p.entryFee }

// priceForROI is the price at which the position's equity is roiPct above its
// cost. It inverts value(): a Polymarket share is worth its price, and a perp
// moves one-for-one with the mark, so both are linear.
func (p *position) priceForROI(cost, roiPct float64) float64 {
	if p.qty <= 0 || cost <= 0 {
		return 0
	}
	target := cost * (1 + roiPct/100)
	if p.venue == strategy.VenueHyperliquid {
		dir := 1.0
		if p.short {
			dir = -1
		}
		return p.entry + dir*(target-p.margin+p.funding)/p.qty
	}
	return target / p.qty
}

// liqPrice is the mark at which equity falls to maintenance margin.
func (p *position) liqPrice(mmr float64) float64 {
	if p.qty <= 0 {
		return 0
	}
	if p.short {
		return (p.margin + p.qty*p.entry - p.funding) / (p.qty * (1 + mmr))
	}
	return (p.qty*p.entry - p.margin + p.funding) / (p.qty * (1 - mmr))
}

func (p *position) snapshot() {
	p.snapQty, p.snapMargin, p.snapFunding, p.snapEntryFee = p.qty, p.margin, p.funding, p.entryFee
}

// a live position slice has no children holding it
func (p *position) value(price float64) float64 {
	if p.closed {
		return 0
	}
	if p.venue == strategy.VenueHyperliquid {
		dir := 1.0
		if p.short {
			dir = -1
		}
		return p.margin + dir*p.qty*(price-p.entry) - p.funding
	}
	return p.qty * price
}

type armed struct {
	cond    string
	raceKey string
	armedAt int64
	cash    float64
	pos     *position
	timeAt  int64 // for TIME conditions: fire time
}

type sim struct {
	// limitFill is true while the actions of a LIMIT_PRICE condition run: that
	// entry rests on the book, so it fills at its own price as a maker even
	// when the run's fill model is taker.
	limitFill bool
	s        *strategy.Strategy
	nodes    map[string]*strategy.Node
	d        Data
	p        Params
	shift    int64
	armed    []*armed
	cancel   map[string]bool    // raceKey -> done
	raceCash map[string]float64 // raceKey -> cash parked with that race
	wallet   float64            // realized cash returned
	idle     float64            // uninvested cash parked in armed-but-unfired races
	live     []*position
	resting  []*restingOrder // maker entry orders still working
	res      Result
	fired    int
	exposure int
	seq      int
	touch    map[string]float64 // token -> trigger fill price for the action being executed
}

// restingOrder is a maker BUY that has not necessarily filled yet. Its cash
// stays in the wallet until a fill consumes it, so an unfilled order never
// vanishes from equity. A partially filled order creates one position on the
// first fill and adds to it on later prints; the remainder keeps resting.
type restingOrder struct {
	node       *strategy.Node
	raceKey    string
	venue      string
	token      string
	label      string
	short      bool
	lev        float64
	price      float64
	reqQty     float64
	remQty     float64
	queueAhead float64
	filled     float64
	createdAt  int64 // unix ms
	printIdx   int   // next Print to consider
	pos        *position
	armed      bool
	cancelled  bool
}

func (ro *restingOrder) order() Order {
	side := SideBuy
	if ro.short {
		side = SideSell
	}
	return Order{Side: side, Price: ro.price, Qty: ro.reqQty, Filled: ro.filled,
		QueueAhead: ro.queueAhead, CreatedAt: ro.createdAt}
}

func Run(s *strategy.Strategy, d Data, p Params) (*Result, error) {
	if p.FeeBps == nil || p.SlippageBps == nil {
		def := DefaultParams()
		if p.FeeBps == nil {
			p.FeeBps = def.FeeBps
		}
		if p.SlippageBps == nil {
			p.SlippageBps = def.SlippageBps
		}
	}
	if p.FillModel == nil {
		p.FillModel = TakerFillModel{}
	}
	explicitAsOf := !p.AsOf.IsZero()
	asOf := p.AsOf.UTC()
	if !explicitAsOf {
		asOf = p.End.UTC()
	}
	if !p.End.IsZero() && p.End.After(asOf) {
		return nil, LookAheadError("window end", p.End, asOf)
	}
	if !p.Start.IsZero() && p.Start.After(asOf) {
		return nil, LookAheadError("window start", p.Start, asOf)
	}
	if err := ValidateDataAsOf(d, asOf); err != nil {
		return nil, err
	}
	if explicitAsOf {
		// An explicit cutoff promises that resolution outcomes known after it
		// cannot be used. Resolution data supplied by a loader is scrubbed;
		// a caller that hands Data directly gets a loud failure instead.
		ids := make([]string, 0, len(d.Meta))
		for id := range d.Meta {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			m := d.Meta[id]
			if m != nil && m.Resolved && m.ResolvedAt > asOf.Unix() {
				return nil, LookAheadError("meta "+id+" resolved_at", time.Unix(m.ResolvedAt, 0), asOf)
			}
		}
	}
	sm := &sim{s: s, nodes: s.NodeMap(), d: d, p: p, cancel: map[string]bool{}, raceCash: map[string]float64{}}
	if !p.TimeOrigin.IsZero() {
		sm.shift = p.Start.Unix() - p.TimeOrigin.Unix()
	}
	// Timeline = union of all series timestamps within [start, end], starting
	// once every series has data (so an immediate root BUY has a price).
	start, end := p.Start.Unix(), p.End.Unix()
	for _, se := range d.Series {
		if len(se.T) > 0 && se.T[0] > start {
			start = se.T[0]
		}
	}
	set := map[int64]bool{}
	for _, se := range d.Series {
		for _, t := range se.T {
			if t >= start && t <= end {
				set[t] = true
			}
		}
	}
	if len(set) < 2 {
		return nil, fmt.Errorf("not enough price history in the selected window")
	}
	timeline := make([]int64, 0, len(set))
	for t := range set {
		timeline = append(timeline, t)
	}
	sort.Slice(timeline, func(i, j int) bool { return timeline[i] < timeline[j] })
	t0 := timeline[0]

	root := sm.nodes[s.RootNodeID]
	if root == nil {
		return nil, fmt.Errorf("root node missing")
	}
	if root.Type == "ACTION" {
		sm.execAction(root, t0, s.PrincipalUSD, nil, 1)
	} else {
		sm.arm(root.NodeID, "root", t0, s.PrincipalUSD, nil)
	}

	peak := s.PrincipalUSD
	var rets []float64
	prevEq := s.PrincipalUSD
	for i, t := range timeline {
		if i > 0 {
			sm.accrueFunding(timeline[i-1], t)
		}
		// Conditions first (a stop above the liquidation price fills at its
		// level), then liquidations for anything still open.
		sm.step(t, i, timeline)
		sm.checkLiquidations(t)
		eq, inv := sm.equity(t)
		if inv > 0 {
			sm.exposure++
		}
		peak = math.Max(peak, eq)
		dd := 0.0
		if peak > 0 {
			dd = (eq/peak - 1) * 100
		}
		sm.res.Equity = append(sm.res.Equity, Point{T: t, Time: iso(t), Equity: r2(eq), Invested: r2(inv), Drawdown: r2(dd)})
		if prevEq > 0 && i > 0 {
			rets = append(rets, eq/prevEq-1)
		}
		prevEq = eq
	}
	tEnd := timeline[len(timeline)-1]
	sm.settle(tEnd)
	sm.finish(timeline, rets)
	sm.res.AsOf = asOf.Format(time.RFC3339)
	sm.res.Fills = p.FillModel.Summary()
	sm.res.Metrics.AsOf = sm.res.AsOf
	sm.res.Metrics.Fills = sm.res.Fills
	return &sm.res, nil
}

func (sm *sim) event(t int64, node, f string, a ...any) {
	sm.res.Events = append(sm.res.Events, Event{Time: iso(t), Node: node, Text: fmt.Sprintf(f, a...)})
}

func (sm *sim) arm(condID, raceKey string, t int64, cash float64, pos *position) {
	n := sm.nodes[condID]
	if n == nil || n.Condition == nil {
		return
	}
	a := &armed{cond: condID, raceKey: raceKey, armedAt: t, cash: cash, pos: pos}
	c := n.Condition
	if c.Signal == strategy.SigTime && c.Timing != nil {
		switch c.Timing.Mode {
		case "ABSOLUTE_TIME":
			if at, err := time.Parse(time.RFC3339, c.Timing.AbsoluteTimeISO); err == nil {
				a.timeAt = at.Unix() + sm.shift
			}
		case "BEFORE_CLOSE":
			if m := sm.d.Meta[c.Watch.MarketID]; m != nil && m.EndTime > 0 {
				a.timeAt = m.EndTime - c.Timing.SecondsBeforeClose
			}
		}
	}
	sm.armed = append(sm.armed, a)
	// Siblings of one race share the same capital; park it once.
	if _, seen := sm.raceCash[raceKey]; !seen {
		sm.raceCash[raceKey] = cash
		sm.idle += cash
	}
	// CROSS_* fire immediately if already true when armed. An ROI take-profit
	// cannot: isTrue rejects it on the bar that opened the position, so the
	// fill that arms it never triggers it.
	if sm.isTrue(a, t, -1, nil) {
		sm.fire(a, t, "already true when armed", 0)
	}
}

// isTrue evaluates a condition at time t. When bar index info is available
// (i >= 0) and the watched series has High/Low, an intrabar touch counts and
// fillOut receives the touch price.
func (sm *sim) isTrue(a *armed, t int64, _ int, fillOut *float64) bool {
	if sm.cancel[a.raceKey] {
		return false
	}
	c := sm.nodes[a.cond].Condition
	switch c.Signal {
	case strategy.SigTime:
		return a.timeAt > 0 && t >= a.timeAt
	case strategy.SigResolution:
		m := sm.d.Meta[c.Watch.MarketID]
		return m != nil && m.Resolved && m.ResolvedAt > 0 && t >= m.ResolvedAt
	case strategy.SigLimit:
		// A resting order, not a price watch: it fills when the tape trades at
		// the limit or through it, and it fills at its own price. Never better
		// than the limit — a fill inside the spread is the queue's reward, and
		// assuming it would flatter every result.
		token := c.Watch.TokenID
		se := sm.d.Series[token]
		if se == nil {
			return false
		}
		i := se.idxAt(t)
		if i < 0 {
			return false
		}
		thr := c.Threshold
		above := c.Trigger == "CROSS_ABOVE"
		touched := false
		if se.T[i] == t && se.High != nil && t > a.armedAt {
			if (above && se.High[i] >= thr) || (!above && se.Low[i] <= thr) {
				touched = true
			}
		}
		if !touched && se.Close != nil {
			px := se.Close[i]
			if (above && px >= thr) || (!above && px <= thr) {
				touched = true
			}
		}
		if !touched {
			return false
		}
		if fillOut != nil {
			*fillOut = thr
		}
		return true
	case strategy.SigProbability, strategy.SigPriceUSD, strategy.SigROI:
		token := c.Watch.TokenID
		above := c.Trigger == "CROSS_ABOVE"
		thr := c.Threshold
		if c.Signal == strategy.SigROI {
			// ROI is a percent of the open position's own cost, never a price
			// to watch: there is nothing to measure before a position exists.
			p := a.pos
			if p == nil || p.closed || p.qty <= 0 {
				return false
			}
			// Never on the bar that opened the position. arm() evaluates a
			// new condition immediately, and reads bar closes (and, for a
			// maker fill, a high that can predate the print), so a bar that
			// touched the target and closed past it would otherwise "take
			// profit" during the very fill that opened the trade.
			if t <= p.openedBar {
				return false
			}
			thr = p.priceForROI(p.costBasis(), c.Threshold)
			if thr <= 0 || math.IsNaN(thr) || math.IsInf(thr, 0) {
				return false
			}
			// Profit rises with the price for a long and falls for a short.
			above = above != p.short
			token = p.token
		}
		se := sm.d.Series[token]
		if se == nil {
			return false
		}
		i := se.idxAt(t)
		if i < 0 {
			return false
		}
		// A condition armed before this bar triggers when the bar touches
		// the level; it fills at the level, or at the open on a gap.
		if se.T[i] == t && se.High != nil && t > a.armedAt {
			if (above && se.High[i] > thr) || (!above && se.Low[i] < thr) {
				f := thr
				if se.Open != nil && ((above && se.Open[i] > thr) || (!above && se.Open[i] < thr)) {
					f = se.Open[i]
				}
				if fillOut != nil {
					*fillOut = f
				}
				return true
			}
		}
		if px := se.Close[i]; (above && px > thr) || (!above && px < thr) {
			if fillOut != nil {
				*fillOut = px
			}
			return true
		}
	}
	return false
}

func (sm *sim) step(t int64, i int, _ []int64) {
	// Maker entries fill from the tape before the bar's conditions are read:
	// a print that consumes the queue is known by the time the bar closes.
	sm.fillResting(t)
	type hit struct {
		a     *armed
		touch float64
	}
	// Evaluate a snapshot first: firing may arm new conditions (which may
	// fire immediately inside arm()).
	var hits []hit
	for _, a := range append([]*armed(nil), sm.armed...) {
		if sm.cancel[a.raceKey] || a.cond == "" {
			continue
		}
		var touch float64
		if sm.isTrue(a, t, i, &touch) {
			hits = append(hits, hit{a, touch})
		}
	}
	// When several siblings of one race trigger in the same bar we cannot
	// know the intrabar order: assume the worst outcome for the position
	// (e.g. the stop-loss before the take-profit).
	valueAt := func(h hit) float64 {
		p := h.a.pos
		c := sm.nodes[h.a.cond].Condition
		if p == nil || p.closed || h.touch <= 0 || c.Watch.TokenID != p.token {
			return math.Inf(1)
		}
		return p.value(h.touch)
	}
	best := map[string]int{}
	for k, h := range hits {
		if j, ok := best[h.a.raceKey]; !ok || valueAt(h) < valueAt(hits[j]) {
			best[h.a.raceKey] = k
		}
	}
	for k, h := range hits {
		if best[h.a.raceKey] == k {
			sm.fire(h.a, t, fmt.Sprintf("triggered at %s", trim(h.touch)), h.touch)
		}
	}
	// drop fired/cancelled
	kept := sm.armed[:0]
	for _, a := range sm.armed {
		if a.cond != "" && !sm.cancel[a.raceKey] {
			kept = append(kept, a)
		}
	}
	sm.armed = kept
}

func (sm *sim) fire(a *armed, t int64, why string, touch float64) {
	if sm.cancel[a.raceKey] || a.cond == "" {
		return
	}
	// Actions on the watched token fill at the trigger price.
	prev := sm.touch
	sm.touch = nil
	c := sm.nodes[a.cond].Condition
	if touch > 0 {
		// A resting order fills at its own price, never at the bar's close: the
		// limit is what the venue was told, and a fill through it is the
		// queue's reward rather than ours to book.
		if c.Signal == strategy.SigLimit && c.Threshold > 0 {
			touch = c.Threshold
		}
		sm.touch = map[string]float64{c.Watch.TokenID: touch}
	}
	defer func() { sm.touch = prev }()
	sm.cancel[a.raceKey] = true // winner takes all among siblings
	sm.idle -= sm.raceCash[a.raceKey]
	if a.pos != nil && !a.pos.closed {
		a.pos.snapshot()
	}
	cond := sm.nodes[a.cond]
	sm.fired++
	sm.event(t, a.cond, "condition met (%s): %s", why, condSummary(cond.Condition))
	cid := a.cond
	a.cond = ""
	g := sm.s.GroupFor(cid)
	if g == nil {
		return
	}
	prevLimit := sm.limitFill
	sm.limitFill = c.Signal == strategy.SigLimit
	defer func() { sm.limitFill = prevLimit }()
	for _, aid := range g.ActionNodeIDs {
		an := sm.nodes[aid]
		if an == nil || an.Action == nil {
			continue
		}
		frac := an.Action.Alloc() / 100
		sm.execAction(an, t, a.cash*frac, a.pos, frac)
	}
}

func (sm *sim) price(token string, t int64) (float64, bool) {
	if px, ok := sm.touch[token]; ok {
		return px, true
	}
	se := sm.d.Series[token]
	if se == nil {
		return 0, false
	}
	return se.PriceAt(t)
}

// fillResting advances every working maker entry to bar time t. Only prints
// that have not been seen before are passed to the model, so queue consumption
// is counted once and a partially filled order keeps its place in the queue.
func (sm *sim) fillResting(t int64) {
	if len(sm.resting) == 0 {
		return
	}
	nowMs := t * 1000
	for _, ro := range sm.resting {
		if ro.cancelled || ro.remQty <= 1e-9 {
			continue
		}
		se := sm.d.Series[ro.token]
		if se == nil {
			continue
		}
		start, end := ro.printIdx, ro.printIdx
		for end < len(se.Prints) && se.Prints[end].T <= nowMs {
			end++
		}
		if end == start {
			continue
		}
		batch := se.Prints[start:end]
		ro.printIdx = end
		f := sm.p.FillModel.Match(ro.order(), batch)
		ro.queueAhead = f.QueueAhead
		if f.Qty <= 1e-12 {
			continue
		}
		fillT := t
		if f.At > 0 {
			fillT = f.At / 1000
		}
		sm.applyMakerFill(ro, f, fillT, t)
	}
	kept := sm.resting[:0]
	for _, ro := range sm.resting {
		if !ro.cancelled && ro.remQty > 1e-9 {
			kept = append(kept, ro)
		}
	}
	sm.resting = kept
}

func (sm *sim) applyMakerFill(ro *restingOrder, f Fill, fillT, bar int64) {
	if ro.pos != nil && ro.pos.closed {
		ro.cancelled = true
		return
	}
	used := f.Qty * ro.price / ro.lev
	sm.wallet -= used
	if ro.pos == nil {
		ro.pos = &position{venue: ro.venue, token: ro.token, label: ro.label, short: ro.short,
			entry: ro.price, margin: used, qty: f.Qty, lev: ro.lev, opened: fillT, openedBar: bar}
		sm.live = append(sm.live, ro.pos)
	} else {
		ro.pos.qty += f.Qty
		ro.pos.margin += used
	}
	ro.filled += f.Qty
	ro.remQty = math.Max(ro.remQty-f.Qty, 0)
	partial := ro.remQty > 1e-9
	outcome := ""
	if ro.node.Action != nil && ro.node.Action.Target.Market != nil {
		outcome = strings.ToUpper(ro.node.Action.Target.Market.OutcomeToken)
	}
	side := "BUY " + outcome
	tr := Trade{Time: iso(fillT), T: fillT, Node: ro.node.NodeID, Action: strategy.ActBuy, Venue: ro.venue,
		Market: ro.label, Side: side, Price: r6(ro.price), Qty: r6(f.Qty), RequestedQty: r6(ro.reqQty),
		RemainingQty: r6(ro.remQty), Partial: partial, Notional: r2(f.Qty * ro.price), Fee: 0}
	if partial {
		tr.Reason = "partial"
	}
	sm.res.Trades = append(sm.res.Trades, tr)
	sm.event(fillT, ro.node.NodeID, "%s %s @ %s: filled %s of %s (%s still resting)", side, ro.label,
		trim(ro.price), trim(f.Qty), trim(ro.reqQty), trim(ro.remQty))
	if !ro.armed {
		ro.armed = true
		for _, c := range sm.s.Next(ro.node.NodeID) {
			sm.arm(c, ro.raceKey, fillT, 0, ro.pos)
		}
	}
}

// cancelRestingFor drops any unfilled remainder whose position has been
// closed (exit or liquidation). The unfilled cash is already in the wallet.
func (sm *sim) cancelRestingFor(p *position, t int64) {
	for _, ro := range sm.resting {
		if ro.pos == p && ro.remQty > 1e-9 && !ro.cancelled {
			ro.cancelled = true
			sm.event(t, ro.node.NodeID, "MAKER BUY remainder cancelled: %s @ %s (%s unfilled)",
				ro.label, trim(ro.price), trim(ro.remQty))
		}
	}
}


// tapeFillPrice is the volume-weighted price of the prints a taker order would
// have met: inside a short window after the decision (feed plus order latency,
// then a minute), on the side it lifts, at or better than the price it was
// willing to pay. ok=false means the tape says nothing about this trade.
func (sm *sim) tapeFillPrice(token string, t int64, limit, qty float64, short bool) (float64, bool) {
	se := sm.d.Series[token]
	if se == nil || len(se.Prints) == 0 || qty <= 0 {
		return 0, false
	}
	from := t*1000 + DefaultFeedLatency.Milliseconds() + DefaultOrderLatency.Milliseconds()
	to := from + 60_000
	buy := !short
	spent, got := 0.0, 0.0
	for _, pr := range se.Prints {
		if pr.T < from || pr.T > to || pr.Size <= 0 || pr.Price <= 0 {
			continue
		}
		better := (buy && pr.Price <= limit+1e-9) || (!buy && pr.Price >= limit-1e-9)
		if !better {
			continue
		}
		if pr.Side != "" && ((buy && pr.Side != "SELL") || (!buy && pr.Side != "BUY")) {
			continue // our aggressor meets the other side
		}
		take := math.Min(pr.Size, qty-got)
		if take <= 0 {
			break
		}
		spent += take * pr.Price
		got += take
		if qty-got <= 1e-9 {
			break
		}
	}
	if got <= 0 {
		return 0, false
	}
	return spent / got, true
}

func (sm *sim) execAction(n *strategy.Node, t int64, cash float64, up *position, frac float64) {
	a := n.Action
	// Each execution of an action starts its own race (an action reachable
	// from two groups may run twice).
	sm.seq++
	raceKey := fmt.Sprintf("%s#%d", n.NodeID, sm.seq)
	switch a.ActionType {
	case strategy.ActBuy:
		m := a.Target.Market
		venue := a.Target.Venue
		// A BUY below another BUY (BUY → condition → BUY) is funded by selling
		// its allocation share of the upstream position first, as the
		// runtime's "__autosell" does; capital already provided is used as is.
		if cash <= 0 && up != nil && !up.closed {
			cash = sm.close(sm.slice(up, frac), t, n.NodeID+"__autosell", "AUTOSELL")
		}
		px, ok := sm.price(m.TokenID, t)
		if !ok || px <= 0 {
			sm.event(t, n.NodeID, "BUY skipped: no price for %s", m.TokenID)
			sm.res.Metrics.SkippedBuys++
			sm.wallet += cash
			return
		}
		lev := 1.0
		if venue == strategy.VenueHyperliquid {
			lev = float64(max(a.Target.Leverage, 1))
		}
		short := strings.EqualFold(m.OutcomeToken, "SHORT")
		if sm.p.FillModel.Mode() != FillModeMaker && !sm.limitFill {
			// A taker order pays what the book shows, not what the bar closed at.
			// Where the tape has prints around the decision, the fill is their
			// volume-weighted price; where it has none, the bar price stands but is
			// counted as unverified, because it is an assumption rather than a trade.
			if vwap, ok := sm.tapeFillPrice(m.TokenID, t, px, cash*lev/px, short); ok {
				px = vwap
			} else {
				sm.res.Metrics.UnverifiedFills++
			}
		}
		if sm.p.FillModel.Mode() == FillModeMaker || sm.limitFill {
			// A maker entry joins the touch instead of crossing it. It pays no
			// taker fee (and no rebate is credited, which is conservative) but
			// only fills if the tape consumes the queue ahead of it.
			fill := px
			if venue == strategy.VenuePolymarket {
				fill = math.Min(fill, 0.999)
			}
			qty := cash * lev / fill
			switch venue {
			case strategy.VenuePolymarket:
				if cash < 1 || qty < 5 {
					sm.event(t, n.NodeID, "BUY skipped below Polymarket minimum ($%.2f)", cash)
					sm.res.Metrics.SkippedBuys++
					sm.wallet += cash
					return
				}
			case strategy.VenueHyperliquid:
				if cash*lev < 10 {
					sm.event(t, n.NodeID, "BUY skipped below Hyperliquid $10 notional ($%.2f)", cash*lev)
					sm.res.Metrics.SkippedBuys++
					sm.wallet += cash
					return
				}
			default:
				if cash <= 0 {
					sm.res.Metrics.SkippedBuys++
					return
				}
			}
			ro := &restingOrder{node: n, raceKey: raceKey, venue: venue, token: m.TokenID,
				label: sm.label(m.TokenID), short: short, lev: lev, price: fill,
				reqQty: qty, remQty: qty, queueAhead: math.Max(sm.p.MakerQueueAhead, 0),
				createdAt: t * 1000}
			if se := sm.d.Series[m.TokenID]; se != nil {
				for ro.printIdx < len(se.Prints) && se.Prints[ro.printIdx].T <= t*1000 {
					ro.printIdx++
				}
			}
			// The cash is not spent until a print fills the order; keeping it
			// in the wallet is what makes an unfilled order show up as cash,
			// not as a position and not as a hole in equity.
			sm.wallet += cash
			sm.resting = append(sm.resting, ro)
			sm.event(t, n.NodeID, "MAKER BUY posted %s @ %s ($%.2f, queue ahead %s)", ro.label, trim(fill), cash, trim(ro.queueAhead))
			return
		}
		slip := sm.p.SlippageBps[venue] / 1e4
		fill := px * (1 + slip)
		if short {
			fill = px * (1 - slip)
		}
		if venue == strategy.VenuePolymarket {
			fill = math.Min(fill, 0.999)
		}
		notional := cash * lev
		fee := notional * sm.feeBps(venue, m.TokenID, fill) / 1e4
		// minimums mirrored from Miramarket's runtime
		switch venue {
		case strategy.VenuePolymarket:
			if cash < 1 || (cash-fee)/fill < 5 {
				sm.event(t, n.NodeID, "BUY skipped below Polymarket minimum ($%.2f)", cash)
				sm.res.Metrics.SkippedBuys++
				sm.wallet += cash
				return
			}
		case strategy.VenueHyperliquid:
			if notional < 10 {
				sm.event(t, n.NodeID, "BUY skipped below Hyperliquid $10 notional ($%.2f)", notional)
				sm.res.Metrics.SkippedBuys++
				sm.wallet += cash
				return
			}
		default:
			if cash <= 0 {
				sm.res.Metrics.SkippedBuys++
				return
			}
		}
		pos := &position{venue: venue, token: m.TokenID, label: sm.label(m.TokenID), short: short, entry: fill, lev: lev, opened: t, openedBar: t}
		if venue == strategy.VenueHyperliquid {
			// margin is the capital left after the fee; the fee is part of
			// what the position cost, so ROI is measured on margin + entryFee.
			pos.margin = cash - fee
			pos.entryFee = fee
			pos.qty = (pos.margin * lev) / fill
		} else {
			// Polymarket's fee is taken as fewer shares, so the cash spend
			// (margin) already includes it: no separate entryFee.
			pos.margin = cash
			pos.qty = (cash - fee) / fill
		}
		sm.live = append(sm.live, pos)
		sm.res.Metrics.FeesUSD += fee
		side := "BUY " + strings.ToUpper(m.OutcomeToken)
		sm.res.Trades = append(sm.res.Trades, Trade{Time: iso(t), T: t, Node: n.NodeID, Action: a.ActionType, Venue: venue, Market: pos.label, Side: side, Price: r6(fill), Qty: r6(pos.qty), Notional: r2(notional), Fee: r4(fee)})
		sm.event(t, n.NodeID, "%s %s @ %s ($%.2f%s)", side, pos.label, trim(fill), cash, levText(lev))
		for _, c := range sm.s.Next(n.NodeID) {
			sm.arm(c, raceKey, t, 0, pos) // BUY forwards $0
		}
	case strategy.ActHold:
		var pos *position
		if up != nil && !up.closed {
			pos = sm.slice(up, frac)
		}
		for _, c := range sm.s.Next(n.NodeID) {
			sm.arm(c, raceKey, t, cash, pos)
		}
		if len(sm.s.Next(n.NodeID)) == 0 {
			sm.wallet += cash
		}
	case strategy.ActToWallet, strategy.ActSell:
		proceeds := cash
		if up != nil && !up.closed {
			sl := sm.slice(up, frac)
			proceeds += sm.close(sl, t, n.NodeID, a.ActionType)
		}
		if a.ActionType == strategy.ActSell && len(sm.s.Next(n.NodeID)) > 0 {
			for _, c := range sm.s.Next(n.NodeID) {
				sm.arm(c, raceKey, t, proceeds, nil)
			}
			return
		}
		sm.wallet += proceeds
	}
}

// slice carves frac (of the size snapshotted when the group fired) out of
// a live position into a new slice.
func (sm *sim) slice(p *position, frac float64) *position {
	if p.liquid || p.closed {
		return &position{closed: true}
	}
	if p.snapQty == 0 {
		p.snapshot()
	}
	ch := &position{venue: p.venue, token: p.token, label: p.label, short: p.short, entry: p.entry, lev: p.lev, parent: p, opened: p.opened, openedBar: p.openedBar}
	ch.qty = math.Min(p.snapQty*frac, p.qty)
	ch.margin = p.snapMargin * frac
	ch.funding = p.snapFunding * frac
	ch.entryFee = p.snapEntryFee * frac
	p.qty -= ch.qty
	p.margin -= ch.margin
	p.funding -= ch.funding
	p.entryFee -= ch.entryFee
	if p.qty <= p.snapQty*1e-9 {
		p.closed = true
		sm.dropLive(p)
	}
	sm.live = append(sm.live, ch)
	if p.closed {
		// A HOLD moved the whole position into the child. The unfilled part
		// of a maker entry belongs to that held slice, not to the closed
		// parent; only a real exit cancels the remainder.
		for _, ro := range sm.resting {
			if ro.pos == p {
				ro.pos = ch
			}
		}
	}
	return ch
}

func (sm *sim) dropLive(p *position) {
	for i, x := range sm.live {
		if x == p {
			sm.live = append(sm.live[:i], sm.live[i+1:]...)
			return
		}
	}
}

func (sm *sim) close(p *position, t int64, node, why string) float64 {
	if p.closed {
		return 0
	}
	px, ok := sm.price(p.token, t)
	if !ok {
		px = p.entry
	}
	slip := sm.p.SlippageBps[p.venue] / 1e4
	fill := px * (1 - slip)
	if p.short {
		fill = px * (1 + slip)
	}
	if p.venue == strategy.VenuePolymarket {
		fill = math.Max(fill, 0.001)
	}
	var gross float64
	if p.venue == strategy.VenueHyperliquid {
		// An exit filling beyond the liquidation price was really a liquidation.
		if lp := p.liqPrice(sm.mmr(p)); (!p.short && fill <= lp) || (p.short && fill >= lp) {
			sm.liquidate(p, t, lp)
			return 0
		}
		dir := 1.0
		if p.short {
			dir = -1
		}
		gross = p.margin + dir*p.qty*(fill-p.entry) - p.funding
	} else {
		gross = p.qty * fill
	}
	fee := p.qty * fill * sm.feeBps(p.venue, p.token, fill) / 1e4
	net := math.Max(gross-fee, 0)
	p.closed = true
	sm.dropLive(p)
	sm.cancelRestingFor(p, t)
	sm.res.Metrics.FeesUSD += fee
	pnl := net - p.margin
	sm.res.Trades = append(sm.res.Trades, Trade{Time: iso(t), T: t, Node: node, Action: why, Venue: p.venue, Market: p.label, Side: "CLOSE", Price: r6(fill), Qty: r6(p.qty), Notional: r2(p.qty * fill), Fee: r4(fee), PnL: r2(pnl)})
	sm.event(t, node, "CLOSE %s @ %s → $%.2f (PnL %+.2f)", p.label, trim(fill), net, pnl)
	return net
}

func (sm *sim) accrueFunding(prev, t int64) {
	for _, p := range sm.live {
		if p.venue != strategy.VenueHyperliquid || p.closed {
			continue
		}
		for _, f := range sm.d.Funding[p.token] {
			if f.T > prev && f.T <= t {
				px, _ := sm.price(p.token, f.T)
				pay := p.qty * px * f.Rate
				if p.short {
					pay = -pay
				}
				p.funding += pay
				sm.res.Metrics.FundingUSD += pay
			}
		}
	}
}

// feeBps is the taker fee for one fill as bps of notional. Polymarket charges
// shares × rate × p(1−p), which is rate × (1 − p) of the spend, so the fee
// depends on the fill price; Miramarket's builder fee rides on top. Perps and
// stocks keep their flat schedule, scaled by the asset's own fee multiple.
func (sm *sim) feeBps(venue, token string, price float64) float64 {
	bps := sm.p.FeeBps[venue]
	if venue == strategy.VenuePolymarket && sm.p.PolymarketFeeRate > 0 && price > 0 && price < 1 {
		rate := sm.p.PolymarketFeeRate
		// Prefer the market's own schedule: most Polymarket markets are
		// fee-free, and charging the platform cap to all of them overstated
		// every backtest on a cheap contract (12% of spend on a 9c leg).
		exp := 1.0
		if m := sm.d.Meta[token]; m != nil && m.FeeKnown {
			rate = m.FeeRate
			if m.FeeExp > 0 {
				exp = m.FeeExp
			}
		} else {
			// The cap stands in for a schedule nobody read. Name it.
			sm.res.Metrics.FeeAssumed++
		}
		// Polymarket charges rate x (p(1-p))^exponent per SHARE. As a fraction
		// of the spend that is that figure over p — which only collapses to
		// rate x (1-p) when the exponent is 1.
		perShare := rate * math.Pow(price*(1-price), exp)
		bps = (perShare/price + PolymarketBuilderFeeRate) * 1e4
	}
	if m := sm.d.Meta[token]; m != nil && m.FeeScale > 0 {
		bps *= m.FeeScale
	}
	return bps
}

func (sm *sim) mmr(p *position) float64 {
	if m := sm.d.Meta[p.token]; m != nil && m.MaintMarginFr > 0 {
		return m.MaintMarginFr
	}
	return 0.025 // = 1/(2*maxLeverage) for a 20x market; the loader sets the real one
}

func (sm *sim) checkLiquidations(t int64) {
	for _, p := range append([]*position(nil), sm.live...) {
		if p.venue != strategy.VenueHyperliquid || p.closed || t <= p.opened {
			continue
		}
		se := sm.d.Series[p.token]
		if se == nil {
			continue
		}
		i := se.idxAt(t)
		if i < 0 || se.T[i] != t {
			continue
		}
		worst := se.Close[i]
		if se.Low != nil && !p.short {
			worst = se.Low[i]
		}
		if se.High != nil && p.short {
			worst = se.High[i]
		}
		if lp := p.liqPrice(sm.mmr(p)); (!p.short && worst <= lp) || (p.short && worst >= lp) {
			sm.liquidate(p, t, lp)
		}
	}
}

func (sm *sim) liquidate(p *position, t int64, px float64) {
	p.closed, p.liquid = true, true
	sm.dropLive(p)
	sm.cancelRestingFor(p, t)
	sm.res.Metrics.Liquidations++
	sm.res.Trades = append(sm.res.Trades, Trade{Time: iso(t), T: t, Node: "-", Action: "LIQUIDATION", Venue: p.venue, Market: p.label, Side: "LIQ", Price: r6(px), Qty: r6(p.qty), PnL: r2(-p.margin)})
	sm.event(t, "-", "LIQUIDATED %s @ %s (margin $%.2f lost)", p.label, trim(px), p.margin)
	// conditions watching this position have nothing left to close
	for _, a := range sm.armed {
		if a.pos == p || (a.pos != nil && a.pos.parent == p) {
			a.pos = &position{closed: true}
		}
	}
}

func (sm *sim) equity(t int64) (float64, float64) {
	inv := 0.0
	for _, p := range sm.live {
		if p.closed {
			continue
		}
		px, ok := sm.price(p.token, t)
		if !ok {
			px = p.entry
		}
		inv += math.Max(p.value(px), 0)
	}
	return sm.wallet + sm.idle + inv, inv
}

// settle resolves Polymarket positions whose market resolved and marks the
// rest to market at the last bar.
func (sm *sim) settle(t int64) {
	for _, p := range append([]*position(nil), sm.live...) {
		if p.closed {
			continue
		}
		if p.venue == strategy.VenuePolymarket {
			for _, m := range sm.d.Meta {
				// Only resolutions inside the window count (no look-ahead).
				if fp, ok := m.FinalPrice[p.token]; ok && m.Resolved && m.ResolvedAt > 0 && m.ResolvedAt <= t && !p.closed {
					p.closed = true
					sm.dropLive(p)
					sm.cancelRestingFor(p, t)
					val := p.qty * fp
					sm.wallet += val
					sm.res.Trades = append(sm.res.Trades, Trade{Time: iso(t), T: t, Node: "-", Action: "RESOLUTION", Venue: p.venue, Market: p.label, Side: "SETTLE", Price: fp, Qty: r6(p.qty), Notional: r2(val), PnL: r2(val - p.margin)})
					sm.event(t, "-", "RESOLVED %s at %g → $%.2f", p.label, fp, val)
					break
				}
			}
		}
	}
	sm.res.Metrics.OpenAtEnd = 0
	for _, p := range sm.live {
		if !p.closed {
			sm.res.Metrics.OpenAtEnd++
		}
	}
}

func (sm *sim) finish(timeline []int64, rets []float64) {
	m := &sm.res.Metrics
	m.Principal = sm.s.PrincipalUSD
	tEnd := timeline[len(timeline)-1]
	eq, _ := sm.equity(tEnd)
	m.FinalEquity = r2(eq)
	if n := len(sm.res.Equity); n > 0 {
		sm.res.Equity[n-1].Equity = m.FinalEquity
	}
	m.TotalReturnPct = r2((eq/m.Principal - 1) * 100)
	for _, p := range sm.res.Equity {
		m.MaxDrawdownPct = math.Min(m.MaxDrawdownPct, p.Drawdown)
	}
	m.StartTime, m.EndTime, m.Bars = iso(timeline[0]), iso(tEnd), len(timeline)
	m.ConditionsFired = sm.fired
	for _, a := range sm.armed {
		if a.cond != "" && !sm.cancel[a.raceKey] {
			m.ConditionsArmed++
		}
	}
	wins := 0
	for _, tr := range sm.res.Trades {
		if strings.HasPrefix(tr.Side, "BUY") {
			m.Trades++
		}
		if tr.Side == "CLOSE" || tr.Side == "SETTLE" || tr.Side == "LIQ" {
			m.ClosedTrades++
			if tr.PnL > 0 {
				wins++
			}
		}
	}
	for _, tr := range sm.res.Trades {
		if tr.Side == "CLOSE" || tr.Side == "SETTLE" || tr.Side == "LIQ" {
			m.RealizedPnLUSD += tr.PnL
		}
	}
	m.RealizedPnLUSD = r2(m.RealizedPnLUSD)
	m.MarkToMarketUSD = r2(m.FinalEquity - m.Principal - m.RealizedPnLUSD)
	if m.ClosedTrades > 0 {
		m.WinRatePct = r2(float64(wins) / float64(m.ClosedTrades) * 100)
	}
	m.FeesUSD, m.FundingUSD = r2(m.FeesUSD), r2(m.FundingUSD)
	m.ExposurePct = r2(float64(sm.exposure) / float64(len(timeline)) * 100)
	// A Sharpe from a handful of bars on one open position is noise, and it was
	// being reported as if it were a result. It needs closed round trips and a
	// window long enough for the number to mean anything (30 days).
	windowSecs := float64(tEnd - timeline[0])
	if len(rets) > 2 && m.ClosedTrades > 0 && windowSecs >= 30*24*3600 {
		mean, sd := meanStd(rets)
		dt := windowSecs / float64(len(timeline)-1)
		if sd > 0 && dt > 0 {
			m.Sharpe = r2(mean / sd * math.Sqrt(365*24*3600/dt))
		}
	}
	// Buy & hold of the first BUY's market over the window.
	for _, n := range sm.s.Nodes {
		if n.Action != nil && n.Action.ActionType == strategy.ActBuy && n.Action.Target.Market != nil {
			if se := sm.d.Series[n.Action.Target.Market.TokenID]; se != nil {
				p0, ok0 := se.PriceAt(timeline[0])
				p1, ok1 := se.PriceAt(tEnd)
				if ok0 && ok1 && p0 > 0 {
					r := p1/p0 - 1
					if strings.EqualFold(n.Action.Target.Market.OutcomeToken, "SHORT") {
						r = -r
					}
					r *= float64(max(n.Action.Target.Leverage, 1))
					m.BenchmarkPct = r2(r * 100)
					m.BenchmarkLabel = se.Label
				}
			}
			break
		}
	}
	sm.res.Notes = append(sm.res.Notes,
		"Fills: "+sm.p.FillModel.Summary()+"."+limitEntryNote(sm.s),
		fmt.Sprintf("Costs: fee bps %v, slippage bps %v.", sm.p.FeeBps, sm.p.SlippageBps),
	)
	if sm.p.FillModel.Mode() == FillModeMaker {
		sm.res.Notes = append(sm.res.Notes,
			fmt.Sprintf("Maker entries join the touch and rest behind %s shares of queue; exits remain taker. Maker fills pay no taker fee and no 25%% maker rebate is credited (conservative). A print must consume more than the queue ahead to fill, so a touch alone does not fill.", trim(sm.p.MakerQueueAhead)))
		var orders int
		var qty float64
		for _, ro := range sm.resting {
			if !ro.cancelled && ro.remQty > 1e-9 {
				orders++
				qty += ro.remQty
			}
		}
		if orders > 0 {
			sm.res.Notes = append(sm.res.Notes, fmt.Sprintf(
				"%d maker order(s) left %s shares unfilled at the end; that cash stayed in the wallet rather than becoming a position.", orders, trim(qty)))
		}
	}
	if sm.p.PolymarketFeeRate > 0 {
		sm.res.Notes = append(sm.res.Notes, fmt.Sprintf(
			"Polymarket taker fills (including exits under the maker model) pay its real schedule: %.0f%% × p(1−p) per share (%.1f%% of the spend at p=0.50, %.1f%% at p=0.90) plus the %.1f%% builder fee — the FeeBps entry above does not apply to them.",
			sm.p.PolymarketFeeRate*100, sm.p.PolymarketFeeRate*0.5*100, sm.p.PolymarketFeeRate*0.1*100, PolymarketBuilderFeeRate*100))
	}
	if sm.shift != 0 {
		sm.res.Notes = append(sm.res.Notes, "ABSOLUTE_TIME triggers were replayed relative to the backtest start (as if the strategy had been posted then).")
	}
	if m.OpenAtEnd > 0 {
		sm.res.Notes = append(sm.res.Notes, fmt.Sprintf("%d position(s) still open at the end are marked to market.", m.OpenAtEnd))
	}
}

func condSummary(c *strategy.Condition) string {
	if c == nil {
		return ""
	}
	op := map[string]string{"CROSS_ABOVE": ">", "CROSS_BELOW": "<"}[c.Trigger]
	switch c.Signal {
	case strategy.SigTime, strategy.SigResolution:
		return c.Signal
	}
	return fmt.Sprintf("%s %s %s %g", c.Watch.TokenID[:min(len(c.Watch.TokenID), 14)], c.Signal, op, c.Threshold)
}

func (sm *sim) label(token string) string {
	if se := sm.d.Series[token]; se != nil && se.Label != "" {
		return se.Label
	}
	return token
}

func meanStd(xs []float64) (float64, float64) {
	var s float64
	for _, x := range xs {
		s += x
	}
	mean := s / float64(len(xs))
	var v float64
	for _, x := range xs {
		v += (x - mean) * (x - mean)
	}
	return mean, math.Sqrt(v / float64(len(xs)-1))
}

func iso(t int64) string   { return time.Unix(t, 0).UTC().Format("2006-01-02 15:04") }
func r2(f float64) float64 { return math.Round(f*100) / 100 }
func r4(f float64) float64 { return math.Round(f*1e4) / 1e4 }
func r6(f float64) float64 { return math.Round(f*1e6) / 1e6 }
func trim(f float64) string {
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.6f", f), "0"), ".")
}
func levText(l float64) string {
	if l > 1 {
		return fmt.Sprintf(", %gx", l)
	}
	return ""
}

// limitEntryNote says so when a LIMIT_PRICE entry fills as a maker inside an
// otherwise taker run, because the fill summary alone would misdescribe it.
func limitEntryNote(st *strategy.Strategy) string {
	if st == nil {
		return ""
	}
	for i := range st.Nodes {
		if n := &st.Nodes[i]; n.Type == "CONDITION" && n.Condition != nil && n.Condition.Signal == strategy.SigLimit {
			return " A LIMIT_PRICE entry rests on the book and fills at its own price as a maker, whatever the model above says; it pays no taker fee."
		}
	}
	return ""
}
