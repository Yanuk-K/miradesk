// Package account is the Miramarket account's holdings across every wallet
// it trades from. Since Miramarket moved to Polymarket's CLOB V2 client,
// Polymarket fills land in a deposit ("proxy") wallet, while the owner
// wallet holds stocks, Hyperliquid margin and anything bought before the
// migration. Miramarket's own portfolio reads Polymarket from the deposit
// wallet only, so this package reads Polymarket positions, settled
// positions and activity from both wallets and tags each row with its
// wallet, alongside Hyperliquid positions and the CLI's balances.
package account

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/miramarket"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// Wallet roles.
const (
	Proxy = "proxy" // Polymarket CLOB V2 deposit wallet (where fills land)
	Owner = "owner" // owner EOA: stocks, perps, pre-V2 Polymarket
)

type Wallets struct {
	Proxy string    `json:"proxy"`
	Owner string    `json:"owner"`
	At    time.Time `json:"at"`
}

// List returns the distinct wallets with their roles (proxy first).
func (w Wallets) List() [][2]string {
	var out [][2]string
	if w.Proxy != "" {
		out = append(out, [2]string{Proxy, w.Proxy})
	}
	if w.Owner != "" && !strings.EqualFold(w.Owner, w.Proxy) {
		out = append(out, [2]string{Owner, w.Owner})
	}
	return out
}

// Role names the wallet an address belongs to ("" when it is not ours).
func (w Wallets) Role(addr string) string {
	switch {
	case addr == "":
		return ""
	case strings.EqualFold(addr, w.Proxy):
		return Proxy
	case strings.EqualFold(addr, w.Owner):
		return Owner
	}
	return ""
}

type Position struct {
	Wallet  string `json:"wallet"` // proxy | owner
	Venue   string `json:"venue"`  // polymarket | hyperliquid | base_stocks
	Market  string `json:"market"`
	Outcome string `json:"outcome,omitempty"`
	// Underlying is the traded asset (BTC, ETH, WTI, SPX, AAPL, …), the axis
	// exposure is capped on. UnderlyingNote says why it could not be derived.
	Underlying     string  `json:"underlying,omitempty"`
	UnderlyingNote string  `json:"underlying_note,omitempty"`
	Slug           string  `json:"slug,omitempty"`
	ConditionID    string  `json:"condition_id,omitempty"`
	Asset          string  `json:"asset,omitempty"`
	Size           float64 `json:"size"`
	AvgPrice       float64 `json:"avg_price"`
	Price          float64 `json:"price"`
	CostUSD        float64 `json:"cost_usd"`
	ValueUSD       float64 `json:"value_usd"`
	PnLUSD         float64 `json:"pnl_usd"`
	PnLPct         float64 `json:"pnl_pct"`
	RealizedUSD    float64 `json:"realized_usd,omitempty"`
	Status         string  `json:"status"` // open | redeemable | lost | settled
	EndDate        string  `json:"end_date,omitempty"`
	// Polymarket markets someone has proposed an outcome on.
	Resolution     string `json:"resolution,omitempty"` // proposed | disputed
	ResolutionNote string `json:"resolution_note,omitempty"`
	// Perps.
	Leverage   float64 `json:"leverage,omitempty"`
	LiqPrice   float64 `json:"liquidation_px,omitempty"`
	LiqDistPct float64 `json:"liquidation_distance_pct,omitempty"`
	FundingUSD float64 `json:"funding_paid_usd,omitempty"`
}

type Fill struct {
	Time    int64   `json:"time"`
	Wallet  string  `json:"wallet"`
	Side    string  `json:"side"` // BUY | SELL | REDEEM | SPLIT | MERGE …
	Market  string  `json:"market"`
	Outcome string  `json:"outcome,omitempty"`
	Price   float64 `json:"price"`
	Size    float64 `json:"size"`
	USD     float64 `json:"usd"`
	Slug    string  `json:"slug,omitempty"`
	TxHash  string  `json:"tx_hash,omitempty"`
}

type WalletSummary struct {
	Role        string  `json:"role"`
	Address     string  `json:"address"`
	Open        int     `json:"open_positions"`
	ValueUSD    float64 `json:"positions_value_usd"`
	OpenPnLUSD  float64 `json:"open_pnl_usd"`
	Redeemable  float64 `json:"redeemable_usd"`
	RealizedUSD float64 `json:"realized_pnl_usd"` // settled positions
	Markets     int     `json:"markets_traded"`
	LastFill    string  `json:"last_fill,omitempty"`
}

type Snapshot struct {
	At            time.Time       `json:"at"`
	Wallets       Wallets         `json:"wallets"`
	CashUSD       float64         `json:"cash_usd"`
	Balances      []Balance       `json:"balances"`
	PositionsUSD  float64         `json:"positions_value_usd"`
	OpenPnLUSD    float64         `json:"open_pnl_usd"`
	RedeemableUSD float64         `json:"redeemable_usd"`
	RealizedUSD   float64         `json:"realized_pnl_usd"`
	Positions     []Position      `json:"positions"`
	Settled       []Position      `json:"settled"`
	Activity      []Fill          `json:"activity"`
	ByWallet      []WalletSummary `json:"by_wallet"`
	Perps         *PerpAccount    `json:"perps,omitempty"`
	Notes         []string        `json:"notes,omitempty"`
	asOf          time.Time       // oldest data used (the CLI portfolio may be cached)
}

// AsOf is when the oldest data in the snapshot was fetched.
func (s *Snapshot) AsOf() time.Time {
	if s.asOf.IsZero() {
		return s.At
	}
	return s.asOf
}

type Balance struct {
	Chain  string  `json:"chain"`
	Token  string  `json:"token"`
	Amount float64 `json:"amount"`
}

type PerpAccount struct {
	Wallet       string  `json:"wallet"`
	AccountValue float64 `json:"account_value_usd"`
	Withdrawable float64 `json:"withdrawable_usd"`
}

// Book reads and caches the account snapshot.
type Book struct {
	CLI   *miramarket.CLI
	PM    *polymarket.Client
	HL    *hyperliquid.Client
	Store *store.Store

	mu      sync.Mutex
	wallets Wallets
	port    *miramarket.Portfolio
	portAt  time.Time
	snap    *Snapshot
	snapAt  time.Time
	flight  *flight // a snapshot being built; concurrent callers share it
}

type flight struct {
	done chan struct{}
	s    *Snapshot
	err  error
}

const (
	walletsKey = "account_wallets"
	walletTTL  = 6 * time.Hour
	portTTL    = 60 * time.Second
	snapTTL    = 20 * time.Second
)

// Wallets returns the account's wallet addresses, from the CLI (cached in
// SQLite so data-API reads don't wait on the CLI).
func (b *Book) Wallets(ctx context.Context) (Wallets, error) {
	b.mu.Lock()
	w := b.wallets
	b.mu.Unlock()
	if w.Proxy != "" && time.Since(w.At) < walletTTL {
		return w, nil
	}
	if w.Proxy == "" && b.Store != nil {
		if raw, err := b.Store.Get(ctx, walletsKey); err == nil && raw != "" {
			_ = json.Unmarshal([]byte(raw), &w)
		}
		if w.Proxy != "" && time.Since(w.At) < walletTTL {
			b.mu.Lock()
			b.wallets = w
			b.mu.Unlock()
			return w, nil
		}
	}
	p, err := b.portfolio(ctx, true)
	if err != nil {
		if w.Proxy != "" { // stale addresses beat none
			return w, nil
		}
		return w, err
	}
	return b.walletsFrom(ctx, p), nil
}

func (b *Book) walletsFrom(ctx context.Context, p *miramarket.Portfolio) Wallets {
	w := Wallets{Proxy: p.DepositWallet, Owner: p.OwnerWallet, At: time.Now()}
	if w.Proxy == "" {
		w.Proxy = w.Owner
	}
	b.mu.Lock()
	b.wallets = w
	b.mu.Unlock()
	if b.Store != nil && w.Proxy != "" {
		if js, err := json.Marshal(w); err == nil {
			_ = b.Store.Put(ctx, walletsKey, string(js))
		}
	}
	return w
}

func (b *Book) portfolio(ctx context.Context, fresh bool) (*miramarket.Portfolio, error) {
	b.mu.Lock()
	if !fresh && b.port != nil && time.Since(b.portAt) < portTTL {
		p := b.port
		b.mu.Unlock()
		httpx.Note(ctx, b.portAt)
		return p, nil
	}
	b.mu.Unlock()
	if b.CLI == nil {
		return nil, errors.New("account view needs miramarket-cli")
	}
	if err := b.CLI.Available(); err != nil {
		return nil, err
	}
	p, err := b.CLI.Portfolio(ctx)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	b.port, b.portAt = p, time.Now()
	b.mu.Unlock()
	return p, nil
}

// Snapshot merges both wallets. refresh skips the short cache. Callers
// arriving while one is being built wait for it (a dashboard tab asks for
// it from several widgets at once, and CLI calls are serialized).
func (b *Book) Snapshot(ctx context.Context, refresh bool) (*Snapshot, error) {
	b.mu.Lock()
	if !refresh && b.snap != nil && time.Since(b.snapAt) < snapTTL {
		s := b.snap
		b.mu.Unlock()
		httpx.Note(ctx, s.AsOf())
		return s, nil
	}
	if f := b.flight; f != nil {
		b.mu.Unlock()
		select {
		case <-f.done:
			if f.s != nil {
				httpx.Note(ctx, f.s.AsOf())
			}
			return f.s, f.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f := &flight{done: make(chan struct{})}
	b.flight = f
	b.mu.Unlock()
	// The build outlives a caller that gives up, so the others still get it.
	// It doesn't report its sub-caches' ages to the caller (settled
	// positions are cached for minutes by design); the snapshot's as-of is
	// the portfolio's.
	bctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	f.s, f.err = b.build(bctx, refresh)
	if f.s != nil {
		httpx.Note(ctx, f.s.AsOf())
	}
	b.mu.Lock()
	b.flight = nil
	if f.err == nil {
		b.snap, b.snapAt = f.s, time.Now()
	}
	b.mu.Unlock()
	close(f.done)
	return f.s, f.err
}

func (b *Book) build(ctx context.Context, refresh bool) (*Snapshot, error) {
	s := &Snapshot{At: time.Now().UTC(), Positions: []Position{}, Settled: []Position{}, Activity: []Fill{}, Balances: []Balance{}}
	if b.CLI != nil {
		sim, err := b.CLI.Simulated(ctx)
		if err != nil {
			return nil, err
		}
		if sim != nil {
			return b.simulatedSnapshot(ctx, s, sim), nil
		}
	}
	p, perr := b.portfolio(ctx, refresh)
	if perr == nil {
		b.mu.Lock()
		s.asOf = b.portAt
		b.mu.Unlock()
		s.Wallets = b.walletsFrom(ctx, p)
	} else {
		w, err := b.Wallets(ctx)
		if err != nil {
			return nil, err
		}
		s.Wallets = w
		s.Notes = append(s.Notes, "Balances unavailable: "+short(perr.Error(), 160))
	}
	if p != nil {
		s.CashUSD = round(p.CashUSD(), 2)
		for _, bl := range p.Balances {
			if a := bl.Amount(); a > 0 {
				s.Balances = append(s.Balances, Balance{Chain: bl.Chain, Token: bl.Token, Amount: a})
			}
		}
		for _, sp := range p.StockPos {
			if sp.Balance <= 0 && sp.ValueUSD <= 0 {
				continue
			}
			s.Positions = append(s.Positions, Position{Wallet: Owner, Venue: "base_stocks", Market: sp.Symbol, Size: sp.Balance, Price: sp.PriceUSD,
				ValueUSD: round(sp.ValueUSD, 4), Status: "open"})
		}
		if p.StockUnknown {
			s.Notes = append(s.Notes, "Stock balances could not be read this time; the stock list may be incomplete.")
		}
	}

	type walletData struct {
		role, addr     string
		open, closed   []polymarket.Position
		fills          []polymarket.FlowTrade
		stats          polymarket.WalletStats
		eOpen, eClosed error
	}
	list := s.Wallets.List()
	data := make([]walletData, len(list))
	var wg sync.WaitGroup
	for i, rw := range list {
		data[i] = walletData{role: rw[0], addr: rw[1]}
		wg.Add(1)
		go func(d *walletData) {
			defer wg.Done()
			d.open, d.eOpen = b.PM.AccountPositions(ctx, d.addr)
			d.closed, d.eClosed = b.PM.ClosedPositions(ctx, d.addr, 100)
			d.fills, _ = b.PM.Activity(ctx, d.addr, 100)
			d.stats, _ = b.PM.WalletStats(ctx, d.addr)
		}(&data[i])
	}
	var hl *hyperliquid.AccountState
	var hlErr error
	if b.HL != nil && s.Wallets.Owner != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			hl, hlErr = b.HL.UserState(ctx, s.Wallets.Owner)
		}()
	}
	wg.Wait()

	for _, d := range data {
		sum := WalletSummary{Role: d.role, Address: d.addr, Markets: d.stats.Traded}
		if d.eOpen != nil {
			s.Notes = append(s.Notes, fmt.Sprintf("Polymarket positions for the %s wallet failed: %s", d.role, short(d.eOpen.Error(), 120)))
		}
		closed := map[string]bool{}
		for _, x := range d.closed {
			pos := pmPosition(d.role, x)
			pos.Status = "settled"
			pos.PnLUSD = round(x.RealizedPnL, 4)
			s.Settled = append(s.Settled, pos)
			sum.RealizedUSD += x.RealizedPnL
			closed[x.Asset] = true
		}
		for _, x := range d.open {
			pos := pmPosition(d.role, x)
			s.Positions = append(s.Positions, pos)
			switch pos.Status {
			case "open":
				sum.Open++
				sum.ValueUSD += pos.ValueUSD
				sum.OpenPnLUSD += pos.PnLUSD
			case "redeemable":
				sum.Redeemable += pos.ValueUSD
			case "lost": // resolved against us but not cleared yet: a realized loss
				if !closed[x.Asset] {
					sum.RealizedUSD += pos.PnLUSD
				}
			}
		}
		for _, f := range d.fills {
			s.Activity = append(s.Activity, Fill{Time: f.Time, Wallet: d.role, Side: f.Side, Market: f.Title, Outcome: f.Outcome, Price: f.Price,
				Size: round(f.Size, 4), USD: round(f.USD, 4), Slug: f.Slug, TxHash: f.TxHash})
			if sum.LastFill == "" || f.Time > 0 && time.Unix(f.Time, 0).UTC().Format("2006-01-02 15:04") > sum.LastFill {
				sum.LastFill = time.Unix(f.Time, 0).UTC().Format("2006-01-02 15:04")
			}
		}
		sum.ValueUSD, sum.OpenPnLUSD, sum.Redeemable, sum.RealizedUSD = round(sum.ValueUSD, 2), round(sum.OpenPnLUSD, 2), round(sum.Redeemable, 2), round(sum.RealizedUSD, 2)
		s.ByWallet = append(s.ByWallet, sum)
	}
	b.markReviews(ctx, s)
	if hlErr != nil {
		s.Notes = append(s.Notes, "Hyperliquid account unavailable: "+short(hlErr.Error(), 120))
	}
	if hl != nil {
		s.Perps = &PerpAccount{Wallet: Owner, AccountValue: round(hl.AccountValue, 2), Withdrawable: round(hl.Withdrawable, 2)}
		for _, x := range hl.Positions {
			side := "LONG"
			if x.Size < 0 {
				side = "SHORT"
			}
			pos := Position{Wallet: Owner, Venue: "hyperliquid", Market: x.Coin + "-PERP", Outcome: side, Size: x.Size, AvgPrice: x.EntryPx, Price: x.MarkPx,
				CostUSD: round(x.MarginUSD, 4), ValueUSD: round(x.MarginUSD+x.UnrealizedPnL, 4), PnLUSD: round(x.UnrealizedPnL, 4), PnLPct: round(x.ROEPct, 2),
				Status: "open", Leverage: x.Leverage, LiqPrice: x.LiqPx, FundingUSD: round(x.FundingOpen, 4)}
			if x.LiqPx > 0 && x.MarkPx > 0 {
				pos.LiqDistPct = round(math.Abs(x.MarkPx-x.LiqPx)/x.MarkPx*100, 2)
			}
			s.Positions = append(s.Positions, pos)
		}
	}

	for i := range s.Positions {
		s.Positions[i].EnsureUnderlying()
	}
	for i := range s.Settled {
		s.Settled[i].EnsureUnderlying()
	}
	for _, pos := range s.Positions {
		switch pos.Status {
		case "open":
			s.PositionsUSD += pos.ValueUSD
			s.OpenPnLUSD += pos.PnLUSD
		case "redeemable":
			s.RedeemableUSD += pos.ValueUSD
		}
	}
	for _, w := range s.ByWallet {
		s.RealizedUSD += w.RealizedUSD
	}
	s.PositionsUSD, s.OpenPnLUSD, s.RedeemableUSD, s.RealizedUSD = round(s.PositionsUSD, 2), round(s.OpenPnLUSD, 2), round(s.RedeemableUSD, 2), round(s.RealizedUSD, 2)
	order := map[string]int{"open": 0, "redeemable": 1, "lost": 2}
	sort.SliceStable(s.Positions, func(i, j int) bool {
		a, c := s.Positions[i], s.Positions[j]
		if order[a.Status] != order[c.Status] {
			return order[a.Status] < order[c.Status]
		}
		return a.ValueUSD > c.ValueUSD
	})
	sort.SliceStable(s.Settled, func(i, j int) bool { return s.Settled[i].EndDate > s.Settled[j].EndDate })
	sort.SliceStable(s.Activity, func(i, j int) bool { return s.Activity[i].Time > s.Activity[j].Time })
	if len(s.Activity) > 200 {
		s.Activity = s.Activity[:200]
	}
	if len(list) == 1 {
		s.Notes = append(s.Notes, "The account reports a single wallet (no separate CLOB V2 deposit wallet).")
	}

	return s, nil
}

func pmPosition(role string, x polymarket.Position) Position {
	p := Position{Wallet: role, Venue: "polymarket", Market: x.Title, Outcome: x.Outcome, Slug: x.Slug, ConditionID: x.ConditionID, Asset: x.Asset,
		Size: round(x.Size, 4), AvgPrice: x.AvgPrice, Price: x.CurPrice, CostUSD: round(x.InitialValue, 4), ValueUSD: round(x.CurrentValue, 4),
		PnLUSD: round(x.CashPnL, 4), PnLPct: round(x.PercentPnL, 2), RealizedUSD: round(x.RealizedPnL, 4), EndDate: x.EndDate, Status: "open"}
	switch {
	case x.Redeemable && x.CurPrice >= 0.5:
		p.Status = "redeemable"
	case x.Redeemable || x.CurPrice == 0 && x.CurrentValue == 0:
		p.Status = "lost" // resolved against the position; nothing to redeem
	}
	return p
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

// Funding sums the owner wallet's Hyperliquid funding payments for a coin in
// a window (received +, paid −).
func (b *Book) Funding(ctx context.Context, coin string, from, to time.Time) (float64, bool) {
	if b == nil || b.HL == nil {
		return 0, false
	}
	w, err := b.Wallets(ctx)
	if err != nil || w.Owner == "" {
		return 0, false
	}
	ps, err := b.HL.UserFunding(ctx, w.Owner, from, to)
	if err != nil {
		return 0, false
	}
	sum := 0.0
	for _, p := range ps {
		if strings.EqualFold(p.Coin, coin) {
			sum += p.USD
		}
	}
	return sum, true
}

// markReviews flags open Polymarket positions whose market has a proposed
// or disputed outcome: they settle soon, or late.
func (b *Book) markReviews(ctx context.Context, s *Snapshot) {
	var conds []string
	seen := map[string]bool{}
	for _, p := range s.Positions {
		if p.Venue == "polymarket" && p.Status == "open" && p.ConditionID != "" && !seen[p.ConditionID] {
			seen[p.ConditionID] = true
			conds = append(conds, p.ConditionID)
		}
	}
	if len(conds) == 0 {
		return
	}
	ms, err := b.PM.MarketsByCondition(ctx, conds)
	if err != nil {
		return
	}
	reviews := map[string]*polymarket.Review{}
	for cond, m := range ms {
		if m.UMAStatus == "" || m.UMAStatus == "resolved" {
			continue
		}
		if v, err := b.PM.Review(ctx, m, time.Now()); err == nil && (v.State == "proposed" || v.State == "disputed") {
			reviews[cond] = v
		}
	}
	for i := range s.Positions {
		p := &s.Positions[i]
		if v := reviews[strings.ToLower(p.ConditionID)]; v != nil && p.Venue == "polymarket" {
			p.Resolution, p.ResolutionNote = v.State, v.Summary
		}
	}
}

// simulatedSnapshot is the account of a self-hosted service that simulates:
// its runs' open positions, valued at their last mark, and their trades.
func (b *Book) simulatedSnapshot(ctx context.Context, s *Snapshot, sim *miramarket.SimulatedBook) *Snapshot {
	num := func(m map[string]any, k string) float64 { f, _ := m[k].(float64); return f }
	str := func(m map[string]any, k string) string { v, _ := m[k].(string); return v }
	// A Polymarket outcome token is named by its market and outcome; one that
	// cannot be looked up keeps its token id.
	type named struct{ market, outcome, slug, conditionID, end string }
	names := map[string]named{}
	name := func(venue, token string) named {
		if venue != "polymarket" || b.PM == nil {
			return named{}
		}
		if n, ok := names[token]; ok {
			return n
		}
		var n named
		if m, err := b.PM.Resolve(ctx, token); err == nil {
			n = named{market: m.Question, slug: m.Slug, conditionID: m.ConditionID, end: m.EndDate}
			for i, id := range m.TokenIDs {
				if id == token && i < len(m.Outcomes) {
					n.outcome = m.Outcomes[i]
				}
			}
		}
		names[token] = n
		return n
	}
	for _, p := range sim.Positions {
		venue, market := simulatedMarket(str(p, "venue"), str(p, "tokenId"))
		outcome := str(p, "perpSide")
		n := name(venue, str(p, "tokenId"))
		if n.market != "" {
			market, outcome = n.market, n.outcome
		}
		pos := Position{Wallet: "simulated", Venue: venue, Market: market, Outcome: outcome, Slug: n.slug, ConditionID: n.conditionID, EndDate: n.end,
			Asset: str(p, "tokenId"), Size: num(p, "shares"), AvgPrice: num(p, "fillPriceUsd"), Price: num(p, "lastMarkPriceUsd"),
			CostUSD: round(num(p, "costBasisUsd"), 4), ValueUSD: round(num(p, "valueUsd"), 4), PnLUSD: round(num(p, "unrealizedPnlUsd"), 4),
			Leverage: num(p, "leverage"), Status: "open"}
		// The service marks only live runs (demo runs were priced by the
		// hosted app's browser), so an unmarked position is priced here from
		// the venue's book, as the Runs tab does. A perp is marked only when
		// its side is known: margin plus the move, never shares x price.
		if pos.Price == 0 {
			b.markSimulated(ctx, &pos, num(p, "bankedProceedsUsd"))
		}
		if pos.Price == 0 {
			pos.Price = pos.AvgPrice
		}
		if pos.CostUSD > 0 {
			pos.PnLPct = round(pos.PnLUSD/pos.CostUSD*100, 2)
		}
		s.Positions = append(s.Positions, pos)
		s.PositionsUSD += pos.ValueUSD
		s.OpenPnLUSD += pos.PnLUSD
	}
	for _, t := range sim.Trades {
		usd := num(t, "costBasisUsd")
		if v := num(t, "proceedsUsd"); v > 0 {
			usd = v
		}
		// A completed sell carries the cost of the slice it closed.
		if strings.EqualFold(str(t, "side"), "sell") && str(t, "status") == "completed" {
			s.RealizedUSD += num(t, "proceedsUsd") - num(t, "costBasisUsd") - num(t, "feePaidUsd")
		}
		venue, market := simulatedMarket("", str(t, "tokenId"))
		n := name(venue, str(t, "tokenId"))
		if n.market != "" {
			market = n.market
		}
		s.Activity = append(s.Activity, Fill{Time: int64(num(t, "at")) / 1000, Wallet: "simulated", Side: strings.ToUpper(str(t, "side")),
			Market: market, Outcome: n.outcome, Slug: n.slug, Price: num(t, "fillPriceUsd"), Size: num(t, "shareSize"), USD: round(usd, 4)})
	}
	s.PositionsUSD, s.OpenPnLUSD, s.RealizedUSD = round(s.PositionsUSD, 4), round(s.OpenPnLUSD, 4), round(s.RealizedUSD, 4)
	s.ByWallet = []WalletSummary{{Role: "simulated", Open: len(s.Positions), ValueUSD: s.PositionsUSD, OpenPnLUSD: s.OpenPnLUSD, RealizedUSD: s.RealizedUSD}}
	s.Notes = append(s.Notes, "Self-hosted Miramarket in simulate mode: these positions and trades are simulated on live prices; no funds are held.")
	return s
}

// simulatedMarket names a simulated position's venue and market from its
// token id as Miramarket reads it (lib/venueOfToken.ts): "hl:<coin>" or
// "hl:<dex>:<coin>" is a Hyperliquid perp, a 0x address a Base stock token,
// anything else a Polymarket outcome token.
func simulatedMarket(venue, token string) (string, string) {
	switch {
	case strings.HasPrefix(token, "hl:"):
		return "hyperliquid", strings.TrimPrefix(token, "hl:")
	case len(token) == 42 && strings.HasPrefix(token, "0x"):
		return "base_stocks", token
	case venue != "":
		return strings.ToLower(venue), token
	}
	return "polymarket", token
}

// markSimulated values an unmarked simulated position at the venue's
// current mid (Polymarket) or mark (a Hyperliquid perp of known side).
func (b *Book) markSimulated(ctx context.Context, pos *Position, banked float64) {
	switch {
	case pos.Venue == "polymarket" && b.PM != nil:
		book, err := b.PM.Book(ctx, pos.Asset)
		if err != nil || book == nil {
			return
		}
		mid := book.Mid
		if mid <= 0 && book.BestBid > 0 && book.BestAsk > 0 {
			mid = (book.BestBid + book.BestAsk) / 2
		}
		if mid <= 0 {
			return
		}
		pos.Price, pos.ValueUSD = mid, round(pos.Size*mid, 4)
		pos.PnLUSD = round(pos.ValueUSD-pos.CostUSD+banked, 4)
	case pos.Venue == "hyperliquid" && b.HL != nil && pos.AvgPrice > 0:
		sign := map[string]float64{"long": 1, "short": -1}[strings.ToLower(pos.Outcome)]
		if sign == 0 {
			return
		}
		_, p, err := b.HL.NormalizeCoin(ctx, strings.TrimPrefix(pos.Asset, "hl:"))
		if err != nil || p == nil || p.MarkPx <= 0 {
			return
		}
		pos.Price = p.MarkPx
		pos.PnLUSD = round(sign*(p.MarkPx-pos.AvgPrice)*pos.Size, 4)
		pos.ValueUSD = round(pos.CostUSD+pos.PnLUSD, 4)
	}
}
