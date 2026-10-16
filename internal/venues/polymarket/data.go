package polymarket

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/venues"
)

// Public data-api endpoints: the global trade tape, trader positions and
// activity, and the leaderboard.

// FlowTrade is one fill from the data-api tape.
type FlowTrade struct {
	Time         int64   `json:"time"`
	Wallet       string  `json:"wallet"`
	Name         string  `json:"name"`
	Side         string  `json:"side"` // BUY | SELL
	Outcome      string  `json:"outcome"`
	OutcomeIndex int     `json:"outcome_index"`
	Price        float64 `json:"price"`
	Size         float64 `json:"size"`
	USD          float64 `json:"usd"`
	ConditionID  string  `json:"condition_id"`
	Asset        string  `json:"asset"`
	Title        string  `json:"title"`
	Slug         string  `json:"slug"`
	EventSlug    string  `json:"event_slug"`
	TxHash       string  `json:"tx_hash"`
}

type rawTrade struct {
	ProxyWallet     string     `json:"proxyWallet"`
	Side            string     `json:"side"`
	Asset           string     `json:"asset"`
	ConditionID     string     `json:"conditionId"`
	Size            venues.Num `json:"size"`
	Price           venues.Num `json:"price"`
	USDCSize        venues.Num `json:"usdcSize"`
	Timestamp       int64      `json:"timestamp"`
	Title           string     `json:"title"`
	Slug            string     `json:"slug"`
	EventSlug       string     `json:"eventSlug"`
	Outcome         string     `json:"outcome"`
	OutcomeIndex    int        `json:"outcomeIndex"`
	Name            string     `json:"name"`
	Pseudonym       string     `json:"pseudonym"`
	TransactionHash string     `json:"transactionHash"`
	Type            string     `json:"type"`
}

func (r rawTrade) trade() FlowTrade {
	name := r.Name
	if name == "" || strings.HasPrefix(name, "0x") {
		name = firstNonEmpty(r.Pseudonym, short(r.ProxyWallet, 10))
	}
	usd := r.USDCSize.F()
	if usd == 0 {
		usd = r.Size.F() * r.Price.F()
	}
	return FlowTrade{Time: r.Timestamp, Wallet: r.ProxyWallet, Name: name, Side: r.Side, Outcome: r.Outcome, OutcomeIndex: r.OutcomeIndex,
		Price: r.Price.F(), Size: r.Size.F(), USD: usd, ConditionID: r.ConditionID, Asset: r.Asset, Title: r.Title, Slug: r.Slug,
		EventSlug: r.EventSlug, TxHash: r.TransactionHash}
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

func short(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

type TapeFilter struct {
	MinUSD      float64 // cash filter
	Limit       int     // max 500
	ConditionID string  // one market
	Wallet      string  // one trader
}

// Tape returns recent taker fills, newest first.
func (c *Client) Tape(ctx context.Context, f TapeFilter) ([]FlowTrade, error) {
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 200
	}
	q := url.Values{"limit": {strconv.Itoa(f.Limit)}, "takerOnly": {"true"}}
	if f.MinUSD > 0 {
		q.Set("filterType", "CASH")
		q.Set("filterAmount", strconv.FormatFloat(f.MinUSD, 'f', 0, 64))
	}
	if f.ConditionID != "" {
		q.Set("market", f.ConditionID)
	}
	if f.Wallet != "" {
		q.Set("user", f.Wallet)
	}
	var raw []rawTrade
	if err := c.h.JSON(ctx, httpx.Req{URL: DataURL + "/trades", Query: q, TTL: 20 * time.Second}, &raw); err != nil {
		return nil, err
	}
	out := make([]FlowTrade, 0, len(raw))
	for _, r := range raw {
		out = append(out, r.trade())
	}
	return out, nil
}

// MarketsByCondition looks open markets up by condition id (≤ 50 per call).
func (c *Client) MarketsByCondition(ctx context.Context, ids []string) (map[string]*Market, error) {
	out := map[string]*Market{}
	for start := 0; start < len(ids); start += 50 {
		end := min(start+50, len(ids))
		q := url.Values{"limit": {strconv.Itoa(end - start)}}
		for _, id := range ids[start:end] {
			q.Add("condition_ids", id)
		}
		var ms []gammaMarket
		if err := c.gamma(ctx, "/markets", q, 2*time.Minute, &ms); err != nil {
			return out, err
		}
		for _, m := range ms {
			n := normalize(m, nil)
			out[strings.ToLower(n.ConditionID)] = &n
		}
	}
	return out, nil
}

type Position struct {
	ConditionID  string  `json:"condition_id"`
	Asset        string  `json:"asset"`
	Title        string  `json:"title"`
	Slug         string  `json:"slug"`
	EventSlug    string  `json:"event_slug"`
	Outcome      string  `json:"outcome"`
	Size         float64 `json:"size"`
	AvgPrice     float64 `json:"avg_price"`
	CurPrice     float64 `json:"cur_price"`
	InitialValue float64 `json:"initial_value"`
	CurrentValue float64 `json:"current_value"`
	CashPnL      float64 `json:"cash_pnl"`
	PercentPnL   float64 `json:"percent_pnl"`
	RealizedPnL  float64 `json:"realized_pnl"`
	TotalBought  float64 `json:"total_bought"`
	EndDate      string  `json:"end_date,omitempty"`
	Redeemable   bool    `json:"redeemable,omitempty"`
}

type rawPosition struct {
	ConditionID  string     `json:"conditionId"`
	Asset        string     `json:"asset"`
	Title        string     `json:"title"`
	Slug         string     `json:"slug"`
	EventSlug    string     `json:"eventSlug"`
	Outcome      string     `json:"outcome"`
	Size         venues.Num `json:"size"`
	AvgPrice     venues.Num `json:"avgPrice"`
	CurPrice     venues.Num `json:"curPrice"`
	InitialValue venues.Num `json:"initialValue"`
	CurrentValue venues.Num `json:"currentValue"`
	CashPnL      venues.Num `json:"cashPnl"`
	PercentPnL   venues.Num `json:"percentPnl"`
	RealizedPnL  venues.Num `json:"realizedPnl"`
	TotalBought  venues.Num `json:"totalBought"`
	EndDate      string     `json:"endDate"`
	Redeemable   bool       `json:"redeemable"`
}

func (r rawPosition) position() Position {
	return Position{ConditionID: r.ConditionID, Asset: r.Asset, Title: r.Title, Slug: r.Slug, EventSlug: r.EventSlug, Outcome: r.Outcome,
		Size: r.Size.F(), AvgPrice: r.AvgPrice.F(), CurPrice: r.CurPrice.F(), InitialValue: r.InitialValue.F(), CurrentValue: r.CurrentValue.F(),
		CashPnL: r.CashPnL.F(), PercentPnL: r.PercentPnL.F(), RealizedPnL: r.RealizedPnL.F(), TotalBought: r.TotalBought.F(),
		EndDate: r.EndDate, Redeemable: r.Redeemable}
}

// Positions lists a wallet's open positions by current value.
func (c *Client) Positions(ctx context.Context, wallet string, limit int) ([]Position, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	q := url.Values{"user": {wallet}, "limit": {strconv.Itoa(limit)}, "sortBy": {"CURRENT"}, "sortDirection": {"DESC"}, "sizeThreshold": {"1"}}
	var raw []rawPosition
	if err := c.h.JSON(ctx, httpx.Req{URL: DataURL + "/positions", Query: q, TTL: time.Minute}, &raw); err != nil {
		return nil, err
	}
	out := make([]Position, 0, len(raw))
	for _, r := range raw {
		out = append(out, r.position())
	}
	return out, nil
}

// AccountPositions lists every position a wallet holds, dust and resolved
// ones awaiting redemption included (for the user's own account).
func (c *Client) AccountPositions(ctx context.Context, wallet string) ([]Position, error) {
	q := url.Values{"user": {wallet}, "limit": {"500"}, "sortBy": {"CURRENT"}, "sortDirection": {"DESC"}, "sizeThreshold": {"0.01"}}
	var raw []rawPosition
	if err := c.h.JSON(ctx, httpx.Req{URL: DataURL + "/positions", Query: q, TTL: 20 * time.Second}, &raw); err != nil {
		return nil, err
	}
	out := make([]Position, 0, len(raw))
	for _, r := range raw {
		out = append(out, r.position())
	}
	return out, nil
}

// ClosedPositions lists a wallet's settled positions, biggest realized PnL first.
func (c *Client) ClosedPositions(ctx context.Context, wallet string, limit int) ([]Position, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	q := url.Values{"user": {wallet}, "limit": {strconv.Itoa(limit)}, "sortBy": {"REALIZEDPNL"}, "sortDirection": {"DESC"}}
	var raw []rawPosition
	if err := c.h.JSON(ctx, httpx.Req{URL: DataURL + "/closed-positions", Query: q, TTL: 5 * time.Minute}, &raw); err != nil {
		return nil, err
	}
	out := make([]Position, 0, len(raw))
	for _, r := range raw {
		out = append(out, r.position())
	}
	return out, nil
}

// Activity is a wallet's recent trades, splits, merges and redemptions.
func (c *Client) Activity(ctx context.Context, wallet string, limit int) ([]FlowTrade, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	q := url.Values{"user": {wallet}, "limit": {strconv.Itoa(limit)}}
	var raw []rawTrade
	if err := c.h.JSON(ctx, httpx.Req{URL: DataURL + "/activity", Query: q, TTL: time.Minute}, &raw); err != nil {
		return nil, err
	}
	out := make([]FlowTrade, 0, len(raw))
	for _, r := range raw {
		t := r.trade()
		if r.Type != "" && r.Type != "TRADE" {
			t.Side = r.Type // SPLIT, MERGE, REDEEM, REWARD …
		}
		out = append(out, t)
	}
	return out, nil
}

// WalletStats is the cheap per-wallet context used to score flow.
type WalletStats struct {
	Wallet  string  `json:"wallet"`
	Traded  int     `json:"markets_traded"`
	ValueUS float64 `json:"portfolio_value_usd"`
}

func (c *Client) WalletStats(ctx context.Context, wallet string) (WalletStats, error) {
	st := WalletStats{Wallet: wallet}
	var traded struct {
		Traded int `json:"traded"`
	}
	if err := c.h.JSON(ctx, httpx.Req{URL: DataURL + "/traded", Query: url.Values{"user": {wallet}}, TTL: 10 * time.Minute}, &traded); err != nil {
		return st, err
	}
	st.Traded = traded.Traded
	var value []struct {
		Value venues.Num `json:"value"`
	}
	if err := c.h.JSON(ctx, httpx.Req{URL: DataURL + "/value", Query: url.Values{"user": {wallet}}, TTL: 5 * time.Minute}, &value); err == nil && len(value) > 0 {
		st.ValueUS = value[0].Value.F()
	}
	return st, nil
}

type Leader struct {
	Rank   int     `json:"rank"`
	Wallet string  `json:"wallet"`
	Name   string  `json:"name"`
	X      string  `json:"x_username,omitempty"`
	PnL    float64 `json:"pnl_usd"`
	Volume float64 `json:"volume_usd"`
}

// Leaderboard ranks traders over a period (day, week, month, all) by PNL or VOL.
func (c *Client) Leaderboard(ctx context.Context, period, orderBy string, limit int) ([]Leader, error) {
	period = strings.ToUpper(period)
	switch period {
	case "DAY", "WEEK", "MONTH", "ALL":
	default:
		period = "WEEK"
	}
	orderBy = strings.ToUpper(orderBy)
	if orderBy != "VOL" {
		orderBy = "PNL"
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	var raw []struct {
		Rank     venues.Num `json:"rank"`
		Wallet   string     `json:"proxyWallet"`
		UserName string     `json:"userName"`
		X        string     `json:"xUsername"`
		Vol      venues.Num `json:"vol"`
		PnL      venues.Num `json:"pnl"`
	}
	q := url.Values{"timePeriod": {period}, "orderBy": {orderBy}, "limit": {strconv.Itoa(limit)}}
	if err := c.h.JSON(ctx, httpx.Req{URL: DataURL + "/v1/leaderboard", Query: q, TTL: 5 * time.Minute}, &raw); err != nil {
		return nil, fmt.Errorf("leaderboard: %w", err)
	}
	out := make([]Leader, 0, len(raw))
	for _, r := range raw {
		out = append(out, Leader{Rank: int(r.Rank.F()), Wallet: r.Wallet, Name: firstNonEmpty(r.UserName, short(r.Wallet, 10)), X: r.X, PnL: r.PnL.F(), Volume: r.Vol.F()})
	}
	return out, nil
}
