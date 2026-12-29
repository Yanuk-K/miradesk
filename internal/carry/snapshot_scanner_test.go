package carry

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/strategy"
	"github.com/Yanuk-K/miradesk/internal/venues/basestocks"
	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
)

func fundingFixtures(now time.Time, days int, rate float64) []hyperliquid.Funding {
	var out []hyperliquid.Funding
	start := now.Add(-time.Duration(days) * 24 * time.Hour).Truncate(time.Hour)
	for t := start; !t.After(now); t = t.Add(time.Hour) {
		out = append(out, hyperliquid.Funding{Time: t.UnixMilli(), Rate: rate, APR: rate * 24 * 365 * 100})
	}
	return out
}

func TestTakeSnapshotMeasuredQuoteAndNullMissing(t *testing.T) {
	now := time.Date(2026, 12, 29, 22, 58, 0, 0, time.UTC)
	tok, _ := basestocks.Lookup("NVDA")
	depth := 207031.25
	quoted := &basestocks.TokenRoundTrip{
		Symbol: "NVDAc", TokenAddress: tok.Address, Pool: tok.Pool, PoolType: basestocks.PoolTypeSlipstream,
		Factory: basestocks.AeroCLFactory, PoolFeeBps: 2.25, TickSpacing: 10, Liquidity: "123456",
		MidPriceUSD: 140.0, NotionalUSD: 500, EntryUSD: 500, TokensOut: 3.57, ExitUSD: 499.77,
		EntryPriceUSD: 140.03, ExitPriceUSD: 139.97, EntryImpactBps: 0.03, ExitImpactBps: 0.03,
		PriceImpactBps: 0.06, RoundTripBps: 4.6, RoundTripCostUSD: 0.23, DepthCapBps: 100,
		DepthUSD: &depth, Block: 999, Source: "base_rpc:test", QuotedAt: now.Unix(),
	}
	deps := SnapshotDeps{
		Basis: func(_ context.Context, symbols []string, at time.Time) ([]markets.BasisRow, error) {
			v1 := 12.0
			v2 := -0.2
			return []markets.BasisRow{
				{Symbol: "NVDA", Token: "NVDAc", TokenPrice: 140, OraclePrice: 140.1, OracleAgeH: 5, PoolPremiumBps: 5,
					Perp: "xyz:NVDA", PerpMark: 139.8, FundingAPR: 5.5, Session: "closed", TokenVsPerp: &v1, PerpVsEquity: &v2},
				{Symbol: "GOOGL", Token: "GOOGLc", TokenPrice: 285, Perp: "xyz:GOOGL", PerpMark: 284.7, FundingAPR: 5.4, Session: "closed", TokenVsPerp: &v1},
			}, nil
		},
		PerpBook: func(_ context.Context, coin string) (*hyperliquid.Book, error) {
			return &hyperliquid.Book{Coin: coin, Bids: []hyperliquid.BookLevel{{Px: 139.79, Sz: 100, USD: 600000}},
				Asks: []hyperliquid.BookLevel{{Px: 139.81, Sz: 100, USD: 500000}}, Mid: 139.8, SpreadBps: 1.43}, nil
		},
		FundingHistory: func(_ context.Context, coin string, start time.Time) ([]hyperliquid.Funding, error) {
			return fundingFixtures(now, 31, 0.00001), nil
		},
		PerpTakerBps: func(_ context.Context, coin string) *float64 { return fp(0.9) },
		ResolveToken: func(_ context.Context, s string) (basestocks.Token, bool) { return basestocks.Lookup(s) },
		TokenQuote: func(_ context.Context, tok basestocks.Token, opts basestocks.QuoteOptions) (*basestocks.TokenRoundTrip, error) {
			if tok.Symbol == "NVDAc" {
				return quoted, nil
			}
			return nil, errors.New("quote rpc timeout")
		},
		Now: func() time.Time { return now },
	}
	rows, err := TakeSnapshot(context.Background(), deps, SnapshotOptions{Symbols: []string{"NVDA", "GOOGL"}, NotionalUSD: 500, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d", len(rows))
	}
	nvda := rows[0]
	if nvda.Symbol != "NVDA" || nvda.TS != (now.Unix()/3600)*3600 || nvda.PerpCoin != "xyz:NVDA" {
		t.Fatalf("nvda identity = %+v", nvda)
	}
	if nvda.TokenRoundTripBps == nil || *nvda.TokenRoundTripBps != 4.6 || nvda.TokenQuoteNotionalUSD == nil || *nvda.TokenQuoteNotionalUSD != 500 ||
		nvda.TokenQuoteEntryUSD == nil || *nvda.TokenQuoteEntryUSD != 500 || nvda.TokenQuoteExitUSD == nil || *nvda.TokenQuoteExitUSD != 499.77 ||
		nvda.TokenQuoteTokensOut == nil || *nvda.TokenQuoteTokensOut != 3.57 || nvda.TokenPoolType != basestocks.PoolTypeSlipstream ||
		nvda.TokenDepthUSD == nil || *nvda.TokenDepthUSD != 207031.25 || nvda.TokenQuoteSource == "" || nvda.TokenQuoteError != "" {
		t.Fatalf("token audit fields = %+v", nvda)
	}
	if nvda.FundMeanAPR == nil || nvda.FundMean7dAPR == nil || *nvda.FundMeanAPR < 8 || *nvda.FundMeanAPR > 9 || nvda.PerpSpreadBps == nil || *nvda.PerpSpreadBps != 1.43 {
		t.Fatalf("perp/funding fields = %+v", nvda)
	}
	if nvda.PerpBidDepthUSD == nil || *nvda.PerpBidDepthUSD != 600000 || nvda.PerpTakerBps == nil || *nvda.PerpTakerBps != 0.9 {
		t.Fatalf("book fields = %+v", nvda)
	}
	googl := rows[1]
	if googl.Symbol != "GOOGL" {
		t.Fatalf("order = %s", googl.Symbol)
	}
	if googl.TokenRoundTripBps != nil || googl.TokenDepthUSD != nil || googl.TokenQuoteError == "" || !strings.Contains(googl.TokenQuoteError, "timeout") {
		t.Fatalf("missing quote must stay NULL with error: %+v", googl)
	}
	// Report must leave GOOGL net outputs blank rather than assuming 10 bps.
	rep := BuildReport(rows, ReportOptions{HoldDays: 30})
	for _, r := range rep.RowsDetail {
		if r.Symbol == "GOOGL" && (r.NetFundingOnlyAPR != nil || r.TokenRoundTripBps != nil) {
			t.Fatalf("GOOGL got a fabricated net/quote: %+v", r)
		}
	}
}

func eligibleRow(symbol string) SnapshotRow {
	r := baseRow(symbol)
	return r
}

func TestScanEligibilityRulesAndCapacity(t *testing.T) {
	nvda := eligibleRow("NVDA")
	// Metrics: funding7=7, funding30=8, basis=10, tokenRT=4.6, taker=0.9, spread=0.7,
	// totalRT=7.1, expected funding over 30d = 8*30/365=0.657534%, net=0.657534-0.071=0.586534%.
	lowFund := eligibleRow("MU")
	lowFund.FundMean7dAPR = fp(3.0)
	wideBasis := eligibleRow("GOOGL")
	wideBasis.TokenVsPerpBps = fp(150)
	noQuote := eligibleRow("TSLA")
	noQuote.TokenRoundTripBps = nil
	noQuote.TokenDepthUSD = nil
	noQuote.TokenQuoteError = "rpc failed"
	shallow := eligibleRow("AAPL")
	shallow.TokenDepthUSD = fp(100)
	shallow.PerpBidDepthUSD = fp(400)
	shallow.PerpAskDepthUSD = fp(400)
	res := ScanSnapshot([]SnapshotRow{nvda, lowFund, wideBasis, noQuote, shallow}, DefaultRules(), 500)
	if len(res.Eligible) != 1 || res.Eligible[0].Symbol != "NVDA" {
		t.Fatalf("eligible = %+v", res.Eligible)
	}
	c := res.Eligible[0]
	if c.TotalRoundTripBps == nil || *c.TotalRoundTripBps != 7.1 {
		t.Fatalf("total round trip = %v", c.TotalRoundTripBps)
	}
	if c.BreakEvenDays == nil || *c.BreakEvenDays < 3.2 || *c.BreakEvenDays > 3.3 {
		t.Fatalf("break even = %v, want ~3.24 days", c.BreakEvenDays)
	}
	if c.ExpectedFundingHoldPct == nil || *c.ExpectedFundingHoldPct != 0.6575 {
		t.Fatalf("expected funding = %v", c.ExpectedFundingHoldPct)
	}
	if c.NetHoldPct == nil || *c.NetHoldPct != 0.5865 {
		t.Fatalf("net hold = %v", c.NetHoldPct)
	}
	if c.CapacityUSD == nil || *c.CapacityUSD != 200000 || c.DepthNotionalMultiple == nil || *c.DepthNotionalMultiple != 400 {
		t.Fatalf("capacity = %v %v", c.CapacityUSD, c.DepthNotionalMultiple)
	}
	rej := map[string]string{}
	for _, r := range res.Rejected {
		rej[r.Symbol] = strings.Join(r.Reasons, ",")
	}
	if !strings.Contains(rej["MU"], "funding_7d_below_threshold") {
		t.Fatalf("MU reasons = %q", rej["MU"])
	}
	if !strings.Contains(rej["GOOGL"], "basis_outside_band") {
		t.Fatalf("GOOGL reasons = %q", rej["GOOGL"])
	}
	if !strings.Contains(rej["TSLA"], "missing_token_round_trip_bps") || !strings.Contains(rej["TSLA"], "missing_token_depth") {
		t.Fatalf("TSLA reasons = %q", rej["TSLA"])
	}
	if !strings.Contains(rej["AAPL"], "token_depth_below_notional") || !strings.Contains(rej["AAPL"], "perp_depth_below_notional") {
		t.Fatalf("AAPL reasons = %q", rej["AAPL"])
	}
}

type carryResolver struct{}

func (carryResolver) ResolveMarket(_ context.Context, venue, market, outcome string) (*strategy.ResolvedMarket, error) {
	venue = strategy.NormalizeVenue(venue)
	switch venue {
	case strategy.VenueBaseStocks:
		tok, ok := basestocks.Lookup(market)
		if !ok {
			return nil, errors.New("unknown stock " + market)
		}
		return &strategy.ResolvedMarket{Venue: venue, MarketID: tok.Address, TokenID: tok.Address,
			Outcome: "LONG", Label: tok.Symbol, Price: 140}, nil
	case strategy.VenueHyperliquid:
		coin := market
		if !strings.Contains(coin, ":") {
			coin = "xyz:" + strings.ToUpper(coin)
		}
		return &strategy.ResolvedMarket{Venue: venue, MarketID: "hl:" + coin, TokenID: "hl:" + coin,
			Outcome: strings.ToUpper(outcome), Label: coin, Price: 140, MaxLeverage: 10}, nil
	}
	return nil, errors.New("unexpected venue " + venue)
}

func TestCompileCarryCandidateIsHedgedPairDemo(t *testing.T) {
	cand := evaluateCandidate(eligibleRow("NVDA"), DefaultRules(), 500)
	if !cand.Eligible {
		t.Fatalf("fixture not eligible: %v", cand.Reasons)
	}
	comp, err := CompileCandidate(context.Background(), cand, CompileOptions{Now: time.Now(), LegNotionalUSD: 500}, carryResolver{})
	if err != nil {
		t.Fatal(err)
	}
	if comp.Shape.Class != strategy.ShapeHedgedPair || !comp.Shape.Hedged {
		t.Fatalf("shape = %+v", comp.Shape)
	}
	if !comp.Validation.Valid || !comp.Strategy.IsDemo {
		t.Fatalf("valid=%v demo=%v errors=%v", comp.Validation.Valid, comp.Strategy.IsDemo, comp.Validation.Errors)
	}
	if comp.Strategy.PrincipalUSD != 1000 {
		t.Fatalf("principal = %v, want 1000 (2 x $500 leg notional)", comp.Strategy.PrincipalUSD)
	}
	if comp.Spec == nil || len(comp.Spec.Legs) != 2 {
		t.Fatalf("spec legs = %+v", comp.Spec)
	}
	if comp.Spec.Legs[0].Venue != strategy.VenueBaseStocks || comp.Spec.Legs[0].Outcome != "LONG" || comp.Spec.Legs[1].Venue != strategy.VenueHyperliquid ||
		comp.Spec.Legs[1].Outcome != "SHORT" || comp.Spec.Legs[1].Leverage != 1 {
		t.Fatalf("legs = %+v", comp.Spec.Legs)
	}
	if comp.Labels["BASE_STOCKS|"+mustToken(t, "NVDA").Address] == "" || comp.Labels["HYPERLIQUID|hl:xyz:NVDA"] == "" {
		t.Fatalf("labels = %v", comp.Labels)
	}
	// Ineligible candidates cannot compile.
	cand.Eligible = false
	if _, err := CompileCandidate(context.Background(), cand, CompileOptions{Now: time.Now()}, carryResolver{}); err == nil {
		t.Fatal("ineligible candidate compiled")
	}
	// Non-xyz perp is refused.
	bad := evaluateCandidate(eligibleRow("NVDA"), DefaultRules(), 500)
	bad.PerpCoin = "flx:NVDA"
	if _, err := CompileCandidate(context.Background(), bad, CompileOptions{Now: time.Now()}, carryResolver{}); err == nil || !strings.Contains(err.Error(), "xyz") {
		t.Fatalf("non-xyz perp error = %v", err)
	}
}

func mustToken(t *testing.T, s string) basestocks.Token {
	t.Helper()
	tok, ok := basestocks.Lookup(s)
	if !ok {
		t.Fatal("missing token " + s)
	}
	return tok
}
