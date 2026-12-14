package strategy

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
)

// Spec is a compact authoring format that the agent (or a user) fills in and
// Compile turns into a valid ConditionalActionStrategy graph. It covers the
// shapes Miramarket executes well (cf. its strategyShapes catalog): single /
// gated / chained entries (incl. cross-venue triggers), baskets and hedges,
// either/or branches, entry ladders, tiered take-profits, stop-losses, time
// exits and thesis-break exits on other markets.
type Spec struct {
	Name            string     `json:"name"`
	PrincipalUSD    float64    `json:"principal_usd"`
	Demo            bool       `json:"demo,omitempty"`
	EntryConditions []CondSpec `json:"entry_conditions,omitempty"`
	Legs            []LegSpec  `json:"legs,omitempty"`
	// Branches is an either/or entry: every branch's `when` races and the
	// first to fire buys its own legs with the full principal; the other
	// branches are cancelled. Mutually exclusive with entry_conditions/legs.
	Branches []Branch `json:"branches,omitempty"`
	// EntryJoin is the entry as a join: every leg of `when` must hold (all) or
	// any one of them (any). It is mutually exclusive with entry_conditions,
	// branches and both at once. A join of one condition is just that
	// condition; the compiler says so rather than drawing a gate around it.
	EntryJoin *JoinSpec `json:"entry_join,omitempty"`
}

// JoinSpec is a set of conditions the entry waits on together.
//
//	op:   "all" (AND) | "any" (OR)
//	mode: "state" (every leg true on the same tick, the default)
//	      | "latched" (each leg true at some point since arming; AND only,
//	        because an OR that latches fires on the first leg and never looks
//	        again)
type JoinSpec struct {
	Op   string     `json:"op"`
	Mode string     `json:"mode,omitempty"`
	When []CondSpec `json:"when"`
}

type Branch struct {
	When CondSpec  `json:"when"`
	Legs []LegSpec `json:"legs"`
}

// EntryTier buys part of a leg when its own market crosses a level
// (entry ladder / buy the dip / scale in on confirmation). Pct is the share
// of the leg's capital; tiers fire in order.
type EntryTier struct {
	Op        string  `json:"op"`
	Threshold float64 `json:"threshold"`
	Pct       float64 `json:"pct"`
	// LimitPrice rests this slice at a price instead of taking the touch.
	LimitPrice float64 `json:"limit_price,omitempty"`
}

// CondSpec describes one trigger.
//
//	signal: "probability" (Polymarket, 0-1) | "price" (stocks/perps, USD)
//	        | "before_close" (Polymarket, seconds_before_close)
//	        | "at_time" (RFC3339 in `at`) | "resolved" (Polymarket)
//	op:     "above" | "below" (probability/price)
type CondSpec struct {
	Venue              string  `json:"venue"`
	Market             string  `json:"market"`
	Outcome            string  `json:"outcome,omitempty"`
	Signal             string  `json:"signal"`
	Op                 string  `json:"op,omitempty"`
	Threshold          float64 `json:"threshold,omitempty"`
	SecondsBeforeClose int64   `json:"seconds_before_close,omitempty"`
	At                 string  `json:"at,omitempty"`
}

type LegSpec struct {
	Venue         string      `json:"venue"`
	Market        string      `json:"market"`
	Outcome       string      `json:"outcome"` // YES/NO/<label> | LONG | SHORT
	AllocationPct float64     `json:"allocation_pct,omitempty"`
	Leverage      int         `json:"leverage,omitempty"`
	EntryTiers    []EntryTier `json:"entry_tiers,omitempty"`
	// LimitPrice makes the entry rest on the venue's book instead of buying
	// at the touch: a LIMIT_PRICE condition at this price, with the BUY under
	// it. It is a fraction 0-1 on Polymarket (0.42 = 42c) and dollars per
	// coin on a perp. Zero means market entry.
	LimitPrice           float64    `json:"limit_price,omitempty"`
	LimitExpirySeconds   int64      `json:"limit_expiry_seconds,omitempty"`
	LimitExpiresAtDayEnd bool       `json:"limit_expires_at_day_end,omitempty"`
	TakeProfits          []ExitSpec `json:"take_profits,omitempty"`
	StopLoss             *ExitSpec  `json:"stop_loss,omitempty"`
	TimeExit             *CondSpec  `json:"time_exit,omitempty"`
	// ExitWhen are extra exits that close the whole remaining position when
	// a condition on ANY market fires (e.g. thesis-break: a driver market's
	// probability crosses a level). They race with the TP/SL at every stage.
	ExitWhen []CondSpec `json:"exit_when,omitempty"`
	// HoldToResolution says the position is meant to be carried to settlement:
	// an arbitrage basket leg that must not be closed early (closing one leg
	// unhedges the trade and pays an exit spread that eats its 1–3% edge). It
	// suppresses the default ROI take-profit, so the leg is only exempt from
	// the pre-flight take-profit gate when it is part of a basket. A
	// single-leg directional bet is never exempt.
	HoldToResolution bool `json:"hold_to_resolution,omitempty"`
}

// ExitSpec triggers on the leg's own market. ClosePct is the share of the
// remaining position to close (default 100). Op defaults by role and side:
// take-profit is "above" for YES/LONG legs and "below" for SHORT legs.
//
// Threshold 0 on a Polymarket take-profit still means "auto": Miramarket's
// (p+1)/2 floor rule from the current price. A zero-threshold STOP is no
// longer manufactured: without an explicit threshold it emits no stop at all,
// because p/2 is an arbitrary level that sits inside the noise band on a
// volatile contract. Set AutoFloor to opt back into the old p/2 behaviour.
type ExitSpec struct {
	Op        string  `json:"op,omitempty"`
	Threshold float64 `json:"threshold"`
	ClosePct  float64 `json:"close_pct,omitempty"`
	// ROIPct is a signed percent of the position's own cost, resolved against
	// the fill (cost + entry fee): +25 is a take-profit, -15 a stop. When set
	// it replaces Threshold and emits ROI_PCT on the leg's own token.
	ROIPct float64 `json:"roi_pct,omitempty"`
	// AutoFloor opts into Miramarket's p/2 floor rule when Threshold is 0 on
	// a Polymarket stop. It is deliberately off by default: a stop has to be
	// justified by volatility, not by the entry price.
	AutoFloor bool `json:"auto_floor,omitempty"`
}

// ResolvedMarket is what a Resolver returns for (venue, market, outcome).
type ResolvedMarket struct {
	Venue       string  `json:"venue"`
	MarketID    string  `json:"market_id"`
	TokenID     string  `json:"token_id"`
	Outcome     string  `json:"outcome"`
	Label       string  `json:"label"`
	Price       float64 `json:"price"`
	MaxLeverage int     `json:"max_leverage,omitempty"`
	EndDate     string  `json:"end_date,omitempty"`
}

type Resolver interface {
	ResolveMarket(ctx context.Context, venue, market, outcome string) (*ResolvedMarket, error)
}

type compiler struct {
	ctx    context.Context
	res    Resolver
	s      *Strategy
	n      int
	cache  map[string]*ResolvedMarket
	Labels map[string]string // node -> human label
}

func (c *compiler) id(prefix string) string {
	c.n++
	return fmt.Sprintf("%s_%d", prefix, c.n)
}

func (c *compiler) resolve(venue, market, outcome string) (*ResolvedMarket, error) {
	venue = NormalizeVenue(venue)
	key := venue + "|" + market + "|" + outcome
	if m, ok := c.cache[key]; ok {
		return m, nil
	}
	m, err := c.res.ResolveMarket(c.ctx, venue, market, outcome)
	if err != nil {
		return nil, err
	}
	c.cache[key] = m
	return m, nil
}

func NormalizeVenue(v string) string {
	switch strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(v), "-", "_")) {
	case "POLYMARKET", "PM", "POLY":
		return VenuePolymarket
	case "HYPERLIQUID", "HL", "PERP", "PERPS":
		return VenueHyperliquid
	case "BASE_STOCKS", "BASESTOCKS", "STOCK", "STOCKS", "BASE":
		return VenueBaseStocks
	}
	return strings.ToUpper(v)
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

func Slug(s string) string {
	s = strings.Trim(slugRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > 60 {
		s = strings.TrimRight(s[:60], "-")
	}
	if s == "" {
		s = "strategy"
	}
	return s
}

// Compile resolves markets and emits the strategy graph.
func Compile(ctx context.Context, spec Spec, res Resolver) (*Strategy, map[string]*ResolvedMarket, error) {
	if spec.PrincipalUSD <= 0 {
		return nil, nil, fmt.Errorf("principal_usd must be > 0")
	}
	c := &compiler{ctx: ctx, res: res, cache: map[string]*ResolvedMarket{}, Labels: map[string]string{}}
	c.s = &Strategy{Version: Version, StrategyID: Slug(spec.Name), PrincipalUSD: spec.PrincipalUSD, IsDemo: spec.Demo,
		Nodes: []Node{}, Edges: []Edge{}, DecisionGroups: []DecisionGroup{}}

	if spec.EntryJoin != nil {
		if len(spec.Branches) > 0 || len(spec.EntryConditions) > 0 {
			return nil, nil, fmt.Errorf("entry_join cannot be combined with branches or entry_conditions")
		}
		if len(spec.Legs) == 0 {
			return nil, nil, fmt.Errorf("entry_join needs at least one leg")
		}
		if len(spec.EntryJoin.When) == 0 {
			return nil, nil, fmt.Errorf("entry_join.when must name at least one condition")
		}
		op, mode, err := joinOp(spec.EntryJoin)
		if err != nil {
			return nil, nil, err
		}
		var inputs []string
		for wi, when := range spec.EntryJoin.When {
			cond, err := c.condition(when, 0)
			if err != nil {
				return nil, nil, fmt.Errorf("entry_join.when[%d]: %w", wi, err)
			}
			inputs = append(inputs, cond)
		}
		root := c.gate(op, mode, inputs)
		c.s.RootNodeID = root
		ids, err := c.legs(spec.Legs, 0)
		if err != nil {
			return nil, nil, err
		}
		c.group(root, 0, ids)
		return c.s, c.cache, nil
	}
	if len(spec.Branches) > 0 {
		if len(spec.Legs) > 0 || len(spec.EntryConditions) > 0 {
			return nil, nil, fmt.Errorf("use either branches or entry_conditions/legs, not both")
		}
		// Root HOLD passes the principal to racing branch conditions.
		root := c.action(ActHold, 0, 100, Target{})
		c.s.RootNodeID = root
		for bi, br := range spec.Branches {
			cond, err := c.condition(br.When, 1)
			if err != nil {
				return nil, nil, fmt.Errorf("branches[%d].when: %w", bi, err)
			}
			c.edge(root, cond)
			ids, err := c.legs(br.Legs, 1)
			if err != nil {
				return nil, nil, fmt.Errorf("branches[%d]: %w", bi, err)
			}
			c.group(cond, 1, ids)
		}
		return c.s, c.cache, nil
	}
	if len(spec.Legs) == 0 {
		return nil, nil, fmt.Errorf("at least one leg (or branches) is required")
	}

	level := 0
	// Entry gates: COND(level L) -> HOLD(level L) -> COND(level L+1) ... The
	// final gate's group holds the legs directly.
	var prevHold string
	for gi, gate := range spec.EntryConditions {
		cond, err := c.condition(gate, level)
		if err != nil {
			return nil, nil, fmt.Errorf("entry_conditions[%d]: %w", gi, err)
		}
		if gi == 0 {
			c.s.RootNodeID = cond
		} else {
			c.edge(prevHold, cond)
		}
		if gi < len(spec.EntryConditions)-1 {
			hold := c.action(ActHold, level, 100, Target{})
			c.group(cond, level, []string{hold})
			prevHold = hold
			level++
			continue
		}
		ids, err := c.legs(spec.Legs, level)
		if err != nil {
			return nil, nil, err
		}
		c.group(cond, level, ids)
	}
	if len(spec.EntryConditions) > 0 {
		return c.s, c.cache, nil
	}
	if len(spec.Legs) == 1 {
		id, err := c.leg(spec.Legs[0], 0, 100)
		if err != nil {
			return nil, nil, fmt.Errorf("legs[0]: %w", err)
		}
		c.s.RootNodeID = id
		return c.s, c.cache, nil
	}
	// Unconditional multi-leg entry: a root gate that is already true
	// (CROSS_* fires immediately when armed) feeding a SPLIT_100 of the legs.
	first, err := c.resolve(spec.Legs[0].Venue, spec.Legs[0].Market, spec.Legs[0].Outcome)
	if err != nil {
		return nil, nil, err
	}
	gate := Condition{Watch: Watch{Venue: first.Venue, MarketID: first.MarketID, OutcomeToken: first.Outcome, TokenID: first.TokenID}, Trigger: "CROSS_ABOVE"}
	if first.Venue == VenuePolymarket {
		gate.Signal, gate.Threshold = SigProbability, 0.001
	} else {
		gate.Signal, gate.Threshold = SigPriceUSD, 0.000001
	}
	root := c.rawCondition(0, gate, "start immediately")
	c.s.RootNodeID = root
	ids, err := c.legs(spec.Legs, 0)
	if err != nil {
		return nil, nil, err
	}
	c.group(root, 0, ids)
	return c.s, c.cache, nil
}

// legs emits several legs into one decision group at `level`, splitting the
// capital by allocation_pct (equal split when unset; must total 100).
func (c *compiler) legs(ls []LegSpec, level int) ([]string, error) {
	if len(ls) == 0 {
		return nil, fmt.Errorf("at least one leg is required")
	}
	total := 0.0
	for _, l := range ls {
		total += l.AllocationPct
	}
	if len(ls) > 1 && total != 0 && (total < 99 || total > 101) {
		return nil, fmt.Errorf("leg allocation_pct values sum to %g; they must sum to 100", total)
	}
	// Rescale so the split sums to exactly 100 (the validator allows 1e-6);
	// the last leg absorbs rounding.
	allocs := make([]float64, len(ls))
	sum := 0.0
	for i, l := range ls {
		switch {
		case len(ls) == 1:
			allocs[i] = 100
		case i == len(ls)-1:
			allocs[i] = 100 - sum
		case total == 0:
			allocs[i] = math.Round(100/float64(len(ls))*1e4) / 1e4
		default:
			allocs[i] = math.Round(l.AllocationPct*100/total*1e4) / 1e4
		}
		sum += allocs[i]
	}
	var ids []string
	for i, l := range ls {
		id, err := c.leg(l, level, allocs[i])
		if err != nil {
			return nil, fmt.Errorf("legs[%d]: %w", i, err)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func (c *compiler) node(id string) *Node {
	for i := range c.s.Nodes {
		if c.s.Nodes[i].NodeID == id {
			return &c.s.Nodes[i]
		}
	}
	return nil
}

func (c *compiler) action(kind string, level int, alloc float64, t Target) string {
	id := c.id(map[string]string{ActBuy: "buy", ActHold: "hold", ActToWallet: "exit", ActSell: "sell"}[kind])
	c.s.Nodes = append(c.s.Nodes, Node{NodeID: id, Type: "ACTION", Level: level, Action: &Action{ActionType: kind, AllocationPct: pct(alloc), Target: t}})
	return id
}

func (c *compiler) edge(from, to string) {
	c.s.Edges = append(c.s.Edges, Edge{EdgeID: c.id("e"), FromNodeID: from, ToNodeID: to})
}

func (c *compiler) group(cond string, level int, actions []string) {
	mode := "SINGLE"
	if len(actions) > 1 {
		mode = "SPLIT_100"
	}
	c.s.DecisionGroups = append(c.s.DecisionGroups, DecisionGroup{GroupID: c.id("g"), ConditionNodeID: cond, ActionNodeIDs: actions, Level: level, Mode: mode})
}

// gate appends a GATE node joining the inputs and returns its id.
func (c *compiler) gate(op, mode string, inputs []string) string {
	id := c.id("gate")
	node := Node{NodeID: id, Type: NodeGate, Level: 0, Gate: &GateSpec{Op: op, Inputs: inputs}}
	if mode != "" && mode != "STATE" {
		node.Gate.Mode = mode
	}
	c.s.Nodes = append(c.s.Nodes, node)
	label := "all of " + fmt.Sprint(len(inputs))
	if op == "OR" {
		label = "any of " + fmt.Sprint(len(inputs))
	}
	c.Labels[id] = label
	return id
}

// joinOp normalizes a JoinSpec's op and mode the way the validators will read
// them, so a typo is refused at compile time instead of at post time.
func joinOp(j *JoinSpec) (op, mode string, err error) {
	switch strings.ToLower(strings.TrimSpace(j.Op)) {
	case "all", "and", "":
		op = "AND"
	case "any", "or":
		op = "OR"
	default:
		return "", "", fmt.Errorf("entry_join.op %q: use all (and) or any (or)", j.Op)
	}
	switch strings.ToLower(strings.TrimSpace(j.Mode)) {
	case "", "state":
		mode = "STATE"
	case "latched", "latch":
		mode = "LATCHED"
	default:
		return "", "", fmt.Errorf("entry_join.mode %q: use state or latched", j.Mode)
	}
	if mode == "LATCHED" && op == "OR" {
		return "", "", fmt.Errorf("entry_join: an OR cannot latch; it fires on the first leg and never looks again")
	}
	return op, mode, nil
}

func (c *compiler) rawCondition(level int, cond Condition, label string) string {
	id := c.id("cond")
	c.s.Nodes = append(c.s.Nodes, Node{NodeID: id, Type: "CONDITION", Level: level, Condition: &cond})
	c.Labels[id] = label
	return id
}

func (c *compiler) condition(cs CondSpec, level int) (string, error) {
	m, err := c.resolve(cs.Venue, cs.Market, cs.Outcome)
	if err != nil {
		return "", err
	}
	cond, err := buildCondition(cs, m)
	if err != nil {
		return "", err
	}
	return c.rawCondition(level, cond, cs.Signal), nil
}

// limitCondition is the entry that rests on the book. A buy wants the price
// at or below its limit (CROSS_BELOW); a short perp wants the price to come up
// to it (CROSS_ABOVE), because the short is sold at a level above the market.
func (c *compiler) limitCondition(m *ResolvedMarket, l LegSpec, price float64, level int) (string, error) {
	if price <= 0 {
		return "", fmt.Errorf("limit_price must be greater than zero")
	}
	if m.Venue == VenuePolymarket && price >= 1 {
		return "", fmt.Errorf("limit_price on Polymarket is a fraction of a dollar (0.42 = 42c), got %g", price)
	}
	trig := "CROSS_BELOW"
	if strings.EqualFold(m.Outcome, "SHORT") {
		trig = "CROSS_ABOVE"
	}
	cond := Condition{
		Watch:     Watch{Venue: m.Venue, MarketID: m.MarketID, OutcomeToken: m.Outcome, TokenID: m.TokenID},
		Signal:    SigLimit,
		Trigger:   trig,
		Threshold: price,
	}
	if l.LimitExpirySeconds > 0 || l.LimitExpiresAtDayEnd {
		cond.Limit = &LimitSpec{ExpiresAfterSeconds: l.LimitExpirySeconds, ExpiresAtDayEnd: l.LimitExpiresAtDayEnd}
	}
	return c.rawCondition(level, cond, fmt.Sprintf("rest at %g until filled", price)), nil
}

func buildCondition(cs CondSpec, m *ResolvedMarket) (Condition, error) {
	cond := Condition{Watch: Watch{Venue: m.Venue, MarketID: m.MarketID, OutcomeToken: m.Outcome, TokenID: m.TokenID}}
	trig := func() (string, error) {
		switch strings.ToLower(cs.Op) {
		case "above", ">", "gt", "cross_above":
			return "CROSS_ABOVE", nil
		case "below", "<", "lt", "cross_below":
			return "CROSS_BELOW", nil
		}
		return "", fmt.Errorf("op must be above or below")
	}
	var err error
	switch strings.ToLower(cs.Signal) {
	case "probability", "prob", "implied_probability":
		if m.Venue != VenuePolymarket {
			return cond, fmt.Errorf("probability triggers are Polymarket-only; use price for %s", m.Venue)
		}
		cond.Signal, cond.Threshold = SigProbability, cs.Threshold
		if cond.Threshold > 1 && cond.Threshold < 100 {
			cond.Threshold /= 100 // accept cents / percent
		}
		cond.Trigger, err = trig()
	case "price", "price_usd":
		if m.Venue == VenuePolymarket {
			return buildCondition(CondSpec{Venue: cs.Venue, Market: cs.Market, Outcome: cs.Outcome, Signal: "probability", Op: cs.Op, Threshold: cs.Threshold}, m)
		}
		cond.Signal, cond.Threshold = SigPriceUSD, cs.Threshold
		cond.Trigger, err = trig()
	case "before_close":
		if m.Venue != VenuePolymarket {
			return cond, fmt.Errorf("before_close needs a Polymarket market")
		}
		if cs.SecondsBeforeClose <= 0 {
			return cond, fmt.Errorf("seconds_before_close must be > 0")
		}
		cond.Signal, cond.Trigger = SigTime, "CROSS_ABOVE"
		cond.Timing = &Timing{Mode: "BEFORE_CLOSE", SecondsBeforeClose: cs.SecondsBeforeClose}
	case "at_time", "absolute_time", "time":
		t, perr := time.Parse(time.RFC3339, cs.At)
		if perr != nil {
			return cond, fmt.Errorf("at must be RFC3339: %v", perr)
		}
		cond.Signal, cond.Trigger = SigTime, "CROSS_ABOVE"
		cond.Timing = &Timing{Mode: "ABSOLUTE_TIME", AbsoluteTimeISO: t.UTC().Format(time.RFC3339)}
	case "resolved", "resolution":
		if m.Venue != VenuePolymarket {
			return cond, fmt.Errorf("resolved triggers are Polymarket-only")
		}
		cond.Signal, cond.Trigger = SigResolution, "CROSS_ABOVE"
	case "roi_pct", "roi":
		// ROI is signed, so the sign picks the direction: +25 takes profit,
		// -15 stops out. An explicit op that disagrees is a mistake.
		cond.Signal = SigROI
		if cs.Threshold == 0 {
			return cond, fmt.Errorf("roi_pct threshold must be non-zero: +25 is a take-profit, -15 a stop")
		}
		if cs.Threshold > 0 {
			cond.Trigger = "CROSS_ABOVE"
		} else {
			cond.Trigger = "CROSS_BELOW"
		}
		if cs.Op != "" {
			if want, ok := map[string]string{"above": "CROSS_ABOVE", ">": "CROSS_ABOVE", "gt": "CROSS_ABOVE",
				"cross_above": "CROSS_ABOVE", "below": "CROSS_BELOW", "<": "CROSS_BELOW", "lt": "CROSS_BELOW",
				"cross_below": "CROSS_BELOW"}[strings.ToLower(cs.Op)]; ok && want != cond.Trigger {
				return cond, fmt.Errorf("roi_pct %g crosses %s; the op must match the threshold's sign", cs.Threshold, cond.Trigger)
			}
		}
		cond.Threshold = cs.Threshold
	default:
		return cond, fmt.Errorf("unknown signal %q (probability|price|before_close|at_time|resolved|roi_pct)", cs.Signal)
	}
	return cond, err
}

// leg emits a leg at `level` with `alloc`% of the capital reaching it and
// returns the node placed in the parent group: the BUY, or for an entry
// ladder the HOLD that carries the not-yet-deployed capital.
func (c *compiler) leg(l LegSpec, level int, alloc float64) (string, error) {
	m, err := c.resolve(l.Venue, l.Market, l.Outcome)
	if err != nil {
		return "", err
	}
	if m.Venue != VenueHyperliquid && l.Leverage > 1 {
		return "", fmt.Errorf("leverage is only supported on Hyperliquid perps")
	}
	if len(l.EntryTiers) == 0 {
		if l.LimitPrice <= 0 {
			return c.position(l, m, level, alloc, 0)
		}
		buy, err := c.position(l, m, level, alloc, l.LimitPrice)
		if err != nil {
			return "", err
		}
		// The order rests at the price the author named; the BUY under it is
		// what the venue executes when the order fills, so the condition is
		// the entry rather than a filter in front of it.
		cond, err := c.limitCondition(m, l, l.LimitPrice, level)
		if err != nil {
			return "", err
		}
		// Condition, group and the BUY under it share one level: the product
		// checks that all three agree.
		c.group(cond, level, []string{buy})
		return cond, nil
	}
	total := 0.0
	for _, t := range l.EntryTiers {
		if t.Pct <= 0 {
			return "", fmt.Errorf("entry_tiers pct must be > 0")
		}
		total += t.Pct
	}
	hold := c.action(ActHold, level, alloc, Target{})
	holder, lvl, remaining := hold, level+1, 100.0
	for i, tier := range l.EntryTiers {
		cond, err := c.condition(CondSpec{Venue: m.Venue, Market: l.Market, Outcome: l.Outcome, Signal: priceSignal(m), Op: tier.Op, Threshold: tier.Threshold}, lvl)
		if err != nil {
			return "", fmt.Errorf("entry_tiers[%d]: %w", i, err)
		}
		c.edge(holder, cond)
		pctOfLeg := tier.Pct / total * 100
		if i == len(l.EntryTiers)-1 {
			buy, err := c.position(l, m, lvl, 100, tier.Threshold)
			if err != nil {
				return "", err
			}
			c.group(cond, lvl, []string{buy})
			break
		}
		share := pctOfLeg / remaining * 100
		buy, err := c.position(l, m, lvl, share, tier.Threshold)
		if err != nil {
			return "", err
		}
		next := c.action(ActHold, lvl, 100-share, Target{})
		c.group(cond, lvl, []string{buy, next})
		holder, lvl, remaining = next, lvl+1, remaining-pctOfLeg
	}
	return hold, nil
}

func priceSignal(m *ResolvedMarket) string {
	if m.Venue == VenuePolymarket {
		return "probability"
	}
	return "price"
}

// position emits a BUY and its exit ladder; returns the BUY id. refPrice is
// the price the BUY is expected to fill at when that differs from today's
// quote (an entry tier's own trigger), and 0 means use the quote.
func (c *compiler) position(l LegSpec, m *ResolvedMarket, level int, alloc, refPrice float64) (string, error) {
	px := m.Price
	if refPrice > 0 {
		// The tier buys at its trigger, not at today's mid. Recording that in
		// the market ref also lets the pre-flight judge the take-profit's
		// headroom at the price the position will actually pay.
		px = refPrice
	}
	t := Target{Venue: m.Venue, Market: &MarketRef{MarketID: m.MarketID, OutcomeToken: m.Outcome, TokenID: m.TokenID, CurrentPrice: px}}
	if m.Venue == VenueHyperliquid {
		t.Leverage = max(l.Leverage, 1)
		if m.MaxLeverage > 0 && t.Leverage > m.MaxLeverage {
			t.Leverage = m.MaxLeverage
		}
	}
	buy := c.action(ActBuy, level, alloc, t)
	c.Labels[buy] = m.Label

	short := strings.EqualFold(m.Outcome, "SHORT")
	tpOp, slOp := "above", "below"
	if short {
		tpOp, slOp = "below", "above"
	}
	exitCond := func(e ExitSpec, defOp string, lvl int) (string, error) {
		if e.ROIPct != 0 {
			// A signed percent of the position's cost; buildCondition derives
			// the crossing direction from the sign.
			return c.condition(CondSpec{Venue: m.Venue, Market: l.Market, Outcome: l.Outcome,
				Signal: "roi_pct", Threshold: e.ROIPct}, lvl)
		}
		op := e.Op
		if op == "" {
			op = defOp
		}
		th := e.Threshold
		if th == 0 {
			if m.Venue != VenuePolymarket || m.Price <= 0 {
				return "", fmt.Errorf("threshold is required for %s exits", m.Venue)
			}
			th = floorThreshold(m.Price, op == "above")
		}
		return c.condition(CondSpec{Venue: m.Venue, Market: l.Market, Outcome: l.Outcome, Signal: priceSignal(m), Op: op, Threshold: th}, lvl)
	}
	// A leg that names no take-profit and is not meant to be carried to
	// settlement gets one: the eth-1900 run reached +154% MFE and gave all of
	// it back because resolution was its only exit. The level is the same
	// DefaultROIPct the pre-flight checks for, so a compiled graph always
	// passes that gate (and a graph with no honest level omits it instead).
	if len(l.TakeProfits) == 0 && !l.HoldToResolution {
		if roiPct, ok := DefaultROIPct(m.Venue, px); ok {
			cond := Condition{
				Watch:     Watch{Venue: m.Venue, MarketID: m.MarketID, OutcomeToken: m.Outcome, TokenID: m.TokenID},
				Signal:    SigROI,
				Trigger:   "CROSS_ABOVE",
				Threshold: roiPct,
			}
			cid := c.rawCondition(level+1, cond, "")
			c.edge(buy, cid)
			c.group(cid, level+1, []string{c.action(ActToWallet, level+1, 100, Target{})})
		}
	}
	// A Polymarket stop with no explicit threshold is not a stop. The old
	// p/2 floor rule manufactured a level inside the noise band on a volatile
	// contract; callers that really want it must say so with AutoFloor.
	stop := l.StopLoss
	if stop != nil && stop.Threshold == 0 && stop.ROIPct == 0 && m.Venue == VenuePolymarket && !stop.AutoFloor {
		stop = nil
	}
	others := stop != nil || l.TimeExit != nil || len(l.ExitWhen) > 0

	// Stage k: siblings [TP_k, SL, time exit, exit_when…] hang off `holder`
	// (the BUY or the HOLD carrying the remaining position).
	holder, lvl := buy, level+1
	tps := l.TakeProfits
	for stage := 0; ; stage++ {
		var tp *ExitSpec
		if stage < len(tps) {
			tp = &tps[stage]
		}
		if tp == nil && !others {
			break
		}
		var nextHolder string
		if tp != nil {
			cond, err := exitCond(*tp, tpOp, lvl)
			if err != nil {
				return "", fmt.Errorf("take_profits[%d]: %w", stage, err)
			}
			c.edge(holder, cond)
			closePct := tp.ClosePct
			if closePct <= 0 || closePct > 100 {
				closePct = 100
			}
			if closePct >= 100 {
				c.group(cond, lvl, []string{c.action(ActToWallet, lvl, 100, Target{})})
			} else {
				exit := c.action(ActToWallet, lvl, closePct, Target{})
				hold := c.action(ActHold, lvl, 100-closePct, Target{})
				c.group(cond, lvl, []string{exit, hold})
				// After the last tier the remainder keeps the SL / other exits,
				// or rides to the end of the strategy when there are none.
				if stage < len(tps)-1 || others {
					nextHolder = hold
				}
			}
		}
		if stop != nil {
			cond, err := exitCond(*stop, slOp, lvl)
			if err != nil {
				return "", fmt.Errorf("stop_loss: %w", err)
			}
			c.edge(holder, cond)
			c.group(cond, lvl, []string{c.action(ActToWallet, lvl, 100, Target{})})
		}
		extra := append([]CondSpec(nil), l.ExitWhen...)
		if l.TimeExit != nil {
			extra = append(extra, *l.TimeExit)
		}
		for i, ce := range extra {
			if ce.Venue == "" {
				ce.Venue, ce.Market, ce.Outcome = m.Venue, l.Market, l.Outcome
			}
			cond, err := c.condition(ce, lvl)
			if err != nil {
				return "", fmt.Errorf("exit_when[%d]: %w", i, err)
			}
			c.edge(holder, cond)
			c.group(cond, lvl, []string{c.action(ActToWallet, lvl, 100, Target{})})
		}
		if nextHolder == "" {
			break
		}
		holder, lvl = nextHolder, lvl+1
	}
	return buy, nil
}

// floorThreshold is Miramarket's meaningfulProbabilityFloor. A stop reaches
// it only through ExitSpec.AutoFloor; take-profits still use it for a zero
// threshold.
func floorThreshold(p float64, above bool) float64 {
	raw := p / 2
	if above {
		raw = (p + 1) / 2
	}
	raw = min(max(raw, 0.03), 0.97)
	return float64(int(raw*1000+0.5)) / 1000
}

// DefaultROIPct is the take-profit the compiler injects when a leg names none:
// +20% of the position's cost on perps and tokenized stocks, +25% on
// Polymarket, clamped so it stays reachable before the $1 payout.
//
// A Polymarket share bought at p can only rise 1/p−1 before it is worth $1, so
// a +25% target is fiction above p≈0.8. The clamp keeps 35% of that headroom
// for the exit's own spread and fee. When the clamped level drops below 12%
// (entry ≳ 0.84, i.e. less than 12% of room to $1) there is no honest
// take-profit: ok is false and the caller omits it, because a level that
// cannot fire is not a take-profit and a second condition would only make the
// pre-flight price a two-sided taker exit.
func DefaultROIPct(venue string, price float64) (float64, bool) {
	const (
		perpPct  = 20.0
		polyPct  = 25.0
		minPct   = 12.0
		headroom = 0.65
	)
	if venue != VenuePolymarket {
		return perpPct, true
	}
	if price <= 0 {
		return polyPct, true
	}
	if price >= 1 {
		return 0, false
	}
	pct := math.Round(math.Min(polyPct, headroom*(1/price-1)*100)*100) / 100
	if pct < minPct {
		return 0, false
	}
	return pct, true
}
