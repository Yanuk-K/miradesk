package miramarket

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
)

// Run history of posted strategies: `strategies list`, `strategies runs` and
// `strategies show --verbose` (node results, executed trades, settlement).
// JSON nulls decode to zero values.

type StrategyItem struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Status    string `json:"status"`    // draft | active | archived …
	Source    string `json:"source"`    // app | cli | mcp
	LiveMode  string `json:"liveMode"`  // live | demo
	RunStatus string `json:"runStatus"` // completed | failed | canceled | running …
	RunID     string `json:"runId"`
	RunCount  int    `json:"runCount"`
}

type RunInfo struct {
	IsDemo              bool            `json:"isDemo"`
	StartedAt           string          `json:"startedAt"`
	CompletedAt         string          `json:"completedAt"`
	SettledAt           string          `json:"settledAt"`
	ActiveNodeKeys      []string        `json:"activeNodeKeys"`
	LastExecutedNodeKey string          `json:"lastExecutedNodeKey"`
	FinalNodeKeys       []string        `json:"finalNodeKeys"`
	FailedNodeKey       string          `json:"failedNodeKey"`
	SkippedNodes        json.RawMessage `json:"skippedNodes"`
	Error               string          `json:"error"`
}

type NodeResult struct {
	Side             string   `json:"side"`
	MarketID         string   `json:"marketId"`
	TokenID          string   `json:"tokenId"`
	FillPriceUSD     *float64 `json:"fillPriceUsd"`
	CostBasisUSD     *float64 `json:"costBasisUsd"`
	ProceedsUSD      *float64 `json:"proceedsUsd"`
	FeePaidUSD       *float64 `json:"feePaidUsd"`
	Shares           *float64 `json:"shares"`
	LastMarkPriceUSD *float64 `json:"lastMarkPriceUsd"`
	LastMarkAt       int64    `json:"lastMarkAt"`
	SettledAt        int64    `json:"settledAt"`
	IsDemoFill       bool     `json:"isDemoFill"`
}

type RunTrade struct {
	At            int64    `json:"at"`
	IntentAt      int64    `json:"intentAt"`
	NodeKey       string   `json:"nodeKey"`
	Side          string   `json:"side"`
	Status        string   `json:"status"` // completed | pending | failed
	TokenID       string   `json:"tokenId"`
	FillPriceUSD  *float64 `json:"fillPriceUsd"`
	CostBasisUSD  *float64 `json:"costBasisUsd"`
	ProceedsUSD   *float64 `json:"proceedsUsd"`
	FeePaidUSD    *float64 `json:"feePaidUsd"`
	ShareSize     float64  `json:"shareSize"`
	IsDemoFill    bool     `json:"isDemoFill"`
	Error         string   `json:"error"`
	FailureReason string   `json:"failureReason"`
	// IntentAmountAtomic is the USDC amount (6 decimals) a buy was sent with.
	IntentAmountAtomic string `json:"intentAmountAtomic"`
}

type RunSettlement struct {
	NodeKey      string   `json:"nodeKey"`
	TokenID      string   `json:"tokenId"`
	ConditionID  string   `json:"conditionId"`
	Method       string   `json:"method"` // auto_sell | redeem | …
	ProceedsUSD  *float64 `json:"proceedsUsd"`
	FeePaidUSD   *float64 `json:"feePaidUsd"`
	FillPriceUSD *float64 `json:"fillPriceUsd"`
}

// StrategyDetail is `strategies show --verbose`: the strategy and its latest
// run.
type StrategyDetail struct {
	ID               string                `json:"id"`
	Name             string                `json:"name"`
	Status           string                `json:"status"`
	Source           string                `json:"source"`
	SettlementPolicy string                `json:"settlementPolicy"`
	PrincipalUSD     float64               `json:"initialPrincipalUsd"`
	RunID            string                `json:"runId"`
	RunStatus        string                `json:"runStatus"`
	RunCount         int                   `json:"runCount"`
	Run              *RunInfo              `json:"run"`
	NodeResults      map[string]NodeResult `json:"nodeResults"`
	Trades           []RunTrade            `json:"executedTrades"`
	Settlement       []RunSettlement       `json:"settlement"`
	RealizedPnlUSD   *float64              `json:"realizedPnlUsd"`
}

type RunSummary struct {
	ID              string   `json:"id"`
	Status          string   `json:"status"`
	IsDemo          bool     `json:"isDemo"`
	StartedAt       string   `json:"startedAt"`
	CompletedAt     string   `json:"completedAt"`
	SettledAt       string   `json:"settledAt"`
	RealizedPnlUSD  *float64 `json:"realizedPnlUsd"`
	FailedNodeKey   string   `json:"failedNodeKey"`
	Error           string   `json:"error"`
	TradeCount      int      `json:"tradeCount"`
	SettlementCount int      `json:"settlementCount"`
}

// Terminal reports whether a run can no longer change (safe to cache).
func Terminal(runStatus string) bool {
	switch runStatus {
	case "completed", "failed", "canceled", "cancelled", "exited":
		return true
	}
	return false
}

func decodeEnv(env Envelope, err error, out any) error {
	if err != nil {
		return err
	}
	if err := env.Err(); err != nil {
		return err
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// Strategies lists the account's strategies with their latest run.
func (c *CLI) Strategies(ctx context.Context) ([]StrategyItem, error) {
	var v struct {
		Strategies []StrategyItem `json:"strategies"`
	}
	env, err := c.ListStrategies(ctx)
	if err := decodeEnv(env, err, &v); err != nil {
		return nil, fmt.Errorf("miramarket-cli strategies list: %w", err)
	}
	return v.Strategies, nil
}

// Detail is `strategies show <id> --verbose`; raw is the envelope as JSON
// (for caching).
func (c *CLI) Detail(ctx context.Context, id string) (*StrategyDetail, []byte, error) {
	env, err := c.Run(ctx, "strategies", "show", id, "--verbose")
	var d StrategyDetail
	if err := decodeEnv(env, err, &d); err != nil {
		return nil, nil, fmt.Errorf("miramarket-cli strategies show: %w", err)
	}
	raw, _ := json.Marshal(env)
	return &d, raw, nil
}

// ParseDetail decodes a cached `show --verbose` envelope.
func ParseDetail(raw []byte) (*StrategyDetail, error) {
	var d StrategyDetail
	return &d, json.Unmarshal(raw, &d)
}

// Runs is `strategies runs <id>`, most recent first.
func (c *CLI) Runs(ctx context.Context, id string, limit int) ([]RunSummary, error) {
	if limit <= 0 {
		limit = 20
	}
	var v struct {
		Runs []RunSummary `json:"runs"`
	}
	env, err := c.Run(ctx, "strategies", "runs", id, "--limit", strconv.Itoa(limit))
	if err := decodeEnv(env, err, &v); err != nil {
		return nil, fmt.Errorf("miramarket-cli strategies runs: %w", err)
	}
	return v.Runs, nil
}
