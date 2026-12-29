// Command miradesk runs MiraDesk, the Miramarket research desk (web UI,
// agent, widget backend and MCP server), plus terminal and Miramarket CLI
// helpers.
//
//	miradesk serve                 run the web UI, agent and MCP server (default)
//	miradesk ask "question"        run the agent in the terminal
//	miradesk mcp                   MCP server on stdio
//	miradesk miramarket <args…>    run miramarket-cli (login, account status, …)
//	miradesk scan                  score the sentiment watchlist once
//	miradesk tools                 list agent tools
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/Yanuk-K/miradesk/internal/account"
	"github.com/Yanuk-K/miradesk/internal/links"
	"github.com/Yanuk-K/miradesk/internal/venues/kalshi"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Yanuk-K/miradesk/internal/agent"
	"github.com/Yanuk-K/miradesk/internal/calendar"
	"github.com/Yanuk-K/miradesk/internal/config"
	"github.com/Yanuk-K/miradesk/internal/fred"
	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/llm"
	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/mcp"
	"github.com/Yanuk-K/miradesk/internal/miramarket"
	"github.com/Yanuk-K/miradesk/internal/opps"
	"github.com/Yanuk-K/miradesk/internal/relations"
	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/runs"
	"github.com/Yanuk-K/miradesk/internal/scanner"
	"github.com/Yanuk-K/miradesk/internal/sec"
	"github.com/Yanuk-K/miradesk/internal/server"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/stream"
	"github.com/Yanuk-K/miradesk/internal/thesis"
	"github.com/Yanuk-K/miradesk/internal/typesafe"
	"github.com/Yanuk-K/miradesk/internal/venues/basestocks"
	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
	"github.com/Yanuk-K/miradesk/internal/watchsync"
	"github.com/Yanuk-K/miradesk/internal/widgets"
)

type app struct {
	cfg     config.Config
	store   *store.Store
	llm     *llm.Client
	markets *markets.Hub
	res     *research.Hub
	scorer  *research.Scorer
	mm      *miramarket.CLI
	runs    *runs.Book
	acct    *account.Book
	theses  *thesis.Repo
	monitor *thesis.Monitor
	opps    *opps.Repo
	oppScan *opps.Scanner
	cal     *calendar.Calendar
	kalshi  *kalshi.Client
	links   *links.Labeler
	fred    *fred.Client
	sec     *sec.Client
	rel     *relations.Service
	watch   *watchsync.Runner
	agent   *agent.Agent
}

func build(cfg config.Config) (*app, error) {
	st, err := store.Open(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	h := httpx.New()
	lc := llm.New(cfg.LLMBaseURL, cfg.LLMAPIKey, cfg.LLMUserAgent, cfg.LLMTimeout)
	jev := typesafe.New(cfg.TypesafeKey, cfg.TypesafeModel)
	mk := &markets.Hub{PM: polymarket.New(h), HL: hyperliquid.New(h), BS: basestocks.New(h, cfg.MiramarketAPIURL), Jev: jev}
	relRepo, relErr := relations.OpenRepo(cfg.DataDir)
	if relErr != nil {
		// A corrupt measurements file must not take down serve/ask/tools.
		// Measurements still run; only this file's persistence is disabled.
		slog.Warn("relations persistence unavailable", "err", relErr)
	}
	relSvc := &relations.Service{Fetch: &relations.Fetcher{PM: mk.PM, HL: mk.HL}, Repo: relRepo}
	rh := research.NewHub(h)
	rh.FinnhubKey, rh.CryptoPanicKey, rh.XBearer = cfg.FinnhubKey, cfg.CryptoPanicKey, cfg.XBearerToken
	rh.RedditID, rh.RedditSecret = cfg.RedditClientID, cfg.RedditSecret
	rh.TavilyKey, rh.ExaKey, rh.BraveKey, rh.DeepSeekWebKey = cfg.TavilyKey, cfg.ExaKey, cfg.BraveKey, cfg.DeepSeekWebKey
	scorer := &research.Scorer{LLM: lc, Model: cfg.LLMFastModel, Jev: jev}
	mm := miramarket.New(miramarket.Config{Command: cfg.MiramarketCLI, ConfigDir: cfg.MiramarketConfigDir,
		WorkDir: filepath.Join(cfg.DataDir, "miramarket"), WebURL: cfg.MiramarketAppURL,
		SelfHostURL: cfg.MiramarketSelfHostURL, SelfHostToken: cfg.MiramarketSelfHostToken})
	fc, sc := fred.New(h, cfg.FREDAPIKey), sec.New(h, cfg.SECUserAgent)
	book := &runs.Book{CLI: mm, Store: st, PM: mk.PM, Quotes: runs.HubQuotes{PM: mk.PM, HL: mk.HL}}
	acct := &account.Book{CLI: mm, PM: mk.PM, HL: mk.HL, Store: st}
	theses := &thesis.Repo{Store: st}
	monitor := &thesis.Monitor{Repo: theses, Markets: mk, RunState: func(ctx context.Context, miramarketID string) (string, *float64, error) {
		a, err := book.Analysis(ctx, miramarketID)
		if err != nil {
			return "", nil, err
		}
		if !miramarket.Terminal(a.RunStatus) {
			return a.RunStatus, nil, nil
		}
		pnl := a.PnLUSD
		return a.RunStatus, &pnl, nil
	}}
	cal := &calendar.Calendar{H: h, PM: mk.PM, Theses: theses}
	oppRepo := &opps.Repo{Store: st}
	kc := kalshi.New(h)
	labeler := &links.Labeler{LLM: lc, Model: cfg.LLMFastModel, Store: st}
	oppScan := &opps.Scanner{Repo: oppRepo, Markets: mk, News: rh.GoogleNews, Every: cfg.OppsInterval, Kalshi: kc, Links: labeler, Calendar: cal,
		FeeRate: func(ctx context.Context) float64 { // what the account's live Polymarket fills paid
			if r, n := book.FeeRate(ctx, "polymarket"); n > 0 {
				return r
			}
			return 0
		}}
	ag := agent.New(agent.Deps{LLM: lc, Model: cfg.LLMModel, FastModel: cfg.LLMFastModel, ForecastModels: cfg.ForecastModels, MaxSteps: cfg.AgentMaxSteps, MaxTokens: cfg.LLMMaxTokens,
		Markets: mk, Research: rh, Scorer: scorer, Store: st, Miramarket: mm, Runs: book, Account: acct, Theses: theses, ThesisMonitor: monitor, Opps: oppRepo, OppScanner: oppScan, Calendar: cal, Kalshi: kc, Links: labeler, Jev: jev, PublicURL: cfg.PublicURL,
		FRED: fc, SEC: sc, BankrollUSD: cfg.BankrollUSD, Relations: relSvc,
		Widgets: agent.WidgetInfos((&widgets.Server{}).Catalog(), func(e widgets.CatalogEntry) agent.WidgetInfo {
			return agent.WidgetInfo{ID: e.ID, Name: e.Name, Desc: e.Description, W: e.W, H: e.H, Params: e.Params}
		})})
	watch := &watchsync.Runner{Theses: theses, Engine: mm, Every: 10 * time.Minute, MaxAssets: watchsync.DefaultMaxAssets}
	return &app{cfg: cfg, store: st, llm: lc, markets: mk, res: rh, scorer: scorer, mm: mm, runs: book, acct: acct, theses: theses, monitor: monitor, opps: oppRepo, oppScan: oppScan, cal: cal, kalshi: kc, links: labeler, fred: fc, sec: sc, rel: relSvc, watch: watch, agent: ag}, nil
}

func main() {
	cfg := config.Load()
	level := slog.LevelInfo
	if cfg.LogLevel == "debug" {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))

	cmd := "serve"
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	a, err := build(cfg)
	if err != nil {
		fatal(err)
	}
	defer a.store.Close()

	switch cmd {
	case "serve":
		err = a.serve(ctx)
	case "ask":
		err = a.ask(ctx, args)
	case "miramarket", "mm":
		err = a.miramarketCmd(ctx, args)
	case "mcp":
		err = (&mcp.Server{Agent: a.agent, Version: version}).ServeStdio(ctx, os.Stdin, os.Stdout)
	case "scan":
		(&scanner.Scanner{Store: a.store, Research: a.res, Scorer: a.scorer, Every: time.Hour}).ScanOnce(ctx)
	case "relations":
		err = a.relationsCmd(ctx, args)
	case "xvenue":
		err = a.xvenueCmd(ctx, args)
	case "edge":
		err = a.edgeCmd(ctx, args)
	case "tools":
		for _, t := range a.agent.Tools() {
			fmt.Printf("%-24s %s\n", t.Name, firstSentence(t.Description))
		}
	case "help", "-h", "--help":
		fmt.Println(strings.TrimSpace(usage))
	default:
		err = fmt.Errorf("unknown command %q\n\n%s", cmd, usage)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		fatal(err)
	}
}

const version = "0.2.0"

const usage = `
miradesk — the Miramarket research desk

  miradesk serve                     start the HTTP server: web UI, agent, widgets, MCP
  miradesk ask [-v] [-model m] [-deep] "question"
                                     run the agent in the terminal
  miradesk miramarket <cli args…>    run the Miramarket CLI with the agent's settings
                                     (e.g. login, auth status, account status, strategies list)
  miradesk scan                      score the sentiment watchlist once
  miradesk relations measure --market <id> --token <clob-token-id> --venue hyperliquid --symbol BTC [--bucket auto|5m|15m|30m|1h|4h|1d] [--days N]
                                     measure whether a Polymarket probability leads an instrument
                                     (window defaults to the market's creation, capped at 180 days)
  miradesk relations candidates [--category politics] [--min-volume-24h 20000] [--min-changes 20] [--window-days 30]
                                     rank candidate pairs by 24h/lifetime volume and observed movement
  miradesk relations list            print saved measurements from data/relations.json
  miradesk xvenue scan [--market id] [--subject text] [--per-subject N]
                      [--label-budget 30] [--fees live|flat:0.02] [--hold]
                      [--tol 0.02] [--min-confidence 0.8] [--min-net-cents 0]
                                     check the arithmetic the Kalshi relations impose and report
                                     bound violations after fees (not arbitrage; Kalshi is read-only)
  miradesk mcp                       MCP server on stdio (Claude Desktop/Code, Cursor, …);
                                     over HTTP it is served at /mcp by "miradesk serve"
  miradesk edge scan [--min-net-usd N] [--min-net-pct P] [--min-apr-pct A]
                      [--unit-usd U] [--maker] [--target name] [--no-ledger]
                                     read-only deterministic macro-ladder arb scan (JSON lines)
  miradesk edge smoke [--live]       offline fixture check, plus live read-only scan with --live
  miradesk edge report [--json] [--limit N]
                                     summarise the deterministic edge ledger
  miradesk edge carry snapshot [--symbols NVDA,GOOGL,MU|all] [--notional 500] [--db data/carry_ledger_v2.db]
                      [--depth-cap-bps 100] [--depth-max-usd 1000000] [--no-depth] [--json]
                                     measure the Base token round trip + depth on-chain and snapshot it
  miradesk edge carry report [--db ...] [--hold-days 30] [--json|--csv]
                                     net-carry report using measured token cost (no 10bps assumption)
  miradesk edge carry scan [--live] [--db ...] [--symbols ...] [--entry-funding-apr 5] [--json|--csv|--text]
                                     deterministic entry-rule scanner (no LLM, no live orders)
  miradesk edge carry post [--dry-run] [--symbols ...] [--notional 500] [--max-posts 1] [--json]
                                     paper-post eligible pairs through the gated demo path only
  miradesk edge carry backtest [--symbols NVDA,GOOGL,MU] [--entry-funding-apr 5] ... [--proxy] [--json|--csv]
                                     historical carry backtest, costs, metrics, stability, capacity
  miradesk tools                     list agent tools

Configuration is read from the environment / .env (see .env.example).
`

func (a *app) serve(ctx context.Context) error {
	srv := &server.Server{Cfg: a.cfg, Agent: a.agent, Store: a.store, Res: a.res, MCP: &mcp.Server{Agent: a.agent, Version: version}, Stream: stream.New(ctx),
		Widgets: &widgets.Server{M: a.markets, R: a.res, Store: a.store, FRED: a.fred, SEC: a.sec, Runs: a.runs, Account: a.acct, Theses: a.theses, Opps: a.opps, OppScanner: a.oppScan, Calendar: a.cal, Kalshi: a.kalshi, Links: a.links}}
	hs := &http.Server{Addr: a.cfg.Addr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go (&scanner.Scanner{Store: a.store, Research: a.res, Scorer: a.scorer, Every: a.cfg.WatchInterval}).Run(ctx)
	go a.monitor.Run(ctx) // theses: resolution scoring, invalidations, catalysts
	go a.oppScan.Run(ctx) // opportunity inbox
	// Keep a self-hosted engine subscribed to the active edge candidates and
	// open theses, capped at watchsync.DefaultMaxAssets so stale tokens do not
	// crowd out the ladder rungs the edge scanner is watching.
	go a.watch.Run(ctx)
	go func() {
		<-ctx.Done()
		sh, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hs.Shutdown(sh)
	}()
	slog.Info("miramarket research listening", "addr", a.cfg.Addr, "public_url", a.cfg.PublicURL, "model", a.cfg.LLMModel,
		"llm_configured", a.cfg.LLMAPIKey != "", "jev", a.cfg.TypesafeKey != "", "miramarket_cli", a.mm.Available() == nil, "miramarket_self_hosted", a.mm.SelfHosted(), "web_search", a.res.SearchProvider(), "auth", len(a.cfg.APIKeys) > 0)
	if err := a.mm.Available(); err != nil {
		slog.Warn("Miramarket account features disabled", "err", err)
	}
	if a.cfg.LLMAPIKey == "" {
		slog.Warn("LLM_API_KEY is not set: data widgets work, the agent will ask you to configure a key")
	}
	if host, _, _ := net.SplitHostPort(a.cfg.Addr); len(a.cfg.APIKeys) == 0 && host != "127.0.0.1" && host != "localhost" && host != "::1" {
		slog.Warn("listening beyond loopback without MMR_API_KEYS: anyone who can reach this port can use the agent, MCP tools and your LLM key", "addr", a.cfg.Addr)
	}
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (a *app) ask(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("ask", flag.ExitOnError)
	verbose := fs.Bool("v", false, "verbose tool output")
	model := fs.String("model", "", "LLM model override")
	deep := fs.Bool("deep", false, "deep research mode")
	_ = fs.Parse(args)
	q := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if q == "" {
		return errors.New(`usage: miradesk ask "your question"`)
	}
	t := newTerm(*verbose)
	err := a.agent.Handle(ctx, &agent.Input{Messages: []llm.Message{{Role: "user", Content: q}}, Model: *model, Deep: *deep}, t)
	fmt.Println()
	return err
}

// miramarketCmd hands `miradesk miramarket <args…>` straight to the Miramarket
// CLI with the terminal attached (login, logout, account setup, …), using
// the same CLI command and config dir as the agent.
func (a *app) miramarketCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		args = []string{"auth", "status"}
	}
	// A self-hosted Miramarket has no `miramarket-cli` binary to hand off
	// to: the desk's own client is the CLI, so run it here and print the same
	// JSON envelope the hosted CLI would have printed. Scripts (the research
	// loop) can then point $C at either product unchanged.
	if a.mm.SelfHosted() {
		var env map[string]any
		var err error
		if len(args) > 0 && args[0] == "post" {
			env, err = a.selfHostPost(ctx, args)
		} else {
			env, err = a.mm.Run(ctx, args...)
		}
		if err != nil {
			return err
		}
		if err := printJSON(env); err != nil {
			return err
		}
		if ok, has := env["ok"].(bool); has && !ok {
			os.Exit(1)
		}
		return nil
	}
	err := a.mm.Passthrough(ctx, args, os.Stdin, os.Stdout, os.Stderr)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		os.Exit(exit.ExitCode()) // the CLI already printed its own error
	}
	return err
}

// selfHostPost is the self-host `miradesk miramarket post` path used by the
// research loop. It parses the CLI's post arguments, then routes the strategy
// through the agent's shared posting gates (exposure, take-profit, class
// calibration) before the self-host client can call POST /v1/strategies.
func (a *app) selfHostPost(ctx context.Context, args []string) (map[string]any, error) {
	path, name, demo, start, err := parsePostArgs(args)
	if err != nil {
		return map[string]any{"ok": false, "command": "post", "code": "INPUT_ERROR", "error": err.Error()}, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return map[string]any{"ok": false, "command": "post", "code": "INPUT_ERROR", "error": err.Error()}, nil
	}
	env, err := a.agent.PostGated(ctx, raw, name, nil, demo, start)
	if err != nil {
		return map[string]any{"ok": false, "command": "post", "error": err.Error()}, nil
	}
	return env, nil
}

// parsePostArgs reads the flags the self-host CLI wrapper passes to `post`:
// <strategy.json> --name <name> [--demo] [--no-start] [--idempotency-key k]
// [--json]. Unknown flags are ignored, matching the CLI's forward-compatible
// argument handling.
func parsePostArgs(args []string) (path, name string, demo, start bool, err error) {
	start = true
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--demo":
			demo = true
		case a == "--no-start":
			start = false
		case a == "--name":
			if i+1 >= len(args) {
				return "", "", false, false, errors.New("--name needs a value")
			}
			i++
			name = args[i]
		case strings.HasPrefix(a, "--name="):
			name = strings.TrimPrefix(a, "--name=")
		case a == "--idempotency-key", a == "--json", a == "--verbose":
			if a == "--idempotency-key" && i+1 < len(args) {
				i++
			}
		case strings.HasPrefix(a, "--idempotency-key="):
		case strings.HasPrefix(a, "-"):
			// Unknown flag: keep forward compatibility with the CLI wrapper.
		default:
			if path == "" {
				path = a
			}
		}
	}
	if path == "" {
		return "", "", false, false, errors.New("a strategy JSON file is required")
	}
	return path, name, demo, start, nil
}

// relationsCmd measures one link or lists the persisted measurements. It is
// the terminal twin of the agent's `relations` tool.
func (a *app) relationsCmd(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "list" {
		return printJSON(a.rel.List())
	}
	if args[0] == "candidates" || args[0] == "scan" {
		return a.relationsCandidatesCmd(ctx, args[1:])
	}
	if args[0] != "measure" {
		return errors.New(`usage: miradesk relations measure --token <clob-token-id> --venue hyperliquid --symbol BTC [--market <id>] [--bucket auto|5m|15m|30m|1h|4h|1d] [--days N] [--from RFC3339] [--to RFC3339] [--as-of RFC3339]
       miradesk relations candidates [--category <name>] [--min-volume-24h 20000] [--min-changes 20] [--window-days 30] [--limit 25]
       miradesk relations list`)
	}
	fs := flag.NewFlagSet("relations measure", flag.ExitOnError)
	market := fs.String("market", "", "Polymarket market/event id (for the live fee schedule and volume)")
	token := fs.String("token", "", "Polymarket CLOB outcome token id")
	venue := fs.String("venue", "hyperliquid", "instrument venue")
	symbol := fs.String("symbol", "", "instrument symbol (BTC, xyz:NVDA)")
	bucket := fs.String("bucket", "auto", "bucket: auto, 5m, 15m, 30m, 1h, 4h or 1d (auto uses the signal's median print gap)")
	days := fs.Float64("days", 0, "explicit lookback days; when omitted the window starts at the market's creation, capped at 180 days")
	fromStr := fs.String("from", "", "start time (RFC3339 or YYYY-MM-DD)")
	toStr := fs.String("to", "", "end time (RFC3339 or YYYY-MM-DD; default as-of)")
	asOfStr := fs.String("as-of", "", "causal cutoff (RFC3339 or YYYY-MM-DD; default now)")
	maxLagHours := fs.Float64("max-lag-hours", 0, "narrower lag cap in hours (still clamped to ±48 buckets)")
	permutations := fs.Int("permutations", 0, "shuffles for the scan-wide null (default 1000)")
	seed := fs.Int64("seed", 0, "shuffle seed (default 0x5EED)")
	_ = fs.Parse(args[1:])
	if strings.TrimSpace(*token) == "" || strings.TrimSpace(*symbol) == "" {
		return errors.New("relations measure needs --token and --symbol")
	}
	b, auto, err := relations.ParseBucketRequest(*bucket)
	if err != nil {
		return err
	}
	asOf := time.Now().UTC()
	if *asOfStr != "" {
		if asOf, err = parseCLITime(*asOfStr); err != nil {
			return fmt.Errorf("as-of: %w", err)
		}
	}
	to := asOf
	if *toStr != "" {
		if to, err = parseCLITime(*toStr); err != nil {
			return fmt.Errorf("to: %w", err)
		}
	}
	if to.After(asOf) {
		return relations.LookAheadError("window end", to, asOf)
	}
	var from time.Time
	if *fromStr != "" {
		if from, err = parseCLITime(*fromStr); err != nil {
			return fmt.Errorf("from: %w", err)
		}
	} else if *days > 0 {
		// Explicit --days wins. Otherwise leave from zero: the service starts
		// at the market's creation, capped at 180 days. No age filter.
		from = to.Add(-time.Duration(*days * 24 * float64(time.Hour)))
	}
	if !from.IsZero() && !from.Before(to) {
		return fmt.Errorf("from (%s) must be before to (%s)", from.Format(time.RFC3339), to.Format(time.RFC3339))
	}
	requested := b
	if auto {
		requested = relations.AutoBucket
	}
	res, err := a.rel.Measure(ctx, relations.MeasureRequest{
		SignalMarketID: *market, SignalTokenID: *token, Venue: *venue, Symbol: *symbol,
		Bucket: requested, From: from, To: to, AsOf: asOf, MaxLagHours: *maxLagHours,
		Permutations: *permutations, Seed: *seed,
	})
	if err != nil {
		return err
	}
	if res.Relation.Note != "" {
		fmt.Fprintln(os.Stderr, "note:", res.Relation.Note)
	}
	fmt.Fprintf(os.Stderr, "bucket: %s (%s)\n", res.Relation.Bucket, res.Relation.BucketReason)
	activity := fmt.Sprintf("%.2fd window", res.Relation.WindowDays)
	if res.Relation.DistinctPrices != nil && res.Relation.DistinctChanges != nil {
		activity = fmt.Sprintf("%d distinct prices, %d changes, %s", *res.Relation.DistinctPrices, *res.Relation.DistinctChanges, activity)
	} else {
		activity = "movement not recorded, " + activity
	}
	if res.Relation.Volume24h != nil {
		activity += fmt.Sprintf(", $%.0f 24h volume", *res.Relation.Volume24h)
	}
	if res.Relation.VolumeTotal != nil {
		activity += fmt.Sprintf(", $%.0f lifetime volume", *res.Relation.VolumeTotal)
	}
	fmt.Fprintln(os.Stderr, "activity:", activity)
	switch res.Relation.Verdict() {
	case "inconclusive":
		fmt.Fprintln(os.Stderr, "inconclusive — the best lag is within what shuffling produces")
	case "unverified":
		fmt.Fprintln(os.Stderr, "unverified — measured without the scan-wide permutation test; re-measure")
	}
	return printJSON(res)
}

func (a *app) relationsCandidatesCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("relations candidates", flag.ExitOnError)
	category := fs.String("category", "", "optional Gamma category (politics, sports, crypto, finance, tech, …)")
	minVolume := fs.Float64("min-volume-24h", relations.DefaultMinVolume24h, "minimum 24h volume in USD")
	minChanges := fs.Int("min-changes", relations.DefaultMinDistinctChanges, "minimum distinct bucket-to-bucket price changes in the window")
	windowDays := fs.Float64("window-days", 30, "recent observation window in days (not a market-age filter)")
	fidelity := fs.Int("fidelity", relations.DefaultCandidateFidelityMinutes, "raw print resolution in minutes")
	scanLimit := fs.Int("scan-limit", relations.DefaultCandidateScanLimit, "markets pulled from each venue ranking")
	limit := fs.Int("limit", relations.DefaultCandidateLimit, "ranked candidates returned")
	_ = fs.Parse(args)

	scan, err := a.rel.ScanCandidates(ctx, relations.CandidateOptions{
		Category:           *category,
		MinVolume24h:       *minVolume,
		MinDistinctChanges: *minChanges,
		Window:             time.Duration(*windowDays * 24 * float64(time.Hour)),
		FidelityMinutes:    *fidelity,
		ScanLimit:          *scanLimit,
		Limit:              *limit,
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "ranked %d of %d scanned (%d below volume floor, %d below movement floor, %d without history)\n",
		len(scan.Candidates), scan.Scanned, scan.VolumeRejected, scan.MovementRejected, scan.FetchRejected)
	fmt.Fprintf(os.Stderr, "ranking: %s; window %.0fd, %dm prints\n", scan.Ranking, scan.WindowDays, scan.FidelityMinutes)
	for _, w := range scan.Warnings {
		fmt.Fprintln(os.Stderr, "warning:", w)
	}
	for i, c := range scan.Candidates {
		fmt.Fprintf(os.Stderr, "%2d. %-10s 24h $%-12.0f lifetime $%-14.0f distinct %-5d changes %-5d stdev %-7.4f max %-6.4f %-3s %s\n",
			i+1, c.MarketID, c.Volume24h, c.VolumeTotal, c.DistinctPrices, c.DistinctChanges,
			c.BucketReturnStdev, c.LargestBucketMove, c.Bucket, c.RankReason)
	}
	return printJSON(scan)
}

func parseCLITime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("parse %q as RFC3339 or YYYY-MM-DD", s)
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func firstSentence(s string) string {
	if i := strings.IndexByte(s, '\n'); i > 0 {
		s = s[:i]
	}
	if i := strings.Index(s, ". "); i > 0 {
		return s[:i+1]
	}
	return s
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
