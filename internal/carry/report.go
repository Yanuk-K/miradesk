package carry

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
)

// ReportOptions configures the net-carry report.
type ReportOptions struct {
	HoldDays             float64 `json:"hold_days"`
	PerpTakerBpsFallback float64 `json:"perp_taker_bps_fallback"`
	NotionalUSD          float64 `json:"notional_usd"`
}

func (o ReportOptions) withDefaults() ReportOptions {
	if o.HoldDays <= 0 {
		o.HoldDays = DefaultHoldDays
	}
	if o.PerpTakerBpsFallback <= 0 {
		o.PerpTakerBpsFallback = DefaultPerpTakerBps
	}
	if o.NotionalUSD <= 0 {
		o.NotionalUSD = DefaultNotionalUSD
	}
	return o
}

// ReportRow is one symbol's latest point-in-time snapshot with the measured
// token round trip plugged into the net-carry model. When a required input is
// missing the dependent metric stays nil rather than falling back to the old
// 10 bps/side token assumption.
type ReportRow struct {
	Symbol   string `json:"symbol"`
	Token    string `json:"token,omitempty"`
	Session  string `json:"session,omitempty"`
	TS       int64  `json:"ts"`
	TakenAt  int64  `json:"taken_at"`
	PerpCoin string `json:"perp_coin,omitempty"`

	TokenPrice     *float64 `json:"token_price,omitempty"`
	OraclePrice    *float64 `json:"oracle_price,omitempty"`
	OracleAgeH     *float64 `json:"oracle_age_h,omitempty"`
	PremiumBps     *float64 `json:"premium_bps,omitempty"`
	PerpMark       *float64 `json:"perp_mark,omitempty"`
	BasisBps       *float64 `json:"basis_bps,omitempty"` // token vs perp
	FundingNowAPR  *float64 `json:"funding_now_apr_pct,omitempty"`
	FundMean7dAPR  *float64 `json:"fund_mean_7d_apr_pct,omitempty"`
	FundMean30dAPR *float64 `json:"fund_mean_30d_apr_pct,omitempty"` // v1 fund_mean_apr_pct
	FundPctPos     *float64 `json:"fund_pct_pos,omitempty"`
	FundStdevAPR   *float64 `json:"fund_stdev_apr_pct,omitempty"`
	FundHours      *int64   `json:"fund_hours,omitempty"`

	PerpBid         *float64 `json:"perp_bid,omitempty"`
	PerpAsk         *float64 `json:"perp_ask,omitempty"`
	PerpSpreadBps   *float64 `json:"perp_spread_bps,omitempty"`
	PerpTakerBps    *float64 `json:"perp_taker_bps,omitempty"`
	PerpBidDepthUSD *float64 `json:"perp_bid_depth_usd,omitempty"`
	PerpAskDepthUSD *float64 `json:"perp_ask_depth_usd,omitempty"`
	PerpDepthUSD    *float64 `json:"perp_depth_usd,omitempty"`

	TokenPool          string   `json:"token_pool,omitempty"`
	TokenPoolType      string   `json:"token_pool_type,omitempty"`
	TokenPoolFeeBps    *float64 `json:"token_pool_fee_bps,omitempty"`
	TokenNotionalUSD   *float64 `json:"token_quote_notional_usd,omitempty"`
	TokenEntryUSD      *float64 `json:"token_quote_entry_usd,omitempty"`
	TokenTokensOut     *float64 `json:"token_quote_tokens_out,omitempty"`
	TokenExitUSD       *float64 `json:"token_quote_exit_usd,omitempty"`
	TokenMidPrice      *float64 `json:"token_quote_mid_price,omitempty"`
	TokenEntryPrice    *float64 `json:"token_quote_entry_price,omitempty"`
	TokenExitPrice     *float64 `json:"token_quote_exit_price,omitempty"`
	TokenEntryImpact   *float64 `json:"token_quote_entry_impact_bps,omitempty"`
	TokenExitImpact    *float64 `json:"token_quote_exit_impact_bps,omitempty"`
	TokenImpactBps     *float64 `json:"token_quote_impact_bps,omitempty"`
	TokenRoundTripBps  *float64 `json:"token_round_trip_bps,omitempty"`
	TokenRoundTripCost *float64 `json:"token_round_trip_cost_usd,omitempty"`
	TokenDepthUSD      *float64 `json:"token_depth_usd,omitempty"`
	TokenDepthCapBps   *float64 `json:"token_depth_cap_bps,omitempty"`
	TokenDepthCapped   *bool    `json:"token_depth_capped,omitempty"`
	TokenQuoteSource   string   `json:"token_quote_source,omitempty"`
	TokenQuoteBlock    *int64   `json:"token_quote_block,omitempty"`
	TokenQuoteAt       *int64   `json:"token_quote_at,omitempty"`
	TokenQuoteError    string   `json:"token_quote_error,omitempty"`

	RTCostBps             *float64 `json:"round_trip_cost_bps,omitempty"`
	CostAnnPct            *float64 `json:"cost_annualised_pct,omitempty"`
	BasisAnnPct           *float64 `json:"basis_annualised_pct,omitempty"`
	NetFundingOnlyAPR     *float64 `json:"net_funding_only_apr_pct,omitempty"`
	NetBasisConvergesAPR  *float64 `json:"net_basis_converges_apr_pct,omitempty"`
	CapacityUSD           *float64 `json:"capacity_usd,omitempty"`
	CapacityLimitedBy     string   `json:"capacity_limited_by,omitempty"`
	DepthNotionalMultiple *float64 `json:"depth_notional_multiple,omitempty"`
	Missing               []string `json:"missing,omitempty"`
}

// CarryReport is the machine-readable net-carry report.
type CarryReport struct {
	AsOf              int64       `json:"as_of,omitempty"`
	HoldDays          float64     `json:"hold_days"`
	Rows              int         `json:"rows"`
	Buckets           int         `json:"hourly_buckets,omitempty"`
	CostModel         string      `json:"cost_model"`
	CapacityModel     string      `json:"capacity_model"`
	PerpTakerFallback float64     `json:"perp_taker_bps_fallback"`
	RowsDetail        []ReportRow `json:"rows_detail"`
}

// BuildReport computes the net-carry table from latest snapshot rows.
func BuildReport(rows []SnapshotRow, opts ReportOptions) *CarryReport {
	opts = opts.withDefaults()
	rep := &CarryReport{
		HoldDays: opts.HoldDays, Rows: len(rows),
		PerpTakerFallback: opts.PerpTakerBpsFallback,
		CostModel: "round_trip_cost_bps = measured token round-trip bps + 2 * perp taker bps + perp top-of-book spread bps; " +
			"cost and basis are annualised over hold_days; netFund = trailing-30d mean funding APR - annualised cost; " +
			"netConv = netFund - annualised basis (positive token premium converges to 0). Returns are on per-leg notional; " +
			"at 1x perp margin cash capital is 2x leg notional.",
		CapacityModel: "per-name capacity = min(measured token depth within depth cap, perp top-10 min(bid,ask) depth); " +
			"token depth is the largest round-trip notional whose measured cost stays within the snapshot's depth cap",
	}
	for _, r := range rows {
		if r.TakenAt > rep.AsOf {
			rep.AsOf = r.TakenAt
		}
		rr := ReportRow{
			Symbol: r.Symbol, Token: r.Token, Session: r.Session, TS: r.TS, TakenAt: r.TakenAt, PerpCoin: r.PerpCoin,
			TokenPrice: r.TokenPrice, OraclePrice: r.OraclePrice, OracleAgeH: r.OracleAgeH, PremiumBps: r.PremiumBps,
			PerpMark: r.PerpMark, BasisBps: r.TokenVsPerpBps, FundingNowAPR: r.FundingAPR,
			FundMean7dAPR: r.FundMean7dAPR, FundMean30dAPR: r.FundMeanAPR,
			FundPctPos: r.FundPctPos, FundStdevAPR: r.FundStdevAPR, FundHours: r.FundHours,
			PerpBid: r.PerpBid, PerpAsk: r.PerpAsk, PerpSpreadBps: r.PerpSpreadBps, PerpTakerBps: r.PerpTakerBps,
			PerpBidDepthUSD: r.PerpBidDepthUSD, PerpAskDepthUSD: r.PerpAskDepthUSD,
			TokenPool: r.TokenPool, TokenPoolType: r.TokenPoolType, TokenPoolFeeBps: r.TokenPoolFeeBps,
			TokenNotionalUSD: r.TokenQuoteNotionalUSD, TokenEntryUSD: r.TokenQuoteEntryUSD,
			TokenTokensOut: r.TokenQuoteTokensOut, TokenExitUSD: r.TokenQuoteExitUSD,
			TokenMidPrice: r.TokenQuoteMidPrice, TokenEntryPrice: r.TokenQuoteEntryPrice,
			TokenExitPrice: r.TokenQuoteExitPrice, TokenEntryImpact: r.TokenQuoteEntryImpact,
			TokenExitImpact: r.TokenQuoteExitImpact, TokenImpactBps: r.TokenQuoteImpactBps,
			TokenRoundTripBps: r.TokenRoundTripBps, TokenRoundTripCost: r.TokenRoundTripCostUSD,
			TokenDepthUSD: r.TokenDepthUSD, TokenDepthCapBps: r.TokenDepthCapBps, TokenDepthCapped: r.TokenDepthCapped,
			TokenQuoteSource: r.TokenQuoteSource, TokenQuoteBlock: r.TokenQuoteBlock, TokenQuoteAt: r.TokenQuoteAt,
			TokenQuoteError: r.TokenQuoteError,
		}
		missing := []string{}
		if r.TokenVsPerpBps == nil {
			missing = append(missing, "basis")
		}
		if r.FundMeanAPR == nil {
			missing = append(missing, "fund_mean_30d")
		}
		if r.TokenRoundTripBps == nil {
			missing = append(missing, "token_round_trip_bps")
			if r.TokenQuoteError != "" {
				rr.TokenQuoteError = r.TokenQuoteError
			}
		}
		// Perp spread: use the stored spread, or derive it from the stored
		// best bid/ask if the snapshot only captured the top of book.
		spread := r.PerpSpreadBps
		if spread == nil && r.PerpBid != nil && r.PerpAsk != nil && *r.PerpBid > 0 && *r.PerpAsk > 0 {
			mid := (*r.PerpBid + *r.PerpAsk) / 2
			s := (*r.PerpAsk - *r.PerpBid) / mid * 1e4
			spread = &s
			rr.PerpSpreadBps = spread
		}
		if spread == nil {
			missing = append(missing, "perp_spread")
		}
		taker := r.PerpTakerBps
		if taker == nil {
			v := opts.PerpTakerBpsFallback
			taker = &v
		}
		rr.PerpTakerBps = taker

		// Capacity / depth is reported even when the net model lacks an input.
		perpDepth := minPair(r.PerpBidDepthUSD, r.PerpAskDepthUSD)
		rr.PerpDepthUSD = perpDepth
		if r.TokenDepthUSD != nil && perpDepth != nil {
			cap := math.Min(*r.TokenDepthUSD, *perpDepth)
			rr.CapacityUSD = &cap
			if *r.TokenDepthUSD <= *perpDepth {
				rr.CapacityLimitedBy = "token"
			} else {
				rr.CapacityLimitedBy = "perp"
			}
		} else if r.TokenDepthUSD != nil {
			c := *r.TokenDepthUSD
			rr.CapacityUSD = &c
			rr.CapacityLimitedBy = "token"
			missing = append(missing, "perp_depth")
		} else if perpDepth != nil {
			c := *perpDepth
			rr.CapacityUSD = &c
			rr.CapacityLimitedBy = "perp"
			missing = append(missing, "token_depth")
		} else {
			missing = append(missing, "capacity_depth")
		}
		if rr.CapacityUSD != nil {
			notional := opts.NotionalUSD
			if r.TokenQuoteNotionalUSD != nil && *r.TokenQuoteNotionalUSD > 0 {
				notional = *r.TokenQuoteNotionalUSD
			}
			if notional > 0 {
				mult := *rr.CapacityUSD / notional
				rr.DepthNotionalMultiple = &mult
			}
		}

		if r.TokenRoundTripBps != nil && r.FundMeanAPR != nil && spread != nil && r.TokenVsPerpBps != nil {
			rt := *r.TokenRoundTripBps + 2*(*taker) + *spread
			rr.RTCostBps = fptr(round(rt, 4))
			costAnn := (rt / 100) * (365 / opts.HoldDays)
			rr.CostAnnPct = fptr(round(costAnn, 4))
			basisAnn := (*r.TokenVsPerpBps / 100) * (365 / opts.HoldDays)
			rr.BasisAnnPct = fptr(round(basisAnn, 4))
			nf := *r.FundMeanAPR - costAnn
			nc := nf - basisAnn
			rr.NetFundingOnlyAPR = fptr(round(nf, 4))
			rr.NetBasisConvergesAPR = fptr(round(nc, 4))
		} else {
			if r.FundMeanAPR == nil {
				missing = append(missing, "net_funding_only")
			} else {
				// Funding-only can still be computed only when token cost and
				// spread exist; otherwise mark the net outputs missing.
				missing = append(missing, "net_outputs")
			}
		}
		rr.Missing = missing
		rep.RowsDetail = append(rep.RowsDetail, rr)
	}
	return rep
}

func minPair(a, b *float64) *float64 {
	switch {
	case a == nil && b == nil:
		return nil
	case a == nil:
		v := *b
		return &v
	case b == nil:
		v := *a
		return &v
	default:
		v := math.Min(*a, *b)
		return &v
	}
}

// BuildReportFromLedger opens the ledger, reads latest rows and builds the
// report with bucket count metadata.
func BuildReportFromLedger(ctx context.Context, l *Ledger, opts ReportOptions) (*CarryReport, error) {
	if l == nil {
		return nil, errors.New("carry report: nil ledger")
	}
	rows, err := l.LatestRows(ctx)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errors.New("carry report: no snapshots in ledger")
	}
	rep := BuildReport(rows, opts)
	if n, err := l.Buckets(ctx); err == nil {
		rep.Buckets = n
	}
	return rep, nil
}

// FormatReportText renders a human-readable table.
func FormatReportText(rep *CarryReport) string {
	if rep == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "carry report · latest snapshot as_of=%d · hold=%.0fd · rows=%d · buckets=%d\n", rep.AsOf, rep.HoldDays, rep.Rows, rep.Buckets)
	fmt.Fprintf(&b, "costs: measured token round-trip (on-chain quote) + 2x perp taker %.1f bps + perp spread; no 10 bps token assumption\n", rep.PerpTakerFallback)
	fmt.Fprintf(&b, "%s\n", rep.CostModel)
	fmt.Fprintf(&b, "%-5s %-6s %7s %8s %8s %8s %5s %5s %8s %8s %7s %9s %9s %9s %9s %9s %s\n",
		"sym", "sess", "basis", "fundNow", "mean7d", "mean30", "%+", "spr", "tokRTbps", "tokFee", "tokDepth", "perpDepth", "capacity", "netFund", "netConv", "capMult", "note")
	for _, r := range rep.RowsDetail {
		fmt.Fprintf(&b, "%-5s %-6s %7s %8s %8s %8s %5s %5s %8s %8s %7s %9s %9s %9s %9s %9s %s\n",
			r.Symbol, r.Session, fmtP(r.BasisBps, 1), fmtP(r.FundingNowAPR, 1), fmtP(r.FundMean7dAPR, 1), fmtP(r.FundMean30dAPR, 1),
			fmtPct(r.FundPctPos), fmtP(r.PerpSpreadBps, 1), fmtP(r.TokenRoundTripBps, 2), fmtP(r.TokenPoolFeeBps, 2),
			fmtUSD(r.TokenDepthUSD), fmtUSD(r.PerpDepthUSD), fmtUSD(r.CapacityUSD),
			fmtP(r.NetFundingOnlyAPR, 2), fmtP(r.NetBasisConvergesAPR, 2), fmtP(r.DepthNotionalMultiple, 1),
			reportNote(r))
	}
	b.WriteString("\nnetFund = trailing-30d mean funding APR minus annualised round-trip cost, basis unchanged at exit\n")
	b.WriteString("netConv = same, but a positive token premium (basis) converges to zero at exit; negative basis adds\n")
	b.WriteString("token depths are measured on-chain; perp depth is top-10 min(bid,ask); missing inputs leave net outputs blank ('—')\n")
	return b.String()
}

func reportNote(r ReportRow) string {
	if r.TokenQuoteError != "" {
		return "token quote error: " + r.TokenQuoteError
	}
	if len(r.Missing) > 0 {
		return "missing: " + strings.Join(r.Missing, ",")
	}
	return ""
}

func fmtP(p *float64, nd int) string {
	if p == nil {
		return "—"
	}
	return fmt.Sprintf("%.*f", nd, *p)
}

func fmtPct(p *float64) string {
	if p == nil {
		return "—"
	}
	return fmt.Sprintf("%.0f", *p*100)
}

func fmtUSD(p *float64) string {
	if p == nil {
		return "—"
	}
	v := *p
	switch {
	case math.Abs(v) >= 1e9:
		return fmt.Sprintf("%.1fB", v/1e9)
	case math.Abs(v) >= 1e6:
		return fmt.Sprintf("%.1fM", v/1e6)
	case math.Abs(v) >= 1e3:
		return fmt.Sprintf("%.1fk", v/1e3)
	default:
		return fmt.Sprintf("%.0f", v)
	}
}
