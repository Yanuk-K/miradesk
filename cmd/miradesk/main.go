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
	rh := research.NewHub(h)
	rh.FinnhubKey, rh.CryptoPanicKey, rh.XBearer = cfg.FinnhubKey, cfg.CryptoPanicKey, cfg.XBearerToken
	rh.RedditID, rh.RedditSecret = cfg.RedditClientID, cfg.RedditSecret
	rh.TavilyKey, rh.ExaKey, rh.BraveKey = cfg.TavilyKey, cfg.ExaKey, cfg.BraveKey
	scorer := &research.Scorer{LLM: lc, Model: cfg.LLMFastModel, Jev: jev}
	mm := miramarket.New(miramarket.Config{Command: cfg.MiramarketCLI, ConfigDir: cfg.MiramarketConfigDir,
		WorkDir: filepath.Join(cfg.DataDir, "miramarket"), WebURL: cfg.MiramarketAppURL})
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
	ag := agent.New(agent.Deps{LLM: lc, Model: cfg.LLMModel, FastModel: cfg.LLMFastModel, MaxSteps: cfg.AgentMaxSteps, MaxTokens: cfg.LLMMaxTokens,
		Markets: mk, Research: rh, Scorer: scorer, Store: st, Miramarket: mm, Runs: book, Account: acct, Theses: theses, ThesisMonitor: monitor, Opps: oppRepo, OppScanner: oppScan, Calendar: cal, Kalshi: kc, Links: labeler, Jev: jev, PublicURL: cfg.PublicURL,
		FRED: fc, SEC: sc, BankrollUSD: cfg.BankrollUSD,
		Widgets: agent.WidgetInfos((&widgets.Server{}).Catalog(), func(e widgets.CatalogEntry) agent.WidgetInfo {
			return agent.WidgetInfo{ID: e.ID, Name: e.Name, Desc: e.Description, W: e.W, H: e.H, Params: e.Params}
		})})
	return &app{cfg: cfg, store: st, llm: lc, markets: mk, res: rh, scorer: scorer, mm: mm, runs: book, acct: acct, theses: theses, monitor: monitor, opps: oppRepo, oppScan: oppScan, cal: cal, kalshi: kc, links: labeler, fred: fc, sec: sc, agent: ag}, nil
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
  miradesk mcp                       MCP server on stdio (Claude Desktop/Code, Cursor, …);
                                     over HTTP it is served at /mcp by "miradesk serve"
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
	go func() {
		<-ctx.Done()
		sh, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hs.Shutdown(sh)
	}()
	slog.Info("miramarket research listening", "addr", a.cfg.Addr, "public_url", a.cfg.PublicURL, "model", a.cfg.LLMModel,
		"llm_configured", a.cfg.LLMAPIKey != "", "jev", a.cfg.TypesafeKey != "", "miramarket_cli", a.mm.Available() == nil, "web_search", a.res.SearchProvider(), "auth", len(a.cfg.APIKeys) > 0)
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
	err := a.mm.Passthrough(ctx, args, os.Stdin, os.Stdout, os.Stderr)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		os.Exit(exit.ExitCode()) // the CLI already printed its own error
	}
	return err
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
