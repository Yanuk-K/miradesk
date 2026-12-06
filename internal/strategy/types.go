// Package strategy models Miramarket's ConditionalActionStrategy graph
// (packages/shared/src/strategy/conditionalActionTypes.ts), validates it with
// the same rules as the Miramarket server plus runtime-aware lint, compiles
// a compact authoring Spec into a graph, and describes graphs for humans.
package strategy

const Version = "1.1.0"

const (
	VenuePolymarket  = "POLYMARKET"
	VenueBaseStocks  = "BASE_STOCKS"
	VenueHyperliquid = "HYPERLIQUID"
)

const (
	SigProbability = "IMPLIED_PROBABILITY"
	SigPriceUSD    = "PRICE_USD"
	SigROI         = "ROI_PCT"
	SigPNL         = "PNL_USD"
	SigTime        = "TIME_SINCE_GROUP_SECONDS"
	SigResolution  = "TIME_TO_RESOLUTION_SECONDS"
	// SigLimit is not a price watch: the runtime places a resting order at
	// Threshold and the condition is met when that order fills.
	SigLimit = "LIMIT_PRICE"
)

const (
	ActBuy         = "BUY_MARKET_OUTCOME"
	ActSell        = "SELL_MARKET_OUTCOME"
	ActMoveToVault = "MOVE_TO_VAULT"
	ActToWallet    = "MOVE_TO_WALLET"
	ActHold        = "HOLD"
)

type Strategy struct {
	Version        string          `json:"version"`
	StrategyID     string          `json:"strategy_id"`
	PrincipalUSD   float64         `json:"initial_principal_usd"`
	RootNodeID     string          `json:"root_node_id"`
	Nodes          []Node          `json:"nodes"`
	Edges          []Edge          `json:"edges"`
	DecisionGroups []DecisionGroup `json:"decision_groups"`
	IsDemo         bool            `json:"is_demo,omitempty"`
}

type Node struct {
	NodeID    string     `json:"node_id"`
	Type      string     `json:"type"` // CONDITION | ACTION
	Level     int        `json:"level"`
	Condition *Condition `json:"condition,omitempty"`
	Action    *Action    `json:"action,omitempty"`
}

type Watch struct {
	Venue        string `json:"venue"`
	MarketID     string `json:"market_id"`
	OutcomeToken string `json:"outcome_token"`
	TokenID      string `json:"token_id,omitempty"`
}

type Timing struct {
	Mode               string `json:"mode"` // BEFORE_CLOSE | ABSOLUTE_TIME
	SecondsBeforeClose int64  `json:"seconds_before_close,omitempty"`
	AbsoluteTimeISO    string `json:"absolute_trigger_time_iso,omitempty"`
}

type Condition struct {
	Watch      Watch          `json:"watch"`
	Signal     string         `json:"signal"`
	Trigger    string         `json:"trigger"` // CROSS_ABOVE | CROSS_BELOW
	Threshold  float64        `json:"threshold"`
	// Limit is only read for SigLimit: when the resting order is cancelled
	// unfilled, and whether its price comes from the book instead of Threshold.
	Limit      *LimitSpec     `json:"limit,omitempty"`
	Timing     *Timing        `json:"timing,omitempty"`
	Reference  map[string]any `json:"reference,omitempty"`
	Stabilizer map[string]any `json:"stabilizers,omitempty"`
	Conjuncts  []Condition    `json:"conjuncts,omitempty"`
}

// LimitSpec is the product's `limit` block on a LIMIT_PRICE condition.
type LimitSpec struct {
	ExpiresAfterSeconds int64  `json:"expires_after_seconds,omitempty"`
	ExpiresAtDayEnd     bool   `json:"expires_at_day_end,omitempty"`
	PriceFrom           string `json:"price_from,omitempty"`
}

type MarketRef struct {
	MarketID     string  `json:"market_id"`
	OutcomeToken string  `json:"outcome_token"`
	TokenID      string  `json:"token_id"`
	CurrentPrice float64 `json:"current_price,omitempty"`
}

type Target struct {
	Venue    string     `json:"venue,omitempty"`
	Leverage int        `json:"leverage,omitempty"`
	Market   *MarketRef `json:"market,omitempty"`
	Vault    any        `json:"vault,omitempty"`
	Wallet   any        `json:"wallet,omitempty"`
}

type Action struct {
	ActionType    string         `json:"action_type"`
	AllocationPct *float64       `json:"allocation_pct,omitempty"`
	Target        Target         `json:"target"`
	RiskGuards    map[string]any `json:"risk_guards,omitempty"`
}

type Edge struct {
	EdgeID     string `json:"edge_id"`
	FromNodeID string `json:"from_node_id"`
	ToNodeID   string `json:"to_node_id"`
}

type DecisionGroup struct {
	GroupID         string   `json:"group_id"`
	ConditionNodeID string   `json:"condition_node_id"`
	ActionNodeIDs   []string `json:"action_node_ids"`
	Level           int      `json:"level"`
	Mode            string   `json:"mode"` // SINGLE | SPLIT_100
	PriorityOrder   []string `json:"priority_order,omitempty"`
}

func (s *Strategy) NodeMap() map[string]*Node {
	m := make(map[string]*Node, len(s.Nodes))
	for i := range s.Nodes {
		m[s.Nodes[i].NodeID] = &s.Nodes[i]
	}
	return m
}

// Next returns the CONDITION ids an ACTION hands off to (edges).
func (s *Strategy) Next(actionID string) []string {
	var out []string
	for _, e := range s.Edges {
		if e.FromNodeID == actionID {
			out = append(out, e.ToNodeID)
		}
	}
	return out
}

// GroupFor returns the decision group of a CONDITION.
func (s *Strategy) GroupFor(condID string) *DecisionGroup {
	for i := range s.DecisionGroups {
		if s.DecisionGroups[i].ConditionNodeID == condID {
			return &s.DecisionGroups[i]
		}
	}
	return nil
}

func (a *Action) Alloc() float64 {
	if a == nil || a.AllocationPct == nil {
		return 0
	}
	return *a.AllocationPct
}

func pct(f float64) *float64 { return &f }
