package strategy

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/venues/basestocks"
)

// perpIDRe matches hl:<COIN> on the main dex and hl:<dex>:<COIN> on a
// builder-deployed (HIP-3) dex, as Miramarket's ids.ts does.
var perpIDRe = regexp.MustCompile(`^hl:(?:[A-Za-z0-9]{1,8}:)?[A-Za-z0-9]{1,16}$`)

var executableActions = map[string]bool{ActBuy: true, ActSell: true, ActHold: true, ActToWallet: true}
var executableVenues = map[string]bool{VenuePolymarket: true, VenueBaseStocks: true, VenueHyperliquid: true}

type Report struct {
	Valid    bool     `json:"valid"`
	Errors   []string `json:"errors"`
	Warnings []string `json:"warnings"`
}

// Parse decodes raw JSON with the same shape guard Miramarket applies.
func Parse(raw []byte) (*Strategy, error) {
	var shape map[string]json.RawMessage
	if err := json.Unmarshal(raw, &shape); err != nil {
		return nil, fmt.Errorf("strategy shape: expected a JSON object: %w", err)
	}
	for _, k := range []string{"nodes", "edges", "decision_groups"} {
		v, ok := shape[k]
		if !ok || len(v) == 0 || v[0] != '[' {
			return nil, fmt.Errorf("strategy shape: %s must be an array", k)
		}
	}
	var s Strategy
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("strategy shape: %w", err)
	}
	return &s, nil
}

func stockByAddress(addr string) (basestocks.Token, bool) {
	for _, t := range basestocks.Catalog {
		if strings.EqualFold(t.Address, addr) {
			return t, true
		}
	}
	return basestocks.Token{}, false
}

// Validate applies Miramarket's validateConditionalActionStrategy rules
// (errors) and extra runtime-behaviour lint (warnings / errors for known
// footguns that the server accepts but executes wrongly).
func Validate(s *Strategy) Report {
	var errs, warns []string
	e := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }
	w := func(f string, a ...any) { warns = append(warns, fmt.Sprintf(f, a...)) }

	if strings.TrimSpace(s.Version) == "" {
		e("version must be a non-empty string.")
	}
	if strings.TrimSpace(s.StrategyID) == "" {
		e("strategy_id must be a non-empty string.")
	}
	if !(s.PrincipalUSD > 0) || math.IsInf(s.PrincipalUSD, 0) {
		e("initial_principal_usd must be > 0.")
	}
	if len(s.Nodes) > 0 && len(s.Roots()) == 0 {
		e("root_node_id (or root_node_ids) must name at least one starting node when nodes are present.")
	}
	if len(s.RootNodeIDs) > 0 && strings.TrimSpace(s.RootNodeID) != "" {
		e("Set root_node_id or root_node_ids, not both.")
	}
	if len(s.Nodes) > 500 {
		e("strategy has %d nodes; Miramarket imports at most 500.", len(s.Nodes))
	}
	nodes := map[string]*Node{}
	for i := range s.Nodes {
		n := &s.Nodes[i]
		if _, dup := nodes[n.NodeID]; dup {
			e("Duplicate node_id: %s.", n.NodeID)
		}
		nodes[n.NodeID] = n
	}
	seenEdge := map[string]bool{}
	for _, ed := range s.Edges {
		if ed.EdgeID == "" {
			continue
		}
		if seenEdge[ed.EdgeID] {
			e("Duplicate edge_id: %s.", ed.EdgeID)
		}
		seenEdge[ed.EdgeID] = true
	}

	for i := range s.Nodes {
		n := &s.Nodes[i]
		if n.Level < 0 {
			e("Node %s has invalid level %d.", n.NodeID, n.Level)
		}
		switch n.Type {
		case "CONDITION":
			if n.Condition == nil {
				e("Condition %s is missing its condition spec.", n.NodeID)
				continue
			}
			validateConjunct(n.NodeID, n.Condition, "base condition", e, w)
			if v := n.Condition.Watch.Venue; v != "" && !executableVenues[v] {
				e("Condition %s uses venue %q which is not supported by the server. Supported: POLYMARKET, BASE_STOCKS, HYPERLIQUID.", n.NodeID, v)
			}
			seen := map[string]bool{conjKey(n.Condition): true}
			for j := range n.Condition.Conjuncts {
				c := &n.Condition.Conjuncts[j]
				validateConjunct(n.NodeID, c, fmt.Sprintf("AND clause #%d", j+1), e, w)
				if k := conjKey(c); seen[k] {
					e("Condition %s has duplicate AND clause #%d.", n.NodeID, j+1)
				} else {
					seen[k] = true
				}
			}
			if len(n.Condition.Conjuncts) > 0 {
				w("Condition %s has AND clauses (conjuncts); Miramarket validates them but drops them at import, so only the base condition is enforced at runtime.", n.NodeID)
			}
			if n.Condition.Stabilizer != nil {
				w("Condition %s sets stabilizers; they are dropped at import (no hysteresis/cooldown at runtime).", n.NodeID)
			}
		case NodeGate:
			if n.Gate == nil {
				e("Gate %s is missing its gate spec.", n.NodeID)
				continue
			}
			op := strings.ToUpper(n.Gate.Op)
			if op != "AND" && op != "OR" {
				e("Gate %s has op %q (expected AND or OR).", n.NodeID, n.Gate.Op)
			}
			mode := strings.ToUpper(n.Gate.Mode)
			if mode == "" {
				mode = "STATE"
			}
			if mode != "STATE" && mode != "LATCHED" {
				e("Gate %s has mode %q (expected STATE or LATCHED).", n.NodeID, n.Gate.Mode)
			}
			if mode == "LATCHED" && op == "OR" {
				e("Gate %s is an OR with mode LATCHED; an OR needs STATE (it fires on the first leg and never looks again).", n.NodeID)
			}
			if len(n.Gate.Inputs) == 0 {
				e("Gate %s names no inputs.", n.NodeID)
			}
			for _, in := range n.Gate.Inputs {
				src := nodes[in]
				if src == nil {
					e("Gate %s input %q is not a node in this strategy.", n.NodeID, in)
					continue
				}
				if src.Type != "CONDITION" {
					e("Gate %s input %q is a %s; a gate joins conditions.", n.NodeID, in, src.Type)
				}
			}
		case "ACTION", "MARKET":
			if n.Action == nil {
				e("Action %s is missing its action spec.", n.NodeID)
				continue
			}
			validateAction(n, e, w)
		default:
			e("Node %s has unknown type %q (expected CONDITION, ACTION or GATE).", n.NodeID, n.Type)
		}
	}

	for _, ed := range s.Edges {
		from, to := nodes[ed.FromNodeID], nodes[ed.ToNodeID]
		if from == nil || to == nil {
			e("Edge %s references missing node(s).", ed.EdgeID)
			continue
		}
		if from.Type != "ACTION" || to.Type != "CONDITION" {
			e("Edge %s must be ACTION -> CONDITION.", ed.EdgeID)
		}
		if to.Level != from.Level+1 {
			e("Edge %s violates level increment rule (%s L%d -> %s L%d).", ed.EdgeID, from.NodeID, from.Level, to.NodeID, to.Level)
		}
	}

	// ROI_PCT is priced from the fill of the BUY it is chained under. A graph
	// with no BUY above it has nothing to measure, so reject it rather than
	// accepting a condition the runtime would arm against an absent position.
	// The parent map follows the runtime's two edge kinds: ACTION -next->
	// CONDITION (edges) and CONDITION -met-> ACTION (decision groups), so a
	// BUY → COND → HOLD → COND(ROI_PCT) ladder is understood.
	parents := map[string][]string{}
	for _, ed := range s.Edges {
		parents[ed.ToNodeID] = append(parents[ed.ToNodeID], ed.FromNodeID)
	}
	for _, g := range s.DecisionGroups {
		for _, aid := range g.ActionNodeIDs {
			parents[aid] = append(parents[aid], g.ConditionNodeID)
		}
	}
	for i := range s.Nodes {
		n := &s.Nodes[i]
		if n.Type != "CONDITION" || n.Condition == nil || !usesROI(n.Condition) {
			continue
		}
		buy := buyAbove(n.NodeID, nodes, parents)
		if buy == nil {
			e("Condition %s uses ROI_PCT but has no BUY above it: ROI_PCT is priced from the fill (cost + entry fee) of the BUY it is chained under. Move it under the BUY/position it measures, or use an absolute IMPLIED_PROBABILITY/PRICE_USD threshold.", n.NodeID)
			continue
		}
		// ROI_PCT measures the position that BUY opened, so it has to watch
		// the same token: a percent of a different market's cost is meaningless.
		if m := buy.Action.Target.Market; m != nil && m.TokenID != "" {
			conds := append([]*Condition{n.Condition}, condPtrs(n.Condition.Conjuncts)...)
			for _, c := range conds {
				if c.Signal == SigROI && c.Watch.TokenID != "" && c.Watch.TokenID != m.TokenID {
					e("Condition %s ROI_PCT watches token %q but the BUY above it buys %q: ROI_PCT must watch the position's own market.", n.NodeID, c.Watch.TokenID, m.TokenID)
				}
			}
		}
	}

	groupCount := map[string]int{}
	for i := range s.DecisionGroups {
		g := &s.DecisionGroups[i]
		validateGroup(g, nodes, e)
		groupCount[g.ConditionNodeID]++
		if len(g.PriorityOrder) > 0 {
			set := map[string]bool{}
			for _, a := range g.ActionNodeIDs {
				set[a] = true
			}
			for _, r := range g.PriorityOrder {
				if !set[r] {
					e("Decision group %s priority_order references unknown action node %q.", g.GroupID, r)
				}
			}
		}
	}
	hasCond := false
	gateInput := map[string]bool{}
	for _, n := range s.Nodes {
		if n.Type == NodeGate && n.Gate != nil {
			for _, in := range n.Gate.Inputs {
				gateInput[in] = true
			}
		}
	}
	for _, n := range s.Nodes {
		if n.Type != "CONDITION" {
			continue
		}
		hasCond = true
		if gateInput[n.NodeID] {
			continue // a gate's leg joins through the gate, not a group
		}
		switch c := groupCount[n.NodeID]; {
		case c == 0:
			e("Condition %s is not in any decision group (it would have no actions).", n.NodeID)
		case c > 1:
			e("Condition %s appears in %d decision groups; expected one.", n.NodeID, c)
		}
	}
	if hasCond && len(s.DecisionGroups) == 0 {
		e("Strategy has CONDITION nodes but no decision_groups.")
	}

	topology(s, nodes, e)
	lintRuntime(s, nodes, w, e)

	if errs == nil {
		errs = []string{}
	}
	if warns == nil {
		warns = []string{}
	}
	return Report{Valid: len(errs) == 0, Errors: errs, Warnings: warns}
}

func conjKey(c *Condition) string {
	tv := ""
	if c.Timing != nil {
		tv = c.Timing.Mode + fmt.Sprint(c.Timing.SecondsBeforeClose) + c.Timing.AbsoluteTimeISO
	}
	return strings.Join([]string{c.Signal, c.Trigger, fmt.Sprint(c.Threshold), c.Watch.MarketID, c.Watch.OutcomeToken, tv}, "|")
}

func validateConjunct(id string, c *Condition, label string, e, w func(string, ...any)) {
	isTime := c.Signal == SigTime || c.Signal == SigResolution
	switch c.Signal {
	case SigProbability, SigPriceUSD, SigTime, SigResolution, SigROI, SigLimit:
	case SigPNL:
		e("Condition %s %s uses %s: Miramarket stores it but the runtime never reads it. Use ROI_PCT (signed percent under the BUY it measures), an absolute IMPLIED_PROBABILITY (0-1) or PRICE_USD threshold instead.", id, label, c.Signal)
	default:
		e("Condition %s %s has unknown signal %q.", id, label, c.Signal)
	}
	if !isTime && c.Trigger != "CROSS_ABOVE" && c.Trigger != "CROSS_BELOW" {
		e("Condition %s %s trigger must be CROSS_ABOVE or CROSS_BELOW.", id, label)
	}
	if c.Signal == SigTime {
		switch {
		case c.Timing == nil:
			e("Condition %s %s TIME signal requires timing.", id, label)
		case c.Timing.Mode == "BEFORE_CLOSE":
			if c.Timing.SecondsBeforeClose <= 0 {
				e("Condition %s %s TIME BEFORE_CLOSE requires seconds_before_close > 0.", id, label)
			}
			if c.Watch.Venue != VenuePolymarket {
				e("Condition %s %s BEFORE_CLOSE timing needs a POLYMARKET watch (close time comes from Gamma).", id, label)
			}
		case c.Timing.Mode == "ABSOLUTE_TIME":
			t, err := time.Parse(time.RFC3339, c.Timing.AbsoluteTimeISO)
			if c.Timing.AbsoluteTimeISO == "" {
				e("Condition %s %s TIME ABSOLUTE_TIME requires absolute_trigger_time_iso.", id, label)
			} else if err != nil || !t.After(time.Now()) {
				e("Condition %s %s TIME ABSOLUTE_TIME absolute_trigger_time_iso must be a future RFC3339 time.", id, label)
			}
		default:
			e("Condition %s %s timing.mode must be BEFORE_CLOSE or ABSOLUTE_TIME.", id, label)
		}
	} else if c.Timing != nil {
		e("Condition %s %s timing is only valid for TIME conditions.", id, label)
	}
	if !isTime && strings.TrimSpace(c.Watch.TokenID) == "" {
		e("Condition %s %s price signal requires watch.token_id.", id, label)
	}
	v := c.Watch.Venue
	isStock, isPerp := v == VenueBaseStocks, v == VenueHyperliquid
	// A perp can rest a limit order on Hyperliquid's own book; a tokenized
	// stock has no resting order at all, so only PRICE_USD (or ROI_PCT on a
	// position) is open to it.
	if isStock && !isTime && c.Signal != SigPriceUSD && c.Signal != SigROI {
		e("Condition %s %s watches %s with %s; a tokenized stock only supports PRICE_USD.", id, label, v, c.Signal)
	} else if isPerp && !isTime && c.Signal != SigPriceUSD && c.Signal != SigROI && c.Signal != SigLimit {
		e("Condition %s %s watches %s with %s; a perp supports PRICE_USD, ROI_PCT and LIMIT_PRICE.", id, label, v, c.Signal)
	} else if !(isStock || isPerp) && c.Signal == SigPriceUSD {
		e("Condition %s %s uses PRICE_USD on %s; PRICE_USD is only for BASE_STOCKS and HYPERLIQUID.", id, label, v)
	}
	if c.Signal == SigPriceUSD && !(c.Threshold > 0) {
		e("Condition %s %s PRICE_USD threshold must be a positive dollar amount.", id, label)
	}
	if c.Signal == SigLimit {
		if v == VenuePolymarket && (c.Threshold <= 0 || c.Threshold >= 1) {
			e("Condition %s %s LIMIT_PRICE on Polymarket is a fraction of a dollar, strictly between 0 and 1 (got %g).", id, label, c.Threshold)
		}
		if v == VenueHyperliquid && !(c.Threshold > 0) {
			e("Condition %s %s LIMIT_PRICE on a perp is dollars per coin and must be positive (got %g).", id, label, c.Threshold)
		}
	}
	if c.Signal == SigProbability && (c.Threshold <= 0 || c.Threshold >= 1) {
		e("Condition %s %s IMPLIED_PROBABILITY threshold must be strictly between 0 and 1 (got %g).", id, label, c.Threshold)
	}
	if c.Signal == SigROI {
		// A signed percent: +20 takes 20% profit, -15 is a 15% stop. Zero is
		// not an exit; it would fire immediately in either direction, and a
		// trigger that crosses the wrong way can never fire at all — both are
		// rejections, not warnings, because a graph that carries one looks
		// protected and is not.
		if c.Threshold == 0 {
			e("Condition %s %s ROI_PCT threshold is 0%%; it fires as soon as the position is marked, so it is not a usable take-profit or stop.", id, label)
		} else if c.Trigger == "CROSS_ABOVE" && c.Threshold < 0 || c.Trigger == "CROSS_BELOW" && c.Threshold > 0 {
			e("Condition %s %s ROI_PCT is signed: a positive threshold is a take-profit (CROSS_ABOVE) and a negative one a stop (CROSS_BELOW); this trigger/threshold combination crosses the wrong way, so it would fire at once or never at all.", id, label)
		}
	}
	if isStock && c.Watch.TokenID != "" {
		if _, ok := stockByAddress(c.Watch.TokenID); !ok {
			e("Condition %s %s watches unknown tokenized stock %s (not in the Base B20 registry).", id, label, c.Watch.TokenID)
		}
	}
	if isPerp {
		if c.Watch.MarketID != "" && !perpIDRe.MatchString(c.Watch.MarketID) {
			e("Condition %s %s market_id %q must look like hl:<COIN> or hl:<dex>:<COIN>.", id, label, c.Watch.MarketID)
		}
		if c.Watch.TokenID != "" && !perpIDRe.MatchString(c.Watch.TokenID) {
			e("Condition %s %s token_id %q must look like hl:<COIN> or hl:<dex>:<COIN>.", id, label, c.Watch.TokenID)
		}
		if o := strings.ToUpper(c.Watch.OutcomeToken); o != "" && o != "LONG" && o != "SHORT" {
			e("Condition %s %s perp outcome_token must be LONG or SHORT.", id, label)
		}
	}
	if (isStock || isPerp) && c.Signal == SigResolution {
		e("Condition %s %s uses TIME_TO_RESOLUTION_SECONDS on a %s market, which never resolves.", id, label, v)
	}
	if c.Watch.Venue == VenuePolymarket && c.Watch.MarketID != "" && !isDigits(c.Watch.MarketID) {
		w("Condition %s %s Polymarket market_id %q is not a Gamma numeric id; resolution and BEFORE_CLOSE lookups use Gamma /markets/{id}.", id, label, c.Watch.MarketID)
	}
}

func validateAction(n *Node, e, w func(string, ...any)) {
	a := n.Action
	if !executableActions[a.ActionType] {
		e("Action %s has action_type %q which is not executable on the server. Supported: BUY_MARKET_OUTCOME, SELL_MARKET_OUTCOME, HOLD, MOVE_TO_WALLET.", n.NodeID, a.ActionType)
	}
	v := a.Target.Venue
	if v != "" && !executableVenues[v] {
		e("Action %s uses venue %q which is not supported. Supported: POLYMARKET, BASE_STOCKS, HYPERLIQUID.", n.NodeID, v)
	}
	needsToken := a.ActionType == ActBuy || a.ActionType == ActSell || (a.ActionType == ActHold && a.Target.Market != nil)
	if needsToken && (a.Target.Market == nil || strings.TrimSpace(a.Target.Market.TokenID) == "") {
		e("Action %s requires target.market.token_id.", n.NodeID)
	}
	if (a.ActionType == ActBuy || a.ActionType == ActSell) && v == "" {
		e("Action %s needs target.venue.", n.NodeID)
	}
	m := a.Target.Market
	if v == VenueHyperliquid && m != nil {
		if m.MarketID != "" && !perpIDRe.MatchString(m.MarketID) {
			e("Action %s market_id %q must look like hl:<COIN> or hl:<dex>:<COIN>.", n.NodeID, m.MarketID)
		}
		if m.TokenID != "" && !perpIDRe.MatchString(m.TokenID) {
			e("Action %s token_id %q must look like hl:<COIN> or hl:<dex>:<COIN>.", n.NodeID, m.TokenID)
		}
		if o := strings.ToUpper(m.OutcomeToken); o != "LONG" && o != "SHORT" {
			e("Action %s perp outcome_token must be LONG or SHORT.", n.NodeID)
		}
	}
	if v == VenueBaseStocks && m != nil {
		t, ok := stockByAddress(m.TokenID)
		switch {
		case !ok:
			e("Action %s targets unknown tokenized stock %s.", n.NodeID, m.TokenID)
		case t.Pool == "" && a.ActionType == ActBuy:
			e("Action %s buys %s, which has no Aerodrome pool and is not tradable on Miramarket.", n.NodeID, t.Symbol)
		}
		if !strings.EqualFold(m.OutcomeToken, "LONG") {
			e("Action %s stock outcome_token must be LONG.", n.NodeID)
		}
	}
	if v == VenuePolymarket && m != nil && m.MarketID != "" && !isDigits(m.MarketID) {
		w("Action %s Polymarket market_id %q is not a Gamma numeric id.", n.NodeID, m.MarketID)
	}
	if a.Target.Leverage != 0 {
		if v != VenueHyperliquid {
			e("Action %s sets leverage, which only a HYPERLIQUID target accepts.", n.NodeID)
		} else if a.Target.Leverage < 1 || a.Target.Leverage > 50 {
			e("Action %s has leverage %d; it must be an integer from 1 to 50.", n.NodeID, a.Target.Leverage)
		}
	}
	if a.AllocationPct != nil && (*a.AllocationPct < 0 || *a.AllocationPct > 100) {
		e("Action %s allocation_pct must be within 0..100.", n.NodeID)
	}
	if a.RiskGuards != nil {
		// Not a warning: an author who writes risk_guards believes the position
		// has a stop. It is dropped at import, so the strategy trades naked.
		// Reject it and say what to write instead.
		e("Action %s sets risk_guards, which Miramarket drops at import, so the position would trade without a stop. Author a CONDITION node (trigger CROSS_ABOVE/CROSS_BELOW) on the same market and an action that moves the position to the wallet instead.", n.NodeID)
	}
}

func validateGroup(g *DecisionGroup, nodes map[string]*Node, e func(string, ...any)) {
	c := nodes[g.ConditionNodeID]
	if c == nil {
		e("Decision group %s condition node is missing.", g.GroupID)
		return
	}
	if c.Type != "CONDITION" && c.Type != NodeGate {
		e("Decision group %s condition node is not CONDITION or GATE.", g.GroupID)
	}
	if c.Level != g.Level {
		e("Decision group %s level mismatches condition level.", g.GroupID)
	}
	if g.Mode != "SINGLE" && g.Mode != "SPLIT_100" {
		e("Decision group %s mode must be SINGLE or SPLIT_100.", g.GroupID)
	}
	if len(g.ActionNodeIDs) == 0 {
		e("Decision group %s has no actions.", g.GroupID)
		return
	}
	total := 0.0
	for _, id := range g.ActionNodeIDs {
		a := nodes[id]
		if a == nil {
			e("Decision group %s action node %s is missing.", g.GroupID, id)
			continue
		}
		if a.Type != "ACTION" && a.Type != "MARKET" {
			e("Decision group %s includes non-ACTION node %s.", g.GroupID, id)
		}
		if a.Level != g.Level {
			e("Decision group %s action node %s has wrong level.", g.GroupID, id)
		}
		if g.Mode == "SPLIT_100" {
			if a.Action == nil || a.Action.AllocationPct == nil {
				e("Decision group %s requires allocation_pct on %s.", g.GroupID, id)
			} else {
				total += *a.Action.AllocationPct
			}
		}
		if g.Mode == "SINGLE" && len(g.ActionNodeIDs) == 1 && a.Action != nil && a.Action.AllocationPct != nil && math.Abs(*a.Action.AllocationPct-100) > 1e-6 {
			e("Decision group %s is SINGLE mode but %s has allocation_pct %g, not 100.", g.GroupID, id, *a.Action.AllocationPct)
		}
	}
	if g.Mode == "SINGLE" && len(g.ActionNodeIDs) > 1 {
		e("Decision group %s is SINGLE mode with %d actions; use SPLIT_100 to run several actions.", g.GroupID, len(g.ActionNodeIDs))
	}
	if g.Mode == "SPLIT_100" && math.Abs(total-100) > 1e-6 {
		e("Decision group %s split allocation is %g, expected 100.", g.GroupID, total)
	}
}

// adjacency follows the runtime semantics: ACTION -next-> CONDITION (edges),
// CONDITION -met-> ACTION (decision groups).
func adjacency(s *Strategy) map[string][]string {
	adj := map[string][]string{}
	for _, n := range s.Nodes {
		adj[n.NodeID] = nil
	}
	for _, ed := range s.Edges {
		adj[ed.FromNodeID] = append(adj[ed.FromNodeID], ed.ToNodeID)
	}
	for _, g := range s.DecisionGroups {
		adj[g.ConditionNodeID] = append(adj[g.ConditionNodeID], g.ActionNodeIDs...)
	}
	// A gate reaches its legs: they are part of the same entry, not orphans.
	for _, n := range s.Nodes {
		if n.Type == NodeGate && n.Gate != nil {
			adj[n.NodeID] = append(adj[n.NodeID], n.Gate.Inputs...)
		}
	}
	return adj
}

func topology(s *Strategy, nodes map[string]*Node, e func(string, ...any)) {
	if len(s.Nodes) == 0 {
		e("Strategy has no nodes.")
		return
	}
	roots := s.Roots()
	if len(roots) == 0 {
		return
	}
	for _, root := range roots {
		if nodes[root] == nil {
			e("root %q does not exist.", root)
		}
	}
	adj := adjacency(s)
	isRoot := map[string]bool{}
	for _, root := range roots {
		isRoot[root] = true
	}
	for _, ed := range s.Edges {
		if isRoot[ed.ToNodeID] {
			e("Root node %s must not have incoming edges.", ed.ToNodeID)
		}
	}
	for _, g := range s.DecisionGroups {
		for _, a := range g.ActionNodeIDs {
			if isRoot[a] {
				e("Root node %s must not be an action of a decision group.", a)
			}
		}
	}
	seen := map[string]bool{}
	stack := append([]string(nil), roots...)
	for len(stack) > 0 {
		id := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[id] {
			continue
		}
		seen[id] = true
		stack = append(stack, adj[id]...)
	}
	var unreachable []string
	for _, n := range s.Nodes {
		if !seen[n.NodeID] {
			unreachable = append(unreachable, n.NodeID)
		}
	}
	if len(unreachable) > 0 {
		e("Nodes unreachable from root: %s.", strings.Join(unreachable, ", "))
	}
	// cycle check
	const (
		white = iota
		grey
		black
	)
	color := map[string]int{}
	var dfs func(string) bool
	dfs = func(id string) bool {
		color[id] = grey
		for _, nx := range adj[id] {
			if color[nx] == grey || (color[nx] == white && dfs(nx)) {
				return true
			}
		}
		color[id] = black
		return false
	}
	for id := range adj {
		if color[id] == white && dfs(id) {
			e("Graph contains a cycle.")
			return
		}
	}
}

// lintRuntime flags graphs the server accepts but that execute unexpectedly.
func lintRuntime(s *Strategy, nodes map[string]*Node, w, e func(string, ...any)) {
	inGroup := map[string]*DecisionGroup{}
	for i := range s.DecisionGroups {
		for _, a := range s.DecisionGroups[i].ActionNodeIDs {
			inGroup[a] = &s.DecisionGroups[i]
		}
	}
	for _, n := range s.Nodes {
		if n.Type != "ACTION" || n.Action == nil {
			continue
		}
		a := n.Action
		if a.AllocationPct == nil && n.NodeID != s.RootNodeID {
			e("Action %s has no allocation_pct; Miramarket computes $0 capital for it. Set allocation_pct (100 for a lone action).", n.NodeID)
		}
		if a.ActionType == ActBuy {
			for _, nx := range s.Next(n.NodeID) {
				if g := s.GroupFor(nx); g != nil {
					for _, ai := range g.ActionNodeIDs {
						if an := nodes[ai]; an != nil && an.Action != nil && an.Action.ActionType == ActBuy {
							w("Action %s (BUY) hands $0 to its next stage, so BUY %s after condition %s will have no capital. Chain new entries from a HOLD instead.", n.NodeID, ai, nx)
						}
					}
				}
			}
		}
		if a.ActionType == ActToWallet && len(s.Next(n.NodeID)) > 0 {
			w("Action %s (MOVE_TO_WALLET) has follow-up conditions; capital moved to the wallet is not re-deployed.", n.NodeID)
		}
		if a.ActionType == ActBuy && a.Target.Venue == VenueHyperliquid && a.Target.Leverage == 0 {
			w("Action %s opens a Hyperliquid position without leverage (defaults to 1x).", n.NodeID)
		}
	}
	// Positions without any exit are closed only when the strategy finishes.
	for _, n := range s.Nodes {
		if n.Type == "ACTION" && n.Action != nil && n.Action.ActionType == ActBuy && len(s.Next(n.NodeID)) == 0 {
			w("Action %s opens a position with no exit conditions; it is only closed/settled when the strategy finishes (Polymarket: at resolution).", n.NodeID)
		}
	}
	// Minimum order sizes (runtime skips undersized buys).
	for _, f := range EstimateCapital(s) {
		n := nodes[f.NodeID]
		if n == nil || n.Action == nil || n.Action.ActionType != ActBuy {
			continue
		}
		switch n.Action.Target.Venue {
		case VenuePolymarket:
			px := 0.0
			if n.Action.Target.Market != nil {
				px = n.Action.Target.Market.CurrentPrice
			}
			if f.CapitalUSD < 1 {
				w("BUY %s receives ~$%.2f; Polymarket buys under $1 are skipped.", n.NodeID, f.CapitalUSD)
			} else if px > 0 && f.CapitalUSD/px < 5 {
				w("BUY %s receives ~$%.2f at %.3f = %.1f shares; Polymarket requires at least 5 shares.", n.NodeID, f.CapitalUSD, px, f.CapitalUSD/px)
			}
		case VenueHyperliquid:
			lev := max(n.Action.Target.Leverage, 1)
			if f.CapitalUSD*float64(lev) < 10 {
				w("BUY %s notional ~$%.2f (margin $%.2f x %dx) is under Hyperliquid's $10 minimum.", n.NodeID, f.CapitalUSD*float64(lev), f.CapitalUSD, lev)
			}
		}
	}
}

// CapitalFlow is the static estimate of capital reaching an action.
type CapitalFlow struct {
	NodeID     string  `json:"node_id"`
	CapitalUSD float64 `json:"capital_usd"`
}

// EstimateCapital walks the graph assuming every condition fires, applying
// Miramarket's capital threading: a BUY forwards $0 but its position carries
// on; a BUY below it sells its share of that position to fund itself
// (autosell), a SELL turns its share into capital for the next stage, and
// HOLD passes capital through and re-slices the position.
func EstimateCapital(s *Strategy) []CapitalFlow {
	nodes := s.NodeMap()
	var out []CapitalFlow
	var visitAction func(id string, capital, pos float64, depth int)
	var visitCond func(id string, capital, pos float64, depth int)
	visitCond = func(id string, capital, pos float64, depth int) {
		g := s.GroupFor(id)
		if g == nil || depth > 64 {
			return
		}
		for _, aid := range g.ActionNodeIDs {
			an := nodes[aid]
			if an == nil || an.Action == nil {
				continue
			}
			share := an.Action.Alloc() / 100
			if g.Mode == "SINGLE" && an.Action.AllocationPct == nil {
				share = 0
			}
			visitAction(aid, capital*share, pos*share, depth+1)
		}
	}
	visitAction = func(id string, capital, pos float64, depth int) {
		n := nodes[id]
		if n == nil || n.Action == nil || depth > 64 {
			return
		}
		fwd, carry := capital, pos
		switch n.Action.ActionType {
		case ActBuy:
			if capital <= 0 && pos > 0 { // funded by selling the upstream slice
				capital = pos
			}
			fwd, carry = 0, capital
		case ActSell, ActToWallet:
			fwd, carry = capital+pos, 0
		}
		out = append(out, CapitalFlow{NodeID: id, CapitalUSD: capital})
		for _, c := range s.Next(id) {
			visitCond(c, fwd, carry, depth+1)
		}
	}
	root := nodes[s.RootNodeID]
	if root == nil {
		return nil
	}
	if root.Type == "ACTION" {
		visitAction(root.NodeID, s.PrincipalUSD, 0, 0)
	} else {
		visitCond(root.NodeID, s.PrincipalUSD, 0, 0)
	}
	return out
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// usesROI reports whether a condition (or one of its AND clauses) is ROI_PCT.
func usesROI(c *Condition) bool {
	if c.Signal == SigROI {
		return true
	}
	for i := range c.Conjuncts {
		if c.Conjuncts[i].Signal == SigROI {
			return true
		}
	}
	return false
}

func condPtrs(cs []Condition) []*Condition {
	out := make([]*Condition, len(cs))
	for i := range cs {
		out[i] = &cs[i]
	}
	return out
}

// buyAbove walks the incoming edges from a condition and returns the nearest
// BUY ancestor. That BUY's fill is what prices ROI_PCT.
//
// The walk stops at SELL_MARKET_OUTCOME / MOVE_TO_WALLET: below those the
// position has already been sold, so a BUY further up is not what the
// condition measures.
func buyAbove(id string, nodes map[string]*Node, parents map[string][]string) *Node {
	seen := map[string]bool{}
	stack := append([]string(nil), parents[id]...)
	for len(stack) > 0 {
		p := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[p] {
			continue
		}
		seen[p] = true
		n := nodes[p]
		if n == nil {
			continue
		}
		if n.Action != nil {
			switch n.Action.ActionType {
			case ActBuy:
				return n
			case ActSell, ActToWallet:
				continue
			}
		}
		stack = append(stack, parents[p]...)
	}
	return nil
}
