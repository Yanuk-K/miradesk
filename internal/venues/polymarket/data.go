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
// activity, and the leaderboard. Every route is v2: v1 retired on 2026-11-02
// and answers 410 "Data API v1 has been retired", so a v1 path is dead, not
// degraded.
const DataV2 = DataURL + "/v2"

// envelope unwraps v2's response contract: the payload is always under
// "data", and paginated routes add a "pagination" object we do not follow
// (the desk reads the newest N rows, not a full crawl).
type envelope[T any] struct {
	Data       T `json:"data"`
	Pagination struct {
		HasMore    bool   `json:"has_more"`
		NextCursor string `json:"next_cursor"`
	} `json:"pagination"`
}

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
	ProxyWallet     string     `json:"proxy_wallet"`
	Side            string     `json:"side"`
	Asset           string     `json:"token_id"`
	ConditionID     string     `json:"condition_id"`
	Size            venues.Num `json:"size"`
	Price           venues.Num `json:"price"`
	USDCSize        venues.Num `json:"usdc_size"`
	Timestamp       int64      `json:"timestamp"`
	Title           string     `json:"title"`
	Slug            string     `json:"slug"`
	EventSlug       string     `json:"event_slug"`
	Outcome         string     `json:"outcome"`
	OutcomeIndex    int        `json:"outcome_index"`
	Name            string     `json:"name"`
	Pseudonym       string     `json:"pseudonym"`
	TransactionHash string     `json:"transaction_hash"`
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
	// Cursor continues a previous page. The data API is cursor-only: an
	// `offset` is rejected outright, so walking back through a window means
	// following `pagination.next_cursor`.
	Cursor string
}

// TapePage is one page of the tape and the cursor that fetches the next, older
// page. `HasMore` is the venue's own answer, not a guess from the page size.
type TapePage struct {
	Trades []FlowTrade
	Next   string
	HasMore bool
}

// Tape returns recent taker fills, newest first: the first page only. Callers
// that need a window use TapeSince.
func (c *Client) Tape(ctx context.Context, f TapeFilter) ([]FlowTrade, error) {
	page, err := c.TapePage(ctx, f)
	if err != nil {
		return nil, err
	}
	return page.Trades, nil
}

// TapeSince walks cursor pages until it has prints older than `from`, the
// venue runs out, or `maxPages` is reached. The newest-first tape means a
// single page of 500 can cover hours on a busy market and miss most of a quiet
// one, which is exactly the case a maker fill model needs: a book that trades
// rarely.
func (c *Client) TapeSince(ctx context.Context, f TapeFilter, from time.Time, maxPages int) ([]FlowTrade, int, error) {
	if maxPages < 1 {
		maxPages = 1
	}
	var out []FlowTrade
	cursor := ""
	pages := 0
	for pages < maxPages {
		page, err := c.TapePage(ctx, TapeFilter{MinUSD: f.MinUSD, Limit: f.Limit, ConditionID: f.ConditionID, Wallet: f.Wallet, Cursor: cursor})
		if err != nil {
			if pages == 0 {
				return nil, 0, err
			}
			break // keep what the earlier pages gave us
		}
		pages++
		out = append(out, page.Trades...)
		oldest := int64(0)
		for _, t := range page.Trades {
			if oldest == 0 || t.Time < oldest {
				oldest = t.Time
			}
		}
		if !page.HasMore || page.Next == "" || len(page.Trades) == 0 {
			break
		}
		if !from.IsZero() && oldest > 0 && oldest <= from.Unix() {
			break // this page already reaches back past the window
		}
		cursor = page.Next
	}
	return out, pages, nil
}

// TapePage returns one page of recent taker fills, newest first.
func (c *Client) TapePage(ctx context.Context, f TapeFilter) (TapePage, error) {
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 200
	}
	q := url.Values{"limit": {strconv.Itoa(f.Limit)}, "takerOnly": {"true"}}
	if f.MinUSD > 0 {
		q.Set("filterType", "CASH")
		q.Set("filterAmount", strconv.FormatFloat(f.MinUSD, 'f', 0, 64))
	}
	if f.ConditionID != "" {
		q.Set("condition", f.ConditionID)
	}
	if f.Wallet != "" {
		q.Set("user", f.Wallet)
	}
	if f.Cursor != "" {
		q.Set("cursor", f.Cursor)
	}
	var env envelope[[]rawTrade]
	if err := c.h.JSON(ctx, httpx.Req{URL: DataV2 + "/trades", Query: q, TTL: 20 * time.Second}, &env); err != nil {
		return TapePage{}, err
	}
	out := make([]FlowTrade, 0, len(env.Data))
	for _, r := range env.Data {
		out = append(out, r.trade())
	}
	return TapePage{Trades: out, Next: env.Pagination.NextCursor, HasMore: env.Pagination.HasMore}, nil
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
	ConditionID  string     `json:"condition_id"`
	Asset        string     `json:"token_id"`
	Title        string     `json:"title"`
	Slug         string     `json:"slug"`
	EventSlug    string     `json:"event_slug"`
	Outcome      string     `json:"outcome"`
	Size         venues.Num `json:"current_size"`
	AvgPrice     venues.Num `json:"avg_price"`
	CurPrice     venues.Num `json:"current_price"`
	InitialValue venues.Num `json:"total_cost_usdc"`
	CurrentValue venues.Num `json:"current_value"`
	CashPnL      venues.Num `json:"total_pnl"`
	PercentPnL   venues.Num `json:"percent_pnl"`
	RealizedPnL  venues.Num `json:"realized_pnl"`
	TotalBought  venues.Num `json:"total_size"`
	EndDate      string     `json:"end_date"`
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
	q := url.Values{"user": {wallet}, "limit": {strconv.Itoa(limit)}, "sortBy": {"CURRENT_VALUE"}, "sortDirection": {"DESC"}, "sizeThreshold": {"1"}}
	var env envelope[[]rawPosition]
	if err := c.h.JSON(ctx, httpx.Req{URL: DataV2 + "/positions", Query: q, TTL: time.Minute}, &env); err != nil {
		return nil, err
	}
	return positionsOf(env.Data), nil
}

// AccountPositions lists every position a wallet holds, dust and resolved
// ones awaiting redemption included (for the user's own account).
func (c *Client) AccountPositions(ctx context.Context, wallet string) ([]Position, error) {
	q := url.Values{"user": {wallet}, "limit": {"500"}, "sortBy": {"CURRENT_VALUE"}, "sortDirection": {"DESC"}, "sizeThreshold": {"0.01"}}
	var env envelope[[]rawPosition]
	if err := c.h.JSON(ctx, httpx.Req{URL: DataV2 + "/positions", Query: q, TTL: 20 * time.Second}, &env); err != nil {
		return nil, err
	}
	return positionsOf(env.Data), nil
}

// ClosedPositions lists a wallet's settled positions, biggest realized PnL first.
// v2 folded /closed-positions into the positions route behind status=CLOSED.
func (c *Client) ClosedPositions(ctx context.Context, wallet string, limit int) ([]Position, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	q := url.Values{"user": {wallet}, "limit": {strconv.Itoa(limit)}, "status": {"CLOSED"},
		"sortBy": {"REALIZED_PNL"}, "sortDirection": {"DESC"}}
	var env envelope[[]rawPosition]
	if err := c.h.JSON(ctx, httpx.Req{URL: DataV2 + "/positions", Query: q, TTL: 5 * time.Minute}, &env); err != nil {
		return nil, err
	}
	return positionsOf(env.Data), nil
}

func positionsOf(raw []rawPosition) []Position {
	out := make([]Position, 0, len(raw))
	for _, r := range raw {
		out = append(out, r.position())
	}
	return out
}

// Activity is a wallet's recent trades, splits, merges and redemptions.
func (c *Client) Activity(ctx context.Context, wallet string, limit int) ([]FlowTrade, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	q := url.Values{"user": {wallet}, "limit": {strconv.Itoa(limit)}}
	var env envelope[[]rawTrade]
	if err := c.h.JSON(ctx, httpx.Req{URL: DataV2 + "/activity", Query: q, TTL: time.Minute}, &env); err != nil {
		return nil, err
	}
	out := make([]FlowTrade, 0, len(env.Data))
	for _, r := range env.Data {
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
	// Traded is -1 = unknown: v2 retired /traded (404) and offers no
	// portfolio-count route, so flow scoring must not read 0 as "new wallet".
	st := WalletStats{Wallet: wallet, Traded: -1}
	var value envelope[struct {
		Value venues.Num `json:"value"`
	}]
	if err := c.h.JSON(ctx, httpx.Req{URL: DataV2 + "/value", Query: url.Values{"user": {wallet}}, TTL: 5 * time.Minute}, &value); err == nil {
		st.ValueUS = value.Data.Value.F()
	}
	// v2 has no /traded (404) and no portfolio-count route; Traded stays -1.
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
	var env envelope[[]struct {
		Rank     venues.Num `json:"rank"`
		Wallet   string     `json:"user_id"`
		UserName string     `json:"user_name"`
		X        string     `json:"x_username"`
		Vol      venues.Num `json:"volume"`
		PnL      venues.Num `json:"pnl"`
	}]
	q := url.Values{"timePeriod": {period}, "orderBy": {orderBy}, "limit": {strconv.Itoa(limit)}}
	if err := c.h.JSON(ctx, httpx.Req{URL: DataV2 + "/leaderboard", Query: q, TTL: 5 * time.Minute}, &env); err != nil {
		return nil, fmt.Errorf("leaderboard: %w", err)
	}
	out := make([]Leader, 0, len(env.Data))
	for _, r := range env.Data {
		out = append(out, Leader{Rank: int(r.Rank.F()), Wallet: r.Wallet, Name: firstNonEmpty(r.UserName, short(r.Wallet, 10)), X: r.X, PnL: r.PnL.F(), Volume: r.Vol.F()})
	}
	return out, nil
}
