package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/agent"
	"github.com/Yanuk-K/miradesk/internal/carry"
	"github.com/Yanuk-K/miradesk/internal/miramarket"
	"github.com/Yanuk-K/miradesk/internal/strategy"
	"github.com/Yanuk-K/miradesk/internal/venues/basestocks"
)

// carryCmd is the deterministic stock-token/perpHIP-3 carry desk:
//
//	miradesk edge carry snapshot  measure the token round trip + depth into the v2 ledger
//	miradesk edge carry report    net-carry report using the measured token cost
//	miradesk edge carry scan      deterministic rule scan over live/recent snapshots
//	miradesk edge carry post      paper-post eligible pairs through the gated demo path
//	miradesk edge carry backtest  historical carry backtest with costs, metrics and stability
func (a *app) carryCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: miradesk edge carry snapshot|report|scan|post|backtest [flags]")
	}
	switch args[0] {
	case "snapshot":
		return a.carrySnapshotCmd(ctx, args[1:])
	case "report":
		return a.carryReportCmd(ctx, args[1:])
	case "scan":
		return a.carryScanCmd(ctx, args[1:])
	case "post":
		return a.carryPostCmd(ctx, args[1:])
	case "backtest":
		return a.carryBacktestCmd(ctx, args[1:])
	case "help", "-h", "--help":
		fmt.Println("usage: miradesk edge carry snapshot|report|scan|post|backtest [flags]")
		return nil
	default:
		return fmt.Errorf("unknown carry subcommand %q (use snapshot, report, scan, post or backtest)", args[0])
	}
}

func (a *app) carryDefaultDB() string {
	if p := strings.TrimSpace(os.Getenv("CARRY_LEDGER_V2_DB")); p != "" {
		return p
	}
	dir := a.cfg.DataDir
	if dir == "" {
		dir = "data"
	}
	return filepath.Join(dir, "carry_ledger_v2.db")
}

func (a *app) carryRPCURL(override string) string {
	if strings.TrimSpace(override) != "" {
		return strings.TrimSpace(override)
	}
	if strings.TrimSpace(a.cfg.BaseRPCURL) != "" {
		return strings.TrimSpace(a.cfg.BaseRPCURL)
	}
	return basestocks.DefaultBaseRPC
}

func carryQuoter(a *app, override string) *basestocks.Quoter {
	return basestocks.NewQuoter(nil, a.carryRPCURL(override))
}

func parseSymbolList(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if strings.EqualFold(s, "all") || strings.EqualFold(s, "catalog") {
		var out []string
		for _, t := range basestocks.Catalog {
			if t.Pool != "" {
				out = append(out, t.Underlying)
			}
		}
		return out
	}
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(s, ",") {
		p := strings.ToUpper(strings.TrimSpace(part))
		if p == "" {
			continue
		}
		if tok, ok := basestocks.Lookup(p); ok {
			p = strings.ToUpper(tok.Underlying)
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

type carryRuleFlags struct {
	shortDays   int
	longDays    int
	entryAPR    float64
	exitAPR     float64
	entryBasis  float64
	exitBlowout float64
	maxHold     int
	perpTaker   float64
}

func (f *carryRuleFlags) bind(fs *flag.FlagSet) {
	fs.IntVar(&f.shortDays, "funding-short-days", carry.DefaultFundingShortDays, "short trailing funding lookback in days")
	fs.IntVar(&f.longDays, "funding-long-days", carry.DefaultFundingLongDays, "long trailing funding lookback in days")
	fs.Float64Var(&f.entryAPR, "entry-funding-apr", carry.DefaultEntryFundingAPR, "minimum trailing 7d AND 30d mean funding APR (%) to enter")
	fs.Float64Var(&f.exitAPR, "exit-funding-apr", carry.DefaultExitFundingAPR, "exit when trailing 7d or 30d mean funding APR falls below this (%)")
	fs.Float64Var(&f.entryBasis, "entry-basis-max-bps", carry.DefaultEntryBasisMaxBps, "maximum |token vs perp basis| bps at entry")
	fs.Float64Var(&f.exitBlowout, "exit-basis-blowout-bps", carry.DefaultExitBasisBlowoutBps, "exit when |token vs perp basis| exceeds this bps")
	fs.IntVar(&f.maxHold, "max-holding-days", carry.DefaultMaxHoldingDays, "maximum holding period in calendar days")
	fs.Float64Var(&f.perpTaker, "perp-taker-bps", carry.DefaultPerpTakerBps, "Hyperliquid perp taker fee bps per side")
}

func (f *carryRuleFlags) rules() carry.Rules {
	return carry.Rules{
		FundingShortDays: f.shortDays, FundingLongDays: f.longDays,
		EntryFundingAPR: f.entryAPR, ExitFundingAPR: f.exitAPR,
		EntryBasisMaxBps: f.entryBasis, ExitBasisBlowoutBps: f.exitBlowout,
		MaxHoldingDays: f.maxHold, PerpTakerBps: f.perpTaker,
	}
}

type carryQuoteFlags struct {
	symbols   string
	notional  float64
	depthCap  float64
	depthMax  float64
	depthStep int
	noDepth   bool
	rpcURL    string
}

func (f *carryQuoteFlags) bind(fs *flag.FlagSet) {
	fs.StringVar(&f.symbols, "symbols", "", "comma-separated underlying tickers (NVDA,GOOGL,MU) or 'all'")
	fs.Float64Var(&f.notional, "notional", carry.DefaultNotionalUSD, "target leg notional in USD for the token round-trip quote")
	fs.Float64Var(&f.depthCap, "depth-cap-bps", carry.DefaultDepthCapBps, "max round-trip cost in bps defining measured token depth")
	fs.Float64Var(&f.depthMax, "depth-max-usd", carry.DefaultDepthMaxUSD, "upper bound of the token depth search in USD")
	fs.IntVar(&f.depthStep, "depth-steps", 8, "binary-search steps for token depth")
	fs.BoolVar(&f.noDepth, "no-depth", false, "skip the token depth search (round-trip cost only)")
	fs.StringVar(&f.rpcURL, "rpc-url", "", "Base JSON-RPC URL (default BASE_RPC_URL or https://mainnet.base.org)")
}

func (f *carryQuoteFlags) snapshotOpts(symbols []string, now time.Time) carry.SnapshotOptions {
	return carry.SnapshotOptions{
		Symbols: symbols, NotionalUSD: f.notional, DepthCapBps: f.depthCap,
		DepthMaxUSD: f.depthMax, DepthSteps: f.depthStep, SkipDepth: f.noDepth, Now: now,
	}
}

func carryRowNote(r carry.SnapshotRow) string {
	if r.TokenQuoteError != "" {
		return "token: " + r.TokenQuoteError
	}
	if r.TokenRoundTripBps == nil {
		return "token quote missing"
	}
	return ""
}

func (a *app) carrySnapshotCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("edge carry snapshot", flag.ExitOnError)
	var qf carryQuoteFlags
	qf.bind(fs)
	db := fs.String("db", a.carryDefaultDB(), "carry v2 SQLite ledger path")
	noSave := fs.Bool("no-save", false, "do not write the snapshot to the ledger")
	asJSON := fs.Bool("json", false, "print snapshot rows as JSON")
	_ = fs.Parse(args)
	if a.markets == nil {
		return errors.New("carry snapshot: markets are not configured")
	}
	now := time.Now()
	symbols := parseSymbolList(qf.symbols)
	quoter := carryQuoter(a, qf.rpcURL)
	deps := carry.LiveSnapshotDeps(a.markets, quoter)
	rows, err := carry.TakeSnapshot(ctx, deps, qf.snapshotOpts(symbols, now))
	if err != nil {
		return err
	}
	saved := 0
	if !*noSave {
		l, err := carry.OpenLedgerPath(*db)
		if err != nil {
			return err
		}
		saved, err = l.StoreSnapshot(ctx, rows)
		if cerr := l.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
	if *asJSON {
		if err := printJSON(map[string]any{"db": *db, "saved": saved, "rows": rows}); err != nil {
			return err
		}
		return nil
	}
	if len(rows) == 0 {
		return errors.New("carry snapshot: no rows returned")
	}
	fmt.Printf("carry snapshot · ts=%d · rows=%d · saved=%d · notional=$%.0f\n", rows[0].TS, len(rows), saved, qf.notional)
	fmt.Printf("%-5s %-6s %8s %8s %9s %10s %9s %10s %12s\n", "sym", "sess", "basis", "fund30", "tokRTbps", "tokFeeBps", "tokDepth$", "perpDepth$", "note")
	for _, r := range rows {
		fmt.Printf("%-5s %-6s %8s %8s %9s %10s %9s %10s %12s\n",
			r.Symbol, r.Session, fmtPtr(r.TokenVsPerpBps, 1), fmtPtr(r.FundMeanAPR, 1),
			fmtPtr(r.TokenRoundTripBps, 2), fmtPtr(r.TokenPoolFeeBps, 2),
			fmtPtr(r.TokenDepthUSD, 0), fmtPtr(minPtr(r.PerpBidDepthUSD, r.PerpAskDepthUSD), 0), carryRowNote(r))
	}
	return nil
}

func (a *app) carryReportCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("edge carry report", flag.ExitOnError)
	db := fs.String("db", a.carryDefaultDB(), "carry v2 SQLite ledger path")
	hold := fs.Float64("hold-days", carry.DefaultHoldDays, "holding period for annualising costs/basis")
	perpTaker := fs.Float64("perp-taker-bps", carry.DefaultPerpTakerBps, "fallback perp taker fee bps/side for rows without a stored fee")
	notional := fs.Float64("notional", carry.DefaultNotionalUSD, "notional used for capacity multiple")
	asJSON := fs.Bool("json", false, "print report as JSON")
	asCSV := fs.Bool("csv", false, "print report as CSV")
	_ = fs.Parse(args)
	if _, err := os.Stat(*db); err != nil {
		return fmt.Errorf("carry report: ledger %s: %w", *db, err)
	}
	l, err := carry.OpenLedgerPath(*db)
	if err != nil {
		return err
	}
	defer l.Close()
	rep, err := carry.BuildReportFromLedger(ctx, l, carry.ReportOptions{HoldDays: *hold, PerpTakerBpsFallback: *perpTaker, NotionalUSD: *notional})
	if err != nil {
		return err
	}
	switch {
	case *asJSON:
		return printJSON(rep)
	case *asCSV:
		w := csv.NewWriter(os.Stdout)
		_ = w.Write([]string{"symbol", "session", "basis_bps", "funding_now_apr_pct", "fund_mean_7d_apr_pct", "fund_mean_30d_apr_pct",
			"fund_pct_pos", "perp_spread_bps", "perp_taker_bps", "token_pool", "token_pool_type", "token_pool_fee_bps",
			"token_round_trip_bps", "token_quote_impact_bps", "token_depth_usd", "token_depth_cap_bps", "perp_depth_usd",
			"capacity_usd", "capacity_limited_by", "round_trip_cost_bps", "net_funding_only_apr_pct", "net_basis_converges_apr_pct", "token_quote_error"})
		for _, r := range rep.RowsDetail {
			_ = w.Write([]string{r.Symbol, r.Session, csvF(r.BasisBps), csvF(r.FundingNowAPR), csvF(r.FundMean7dAPR), csvF(r.FundMean30dAPR),
				csvF(r.FundPctPos), csvF(r.PerpSpreadBps), csvF(r.PerpTakerBps), r.TokenPool, r.TokenPoolType, csvF(r.TokenPoolFeeBps),
				csvF(r.TokenRoundTripBps), csvF(r.TokenImpactBps), csvF(r.TokenDepthUSD), csvF(r.TokenDepthCapBps), csvF(r.PerpDepthUSD),
				csvF(r.CapacityUSD), r.CapacityLimitedBy, csvF(r.RTCostBps), csvF(r.NetFundingOnlyAPR), csvF(r.NetBasisConvergesAPR), r.TokenQuoteError})
		}
		w.Flush()
		return w.Error()
	default:
		fmt.Print(carry.FormatReportText(rep))
		return nil
	}
}

func (a *app) loadCarryScanRows(ctx context.Context, live bool, save bool, db string, qf carryQuoteFlags, symbols []string, now time.Time) ([]carry.SnapshotRow, error) {
	if live {
		if a.markets == nil {
			return nil, errors.New("carry scan: markets are not configured")
		}
		quoter := carryQuoter(a, qf.rpcURL)
		deps := carry.LiveSnapshotDeps(a.markets, quoter)
		rows, err := carry.TakeSnapshot(ctx, deps, qf.snapshotOpts(symbols, now))
		if err != nil {
			return nil, err
		}
		if save {
			l, err := carry.OpenLedgerPath(db)
			if err != nil {
				return nil, err
			}
			if _, err := l.StoreSnapshot(ctx, rows); err != nil {
				l.Close()
				return nil, err
			}
			if err := l.Close(); err != nil {
				return nil, err
			}
		}
		return rows, nil
	}
	if _, err := os.Stat(db); err != nil {
		return nil, fmt.Errorf("carry scan: ledger %s: %w (use --live to take a fresh snapshot)", db, err)
	}
	l, err := carry.OpenLedgerPath(db)
	if err != nil {
		return nil, err
	}
	defer l.Close()
	return l.LatestRows(ctx)
}

func (a *app) carryScanCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("edge carry scan", flag.ExitOnError)
	var qf carryQuoteFlags
	qf.bind(fs)
	var rf carryRuleFlags
	rf.bind(fs)
	db := fs.String("db", a.carryDefaultDB(), "carry v2 SQLite ledger path")
	live := fs.Bool("live", false, "take a fresh live snapshot instead of reading the latest ledger rows")
	save := fs.Bool("save", false, "with --live, also store the snapshot in the ledger")
	asJSON := fs.Bool("json", false, "print scanner output as JSON (default)")
	asCSV := fs.Bool("csv", false, "print scanner candidates as CSV")
	asText := fs.Bool("text", false, "print a human-readable table")
	_ = fs.Parse(args)
	symbols := parseSymbolList(qf.symbols)
	if *live && len(symbols) == 0 {
		symbols = carry.DefaultSymbols()
	}
	now := time.Now()
	rows, err := a.loadCarryScanRows(ctx, *live, *save, *db, qf, symbols, now)
	if err != nil {
		return err
	}
	res := carry.ScanSnapshot(rows, rf.rules(), qf.notional)
	switch {
	case *asCSV:
		w := csv.NewWriter(os.Stdout)
		_ = w.Write([]string{"symbol", "eligible", "action", "reasons", "basis_bps", "funding_now_apr_pct", "fund_mean_7d_apr_pct", "fund_mean_30d_apr_pct",
			"perp_spread_bps", "token_round_trip_bps", "total_round_trip_bps", "break_even_days", "expected_funding_hold_pct", "net_hold_pct",
			"token_depth_usd", "perp_depth_usd", "capacity_usd", "capacity_limited_by"})
		all := append(append([]carry.Candidate{}, res.Eligible...), res.Rejected...)
		for _, c := range all {
			_ = w.Write([]string{c.Symbol, strconv.FormatBool(c.Eligible), c.Action, strings.Join(c.Reasons, ";"), csvF(c.BasisBps),
				csvF(c.FundingNowAPR), csvF(c.FundMean7dAPR), csvF(c.FundMean30dAPR), csvF(c.PerpSpreadBps), csvF(c.TokenRoundTripBps),
				csvF(c.TotalRoundTripBps), csvF(c.BreakEvenDays), csvF(c.ExpectedFundingHoldPct), csvF(c.NetHoldPct),
				csvF(c.TokenDepthUSD), csvF(c.PerpDepthUSD), csvF(c.CapacityUSD), c.CapacityLimitedBy})
		}
		w.Flush()
		return w.Error()
	case *asText:
		printCarryScanText(res)
		return nil
	default:
		_ = asJSON
		return printJSON(res)
	}
}

func printCarryScanText(res *carry.ScanResult) {
	fmt.Printf("carry scan · at=%d · notional=$%.0f · eligible=%d rejected=%d\n", res.At, res.NotionalUSD, len(res.Eligible), len(res.Rejected))
	fmt.Printf("%-5s %-8s %7s %8s %8s %9s %9s %8s %9s %9s %s\n", "sym", "status", "basis", "fund7d", "fund30", "tokRTbps", "totalRT", "netHold%", "tokDepth", "capacity", "reasons")
	for _, c := range append(append([]carry.Candidate{}, res.Eligible...), res.Rejected...) {
		st := "rejected"
		if c.Eligible {
			st = "eligible"
		}
		fmt.Printf("%-5s %-8s %7s %8s %8s %9s %9s %8s %9s %9s %s\n", c.Symbol, st, fmtPtr(c.BasisBps, 1), fmtPtr(c.FundMean7dAPR, 1),
			fmtPtr(c.FundMean30dAPR, 1), fmtPtr(c.TokenRoundTripBps, 2), fmtPtr(c.TotalRoundTripBps, 2), fmtPtr(c.NetHoldPct, 3),
			fmtPtr(c.TokenDepthUSD, 0), fmtPtr(c.CapacityUSD, 0), strings.Join(c.Reasons, ","))
	}
}

func (a *app) carryPostCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("edge carry post", flag.ExitOnError)
	var qf carryQuoteFlags
	qf.bind(fs)
	var rf carryRuleFlags
	rf.bind(fs)
	live := fs.Bool("live", true, "take a fresh live snapshot (paper post requires current quotes)")
	save := fs.Bool("save", false, "store the snapshot in the ledger as well")
	db := fs.String("db", a.carryDefaultDB(), "carry v2 SQLite ledger path")
	dryRun := fs.Bool("dry-run", false, "compile and run the desk gates, but do not post")
	maxPosts := fs.Int("max-posts", 1, "maximum eligible pairs to paper-post in one invocation")
	tp := fs.Float64("take-profit-roi-pct", carry.DefaultTakeProfitROIPct, "protective take-profit ROI % per leg in the posted demo graph")
	asJSON := fs.Bool("json", true, "print post results as JSON")
	_ = fs.Parse(args)
	_ = asJSON
	symbols := parseSymbolList(qf.symbols)
	if len(symbols) == 0 {
		symbols = carry.DefaultSymbols()
	}
	now := time.Now()
	rows, err := a.loadCarryScanRows(ctx, *live, *save, *db, qf, symbols, now)
	if err != nil {
		return err
	}
	rules := rf.rules()
	scan := carry.ScanSnapshot(rows, rules, qf.notional)
	if len(scan.Eligible) == 0 {
		return printJSON(map[string]any{"ok": false, "posted": 0, "dry_run": *dryRun, "reason": "no eligible carry pairs", "scan": scan})
	}
	if a.agent == nil {
		return errors.New("carry post: agent is not configured")
	}
	type postResult struct {
		Symbol    string                `json:"symbol"`
		PerpCoin  string                `json:"perp_coin"`
		Name      string                `json:"name"`
		Shape     string                `json:"shape"`
		DryRun    bool                  `json:"dry_run"`
		Posted    bool                  `json:"posted"`
		Gate      string                `json:"gate,omitempty"`
		Reason    string                `json:"reason,omitempty"`
		Envelope  miramarket.Envelope   `json:"envelope,omitempty"`
		GateInfo  *agent.PostGateResult `json:"gate_result,omitempty"`
		Candidate carry.Candidate       `json:"candidate"`
	}
	var results []postResult
	postedCount := 0
	for _, cand := range scan.Eligible {
		if postedCount >= *maxPosts {
			break
		}
		comp, cerr := carry.CompileCandidate(ctx, cand, carry.CompileOptions{
			Now: now, LegNotionalUSD: qf.notional, MaxHoldingDays: rules.MaxHoldingDays, TakeProfitROIPct: *tp,
		}, a.markets)
		if cerr != nil {
			results = append(results, postResult{Symbol: cand.Symbol, PerpCoin: cand.PerpCoin, DryRun: *dryRun,
				Gate: "compile", Reason: cerr.Error(), Candidate: cand})
			continue
		}
		name := comp.Strategy.StrategyID
		res := postResult{Symbol: cand.Symbol, PerpCoin: comp.PerpCoin, Name: name, Shape: comp.Shape.String(),
			DryRun: *dryRun, Candidate: cand}
		if *dryRun {
			g := a.agent.CheckPostGates(ctx, comp.Strategy, comp.Labels, name, true)
			res.GateInfo = g
			res.Posted = false
			if !g.Allowed {
				res.Gate, res.Reason = g.Gate, g.Reason
			}
			results = append(results, res)
			break
		}
		if why := edgePostingAllowed(); why != "" {
			res.Gate, res.Reason = "state_switch", why
			results = append(results, res)
			break
		}
		env, perr := postCarryDemo(ctx, a.agent, comp, name)
		res.Envelope = env
		if perr != nil {
			res.Gate, res.Reason = "post_error", perr.Error()
		} else if env["posted"] == true {
			res.Posted = true
			postedCount++
		} else {
			if g, ok := env["gate"].(string); ok {
				res.Gate = g
			}
			if r, ok := env["reason"].(string); ok {
				res.Reason = r
			}
		}
		results = append(results, res)
		if !res.Posted {
			break
		}
	}
	out := map[string]any{
		"ok": postedCount > 0 || (*dryRun && len(results) > 0 && results[0].Gate == ""), "dry_run": *dryRun,
		"posted": postedCount, "results": results, "rules": rules, "exit_rules": rules.ExitRulesText(),
		"warning": "carry post always uses the demo/paper path (PostGated demo=true start=true); no live order path exists",
	}
	return printJSON(out)
}

// postCarryDemo is the only posting helper for the carry desk. It refuses
// anything that is not a demo hedged_pair strategy and always calls PostGated
// with demo=true and start=true; a live order cannot be submitted from it.
func postCarryDemo(ctx context.Context, ag *agent.Agent, comp *carry.Compilation, name string) (miramarket.Envelope, error) {
	if ag == nil {
		return nil, errors.New("carry post: agent is not configured")
	}
	if comp == nil || comp.Strategy == nil {
		return nil, errors.New("carry post: no compiled strategy")
	}
	if !comp.Strategy.IsDemo || comp.Shape.Class != strategy.ShapeHedgedPair || !comp.Shape.Hedged {
		return nil, fmt.Errorf("carry post: strategy must be a demo hedged_pair cross-venue carry (demo=%v shape=%s hedged=%v)", comp.Strategy.IsDemo, comp.Shape, comp.Shape.Hedged)
	}
	raw, err := json.Marshal(comp.Strategy)
	if err != nil {
		return nil, err
	}
	if name == "" {
		name = comp.Strategy.StrategyID
	}
	return ag.PostGated(ctx, raw, name, comp.Labels, true, true)
}

// ---- backtest ----

type carryStressResult struct {
	Name                string                 `json:"name"`
	TokenCostMultiplier float64                `json:"token_cost_multiplier,omitempty"`
	FixedTokenCostBps   *float64               `json:"fixed_token_cost_bps,omitempty"`
	Basket              carry.Metrics          `json:"basket_equal_weight"`
	Costs               []carry.CostAssumption `json:"costs"`
	Note                string                 `json:"note,omitempty"`
}

type carryBacktestOutput struct {
	Primary      *carry.BacktestResult `json:"primary"`
	CostStress   []carryStressResult   `json:"cost_stress,omitempty"`
	Proxy        *carry.BacktestResult `json:"underlying_proxy,omitempty"`
	HistoryNotes []string              `json:"history_notes,omitempty"`
	CostInputs   []string              `json:"cost_inputs,omitempty"`
}

func parseTokenCostOverrides(s string) (map[string]float64, error) {
	out := map[string]float64{}
	s = strings.TrimSpace(s)
	if s == "" {
		return out, nil
	}
	for _, part := range strings.Split(s, ",") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			return nil, fmt.Errorf("bad --token-costs entry %q (want SYMBOL=BPS)", part)
		}
		sym := strings.ToUpper(strings.TrimSpace(kv[0]))
		if tok, ok := basestocks.Lookup(sym); ok {
			sym = strings.ToUpper(tok.Underlying)
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(kv[1]), 64)
		if err != nil || v < 0 {
			return nil, fmt.Errorf("bad --token-costs bps %q", kv[1])
		}
		out[sym] = v
	}
	return out, nil
}

func parseDateFlag(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	for _, layout := range []string{"2006-01-02", time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("bad date %q (want YYYY-MM-DD or RFC3339)", s)
}

func (a *app) carryBacktestCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("edge carry backtest", flag.ExitOnError)
	var qf carryQuoteFlags
	qf.bind(fs)
	var rf carryRuleFlags
	rf.bind(fs)
	startS := fs.String("start", "", "optional window start date YYYY-MM-DD or RFC3339")
	endS := fs.String("end", "", "optional window end date YYYY-MM-DD or RFC3339")
	tokenCosts := fs.String("token-costs", "", "override measured token round-trip bps, e.g. NVDA=4.6,GOOGL=5.2,MU=6.1")
	costMult := fs.Float64("cost-multiplier", 1.0, "multiply all measured token round-trip costs (stress scenario)")
	proxy := fs.Bool("proxy", false, "also run a clearly labelled underlying-equity proxy backtest over the longer perp/funding history")
	stress := fs.Bool("stress", true, "also run 2x-measured and legacy-20bps-round-trip cost scenarios")
	asJSON := fs.Bool("json", false, "print full backtest result as JSON")
	asCSV := fs.Bool("csv", false, "print summary metrics as CSV")
	tradesCSV := fs.String("trades-csv", "", "optional path to write the primary run's closed trades as CSV")
	_ = fs.Parse(args)
	if a.markets == nil {
		return errors.New("carry backtest: markets are not configured")
	}
	symbols := parseSymbolList(qf.symbols)
	if len(symbols) == 0 {
		symbols = carry.DefaultSymbols()
	}
	start, err := parseDateFlag(*startS)
	if err != nil {
		return err
	}
	end, err := parseDateFlag(*endS)
	if err != nil {
		return err
	}
	overrides, err := parseTokenCostOverrides(*tokenCosts)
	if err != nil {
		return err
	}
	now := time.Now()
	quoter := carryQuoter(a, qf.rpcURL)
	hd, err := carry.LoadHistory(ctx, a.markets, carry.HistoryOptions{
		Symbols: symbols, Now: now, NotionalUSD: qf.notional, MeasureDepth: !qf.noDepth,
		TokenCosts: overrides, RPCQuoter: quoter, SkipProxy: !*proxy,
	})
	if err != nil {
		return err
	}
	for _, sym := range symbols {
		if c := hd.Costs[sym]; c.TokenRoundTripBps == 0 && c.QuoteError != "" {
			return fmt.Errorf("carry backtest: measured token cost for %s failed (%s); pass --token-costs %s=<bps> to run a labelled scenario", sym, c.QuoteError, sym)
		}
	}
	rules := rf.rules()
	if !flagSet(fs, "perp-taker-bps") {
		// Use the live measured HIP-3 taker fee when every name agrees.
		measured := 0.0
		count := 0
		for _, sym := range symbols {
			if v, ok := hd.PerpTakerBps(sym); ok {
				measured += v
				count++
			}
		}
		if count > 0 {
			rules.PerpTakerBps = measured / float64(count)
		}
	}
	opts := carry.BacktestOptions{Rules: rules, Start: start, End: end, NotionalUSD: qf.notional, PriceSource: "token_pool"}
	base, err := carry.RunBacktest(hd.Markets(symbols, false, *costMult, nil), hd.Benchmarks, opts)
	if err != nil {
		return err
	}
	out := &carryBacktestOutput{Primary: base, HistoryNotes: hd.Notes}
	if *costMult != 1 {
		out.HistoryNotes = append(out.HistoryNotes, fmt.Sprintf("token costs were multiplied by %.2f in the primary run", *costMult))
	}
	if *stress {
		for _, sc := range []struct {
			name  string
			mult  float64
			fixed *float64
			note  string
		}{
			{"2x_measured_token_cost", 2, nil, "all measured token round-trip costs doubled; perp taker unchanged"},
			{"legacy_20bps_token_round_trip", 1, fptrFloat(20), "token round-trip set to 20 bps (the old 10 bps/side assumption) as a conservative stress, perp taker unchanged"},
			{"measured_plus_5bps_token", 1, nil, "placeholder"},
		} {
			if sc.name == "measured_plus_5bps_token" {
				continue
			}
			var markets []carry.SymbolMarketData
			if sc.fixed != nil {
				all := map[string]float64{}
				for _, sym := range symbols {
					all[sym] = *sc.fixed
				}
				markets = hd.Markets(symbols, false, 1, all)
			} else {
				markets = hd.Markets(symbols, false, sc.mult, nil)
			}
			r, rerr := carry.RunBacktest(markets, hd.Benchmarks, opts)
			if rerr != nil {
				out.HistoryNotes = append(out.HistoryNotes, fmt.Sprintf("stress %s failed: %v", sc.name, rerr))
				continue
			}
			out.CostStress = append(out.CostStress, carryStressResult{
				Name: sc.name, TokenCostMultiplier: sc.mult, FixedTokenCostBps: sc.fixed,
				Basket: r.Basket, Costs: r.Costs, Note: sc.note,
			})
		}
	}
	if *proxy {
		pOpts := opts
		pOpts.PriceSource = "underlying_equity_proxy"
		pr, perr := carry.RunBacktest(hd.Markets(symbols, true, 1, nil), hd.Benchmarks, pOpts)
		if perr != nil {
			out.HistoryNotes = append(out.HistoryNotes, "proxy backtest failed: "+perr.Error())
		} else {
			out.Proxy = pr
		}
	}
	// Cost inputs are recorded even when not printing JSON.
	for _, sym := range symbols {
		c := hd.Costs[sym]
		out.CostInputs = append(out.CostInputs, fmt.Sprintf("%s token round-trip %.4f bps (%s); perp taker %.2f bps/side", sym, c.TokenRoundTripBps, c.TokenCostSource, rules.PerpTakerBps))
	}
	if *tradesCSV != "" {
		if err := writeCarryTradesCSV(*tradesCSV, base.Trades); err != nil {
			return err
		}
	}
	if *asJSON {
		return printJSON(out)
	}
	if *asCSV {
		return writeCarryBacktestCSV(out)
	}
	printCarryBacktestText(out)
	return nil
}

func fptrFloat(v float64) *float64 { return &v }

func flagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	return set
}

func printCarryBacktestText(out *carryBacktestOutput) {
	b := out.Primary
	if b == nil {
		return
	}
	fmt.Printf("carry backtest · %s · price_source=%s · window %s..%s (%d days)\n", b.GeneratedAt, b.PriceSource, b.Window.Start, b.Window.End, b.Window.Days)
	fmt.Println("entry rules:")
	for _, r := range b.EntryRules {
		fmt.Println("  -", r)
	}
	fmt.Println("exit rules:")
	for _, r := range b.ExitRules {
		fmt.Println("  -", r)
	}
	fmt.Println("rules:", fmt.Sprintf("trailing %dd/%dd funding; entry>=%.2f%% APR; exit<%.2f%%; basis entry<=%.0fbps, blowout>%.0fbps; max hold %d days; perp taker %.2fbps/side",
		b.Rules.FundingShortDays, b.Rules.FundingLongDays, b.Rules.EntryFundingAPR, b.Rules.ExitFundingAPR,
		b.Rules.EntryBasisMaxBps, b.Rules.ExitBasisBlowoutBps, b.Rules.MaxHoldingDays, b.Rules.PerpTakerBps))
	fmt.Println("assumptions:")
	for _, x := range b.Assumptions {
		fmt.Println("  -", x)
	}
	fmt.Println("capital model:", b.CapitalModel)
	fmt.Println("costs:")
	for _, c := range b.Costs {
		fmt.Printf("  %-5s tokenRT=%.3f bps (%s) perpRT=%.2f bps totalRT=%.3f bps tokenDepth=%s perpDepth=%s capacity=%s\n",
			c.Symbol, c.TokenRoundTripBps, c.TokenCostSource, c.PerpRoundTripBps, c.TotalRoundTripBps,
			fptrText(c.TokenDepthUSD), fptrText(c.PerpDepthUSD), fptrText(c.CapacityUSD))
	}
	fmt.Printf("\n%-8s %5s %9s %9s %9s %8s %8s %9s %8s %6s %7s %7s %9s\n",
		"stream", "days", "netCAGR%", "netAPR%", "annVol%", "Sharpe", "maxDD%", "worstMo%", "hitRate%", "trades", "avgHold", "turnov", "capacity$")
	printMetricsRow("BASKET", b.Basket, b.Capacity.CapacityUSD)
	for _, p := range b.PerName {
		var capUSD *float64
		for _, c := range b.Costs {
			if c.Symbol == p.Symbol {
				capUSD = c.CapacityUSD
			}
		}
		printMetricsRow(p.Symbol, p.Metrics, capUSD)
	}
	fmt.Println("\nstability (two halves):")
	fmt.Printf("  split date %s · first half %s..%s (%d days) · second half %s..%s (%d days)\n",
		b.Stability.SplitDate, b.Stability.FirstHalf.Start, b.Stability.FirstHalf.End, b.Stability.FirstHalf.Days,
		b.Stability.SecondHalf.Start, b.Stability.SecondHalf.End, b.Stability.SecondHalf.Days)
	fmt.Printf("  basket first half: CAGR %+.2f%% APR %+.2f%% Sharpe %s maxDD %.2f%% | second half: CAGR %+.2f%% APR %+.2f%% Sharpe %s maxDD %.2f%%\n",
		b.Stability.FirstHalf.NetCAGRpct, b.Stability.FirstHalf.NetAPRpct, fptrText(b.Stability.FirstHalf.Sharpe), b.Stability.FirstHalf.MaxDrawdownPct,
		b.Stability.SecondHalf.NetCAGRpct, b.Stability.SecondHalf.NetAPRpct, fptrText(b.Stability.SecondHalf.Sharpe), b.Stability.SecondHalf.MaxDrawdownPct)
	for _, sym := range sortedKeys(b.Stability.PerNameFirstPct) {
		fmt.Printf("  %-5s first %+.2f%% (rank %d) second %+.2f%% (rank %d)\n", sym,
			b.Stability.PerNameFirstPct[sym], b.Stability.FirstHalfRanks[sym],
			b.Stability.PerNameSecondPct[sym], b.Stability.SecondHalfRanks[sym])
	}
	fmt.Printf("  per-name rank Spearman across halves: %s\n", fptrText(b.Stability.RankSpearman))
	fmt.Println("\nmonthly basket returns:")
	for _, m := range b.Monthly {
		fmt.Printf("  %s days=%d %+.4f%%\n", m.Month, m.Days, m.ReturnPct)
	}
	fmt.Println("\nbenchmark correlations:")
	for _, c := range b.Correlations {
		fmt.Printf("  %-6s points=%d r=%s\n", c.Name, c.Points, fptrText(c.Correlation))
	}
	fmt.Println("\ncapacity:")
	fmt.Printf("  token depth total %s · perp depth total %s · basket capacity %s (limited by %s) · notional $%.0f · max names at notional %s\n",
		fptrText(b.Capacity.TokenDepthUSD), fptrText(b.Capacity.PerpDepthUSD), fptrText(b.Capacity.CapacityUSD),
		b.Capacity.LimitedBy, b.Capacity.NotionalUSD, fptrText(b.Capacity.MaxNamesAtNotional))
	if len(out.CostStress) > 0 {
		fmt.Println("\ncost stress scenarios (basket):")
		for _, s := range out.CostStress {
			fmt.Printf("  %-32s netCAGR %+8.3f%% netAPR %+8.3f%% Sharpe %6s maxDD %7.3f%% hitRate %7s trades %d\n",
				s.Name, s.Basket.NetCAGRpct, s.Basket.NetAPRpct, fptrText(s.Basket.Sharpe), s.Basket.MaxDrawdownPct, fptrText(s.Basket.HitRatePct), s.Basket.Trades)
		}
	}
	if out.Proxy != nil {
		p := out.Proxy
		fmt.Printf("\nunderlying-equity proxy backtest (NOT token pool prices) · window %s..%s (%d days)\n", p.Window.Start, p.Window.End, p.Window.Days)
		printMetricsRow("PROXY", p.Basket, p.Capacity.CapacityUSD)
		for _, c := range p.Correlations {
			fmt.Printf("  proxy corr %-6s points=%d r=%s\n", c.Name, c.Points, fptrText(c.Correlation))
		}
		for _, x := range p.MissingData {
			fmt.Println("  note:", x)
		}
	}
	if len(b.MissingData) > 0 || len(out.HistoryNotes) > 0 {
		fmt.Println("\ndata notes / missing data:")
		for _, x := range append(append([]string{}, out.HistoryNotes...), b.MissingData...) {
			fmt.Println("  -", x)
		}
	}
	fmt.Println("\nper-name detail:")
	for _, p := range b.PerName {
		fmt.Printf("  %-5s trades=%d reasons: ", p.Symbol, len(p.Trades))
		counts := map[string]int{}
		for _, tr := range p.Trades {
			counts[tr.ExitReason]++
		}
		var keys []string
		for k := range counts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for i, k := range keys {
			if i > 0 {
				fmt.Print(", ")
			}
			fmt.Printf("%s=%d", k, counts[k])
		}
		fmt.Println()
		for _, tr := range p.Trades {
			fmt.Printf("    %s -> %s (%.2fd, %s): net %+.2f%% (token %+.2f%% perp %+.2f%% funding %+.2f%% cost %.2f%%)\n",
				tr.EntryDate, tr.ExitDate, tr.HoldingDays, tr.ExitReason, tr.NetReturnPct,
				tr.TokenLegReturnBps/100, tr.PerpLegReturnBps/100, tr.FundingReceivedBps/100, tr.TotalCostBps/100)
		}
	}
}

func printMetricsRow(name string, m carry.Metrics, capUSD *float64) {
	fmt.Printf("%-8s %5d %9.3f %9.3f %9.3f %8s %8.3f %9s %8s %6d %7s %7s %9s\n",
		name, m.Days, m.NetCAGRpct, m.NetAPRpct, m.AnnVolPct, fptrText(m.Sharpe), m.MaxDrawdownPct,
		fptrText(m.WorstMonthPct), fptrText(m.HitRatePct), m.Trades, fptrText(m.AvgHoldingDays), fptrText(m.TurnoverX), fptrText(capUSD))
}

func writeCarryBacktestCSV(out *carryBacktestOutput) error {
	b := out.Primary
	w := csv.NewWriter(os.Stdout)
	_ = w.Write([]string{"section", "stream", "days", "cost", "net_cagr_pct", "net_apr_pct", "ann_vol_pct", "sharpe",
		"max_drawdown_pct", "worst_month_pct", "hit_rate_pct", "trades", "avg_holding_days", "turnover_x", "capacity_usd", "total_return_pct"})
	writeRow := func(section, stream, cost string, m carry.Metrics, cap *float64) {
		_ = w.Write([]string{section, stream, strconv.Itoa(m.Days), cost, f2(m.NetCAGRpct), f2(m.NetAPRpct), f2(m.AnnVolPct),
			csvF(m.Sharpe), f2(m.MaxDrawdownPct), csvF(m.WorstMonthPct), csvF(m.HitRatePct), strconv.Itoa(m.Trades),
			csvF(m.AvgHoldingDays), csvF(m.TurnoverX), csvF(cap), f2(m.TotalReturnPct)})
	}
	writeRow("primary", "basket", "measured", b.Basket, b.Capacity.CapacityUSD)
	for _, p := range b.PerName {
		cost := ""
		for _, c := range b.Costs {
			if c.Symbol == p.Symbol {
				cost = strconv.FormatFloat(c.TotalRoundTripBps, 'f', 3, 64)
			}
		}
		writeRow("primary", p.Symbol, cost, p.Metrics, nil)
	}
	for _, s := range out.CostStress {
		writeRow("stress:"+s.Name, "basket", fmt.Sprintf("mult=%.1f", s.TokenCostMultiplier), s.Basket, nil)
	}
	if out.Proxy != nil {
		writeRow("proxy_underlying", "basket", "measured", out.Proxy.Basket, out.Proxy.Capacity.CapacityUSD)
	}
	w.Flush()
	return w.Error()
}

func writeCarryTradesCSV(path string, trades []carry.Trade) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"symbol", "token", "perp_coin", "entry_date", "exit_date", "holding_days", "exit_reason",
		"entry_token_price", "exit_token_price", "entry_perp_price", "exit_perp_price",
		"entry_funding_7d_apr_pct", "entry_funding_30d_apr_pct", "token_leg_return_bps", "perp_leg_return_bps",
		"funding_received_bps", "token_cost_bps", "perp_cost_bps", "total_cost_bps", "net_return_bps", "net_return_pct"})
	for _, tr := range trades {
		_ = w.Write([]string{tr.Symbol, tr.Token, tr.PerpCoin, tr.EntryDate, tr.ExitDate, f2(tr.HoldingDays), tr.ExitReason,
			strconv.FormatFloat(tr.EntryTokenPrice, 'f', 6, 64), strconv.FormatFloat(tr.ExitTokenPrice, 'f', 6, 64),
			strconv.FormatFloat(tr.EntryPerpPrice, 'f', 6, 64), strconv.FormatFloat(tr.ExitPerpPrice, 'f', 6, 64),
			csvF(tr.EntryFunding7d), csvF(tr.EntryFunding30d), f4(tr.TokenLegReturnBps), f4(tr.PerpLegReturnBps),
			f4(tr.FundingReceivedBps), f4(tr.TokenCostBps), f4(tr.PerpCostBps), f4(tr.TotalCostBps),
			f4(tr.NetReturnBps), f4(tr.NetReturnPct)})
	}
	w.Flush()
	return w.Error()
}

func fmtPtr(p *float64, nd int) string {
	if p == nil {
		return "—"
	}
	return strconv.FormatFloat(*p, 'f', nd, 64)
}

func fptrText(p *float64) string {
	if p == nil {
		return "—"
	}
	return strconv.FormatFloat(*p, 'f', 3, 64)
}

func f2(v float64) string { return strconv.FormatFloat(v, 'f', 2, 64) }
func f4(v float64) string { return strconv.FormatFloat(v, 'f', 4, 64) }

func csvF(p *float64) string {
	if p == nil {
		return ""
	}
	return strconv.FormatFloat(*p, 'g', -1, 64)
}

func minPtr(a, b *float64) *float64 {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	case *a < *b:
		return a
	default:
		return b
	}
}

func sortedKeys(m map[string]float64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
