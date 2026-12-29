package carry

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/strategy"
	"github.com/Yanuk-K/miradesk/internal/venues/basestocks"
)

// Candidate is one scanned symbol with the rule decision and its measured
// cost/depth audit fields.
type Candidate struct {
	Symbol   string   `json:"symbol"`
	Token    string   `json:"token,omitempty"`
	PerpCoin string   `json:"perp_coin,omitempty"`
	Session  string   `json:"session,omitempty"`
	TS       int64    `json:"ts"`
	Eligible bool     `json:"eligible"`
	Action   string   `json:"action"` // paper_entry | rejected
	Reasons  []string `json:"reasons,omitempty"`

	BasisBps       *float64 `json:"basis_bps,omitempty"`
	FundingNowAPR  *float64 `json:"funding_now_apr_pct,omitempty"`
	FundMean7dAPR  *float64 `json:"fund_mean_7d_apr_pct,omitempty"`
	FundMean30dAPR *float64 `json:"fund_mean_30d_apr_pct,omitempty"`
	FundPctPos     *float64 `json:"fund_pct_pos,omitempty"`

	PerpTakerBps    *float64 `json:"perp_taker_bps_per_side,omitempty"`
	PerpSpreadBps   *float64 `json:"perp_spread_bps,omitempty"`
	PerpBidDepthUSD *float64 `json:"perp_bid_depth_usd,omitempty"`
	PerpAskDepthUSD *float64 `json:"perp_ask_depth_usd,omitempty"`
	PerpDepthUSD    *float64 `json:"perp_depth_usd,omitempty"`

	TokenPool           string   `json:"token_pool,omitempty"`
	TokenPoolType       string   `json:"token_pool_type,omitempty"`
	TokenPoolFeeBps     *float64 `json:"token_pool_fee_bps,omitempty"`
	TokenRoundTripBps   *float64 `json:"token_round_trip_bps,omitempty"`
	TokenQuoteImpactBps *float64 `json:"token_quote_impact_bps,omitempty"`
	TokenDepthUSD       *float64 `json:"token_depth_usd,omitempty"`
	TokenDepthCapBps    *float64 `json:"token_depth_cap_bps,omitempty"`
	TokenDepthCapped    *bool    `json:"token_depth_capped,omitempty"`
	TokenQuoteSource    string   `json:"token_quote_source,omitempty"`
	TokenQuoteAt        *int64   `json:"token_quote_at,omitempty"`
	TokenQuoteError     string   `json:"token_quote_error,omitempty"`

	TotalRoundTripBps      *float64 `json:"total_round_trip_bps,omitempty"`
	BreakEvenDays          *float64 `json:"break_even_days,omitempty"`
	ExpectedFundingHoldPct *float64 `json:"expected_funding_hold_pct,omitempty"`
	NetHoldPct             *float64 `json:"net_hold_pct,omitempty"`
	CapacityUSD            *float64 `json:"capacity_usd,omitempty"`
	CapacityLimitedBy      string   `json:"capacity_limited_by,omitempty"`
	DepthNotionalMultiple  *float64 `json:"depth_notional_multiple,omitempty"`
}

// ScanResult is the deterministic scanner output.
type ScanResult struct {
	At              int64       `json:"at"`
	NotionalUSD     float64     `json:"notional_usd"`
	Rules           Rules       `json:"rules"`
	EntryRules      []string    `json:"entry_rules"`
	ExitRules       []string    `json:"exit_rules"`
	ExecutionChecks []string    `json:"execution_checks"`
	Eligible        []Candidate `json:"eligible"`
	Rejected        []Candidate `json:"rejected"`
}

// ScanSnapshot evaluates every snapshot row against the exact backtest rules
// plus execution feasibility for the target notional (measured token depth
// and perp top-10 depth must cover the size). It is pure and deterministic.
func ScanSnapshot(rows []SnapshotRow, rules Rules, notional float64) *ScanResult {
	if rules.FundingShortDays == 0 && rules.FundingLongDays == 0 && rules.EntryFundingAPR == 0 {
		rules = DefaultRules()
	}
	rules = rules.withDefaults()
	if notional <= 0 {
		notional = DefaultNotionalUSD
	}
	res := &ScanResult{
		NotionalUSD: notional, Rules: rules,
		EntryRules: rules.EntryRulesText(), ExitRules: rules.ExitRulesText(),
		ExecutionChecks: []string{
			fmt.Sprintf("measured token round trip must exist and token depth (largest round-trip notional within its depth cap) must be >= $%.0f", notional),
			fmt.Sprintf("perp top-10 min(bid,ask) depth must be >= $%.0f", notional),
			"no LLM and no live order: eligible pairs are paper-posted only through the gated demo path",
		},
	}
	for _, r := range rows {
		if r.TakenAt > res.At {
			res.At = r.TakenAt
		}
		c := evaluateCandidate(r, rules, notional)
		if c.Eligible {
			res.Eligible = append(res.Eligible, c)
		} else {
			res.Rejected = append(res.Rejected, c)
		}
	}
	sort.SliceStable(res.Eligible, func(i, j int) bool {
		a, b := res.Eligible[i], res.Eligible[j]
		an, bn := -1e18, -1e18
		if a.NetHoldPct != nil {
			an = *a.NetHoldPct
		}
		if b.NetHoldPct != nil {
			bn = *b.NetHoldPct
		}
		if an == bn {
			return a.Symbol < b.Symbol
		}
		return an > bn
	})
	sort.SliceStable(res.Rejected, func(i, j int) bool { return res.Rejected[i].Symbol < res.Rejected[j].Symbol })
	return res
}

func evaluateCandidate(r SnapshotRow, rules Rules, notional float64) Candidate {
	c := Candidate{
		Symbol: r.Symbol, Token: r.Token, PerpCoin: r.PerpCoin, Session: r.Session, TS: r.TS,
		BasisBps: r.TokenVsPerpBps, FundingNowAPR: r.FundingAPR,
		FundMean7dAPR: r.FundMean7dAPR, FundMean30dAPR: r.FundMeanAPR, FundPctPos: r.FundPctPos,
		PerpTakerBps: r.PerpTakerBps, PerpSpreadBps: r.PerpSpreadBps,
		PerpBidDepthUSD: r.PerpBidDepthUSD, PerpAskDepthUSD: r.PerpAskDepthUSD,
		TokenPool: r.TokenPool, TokenPoolType: r.TokenPoolType, TokenPoolFeeBps: r.TokenPoolFeeBps,
		TokenRoundTripBps: r.TokenRoundTripBps, TokenQuoteImpactBps: r.TokenQuoteImpactBps,
		TokenDepthUSD: r.TokenDepthUSD, TokenDepthCapBps: r.TokenDepthCapBps, TokenDepthCapped: r.TokenDepthCapped,
		TokenQuoteSource: r.TokenQuoteSource, TokenQuoteAt: r.TokenQuoteAt, TokenQuoteError: r.TokenQuoteError,
	}
	var reasons []string
	entryOK, entryReasons := EvaluateEntry(rules, r.FundMean7dAPR, r.FundMeanAPR, r.TokenVsPerpBps)
	reasons = append(reasons, entryReasons...)
	if !entryOK && len(entryReasons) == 0 {
		reasons = append(reasons, "entry_rule_failed")
	}
	if r.TokenRoundTripBps == nil {
		reasons = append(reasons, "missing_token_round_trip_bps")
	}
	spread := r.PerpSpreadBps
	if spread == nil && r.PerpBid != nil && r.PerpAsk != nil && *r.PerpBid > 0 && *r.PerpAsk > 0 {
		mid := (*r.PerpBid + *r.PerpAsk) / 2
		v := (*r.PerpAsk - *r.PerpBid) / mid * 1e4
		spread = &v
		c.PerpSpreadBps = spread
	}
	if spread == nil {
		reasons = append(reasons, "missing_perp_spread")
	}
	taker := r.PerpTakerBps
	if taker == nil {
		v := rules.PerpTakerBps
		taker = &v
		c.PerpTakerBps = taker
	}
	perpDepth := minPair(r.PerpBidDepthUSD, r.PerpAskDepthUSD)
	c.PerpDepthUSD = perpDepth
	if r.TokenDepthUSD != nil && perpDepth != nil {
		capUSD := math.Min(*r.TokenDepthUSD, *perpDepth)
		c.CapacityUSD = &capUSD
		if *r.TokenDepthUSD <= *perpDepth {
			c.CapacityLimitedBy = "token"
		} else {
			c.CapacityLimitedBy = "perp"
		}
		c.DepthNotionalMultiple = fptr(round(capUSD/notional, 2))
	} else if r.TokenDepthUSD != nil {
		c.CapacityUSD = fptr(*r.TokenDepthUSD)
		c.CapacityLimitedBy = "token"
		c.DepthNotionalMultiple = fptr(round(*r.TokenDepthUSD/notional, 2))
	} else if perpDepth != nil {
		c.CapacityUSD = fptr(*perpDepth)
		c.CapacityLimitedBy = "perp"
		c.DepthNotionalMultiple = fptr(round(*perpDepth/notional, 2))
	}
	if r.TokenDepthUSD == nil {
		reasons = append(reasons, "missing_token_depth")
	} else if *r.TokenDepthUSD < notional {
		reasons = append(reasons, fmt.Sprintf("token_depth_below_notional(%.0f<%.0f)", *r.TokenDepthUSD, notional))
	}
	if perpDepth == nil {
		reasons = append(reasons, "missing_perp_depth")
	} else if *perpDepth < notional {
		reasons = append(reasons, fmt.Sprintf("perp_depth_below_notional(%.0f<%.0f)", *perpDepth, notional))
	}
	if r.TokenRoundTripBps != nil && spread != nil {
		total := *r.TokenRoundTripBps + 2*(*taker) + *spread
		c.TotalRoundTripBps = fptr(round(total, 4))
		if r.FundMeanAPR != nil && *r.FundMeanAPR > 0 {
			be := total * 365 / (*r.FundMeanAPR * 100)
			c.BreakEvenDays = fptr(round(be, 4))
			expFundPct := *r.FundMeanAPR * float64(rules.MaxHoldingDays) / 365
			c.ExpectedFundingHoldPct = fptr(round(expFundPct, 4))
			net := expFundPct - total/100
			c.NetHoldPct = fptr(round(net, 4))
		}
	}
	c.Reasons = reasons
	c.Eligible = len(reasons) == 0
	if c.Eligible {
		c.Action = "paper_entry"
	} else {
		c.Action = "rejected"
	}
	return c
}

// CompileOptions configures the two-leg carry strategy graph.
type CompileOptions struct {
	Now              time.Time
	LegNotionalUSD   float64
	PrincipalUSD     float64
	MaxHoldingDays   int
	TakeProfitROIPct float64
}

func (o CompileOptions) withDefaults() CompileOptions {
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	if o.LegNotionalUSD <= 0 {
		o.LegNotionalUSD = DefaultNotionalUSD
	}
	if o.PrincipalUSD <= 0 {
		o.PrincipalUSD = 2 * o.LegNotionalUSD
	}
	if o.MaxHoldingDays <= 0 {
		o.MaxHoldingDays = DefaultMaxHoldingDays
	}
	if o.TakeProfitROIPct <= 0 {
		o.TakeProfitROIPct = DefaultTakeProfitROIPct
	}
	return o
}

// Compilation is the compiled carry strategy and its honest shape.
type Compilation struct {
	Symbol        string             `json:"symbol"`
	Token         string             `json:"token"`
	PerpCoin      string             `json:"perp_coin"`
	Spec          *strategy.Spec     `json:"spec"`
	Strategy      *strategy.Strategy `json:"strategy"`
	Shape         strategy.Shape     `json:"shape"`
	Validation    strategy.Report    `json:"validation"`
	GraphExitNote string             `json:"graph_exit_note"`
	Labels        map[string]string  `json:"-"`
}

// CompileCandidate builds the 2-leg strategy (BUY Base stock token LONG +
// SHORT hl:xyz perp 1x) from an eligible scanner candidate and verifies it
// compiles valid as a genuine hedged_pair cross-venue graph. It is marked
// demo so the only posting path is paper.
func CompileCandidate(ctx context.Context, cand Candidate, opts CompileOptions, res strategy.Resolver) (*Compilation, error) {
	if !cand.Eligible {
		return nil, fmt.Errorf("carry %s is not eligible: %s", cand.Symbol, strings.Join(cand.Reasons, ", "))
	}
	if res == nil {
		return nil, errors.New("carry compile: resolver is not configured")
	}
	opts = opts.withDefaults()
	tok, ok := basestocks.Lookup(cand.Symbol)
	if !ok {
		return nil, fmt.Errorf("unknown tokenized stock %q", cand.Symbol)
	}
	if tok.Pool == "" {
		return nil, fmt.Errorf("%s has no Aerodrome pool", tok.Symbol)
	}
	perp := cand.PerpCoin
	if perp == "" {
		perp = "xyz:" + strings.ToUpper(tok.Underlying)
	}
	if !strings.HasPrefix(strings.ToLower(perp), "xyz:") {
		return nil, fmt.Errorf("carry perp %q is not an hl:xyz HIP-3 listing; the desk's carry compiler requires the xyz same-ticker perp", perp)
	}
	if _, ticker := splitCoin(perp); !strings.EqualFold(ticker, tok.Underlying) {
		return nil, fmt.Errorf("perp %q is not %s's same-ticker listing", perp, tok.Underlying)
	}
	at := opts.Now.Add(time.Duration(opts.MaxHoldingDays) * 24 * time.Hour).UTC().Format(time.RFC3339)
	tp := opts.TakeProfitROIPct
	spec := &strategy.Spec{
		Name: "edge-carry-" + strings.ToLower(tok.Underlying), PrincipalUSD: opts.PrincipalUSD, Demo: true,
		Legs: []strategy.LegSpec{
			{
				Venue: strategy.VenueBaseStocks, Market: tok.Underlying, Outcome: "LONG", AllocationPct: 50,
				TakeProfits: []strategy.ExitSpec{{ROIPct: tp}},
				TimeExit:    &strategy.CondSpec{Signal: "at_time", At: at},
			},
			{
				Venue: strategy.VenueHyperliquid, Market: perp, Outcome: "SHORT", AllocationPct: 50, Leverage: 1,
				TakeProfits: []strategy.ExitSpec{{ROIPct: tp}},
				TimeExit:    &strategy.CondSpec{Signal: "at_time", At: at},
			},
		},
	}
	s, cache, err := strategy.Compile(ctx, *spec, res)
	if err != nil {
		return nil, fmt.Errorf("compile carry %s: %w", cand.Symbol, err)
	}
	rep := strategy.Validate(s)
	if !rep.Valid {
		return nil, fmt.Errorf("compiled carry %s invalid: %s", cand.Symbol, strings.Join(rep.Errors, "; "))
	}
	shape := strategy.ClassifyStrategy(s)
	if shape.Class != strategy.ShapeHedgedPair || !shape.Hedged {
		return nil, fmt.Errorf("carry %s shape = %s (hedged=%v); expected genuine hedged_pair cross-venue pair", cand.Symbol, shape, shape.Hedged)
	}
	if err := verifyCarryLegs(s, tok, perp); err != nil {
		return nil, err
	}
	labels := map[string]string{
		strategy.VenueBaseStocks + "|" + tok.Symbol:     tok.Symbol,
		strategy.VenueBaseStocks + "|" + tok.Address:    tok.Symbol,
		strategy.VenueBaseStocks + "|" + tok.Underlying: tok.Symbol,
		strategy.VenueHyperliquid + "|hl:" + perp:       perp,
		strategy.VenueHyperliquid + "|" + perp:          perp,
	}
	_ = cache
	return &Compilation{
		Symbol: tok.Underlying, Token: tok.Symbol, PerpCoin: perp,
		Spec: spec, Strategy: s, Shape: shape, Validation: rep,
		GraphExitNote: "The demo graph enters immediately (the scanner already evaluated the entry rule) and encodes a protective +20% ROI take-profit and a max-hold time exit on both legs. Funding-flip and basis-blowout exits are desk-side rules in scan/report/backtest because Miramarket strategy conditions have no cross-venue funding/basis signal.",
		Labels:        labels,
	}, nil
}

func verifyCarryLegs(s *strategy.Strategy, tok basestocks.Token, perp string) error {
	buys := 0
	var stockLeg, perpLeg bool
	for i := range s.Nodes {
		n := &s.Nodes[i]
		if n.Type != "ACTION" || n.Action == nil || n.Action.ActionType != strategy.ActBuy {
			continue
		}
		buys++
		a := n.Action
		m := a.Target.Market
		if m == nil {
			return fmt.Errorf("carry leg %s has no market", n.NodeID)
		}
		switch a.Target.Venue {
		case strategy.VenueBaseStocks:
			if !strings.EqualFold(m.TokenID, tok.Address) || !strings.EqualFold(m.OutcomeToken, "LONG") || a.AllocationPct == nil || *a.AllocationPct != 50 {
				return fmt.Errorf("base stock carry leg is not LONG %s at 50%%, got %+v", tok.Symbol, a)
			}
			stockLeg = true
		case strategy.VenueHyperliquid:
			wantID := "hl:" + perp
			if !strings.EqualFold(m.TokenID, wantID) || !strings.EqualFold(m.OutcomeToken, "SHORT") ||
				a.Target.Leverage != 1 || a.AllocationPct == nil || *a.AllocationPct != 50 {
				return fmt.Errorf("perp carry leg is not SHORT %s 1x at 50%%, got %+v", wantID, a)
			}
			perpLeg = true
		default:
			return fmt.Errorf("unexpected venue %q in carry strategy", a.Target.Venue)
		}
	}
	if buys != 2 || !stockLeg || !perpLeg {
		return fmt.Errorf("carry strategy must have exactly 2 BUY legs (stock LONG + perp SHORT 1x); got buys=%d stock=%v perp=%v", buys, stockLeg, perpLeg)
	}
	if !s.IsDemo {
		return errors.New("carry strategy must be a demo (paper) strategy")
	}
	return nil
}

func splitCoin(coin string) (dex, ticker string) {
	s := strings.TrimPrefix(strings.TrimSpace(coin), "hl:")
	if i := strings.IndexByte(s, ':'); i > 0 {
		return s[:i], s[i+1:]
	}
	return "", s
}
