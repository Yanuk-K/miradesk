package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/edge"
)

// edgeCmd is the deterministic edge desk CLI: scan (one live read-only pass),
// smoke (offline fixture plus optional live read-only pass) and report (read
// the SQLite ledger). It never auto-posts and is not wired into the cron loop.
func (a *app) edgeCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: miradesk edge scan|smoke|report|carry [flags]")
	}
	switch args[0] {
	case "scan":
		return a.edgeScanCmd(ctx, args[1:])
	case "smoke":
		return a.edgeSmokeCmd(ctx, args[1:])
	case "report":
		return a.edgeReportCmd(ctx, args[1:])
	case "carry":
		return a.carryCmd(ctx, args[1:])
	case "help", "-h", "--help":
		fmt.Println("usage: miradesk edge scan|smoke|report|carry [flags]")
		return nil
	default:
		return fmt.Errorf("unknown edge subcommand %q (use scan, smoke, report or carry)", args[0])
	}
}

func edgeTargetsFromFlags(names []string) []edge.Target {
	all := edge.DefaultTargets()
	if len(names) == 0 {
		return all
	}
	want := map[string]bool{}
	for _, n := range names {
		for _, part := range strings.Split(n, ",") {
			if p := strings.ToLower(strings.TrimSpace(part)); p != "" {
				want[p] = true
			}
		}
	}
	var out []edge.Target
	for _, t := range all {
		if want[strings.ToLower(t.Name)] {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return all
	}
	return out
}

type edgeFlags struct {
	minNetUSD  float64
	minNetPct  float64
	minAprPct  float64
	unitUSD    float64
	targetSets float64
	maker      bool
	targets    []string
}

func (f *edgeFlags) bind(fs *flag.FlagSet) {
	fs.Float64Var(&f.minNetUSD, "min-net-usd", 0, "absolute net EV floor in USD (default 0; percent floor still applies)")
	fs.Float64Var(&f.minNetPct, "min-net-pct", 1.0, "minimum net EV as percent of all-in cost (default 1%)")
	fs.Float64Var(&f.minAprPct, "min-apr-pct", 15.0, "minimum annualized net return percent (default 15%)")
	fs.Float64Var(&f.unitUSD, "unit-usd", 50.0, "per-basket budget cap in USD (default 50)")
	fs.Float64Var(&f.targetSets, "sets", 0, "target sets (0 = solve by depth/budget)")
	fs.BoolVar(&f.maker, "maker", false, "compile entries as LIMIT_PRICE maker orders")
	fs.Func("target", "macro target name to include (repeatable: us_cpi, ppi, pce, payrolls, uk_cpi)", func(v string) error {
		f.targets = append(f.targets, v)
		return nil
	})
}

func (f *edgeFlags) opts() edge.ScanOptions {
	return edge.ScanOptions{MinNetUSD: f.minNetUSD, MinNetPct: f.minNetPct, MinAPRPct: f.minAprPct,
		UnitUSD: f.unitUSD, TargetSets: f.targetSets}
}

func (a *app) edgeScanCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("edge scan", flag.ExitOnError)
	var ef edgeFlags
	ef.bind(fs)
	noLedger := fs.Bool("no-ledger", false, "do not write the ledger")
	post := fs.Bool("post", false, "post qualifying baskets through the gated demo path (needs kill_switch false and demo_post_mode autonomous in STATE.md)")
	_ = fs.Parse(args)
	if a.markets == nil || a.markets.PM == nil {
		return errors.New("edge scan: Polymarket client is not configured")
	}
	targets := edgeTargetsFromFlags(ef.targets)
	now := time.Now()
	opts := ef.opts()
	opts.Now = now
	res, err := edge.LiveScan(ctx, a.markets.PM, targets, opts)
	if err != nil {
		return err
	}
	var ledger *edge.Ledger
	if !*noLedger {
		if ledger, err = edge.OpenLedger(a.store); err != nil {
			return err
		}
	}
	enc := json.NewEncoder(os.Stdout)
	emitted := 0
	for _, opp := range res.Opportunities {
		comp, cerr := edge.CompileOpportunity(ctx, opp, nil, ef.maker)
		if cerr != nil {
			if ledger != nil {
				rec := edge.RecordFromOpportunity(opp, now, "rejected_compile", "", "", "rejected")
				rec.Reason = cerr.Error()
				if _, lerr := ledger.LogOpportunity(ctx, rec); lerr != nil {
					return lerr
				}
			}
			fmt.Fprintf(os.Stderr, "edge scan: compile rejected %s: %v\n", opp.ID, cerr)
			continue
		}
		strategyID := comp.Strategy.StrategyID
		for _, w := range comp.Warnings {
			fmt.Fprintf(os.Stderr, "edge scan: warning %s: %s\n", opp.ID, w)
		}
		action, status, runID := edge.ActionShadow, "open", ""
		if *post {
			if why := edgePostingAllowed(); why != "" {
				fmt.Fprintf(os.Stderr, "edge scan: not posting %s: %s\n", opp.ID, why)
			} else if a.agent == nil {
				fmt.Fprintf(os.Stderr, "edge scan: not posting %s: agent not configured\n", opp.ID)
			} else {
				raw, merr := json.Marshal(comp.Strategy)
				if merr != nil {
					fmt.Fprintf(os.Stderr, "edge scan: not posting %s: %v\n", opp.ID, merr)
				} else {
					name := "edge-" + strings.ToLower(opp.Kind) + "-" + opp.EventID
					env, perr := a.agent.PostGated(ctx, raw, name, nil, true, true)
					switch {
					case perr != nil:
						fmt.Fprintf(os.Stderr, "edge scan: post error %s: %v\n", opp.ID, perr)
					case env["posted"] == true:
						action, status = "posted", "running"
						if sid, ok := env["strategyId"].(string); ok && sid != "" {
							strategyID = sid
						}
						if rid, ok := env["runId"].(string); ok {
							runID = rid
						}
						fmt.Fprintf(os.Stderr, "edge scan: posted %s strategy=%s run=%s\n", opp.ID, strategyID, runID)
					default:
						fmt.Fprintf(os.Stderr, "edge scan: post refused %s: gate=%v reason=%v\n", opp.ID, env["gate"], env["reason"])
					}
				}
			}
		}
		if ledger != nil {
			rec := edge.RecordFromOpportunity(opp, now, action, strategyID, runID, status)
			oppID, lerr := ledger.LogOpportunity(ctx, rec)
			if lerr != nil {
				return lerr
			}
			legs, _ := json.Marshal(opp.Legs)
			if _, lerr = ledger.LogTrade(ctx, edge.TradeRecord{OpportunityID: oppID, TS: now.Unix(), Kind: opp.Kind,
				EventID: opp.EventID, LegsJSON: legs, Sets: opp.Sets, CostUSD: opp.CostUSD, FeeUSD: opp.TotalFeeUSD,
				FeeSource: opp.FeeSource, ExpectedPayoutUSD: opp.GrossPayoutUSD, NetEVUSD: opp.NetEVUSD, APR: opp.APR,
				Action: action, StrategyID: strategyID, RunID: runID, Status: status, OpenedAt: now.Unix()}); lerr != nil {
				return lerr
			}
		}
		if err := enc.Encode(opp); err != nil {
			return err
		}
		emitted++
	}
	if ledger != nil {
		for _, rej := range res.Rejections {
			rec := edge.OpportunityRecord{TS: now.Unix(), Kind: rej.Kind, EventID: rej.EventID, EventTitle: rej.EventTitle,
				LegsJSON: json.RawMessage("[]"), FeeSource: "", Action: rej.Action, Status: "rejected", Reason: rej.Reason}
			if _, lerr := ledger.LogOpportunity(ctx, rec); lerr != nil {
				return lerr
			}
		}
	}
	var netTotal float64
	for _, o := range res.Opportunities {
		netTotal += o.NetEVUSD
	}
	fmt.Fprintf(os.Stderr, "edge scan: events=%d opportunities=%d emitted=%d rejections=%d modeled_net_ev_usd=%.4f\n",
		res.EventsScanned, len(res.Opportunities), emitted, len(res.Rejections), netTotal)
	return nil
}

func (a *app) edgeSmokeCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("edge smoke", flag.ExitOnError)
	var ef edgeFlags
	ef.bind(fs)
	live := fs.Bool("live", false, "also run one read-only scan against live Gamma/CLOB (no posting)")
	_ = fs.Parse(args)
	now := time.Now()
	opts := ef.opts()
	opts.Now = now

	evs, books := edge.OfflineFixture(now)
	res := edge.ScanEvents(ctx, evs, edge.MapBook(books), opts)
	if len(res.Opportunities) == 0 {
		return fmt.Errorf("edge smoke: offline fixture produced no opportunity (%d rejections)", len(res.Rejections))
	}
	opp := res.Opportunities[0]
	comp, err := edge.CompileOpportunity(ctx, opp, nil, ef.maker)
	if err != nil {
		return fmt.Errorf("edge smoke: compile fixture: %w", err)
	}
	if !comp.Validation.Valid {
		return fmt.Errorf("edge smoke: compiled fixture invalid: %v", comp.Validation.Errors)
	}
	if !ef.maker && comp.Shape.Class != "arb_basket" {
		return fmt.Errorf("edge smoke: complete-set fixture shape = %q, want arb_basket", comp.Shape.Class)
	}
	offline := map[string]any{
		"mode": "offline", "events": res.EventsScanned, "opportunities": len(res.Opportunities),
		"rejections": len(res.Rejections), "kind": opp.Kind, "sets": opp.Sets,
		"vwap_cost_usd": opp.VWAPCostUSD, "fee_usd": opp.TotalFeeUSD, "cost_usd": opp.CostUSD,
		"gross_payout_usd": opp.GrossPayoutUSD, "net_ev_usd": opp.NetEVUSD, "net_pct": opp.NetPct,
		"apr_pct": opp.APR, "days_left": opp.DaysLeft, "shape": comp.Shape.Class,
		"strategy_id": comp.Strategy.StrategyID, "valid": comp.Validation.Valid, "maker": ef.maker,
	}
	if len(comp.Warnings) > 0 {
		offline["warnings"] = comp.Warnings
	}
	out := map[string]any{"ok": true, "offline": offline, "posted": false}
	if *live {
		liveTargets := edgeTargetsFromFlags(ef.targets)
		liveRes, err := edge.LiveScan(ctx, a.markets.PM, liveTargets, opts)
		if err != nil {
			return fmt.Errorf("edge smoke --live: %w", err)
		}
		rejBy := map[string]int{}
		for _, r := range liveRes.Rejections {
			rejBy[r.Kind+":"+r.Reason]++
		}
		liveSummary := map[string]any{"mode": "live", "events": liveRes.EventsScanned,
			"opportunities": len(liveRes.Opportunities), "rejections": len(liveRes.Rejections),
			"rejection_reasons": rejBy, "posted": false}
		var sample []map[string]any
		for i, o := range liveRes.Opportunities {
			if i >= 10 {
				break
			}
			sample = append(sample, map[string]any{"id": o.ID, "kind": o.Kind, "event_id": o.EventID,
				"sets": o.Sets, "net_ev_usd": o.NetEVUSD, "apr_pct": o.APR})
		}
		liveSummary["opportunities_sample"] = sample
		out["live"] = liveSummary
	}
	return printJSON(out)
}

func (a *app) edgeReportCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("edge report", flag.ExitOnError)
	limit := fs.Int("limit", 50, "number of newest ledger rows to show")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	_ = fs.Parse(args)
	ledger, err := edge.OpenLedger(a.store)
	if err != nil {
		return err
	}
	rep, err := ledger.Report(ctx, true, *limit)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(rep)
	}
	fmt.Printf("edge ledger: opportunities=%d paper_trades=%d total_net_ev_usd=%.4f total_realized_pnl_usd=%.4f realization_ratio=%.2f\n",
		rep.Opportunities, rep.PaperTrades, rep.TotalNetEVUSD, rep.TotalRealized, rep.RealizationRatio())
	actions := make([]string, 0, len(rep.ByAction))
	for k := range rep.ByAction {
		actions = append(actions, k)
	}
	sort.Strings(actions)
	for _, k := range actions {
		fmt.Printf("  action %-20s %d\n", k, rep.ByAction[k])
	}
	kinds := make([]string, 0, len(rep.ByKind))
	for k := range rep.ByKind {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		ks := rep.ByKind[k]
		fmt.Printf("  kind %-18s n=%d net_ev_usd=%.4f avg_apr_pct=%.1f realized_pnl_usd=%.4f\n",
			k, ks.Opportunities, ks.NetEVUSD, ks.AvgAPR, ks.RealizedPnLUSD)
	}
	if len(rep.OpportunityRows) == 0 {
		fmt.Println("  (no ledger rows yet; run `miradesk edge scan` or `miradesk edge smoke`)")
		return nil
	}
	fmt.Printf("  newest %d opportunities:\n", len(rep.OpportunityRows))
	for _, r := range rep.OpportunityRows {
		fmt.Printf("    %s %-15s event=%s sets=%.0f cost=$%.2f net_ev=$%.2f apr=%.1f%% action=%s status=%s\n",
			time.Unix(r.TS, 0).UTC().Format("2006-01-02 15:04"), r.Kind, r.EventID, r.Sets, r.TotalCostUSD,
			r.NetEVUSD, r.APR, r.Action, r.Status)
	}
	return nil
}

// edgePostingAllowed reads the lab's human switches (STATE.md) so the
// deterministic scanner cannot post while the desk is stopped or supervised.
// MIRALAB_STATE overrides the path (tests).
func edgePostingAllowed() string {
	path := os.Getenv("MIRALAB_STATE")
	if path == "" {
		home, _ := os.UserHomeDir()
		path = home + "/Documents/deepseek-harness/default-workspace/mira-lab/STATE.md"
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "cannot read STATE.md: " + err.Error()
	}
	var kill, mode string
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "kill_switch:"); ok {
			kill = strings.TrimSpace(strings.SplitN(v, "#", 2)[0])
		}
		if v, ok := strings.CutPrefix(line, "demo_post_mode:"); ok {
			mode = strings.TrimSpace(strings.SplitN(v, "#", 2)[0])
		}
	}
	if kill != "false" {
		return "kill_switch is " + kill
	}
	if mode != "autonomous" {
		return "demo_post_mode is " + mode
	}
	return ""
}
