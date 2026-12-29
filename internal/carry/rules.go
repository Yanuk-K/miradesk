// Package carry implements the Base tokenized-stock <-> Hyperliquid HIP-3
// perp delta-neutral carry: size-aware on-chain token quotes, a point-in-time
// ledger and report, a deterministic scanner/compiler and a historical
// backtest. It never submits live orders; paper posting goes through the
// desk's existing gated demo path.
package carry

import (
	"fmt"
	"math"
	"time"
)

// Default assumptions and rule thresholds. Every one is configurable on the
// CLI; the defaults are the published rule set the backtest and scanner share.
const (
	DefaultNotionalUSD         = 500.0
	DefaultDepthCapBps         = 100.0
	DefaultDepthMaxUSD         = 1_000_000.0
	DefaultHoldDays            = 30.0
	DefaultFundingShortDays    = 7
	DefaultFundingLongDays     = 30
	DefaultEntryFundingAPR     = 5.0 // trailing 7d AND 30d mean funding APR must be >= this
	DefaultExitFundingAPR      = 0.0 // exit when either mean falls below this (funding flip at 0)
	DefaultEntryBasisMaxBps    = 100.0
	DefaultExitBasisBlowoutBps = 300.0
	DefaultMaxHoldingDays      = 30
	DefaultPerpTakerBps        = 0.9 // xyz HIP-3 growth-mode base taker fee per side
	DefaultTakeProfitROIPct    = 20.0
	CapitalPerLegMultiple      = 2.0 // 1x short perp locks 1x margin beside the long token: cash capital = 2 * leg notional
)

// Rules are the entry/exit parameters shared by the backtest and scanner.
type Rules struct {
	FundingShortDays    int     `json:"funding_short_lookback_days"`
	FundingLongDays     int     `json:"funding_long_lookback_days"`
	EntryFundingAPR     float64 `json:"entry_funding_apr_pct"`
	ExitFundingAPR      float64 `json:"exit_funding_apr_pct"`
	EntryBasisMaxBps    float64 `json:"entry_basis_abs_max_bps"`
	ExitBasisBlowoutBps float64 `json:"exit_basis_blowout_abs_bps"`
	MaxHoldingDays      int     `json:"max_holding_days"`
	PerpTakerBps        float64 `json:"perp_taker_bps_per_side"`
}

func DefaultRules() Rules {
	return Rules{
		FundingShortDays: DefaultFundingShortDays, FundingLongDays: DefaultFundingLongDays,
		EntryFundingAPR: DefaultEntryFundingAPR, ExitFundingAPR: DefaultExitFundingAPR,
		EntryBasisMaxBps: DefaultEntryBasisMaxBps, ExitBasisBlowoutBps: DefaultExitBasisBlowoutBps,
		MaxHoldingDays: DefaultMaxHoldingDays, PerpTakerBps: DefaultPerpTakerBps,
	}
}

func (r Rules) withDefaults() Rules {
	d := DefaultRules()
	if r.FundingShortDays <= 0 {
		r.FundingShortDays = d.FundingShortDays
	}
	if r.FundingLongDays <= 0 {
		r.FundingLongDays = d.FundingLongDays
	}
	if r.FundingLongDays < r.FundingShortDays {
		r.FundingLongDays = r.FundingShortDays
	}
	if r.EntryFundingAPR == 0 {
		r.EntryFundingAPR = d.EntryFundingAPR
	}
	if r.EntryBasisMaxBps <= 0 {
		r.EntryBasisMaxBps = d.EntryBasisMaxBps
	}
	if r.ExitBasisBlowoutBps <= 0 {
		r.ExitBasisBlowoutBps = d.ExitBasisBlowoutBps
	}
	if r.MaxHoldingDays <= 0 {
		r.MaxHoldingDays = d.MaxHoldingDays
	}
	if r.PerpTakerBps <= 0 {
		r.PerpTakerBps = d.PerpTakerBps
	}
	return r
}

// ValidateRules rejects nonsensical rule combinations before a run.
func (r Rules) Validate() error {
	if r.EntryFundingAPR < 0 {
		return fmt.Errorf("entry funding threshold must be >= 0")
	}
	if r.EntryBasisMaxBps <= 0 {
		return fmt.Errorf("entry basis band must be > 0 bps")
	}
	if r.ExitBasisBlowoutBps < r.EntryBasisMaxBps {
		return fmt.Errorf("exit basis blowout (%g bps) must be >= entry basis band (%g bps)", r.ExitBasisBlowoutBps, r.EntryBasisMaxBps)
	}
	if r.MaxHoldingDays <= 0 {
		return fmt.Errorf("max holding days must be > 0")
	}
	if r.PerpTakerBps < 0 {
		return fmt.Errorf("perp taker fee must be >= 0")
	}
	return nil
}

// EntryReason describes why a row is or is not eligible under Rules.
func EvaluateEntry(r Rules, fundingShortAPR, fundingLongAPR, basisBps *float64) (eligible bool, reasons []string) {
	r = r.withDefaults()
	if fundingShortAPR == nil {
		return false, []string{"missing_funding_7d"}
	}
	if fundingLongAPR == nil {
		return false, []string{"missing_funding_30d"}
	}
	if basisBps == nil {
		return false, []string{"missing_basis"}
	}
	if !(*fundingShortAPR >= r.EntryFundingAPR) {
		reasons = append(reasons, fmt.Sprintf("funding_7d_below_threshold(%.2f<%.2f)", *fundingShortAPR, r.EntryFundingAPR))
	}
	if !(*fundingLongAPR >= r.EntryFundingAPR) {
		reasons = append(reasons, fmt.Sprintf("funding_30d_below_threshold(%.2f<%.2f)", *fundingLongAPR, r.EntryFundingAPR))
	}
	if math.Abs(*basisBps) > r.EntryBasisMaxBps {
		reasons = append(reasons, fmt.Sprintf("basis_outside_band(|%.2f|>%.2f)", *basisBps, r.EntryBasisMaxBps))
	}
	return len(reasons) == 0, reasons
}

// EvaluateExit returns the exit reason ("" to keep holding) for an open
// position observed at a daily open with the given trailing funding and basis.
func EvaluateExit(r Rules, fundingShortAPR, fundingLongAPR, basisBps *float64, holdingDays float64) string {
	r = r.withDefaults()
	if fundingShortAPR != nil && *fundingShortAPR < r.ExitFundingAPR {
		return "funding_flip"
	}
	if fundingLongAPR != nil && *fundingLongAPR < r.ExitFundingAPR {
		return "funding_flip"
	}
	if fundingShortAPR == nil || fundingLongAPR == nil {
		return "funding_missing"
	}
	if basisBps != nil && math.Abs(*basisBps) > r.ExitBasisBlowoutBps {
		return "basis_blowout"
	}
	if holdingDays >= float64(r.MaxHoldingDays) {
		return "max_holding_days"
	}
	return ""
}

// ExitRulesText is the exact exit rule set printed with scan/backtest output.
func (r Rules) ExitRulesText() []string {
	r = r.withDefaults()
	return []string{
		fmt.Sprintf("funding flip: trailing %dd or %dd mean funding APR below %.2f%%", r.FundingShortDays, r.FundingLongDays, r.ExitFundingAPR),
		fmt.Sprintf("basis blowout: |token vs perp basis| > %.0f bps", r.ExitBasisBlowoutBps),
		fmt.Sprintf("max holding: %d calendar days", r.MaxHoldingDays),
	}
}

// EntryRulesText is the exact entry rule set printed with scan/backtest output.
func (r Rules) EntryRulesText() []string {
	r = r.withDefaults()
	return []string{
		fmt.Sprintf("trailing %dd mean funding APR >= %.2f%% AND trailing %dd mean funding APR >= %.2f%%", r.FundingShortDays, r.EntryFundingAPR, r.FundingLongDays, r.EntryFundingAPR),
		fmt.Sprintf("|token vs perp basis| <= %.0f bps at the signal close", r.EntryBasisMaxBps),
		fmt.Sprintf("long Base token + short same-ticker HIP-3 perp at 1x, equal notional per leg"),
	}
}

func round(v float64, places int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	m := math.Pow(10, float64(places))
	return math.Round(v*m) / m
}

func round4(v float64) float64 { return round(v, 4) }
func round6(v float64) float64 { return round(v, 6) }

func fptr(v float64) *float64 { return &v }

func fval(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

func utcDay(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

func dayKey(t int64) string { return time.Unix(t, 0).UTC().Format("2006-01-02") }
