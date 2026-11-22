package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/Yanuk-K/miradesk/internal/xvenue"
)

// xvenueCmd is the terminal twin of the agent's xvenue tool: it reuses the
// kalshi compare path, evaluates the labelled relations as bounds, and
// prints the report as JSON with a human summary on stderr.
func (a *app) xvenueCmd(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "scan" {
		return errors.New(`usage: miradesk xvenue scan [--market id] [--subject text] [--per-subject N]
       [--label-budget 30] [--fees live|flat:0.02] [--hold]
       [--tol 0.02] [--min-confidence 0.8] [--min-net-cents 0]`)
	}
	fs := flag.NewFlagSet("xvenue scan", flag.ExitOnError)
	market := fs.String("market", "", "comma-separated Polymarket ids/slugs/URLs")
	subject := fs.String("subject", "", "comma-separated search terms (watchlist subjects)")
	perSubject := fs.Int("per-subject", 1, "markets per subject")
	budget := fs.Int("label-budget", 30, "new LLM labels across the scan (0 = cached only)")
	feesStr := fs.String("fees", "live", "live or flat:<rate>")
	hold := fs.Bool("hold", false, "hold to settlement (one fill per leg) instead of a round trip")
	tol := fs.Float64("tol", xvenue.DefaultTolerance, "tolerance in probability points")
	minConf := fs.Float64("min-confidence", xvenue.DefaultMinConfidence, "minimum label confidence")
	minNet := fs.Float64("min-net-cents", 0, "minimum net edge in cents to call a row tradeable")
	_ = fs.Parse(args[1:])

	fees, err := xvenue.ParseFees(*feesStr)
	if err != nil {
		return err
	}
	sc := &xvenue.Scanner{Markets: a.markets, Kalshi: a.kalshi, Links: a.links, Store: a.store}
	rep, err := sc.Scan(ctx, xvenue.Request{
		Markets: csvList(*market), Subjects: csvList(*subject), PerSubject: *perSubject,
		LabelBudget: *budget, Fees: fees, Tolerance: *tol, MinConfidence: *minConf,
		HoldToSettlement: *hold, MinNetCents: *minNet,
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "labels: %d pairs (%d cached, %d fresh, %d attempted, %d pending, %d failed)\n",
		rep.Labels.Pairs, rep.Labels.Cached, rep.Labels.Fresh, rep.Labels.Attempted, rep.Labels.Pending, rep.Labels.Failed)
	fmt.Fprintf(os.Stderr, "fees: %s, %s\n", rep.FeeModel.Name, feeBasis(rep.FeeModel))
	fmt.Fprintf(os.Stderr, "%d market(s), %d pair(s), %d constraint(s), %d bound violation(s), %d consistent\n",
		rep.MarketsScanned, rep.Counts.Pairs, rep.Counts.Constraints, len(rep.Rows), rep.Counts.Consistent)
	for _, w := range rep.Warnings {
		fmt.Fprintln(os.Stderr, "warning:", w)
	}
	for _, e := range rep.Errors {
		fmt.Fprintln(os.Stderr, "error:", e)
	}
	for _, r := range rep.Rows {
		var ks []string
		for _, k := range r.Kalshi {
			ks = append(ks, fmt.Sprintf("%s %.3f/%.3f", k.Market, k.YesBid, k.YesAsk))
		}
		fmt.Fprintf(os.Stderr, "%-9s %-12s rule %-42s viol %6.2fc fees %6.2fc net %+7.2fc short %5.2fc pm %.3f/%.3f k %s\n",
			r.Relation, r.Status, r.Rule, r.ViolationCents, r.FeeTotalCents, r.NetEdgeCents, r.ShortfallCents,
			r.Polymarket.YesBid, r.Polymarket.YesAsk, strings.Join(ks, " | "))
	}
	return printJSON(rep)
}

func feeBasis(m xvenue.FeeModel) string {
	mode := "one fill per leg (hold)"
	if m.RoundTrip {
		mode = "round trip"
	}
	return fmt.Sprintf("%s, %d fill(s)/leg", mode, m.FillsPerLeg)
}

func csvList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
