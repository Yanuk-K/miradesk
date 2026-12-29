package carry

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/venues/basestocks"
	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
)

// SnapshotOptions configures one point-in-time carry snapshot.
type SnapshotOptions struct {
	Symbols     []string // default: every tradable token in basestocks.Catalog
	NotionalUSD float64
	DepthCapBps float64
	DepthMaxUSD float64
	DepthSteps  int
	SkipDepth   bool
	FundingDays int
	Now         time.Time
}

func (o SnapshotOptions) withDefaults() SnapshotOptions {
	if o.NotionalUSD <= 0 {
		o.NotionalUSD = DefaultNotionalUSD
	}
	if o.DepthCapBps <= 0 {
		o.DepthCapBps = DefaultDepthCapBps
	}
	if o.DepthMaxUSD <= 0 {
		o.DepthMaxUSD = DefaultDepthMaxUSD
	}
	if o.DepthMaxUSD < o.NotionalUSD {
		o.DepthMaxUSD = o.NotionalUSD
	}
	if o.DepthSteps <= 0 {
		o.DepthSteps = 8
	}
	if o.FundingDays <= 0 {
		o.FundingDays = DefaultFundingLongDays
	}
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	return o
}

// SnapshotRow is one symbol at one hourly bucket. The first block mirrors the
// v1 ledger's carry_snapshots columns; the token_* block is the measured
// on-chain token round trip and depth. Nullable fields are pointers so a
// missing value is NULL in SQLite and null in JSON, never 0 or an estimate.
type SnapshotRow struct {
	TS      int64  `json:"ts"`
	TakenAt int64  `json:"taken_at"`
	Symbol  string `json:"symbol"`
	Token   string `json:"token,omitempty"`
	Session string `json:"session,omitempty"`

	TokenPrice     *float64 `json:"token_price,omitempty"`
	OraclePrice    *float64 `json:"oracle_price,omitempty"`
	OracleAgeH     *float64 `json:"oracle_age_h,omitempty"`
	PremiumBps     *float64 `json:"premium_bps,omitempty"`
	PerpCoin       string   `json:"perp_coin,omitempty"`
	PerpMark       *float64 `json:"perp_mark,omitempty"`
	FundingAPR     *float64 `json:"funding_apr_pct,omitempty"`
	FundingHourly  *float64 `json:"funding_hourly_rate,omitempty"`
	TokenVsPerpBps *float64 `json:"token_vs_perp_bps,omitempty"`
	PerpVsClosePct *float64 `json:"perp_vs_close_pct,omitempty"`

	PerpBid         *float64 `json:"perp_bid,omitempty"`
	PerpAsk         *float64 `json:"perp_ask,omitempty"`
	PerpSpreadBps   *float64 `json:"perp_spread_bps,omitempty"`
	PerpBidDepthUSD *float64 `json:"perp_bid_depth_usd,omitempty"`
	PerpAskDepthUSD *float64 `json:"perp_ask_depth_usd,omitempty"`
	PerpTakerBps    *float64 `json:"perp_taker_bps,omitempty"`

	FundMeanAPR   *float64 `json:"fund_mean_apr_pct,omitempty"` // 30d mean, v1 column
	FundMean7dAPR *float64 `json:"fund_mean_7d_apr_pct,omitempty"`
	FundStdevAPR  *float64 `json:"fund_stdev_apr_pct,omitempty"`
	FundPctPos    *float64 `json:"fund_pct_pos,omitempty"`
	FundHours     *int64   `json:"fund_hours,omitempty"`

	// Measured token-side round trip and its audit trail.
	TokenPool             string   `json:"token_pool,omitempty"`
	TokenPoolType         string   `json:"token_pool_type,omitempty"`
	TokenPoolFeeBps       *float64 `json:"token_pool_fee_bps,omitempty"`
	TokenQuoteNotionalUSD *float64 `json:"token_quote_notional_usd,omitempty"`
	TokenQuoteEntryUSD    *float64 `json:"token_quote_entry_usd,omitempty"`
	TokenQuoteTokensOut   *float64 `json:"token_quote_tokens_out,omitempty"`
	TokenQuoteExitUSD     *float64 `json:"token_quote_exit_usd,omitempty"`
	TokenQuoteMidPrice    *float64 `json:"token_quote_mid_price,omitempty"`
	TokenQuoteEntryPrice  *float64 `json:"token_quote_entry_price,omitempty"`
	TokenQuoteExitPrice   *float64 `json:"token_quote_exit_price,omitempty"`
	TokenQuoteEntryImpact *float64 `json:"token_quote_entry_impact_bps,omitempty"`
	TokenQuoteExitImpact  *float64 `json:"token_quote_exit_impact_bps,omitempty"`
	TokenQuoteImpactBps   *float64 `json:"token_quote_impact_bps,omitempty"`
	TokenRoundTripBps     *float64 `json:"token_round_trip_bps,omitempty"`
	TokenRoundTripCostUSD *float64 `json:"token_round_trip_cost_usd,omitempty"`
	TokenDepthUSD         *float64 `json:"token_depth_usd,omitempty"`
	TokenDepthCapBps      *float64 `json:"token_depth_cap_bps,omitempty"`
	TokenDepthCapped      *bool    `json:"token_depth_capped,omitempty"`
	TokenPoolLiquidity    string   `json:"token_pool_liquidity,omitempty"`
	TokenQuoteBlock       *int64   `json:"token_quote_block,omitempty"`
	TokenQuoteSource      string   `json:"token_quote_source,omitempty"`
	TokenQuoteAt          *int64   `json:"token_quote_at,omitempty"`
	TokenQuoteError       string   `json:"token_quote_error,omitempty"`
}

// SnapshotDeps are the data dependencies of TakeSnapshot. LiveSnapshotDeps
// wires them to the desk's existing venue clients; tests supply fixtures.
type SnapshotDeps struct {
	Basis          func(ctx context.Context, symbols []string, now time.Time) ([]markets.BasisRow, error)
	PerpBook       func(ctx context.Context, coin string) (*hyperliquid.Book, error)
	FundingHistory func(ctx context.Context, coin string, start time.Time) ([]hyperliquid.Funding, error)
	PerpTakerBps   func(ctx context.Context, coin string) *float64
	ResolveToken   func(ctx context.Context, symbol string) (basestocks.Token, bool)
	TokenQuote     func(ctx context.Context, tok basestocks.Token, opts basestocks.QuoteOptions) (*basestocks.TokenRoundTrip, error)
	Now            func() time.Time
}

// LiveSnapshotDeps wires SnapshotDeps to the live markets hub and Base RPC.
func LiveSnapshotDeps(hub *markets.Hub, quoter *basestocks.Quoter) SnapshotDeps {
	var quotesOnce sync.Once
	var quotesBySymbol map[string]basestocks.Quote
	loadQuotes := func(ctx context.Context) map[string]basestocks.Quote {
		quotesOnce.Do(func() {
			quotesBySymbol = map[string]basestocks.Quote{}
			if hub == nil || hub.BS == nil {
				return
			}
			if qs, err := hub.BS.Quotes(ctx); err == nil {
				for _, q := range qs {
					quotesBySymbol[strings.ToUpper(q.Symbol)] = q
				}
			}
		})
		return quotesBySymbol
	}
	var perpsOnce sync.Once
	var perpsByCoin map[string]float64
	loadPerpFees := func(ctx context.Context) map[string]float64 {
		perpsOnce.Do(func() {
			perpsByCoin = map[string]float64{}
			if hub == nil || hub.HL == nil {
				return
			}
			if ps, err := hub.HL.Perps(ctx); err == nil {
				for _, p := range ps {
					perpsByCoin[strings.ToLower(p.Coin)] = p.TakerFeeBps
				}
			}
		})
		return perpsByCoin
	}
	return SnapshotDeps{
		Basis: func(ctx context.Context, symbols []string, now time.Time) ([]markets.BasisRow, error) {
			if hub == nil {
				return nil, errors.New("markets hub is not configured")
			}
			return hub.StockBasis(ctx, markets.BasisOptions{Universe: "miramarket", Symbols: symbols}, now)
		},
		PerpBook: func(ctx context.Context, coin string) (*hyperliquid.Book, error) {
			if hub == nil || hub.HL == nil {
				return nil, errors.New("Hyperliquid client is not configured")
			}
			return hub.HL.L2Book(ctx, coin)
		},
		FundingHistory: func(ctx context.Context, coin string, start time.Time) ([]hyperliquid.Funding, error) {
			if hub == nil || hub.HL == nil {
				return nil, errors.New("Hyperliquid client is not configured")
			}
			return hub.HL.FundingHistory(ctx, coin, start)
		},
		PerpTakerBps: func(ctx context.Context, coin string) *float64 {
			m := loadPerpFees(ctx)
			if v, ok := m[strings.ToLower(coin)]; ok && v > 0 {
				return fptr(v)
			}
			return nil
		},
		ResolveToken: func(ctx context.Context, symbol string) (basestocks.Token, bool) {
			t, ok := basestocks.Lookup(symbol)
			if !ok {
				return basestocks.Token{}, false
			}
			if q, ok := loadQuotes(ctx)[strings.ToUpper(t.Symbol)]; ok {
				if q.Pool != "" {
					t.Pool = q.Pool
				}
			}
			return t, true
		},
		TokenQuote: func(ctx context.Context, tok basestocks.Token, opts basestocks.QuoteOptions) (*basestocks.TokenRoundTrip, error) {
			if quoter == nil {
				return nil, errors.New("Base RPC quoter is not configured")
			}
			return quoter.Quote(ctx, tok, opts)
		},
		Now: time.Now,
	}
}

// TakeSnapshot reads the live (or fixture) stock basis, perp book, trailing
// funding and size-aware token round trip for each requested symbol. Failures
// on one optional field leave that field NULL and record an error for the
// token quote; no value is interpolated or invented.
func TakeSnapshot(ctx context.Context, deps SnapshotDeps, opts SnapshotOptions) ([]SnapshotRow, error) {
	opts = opts.withDefaults()
	if deps.Basis == nil {
		return nil, errors.New("snapshot: basis source is not configured")
	}
	nowFn := deps.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := opts.Now
	if now.IsZero() {
		now = nowFn()
	}
	symbols := opts.Symbols
	if len(symbols) == 0 {
		for _, t := range basestocks.Catalog {
			if t.Pool != "" {
				symbols = append(symbols, t.Underlying)
			}
		}
	}
	resolve := deps.ResolveToken
	if resolve == nil {
		resolve = func(_ context.Context, s string) (basestocks.Token, bool) { return basestocks.Lookup(s) }
	}
	tokens := map[string]basestocks.Token{}
	var underlyings []string
	seen := map[string]bool{}
	for _, s := range symbols {
		if deps.ResolveToken != nil {
			if t, ok := resolve(ctx, s); ok {
				u := strings.ToUpper(t.Underlying)
				tokens[u] = t
				if !seen[u] {
					seen[u] = true
					underlyings = append(underlyings, u)
				}
				continue
			}
		}
		t, ok := basestocks.Lookup(s)
		if !ok {
			continue
		}
		u := strings.ToUpper(t.Underlying)
		tokens[u] = t
		if !seen[u] {
			seen[u] = true
			underlyings = append(underlyings, u)
		}
	}
	if len(underlyings) == 0 {
		return nil, errors.New("snapshot: no known symbols")
	}
	basisRows, err := deps.Basis(ctx, underlyings, now)
	if err != nil {
		return nil, fmt.Errorf("snapshot basis: %w", err)
	}
	ts := (now.Unix() / 3600) * 3600
	taken := now.Unix()
	var out []SnapshotRow
	fundingStart := now.Add(-time.Duration(opts.FundingDays) * 24 * time.Hour)
	for _, b := range basisRows {
		u := strings.ToUpper(b.Symbol)
		tok, ok := tokens[u]
		if !ok {
			continue
		}
		row := SnapshotRow{TS: ts, TakenAt: taken, Symbol: u, Token: tok.Symbol, Session: b.Session}
		row.TokenPrice = optF(b.TokenPrice)
		row.OraclePrice = optF(b.OraclePrice)
		row.OracleAgeH = optF(b.OracleAgeH)
		row.PremiumBps = optF(b.PoolPremiumBps)
		row.PerpCoin = b.Perp
		row.PerpMark = optF(b.PerpMark)
		row.FundingAPR = optF(b.FundingAPR)
		row.TokenVsPerpBps = b.TokenVsPerp
		row.PerpVsClosePct = b.PerpVsEquity

		if b.Perp != "" && deps.PerpBook != nil {
			if book, err := deps.PerpBook(ctx, b.Perp); err == nil && book != nil && len(book.Bids) > 0 && len(book.Asks) > 0 {
				row.PerpBid = optF(book.Bids[0].Px)
				row.PerpAsk = optF(book.Asks[0].Px)
				row.PerpSpreadBps = optF(book.SpreadBps)
				row.PerpBidDepthUSD = optF(topDepthUSD(book.Bids))
				row.PerpAskDepthUSD = optF(topDepthUSD(book.Asks))
				if row.PerpMark == nil && book.Mid > 0 {
					row.PerpMark = optF(book.Mid)
				}
			}
		}
		if b.Perp != "" && deps.PerpTakerBps != nil {
			row.PerpTakerBps = deps.PerpTakerBps(ctx, b.Perp)
		}
		if b.Perp != "" && deps.FundingHistory != nil {
			if pts, err := deps.FundingHistory(ctx, b.Perp, fundingStart); err == nil {
				applyFundingStats(&row, pts, now)
			}
		}
		// Token-side measured round trip. Missing quote stays NULL with the
		// error string recorded, never the old 10 bps assumption.
		row.TokenPool = tok.Pool
		row.TokenQuoteAt = optI64(now.Unix())
		if tok.Pool == "" {
			row.TokenQuoteError = "no Aerodrome pool for token"
		} else if deps.TokenQuote == nil {
			row.TokenQuoteError = "token quoter is not configured"
		} else {
			q, qerr := deps.TokenQuote(ctx, tok, basestocks.QuoteOptions{
				NotionalUSD: opts.NotionalUSD, DepthCapBps: opts.DepthCapBps,
				DepthMaxUSD: opts.DepthMaxUSD, DepthSteps: opts.DepthSteps, SkipDepth: opts.SkipDepth,
			})
			if qerr != nil {
				row.TokenQuoteError = qerr.Error()
			} else if q != nil {
				row.TokenPool = q.Pool
				row.TokenPoolType = q.PoolType
				row.TokenPoolFeeBps = optF(q.PoolFeeBps)
				row.TokenQuoteNotionalUSD = optF(q.NotionalUSD)
				row.TokenQuoteEntryUSD = optF(q.EntryUSD)
				row.TokenQuoteTokensOut = optF(q.TokensOut)
				row.TokenQuoteExitUSD = optF(q.ExitUSD)
				row.TokenQuoteMidPrice = optF(q.MidPriceUSD)
				row.TokenQuoteEntryPrice = optF(q.EntryPriceUSD)
				row.TokenQuoteExitPrice = optF(q.ExitPriceUSD)
				row.TokenQuoteEntryImpact = optF(q.EntryImpactBps)
				row.TokenQuoteExitImpact = optF(q.ExitImpactBps)
				row.TokenQuoteImpactBps = optF(q.PriceImpactBps)
				row.TokenRoundTripBps = optF(q.RoundTripBps)
				row.TokenRoundTripCostUSD = optF(q.RoundTripCostUSD)
				row.TokenDepthUSD = q.DepthUSD
				row.TokenDepthCapBps = optF(q.DepthCapBps)
				if q.DepthUSD != nil {
					row.TokenDepthCapped = &q.DepthCapped
				}
				row.TokenPoolLiquidity = q.Liquidity
				if q.Block > 0 {
					v := int64(q.Block)
					row.TokenQuoteBlock = &v
				}
				row.TokenQuoteSource = q.Source
			}
		}
		out = append(out, row)
	}
	return out, nil
}

func optF(v float64) *float64 {
	if v == 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}

func optI64(v int64) *int64 {
	if v == 0 {
		return nil
	}
	return &v
}

func topDepthUSD(levels []hyperliquid.BookLevel) float64 {
	n := min(len(levels), 10)
	var sum float64
	for i := 0; i < n; i++ {
		sum += levels[i].USD
	}
	return sum
}

// applyFundingStats fills the v1 funding fields plus the 7d mean from the
// hourly history returned up to asOf. Values are computed only from actual
// rows; with no rows nothing is written.
func applyFundingStats(row *SnapshotRow, pts []hyperliquid.Funding, asOf time.Time) {
	if len(pts) == 0 {
		return
	}
	asOfMs := asOf.UnixMilli()
	var all, short []float64
	var lastT int64
	var lastRate float64
	for _, f := range pts {
		if f.Time > asOfMs || f.Time <= 0 {
			continue
		}
		r := f.Rate
		if r == 0 && f.APR != 0 {
			r = f.APR / (24 * 365 * 100)
		}
		all = append(all, r)
		if f.Time > asOf.Add(-time.Duration(DefaultFundingShortDays)*24*time.Hour).UnixMilli() {
			short = append(short, r)
		}
		if f.Time >= lastT {
			lastT, lastRate = f.Time, r
		}
	}
	if len(all) == 0 {
		return
	}
	meanAPR := func(xs []float64) *float64 {
		if len(xs) == 0 {
			return nil
		}
		var s float64
		for _, r := range xs {
			s += r
		}
		return fptr(round((s/float64(len(xs)))*24*365*100, 4))
	}
	meanLong := meanAPR(all)
	row.FundMeanAPR = meanLong
	row.FundMean7dAPR = meanAPR(short)
	if meanLong != nil {
		var sum2 float64
		for _, r := range all {
			a := r * 24 * 365 * 100
			d := a - *meanLong
			sum2 += d * d
		}
		if len(all) > 1 {
			row.FundStdevAPR = fptr(round(math.Sqrt(sum2/float64(len(all)-1)), 4))
		}
	}
	pos := 0
	for _, r := range all {
		if r > 0 {
			pos++
		}
	}
	row.FundPctPos = fptr(round(float64(pos)/float64(len(all)), 4))
	row.FundHours = optI64(int64(len(all)))
	row.FundingHourly = fptr(round(lastRate, 10))
	row.FundingAPR = fptr(round(lastRate*24*365*100, 4))
}
