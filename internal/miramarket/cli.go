// Package miramarket drives the official Miramarket CLI (@miramarket/cli,
// services/miramarket-cli in the Miramarket repo) as a subprocess. Every
// account / strategy operation goes through `miramarket-cli … --json`, so
// auth (Privy device flow + refresh), validation, generation and posting
// stay exactly in sync with the CLI you ship.
//
// Safety boundary: Post never starts a live run — it always passes
// --no-start unless the strategy is a demo (paper) strategy and the caller
// explicitly asks for a demo run.
package miramarket

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

type Config struct {
	// Command runs the CLI, e.g. "miramarket-cli" (default) or
	// "node /path/to/prediction_market/services/miramarket-cli/bin/run.js".
	Command string
	// ConfigDir overrides MIRAMARKET_CONFIG_DIR for the CLI. Empty = the
	// CLI's default (~/.config/miramarket-cli), i.e. share your CLI login.
	ConfigDir string
	// WorkDir holds the strategy files handed to the CLI.
	WorkDir string
	// WebURL is used for deep links to strategies.
	WebURL string
	// SelfHostURL, with SelfHostToken, points at a self-hosted Miramarket
	// service: the CLI's commands are then answered by its HTTP API and no
	// CLI is run (see selfhost.go).
	SelfHostURL   string
	SelfHostToken string
}

type CLI struct {
	cfg  Config
	argv []string
	self *selfHost // set when a self-hosted service answers instead of the CLI

	// The CLI refreshes (and rotates) the Privy refresh token at the start of
	// every command, so concurrent invocations could race on token.json.
	mu sync.Mutex

	authMu    sync.Mutex
	authAt    time.Time
	authCache *AuthStatus

	loginMu sync.Mutex
	login   *DeviceLogin
}

func New(cfg Config) *CLI {
	if strings.TrimSpace(cfg.Command) == "" {
		cfg.Command = "miramarket-cli"
	}
	if cfg.WebURL == "" {
		cfg.WebURL = "https://app.miramarket.org"
	}
	if cfg.WorkDir == "" {
		cfg.WorkDir = filepath.Join(os.TempDir(), "miradesk-miramarket")
	}
	c := &CLI{cfg: cfg, argv: strings.Fields(cfg.Command)}
	if strings.TrimSpace(cfg.SelfHostURL) != "" {
		c.self = newSelfHost(strings.TrimSpace(cfg.SelfHostURL), strings.TrimSpace(cfg.SelfHostToken))
	}
	return c
}

// SelfHosted reports whether a self-hosted Miramarket service answers
// instead of the hosted product's CLI.
func (c *CLI) SelfHosted() bool { return c.self != nil }

var errSelfHostedLogin = errors.New("a self-hosted Miramarket has no login: set MIRAMARKET_SELFHOST_TOKEN to its API token (`docker compose exec miramarket miramarket token`)")

var ErrNotLoggedIn = errors.New("not connected to Miramarket: run `miramarket-cli login` (or `miradesk miramarket login`), or ask the agent to connect your account")

// ErrSelfHostedToken is ErrNotLoggedIn for a self-hosted service: there is
// no login, only its API token.
var ErrSelfHostedToken = errors.New("the self-hosted Miramarket service refused the token: set MIRAMARKET_SELFHOST_TOKEN to its API token (`docker compose exec miramarket miramarket token`) and restart MiraDesk")

// NotConnected is the error for an operation that needs a connected
// account: ErrNotLoggedIn, or ErrSelfHostedToken on a self-hosted service.
func (c *CLI) NotConnected() error {
	if c.self != nil {
		return ErrSelfHostedToken
	}
	return ErrNotLoggedIn
}

// Available reports whether the CLI binary can be found.
func (c *CLI) Available() error {
	if c.self != nil {
		return nil
	}
	if len(c.argv) == 0 {
		return errors.New("MIRAMARKET_CLI is empty")
	}
	if _, err := exec.LookPath(c.argv[0]); err != nil {
		return fmt.Errorf("miramarket CLI %q not found (install with `npm install -g @miramarket/cli` or set MIRAMARKET_CLI): %w", c.argv[0], err)
	}
	return nil
}

func (c *CLI) env() []string {
	env := append(os.Environ(), "NO_COLOR=1", "CI=1")
	if c.cfg.ConfigDir != "" {
		env = append(env, "MIRAMARKET_CONFIG_DIR="+c.cfg.ConfigDir)
	}
	return env
}

func (c *CLI) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, c.argv[0], append(append([]string{}, c.argv[1:]...), args...)...)
	cmd.Env = c.env()
	cmd.Dir = c.cfg.WorkDir
	return cmd
}

// Envelope is the CLI's --json result: {ok, command, error?, code?, ...}.
type Envelope map[string]any

func (e Envelope) OK() bool            { b, _ := e["ok"].(bool); return b }
func (e Envelope) Str(k string) string { s, _ := e[k].(string); return s }
func (e Envelope) Bool(k string) bool  { b, _ := e[k].(bool); return b }

// Err converts a failure envelope into an error (nil when ok).
func (e Envelope) Err() error {
	if e.OK() {
		return nil
	}
	msg := e.Str("error")
	if msg == "" {
		msg = "miramarket-cli " + e.Str("command") + " failed"
	}
	if code := e.Str("code"); code == "SELFHOST_TOKEN_REFUSED" {
		return ErrSelfHostedToken
	} else if code == "NOT_AUTHENTICATED" {
		return fmt.Errorf("%w (%s)", ErrNotLoggedIn, msg)
	} else if code != "" {
		return fmt.Errorf("%s [%s]", msg, code)
	}
	return errors.New(msg)
}

// Run executes `miramarket-cli <args…> --json` and returns its envelope.
// A non-zero exit with an envelope (ok:false) is returned without error so
// callers can read code/details; err is only for "no envelope at all".
func (c *CLI) Run(ctx context.Context, args ...string) (Envelope, error) {
	if c.self != nil {
		return c.self.run(ctx, args)
	}
	if err := c.Available(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(c.cfg.WorkDir, 0o700); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	cmd := c.command(ctx, append(args, "--json")...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	var env Envelope
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &env); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		if runErr == nil {
			runErr = err
		}
		return nil, fmt.Errorf("miramarket-cli %s: %v: %s", strings.Join(args, " "), runErr, clip(detail, 400))
	}
	return env, nil
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// writeStrategy stores a strategy JSON in the work dir for the CLI to read.
func (c *CLI) writeStrategy(raw []byte, name string) (string, error) {
	if err := os.MkdirAll(c.cfg.WorkDir, 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(c.cfg.WorkDir, strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == ' ' {
			return '-'
		}
		return r
	}, name)+"-*.json")
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.Write(raw); err != nil {
		return "", err
	}
	// Hand the CLI an absolute path: Run() sets cmd.Dir to WorkDir, so a
	// relative WorkDir (e.g. MMR_DATA_DIR=./data) would make the CLI resolve
	// the path a second time and fail with "File not found".
	abs, err := filepath.Abs(f.Name())
	if err != nil {
		return "", err
	}
	return abs, nil
}

// ---- auth ----

type AuthStatus struct {
	Authenticated  bool   `json:"authenticated"`
	DID            string `json:"did,omitempty"`
	ExpiresAt      string `json:"expires_at,omitempty"`
	RequiredAction string `json:"required_action,omitempty"`
}

// Auth runs `auth status`; results are cached briefly because the system
// prompt asks on every chat turn.
func (c *CLI) Auth(ctx context.Context) (*AuthStatus, error) {
	c.authMu.Lock()
	if c.authCache != nil && time.Since(c.authAt) < 60*time.Second {
		a := *c.authCache
		c.authMu.Unlock()
		return &a, nil
	}
	c.authMu.Unlock()
	env, err := c.Run(ctx, "auth", "status")
	if err != nil {
		return nil, err
	}
	a := &AuthStatus{Authenticated: env.Bool("authenticated"), DID: env.Str("did"), ExpiresAt: env.Str("expiresAt"), RequiredAction: env.Str("requiredAction")}
	c.authMu.Lock()
	c.authCache, c.authAt = a, time.Now()
	c.authMu.Unlock()
	return a, nil
}

func (c *CLI) invalidateAuth() {
	c.authMu.Lock()
	c.authCache = nil
	c.authMu.Unlock()
}

// Connected is a cheap yes/no for prompts and tools.
func (c *CLI) Connected(ctx context.Context) bool {
	a, err := c.Auth(ctx)
	return err == nil && a.Authenticated
}

// DeviceLogin tracks a background `miramarket-cli login` process.
type DeviceLogin struct {
	VerificationURL string    `json:"verification_url,omitempty"`
	UserCode        string    `json:"user_code,omitempty"`
	StartedAt       time.Time `json:"started_at"`
	Status          string    `json:"status"` // pending | approved | failed
	Error           string    `json:"error,omitempty"`
}

var (
	urlRe  = regexp.MustCompile(`https?://\S+`)
	codeRe = regexp.MustCompile(`\(code:\s*([A-Za-z0-9-]+)\)`)
)

// StartLogin launches `miramarket-cli login` in the background (human mode,
// so the CLI prints the verification URL to stderr when stdout is not a
// TTY) and returns once the URL is known or the login finished.
func (c *CLI) StartLogin(ctx context.Context) (*DeviceLogin, error) {
	if c.self != nil {
		return nil, errSelfHostedLogin
	}
	if err := c.Available(); err != nil {
		return nil, err
	}
	c.loginMu.Lock()
	if c.login != nil && c.login.Status == "pending" && time.Since(c.login.StartedAt) < 10*time.Minute {
		cp := *c.login
		c.loginMu.Unlock()
		return &cp, nil
	}
	dl := &DeviceLogin{StartedAt: time.Now(), Status: "pending"}
	c.login = dl
	c.loginMu.Unlock()

	if err := os.MkdirAll(c.cfg.WorkDir, 0o700); err != nil {
		return nil, err
	}
	// Detached from the request context: approval can take minutes.
	lctx, cancel := context.WithTimeout(context.Background(), 11*time.Minute)
	cmd := c.command(lctx, "login")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	urlSeen := make(chan struct{}, 1)
	go func() {
		sc := bufio.NewScanner(stderr)
		var tail []string
		for sc.Scan() {
			line := sc.Text()
			tail = append(tail, line)
			if u := urlRe.FindString(line); u != "" {
				c.loginMu.Lock()
				if dl.VerificationURL == "" {
					dl.VerificationURL = u
					if m := codeRe.FindStringSubmatch(line); m != nil {
						dl.UserCode = m[1]
					}
					select {
					case urlSeen <- struct{}{}:
					default:
					}
				}
				c.loginMu.Unlock()
			}
		}
		werr := cmd.Wait()
		cancel()
		c.loginMu.Lock()
		if werr == nil {
			dl.Status = "approved"
		} else {
			dl.Status = "failed"
			dl.Error = clip(strings.TrimSpace(strings.Join(tail, "\n")+"\n"+stdout.String()), 400)
		}
		c.loginMu.Unlock()
		c.invalidateAuth()
		select {
		case urlSeen <- struct{}{}:
		default:
		}
	}()
	select {
	case <-urlSeen:
	case <-time.After(30 * time.Second):
	case <-ctx.Done():
	}
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	cp := *dl
	if cp.Status == "pending" && cp.VerificationURL == "" {
		return &cp, errors.New("miramarket-cli login did not print a verification URL within 30s")
	}
	return &cp, nil
}

func (c *CLI) LoginStatus() *DeviceLogin {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	if c.login == nil {
		return nil
	}
	cp := *c.login
	return &cp
}

// ---- account & strategies ----

// AccountStatus mirrors `account status --json`. The CLI's blockers only
// cover Polymarket's region check, so per-venue availability comes from
// checks.geo.providers instead.
type AccountStatus struct {
	// Mode is "simulate" or "live" on a self-hosted service, empty on the
	// hosted product.
	Mode     string    `json:"mode,omitempty"`
	Ready    bool      `json:"ready"`
	Blockers []Blocker `json:"blockers"`
	Region   string    `json:"region,omitempty"` // "US-CA"
	// Venues is nil when the geo check failed (see CheckErrors["geo"]).
	Venues               []VenueAccess     `json:"venues,omitempty"`
	PoliciesAccepted     *bool             `json:"policies_accepted,omitempty"`
	WalletDelegated      *bool             `json:"wallet_delegated,omitempty"`
	DepositWallet        string            `json:"deposit_wallet,omitempty"`
	CashUSD              *float64          `json:"cash_usd,omitempty"`
	LockedUSD            *float64          `json:"locked_usd,omitempty"`
	PendingWithdrawalUSD *float64          `json:"pending_withdrawal_usd,omitempty"`
	CheckErrors          map[string]string `json:"check_errors,omitempty"`
}

type Blocker struct {
	Code           string `json:"code"`
	Message        string `json:"message"`
	RequiredAction string `json:"required_action,omitempty"`
	HumanRequired  bool   `json:"human_required"`
}

// VenueAccess is one provider from the geo check (polymarket, hyperliquid,
// base_stocks, limitless, …).
type VenueAccess struct {
	Venue     string `json:"venue"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

func (c *CLI) AccountStatus(ctx context.Context) (*AccountStatus, error) {
	env, err := c.Run(ctx, "account", "status")
	if err != nil {
		return nil, err
	}
	if err := env.Err(); err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(env)
	return parseAccountStatus(raw)
}

func parseAccountStatus(raw []byte) (*AccountStatus, error) {
	type check struct {
		OK    *bool  `json:"ok"`
		Error string `json:"error"`
	}
	var v struct {
		Mode     string `json:"mode"`
		Ready    bool   `json:"ready"`
		Blockers []struct {
			Code           string `json:"code"`
			Message        string `json:"message"`
			RequiredAction string `json:"requiredAction"`
			HumanRequired  bool   `json:"humanRequired"`
		} `json:"blockers"`
		Checks struct {
			Geo struct {
				check
				Country     string `json:"country"`
				Subdivision string `json:"subdivision"`
				Providers   map[string]struct {
					Available bool   `json:"available"`
					Reason    string `json:"reason"`
				} `json:"providers"`
			} `json:"geo"`
			Policies struct {
				check
				Accepted *bool `json:"accepted"`
			} `json:"policies"`
			Wallet struct {
				check
				Delegated     *bool  `json:"delegated"`
				DepositWallet string `json:"depositWalletAddress"`
			} `json:"wallet"`
			Capital struct {
				check
				Cash    *float64 `json:"cashAtomic"`
				Locked  *float64 `json:"lockedLiquidAtomic"`
				Pending *float64 `json:"pendingWithdrawalAtomic"`
			} `json:"capital"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("miramarket-cli account status: %w", err)
	}
	s := &AccountStatus{Mode: v.Mode, Ready: v.Ready, Blockers: []Blocker{}, CheckErrors: map[string]string{}}
	for _, b := range v.Blockers {
		s.Blockers = append(s.Blockers, Blocker{Code: b.Code, Message: b.Message, RequiredAction: b.RequiredAction, HumanRequired: b.HumanRequired})
	}
	ck := v.Checks
	for name, e := range map[string]string{"geo": ck.Geo.Error, "policies": ck.Policies.Error, "wallet": ck.Wallet.Error, "capital": ck.Capital.Error} {
		if e != "" {
			s.CheckErrors[name] = e
		}
	}
	if len(s.CheckErrors) == 0 {
		s.CheckErrors = nil
	}
	if ck.Geo.OK != nil && *ck.Geo.OK {
		s.Region = strings.Trim(ck.Geo.Country+"-"+ck.Geo.Subdivision, "-")
		s.Venues = []VenueAccess{}
		for name, p := range ck.Geo.Providers {
			s.Venues = append(s.Venues, VenueAccess{Venue: name, Available: p.Available, Reason: p.Reason})
		}
		sort.Slice(s.Venues, func(i, j int) bool { return s.Venues[i].Venue < s.Venues[j].Venue })
	}
	s.PoliciesAccepted = ck.Policies.Accepted
	if ck.Wallet.OK != nil { // absent = skipped (not logged in)
		s.WalletDelegated = ck.Wallet.Delegated
		s.DepositWallet = ck.Wallet.DepositWallet
	}
	// Capital amounts are USDC atomic units (6 decimals).
	usd := func(p *float64) *float64 {
		if p == nil {
			return nil
		}
		x := *p / 1e6
		return &x
	}
	s.CashUSD, s.LockedUSD, s.PendingWithdrawalUSD = usd(ck.Capital.Cash), usd(ck.Capital.Locked), usd(ck.Capital.Pending)
	return s, nil
}

type Validation struct {
	Valid    bool     `json:"valid"`
	Errors   []string `json:"errors"`
	Warnings []string `json:"warnings"`
}

func messages(v any) []string {
	out := []string{}
	list, _ := v.([]any)
	for _, x := range list {
		switch t := x.(type) {
		case string:
			out = append(out, t)
		case map[string]any:
			if m, ok := t["message"].(string); ok {
				if code, ok := t["code"].(string); ok && code != "" {
					m += " [" + code + "]"
				}
				out = append(out, m)
			} else {
				b, _ := json.Marshal(t)
				out = append(out, string(b))
			}
		}
	}
	return out
}

// Validate runs the CLI's validator (the same one `post` and the server use).
func (c *CLI) Validate(ctx context.Context, raw []byte, name string) (*Validation, error) {
	path, err := c.writeStrategy(raw, name)
	if err != nil {
		return nil, err
	}
	defer os.Remove(path)
	env, err := c.Run(ctx, "validate", path)
	if err != nil {
		return nil, err
	}
	if _, ok := env["valid"]; !ok {
		return nil, env.Err()
	}
	return &Validation{Valid: env.Bool("valid"), Errors: messages(env["errors"]), Warnings: messages(env["warnings"])}, nil
}

// Preview returns the CLI's summary (counts, groups, warnings).
func (c *CLI) Preview(ctx context.Context, raw []byte, name string) (Envelope, error) {
	path, err := c.writeStrategy(raw, name)
	if err != nil {
		return nil, err
	}
	defer os.Remove(path)
	return c.Run(ctx, "preview", path)
}

// PostResult mirrors `post --json`.
type PostResult struct {
	StrategyID string `json:"strategy_id"`
	RunID      string `json:"run_id,omitempty"`
	Started    bool   `json:"started"`
	Demo       bool   `json:"demo"`
	Name       string `json:"name"`
}

// Post imports a strategy. With start=false it is a draft (--no-start); with
// start=true the CLI starts a run right after the import: a paper run for a
// demo strategy, a real-money run (after the server's market health check)
// otherwise. When the import succeeds but the start fails, the error comes
// with a PostResult carrying the saved draft's id.
func (c *CLI) Post(ctx context.Context, raw []byte, name string, demo, start bool) (*PostResult, Envelope, error) {
	path, err := c.writeStrategy(raw, name)
	if err != nil {
		return nil, nil, err
	}
	defer os.Remove(path)
	args := []string{"post", path, "--name", name}
	if demo {
		args = append(args, "--demo")
	}
	if !start {
		args = append(args, "--no-start")
	}
	env, err := c.Run(ctx, args...)
	if err != nil {
		return nil, nil, err
	}
	if !env.OK() {
		if m := savedButNotStarted.FindStringSubmatch(env.Str("error")); m != nil {
			return &PostResult{StrategyID: m[1], Demo: demo, Name: name}, env, env.Err()
		}
		return nil, env, env.Err()
	}
	r := &PostResult{StrategyID: env.Str("strategyId"), RunID: env.Str("runId"), Started: env.Bool("started"), Demo: env.Bool("demo"), Name: env.Str("name")}
	if r.Started && !start {
		// Should be impossible given --no-start; surface loudly if the CLI changes.
		return r, env, errors.New("miramarket-cli started a run although --no-start was passed; check the run in the Miramarket app")
	}
	return r, env, nil
}

// savedButNotStarted matches the CLI's error when the import went through
// but starting the run failed (prediction_market post-flow.ts).
var savedButNotStarted = regexp.MustCompile(`Strategy saved \(id=([^)\s]+)\) but run failed to start`)

func (c *CLI) ListStrategies(ctx context.Context) (Envelope, error) {
	return c.Run(ctx, "strategies", "list")
}

func (c *CLI) ShowStrategy(ctx context.Context, id string) (Envelope, error) {
	return c.Run(ctx, "strategies", "show", id)
}

// Pull downloads a posted strategy as authoring JSON (embedded as "strategy").
func (c *CLI) Pull(ctx context.Context, id string) (Envelope, error) {
	return c.Run(ctx, "strategies", "pull", id)
}

// Amendment is an armed level that moved with an edit: the condition's
// operator and value as its trigger now holds them.
type Amendment struct {
	NodeKey  string  `json:"nodeKey"`
	Operator string  `json:"operator"`
	Value    float64 `json:"value"`
}

// EditResult is what an in-place edit of a running strategy changed.
// Amended is nil when the answer does not say (miramarket-cli's update does
// not report it); a self-hosted service always does, empty when no armed
// level moved.
type EditResult struct {
	StrategyID           string      `json:"strategyId"`
	RunID                string      `json:"runId,omitempty"`
	Amended              []Amendment `json:"amended"`
	LockedNodeKeys       []string    `json:"lockedNodeKeys"`
	WaitingConditionKeys []string    `json:"waitingConditionKeys,omitempty"`
}

// Edit replaces a running strategy's graph with raw (`strategies update`).
// What the run has done or is waiting on stays as it is, except that a
// waiting condition may move its level; anything else is refused, and the
// refusal comes back as the error, in the service's own words.
func (c *CLI) Edit(ctx context.Context, id string, raw []byte) (*EditResult, Envelope, error) {
	path, err := c.writeStrategy(raw, "edit")
	if err != nil {
		return nil, nil, err
	}
	defer os.Remove(path)
	env, err := c.Run(ctx, "strategies", "update", id, path)
	if err != nil {
		return nil, nil, err
	}
	if !env.OK() {
		return nil, env, env.Err()
	}
	r := &EditResult{StrategyID: id, RunID: env.Str("runId"), LockedNodeKeys: stringList(env["lockedNodeKeys"]), WaitingConditionKeys: stringList(env["waitingConditionKeys"])}
	if list, ok := env["amended"].([]any); ok {
		r.Amended = []Amendment{}
		for _, x := range list {
			m, _ := x.(map[string]any)
			a := Amendment{}
			a.NodeKey, _ = m["nodeKey"].(string)
			a.Operator, _ = m["operator"].(string)
			a.Value, _ = m["value"].(float64)
			r.Amended = append(r.Amended, a)
		}
	}
	return r, env, nil
}

func stringList(v any) []string {
	list, _ := v.([]any)
	out := []string{}
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// CloseResult is what closing a strategy did: the runs it ended, or the
// exit of one already complete.
type CloseResult struct {
	StrategyID    string   `json:"strategyId"`
	Action        string   `json:"action"` // "cancelled" or "exited"
	CancelledRuns []string `json:"cancelledRuns,omitempty"`
	Message       string   `json:"message,omitempty"`
}

// ErrNothingToClose is returned by Close for a strategy that has no run
// under way and has not completed (a draft, or one already archived).
var ErrNothingToClose = errors.New("the strategy has no run under way and has not completed, so there is nothing to close")

// Close ends a strategy and the positions it holds. A run under way is
// cancelled (`strategies cancel`), which also closes what it holds and
// archives the strategy; a strategy whose run has completed is exited
// (`strategies exit`), which archives it and closes what it still holds.
func (c *CLI) Close(ctx context.Context, id string) (*CloseResult, Envelope, error) {
	show, err := c.ShowStrategy(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if !show.OK() {
		return nil, show, show.Err()
	}
	switch run := show.Str("runStatus"); {
	case run == "running" || run == "pending":
		env, err := c.Run(ctx, "strategies", "cancel", show.Str("runId"), "--strategy-id", id)
		if err != nil {
			return nil, nil, err
		}
		if !env.OK() {
			return nil, env, env.Err()
		}
		r := &CloseResult{StrategyID: id, Action: "cancelled", CancelledRuns: stringList(env["cancelledRuns"]), Message: env.Str("message")}
		if len(r.CancelledRuns) == 0 && env.Str("runId") != "" {
			r.CancelledRuns = []string{env.Str("runId")}
		}
		return r, env, nil
	case show.Str("status") == "completed":
		env, err := c.Run(ctx, "strategies", "exit", id)
		if err != nil {
			return nil, nil, err
		}
		if !env.OK() {
			return nil, env, env.Err()
		}
		return &CloseResult{StrategyID: id, Action: "exited", Message: env.Str("message")}, env, nil
	}
	return nil, show, ErrNothingToClose
}

// Generate runs Miramarket's text-to-strategy pipeline. For a pending market
// question, pass choose (+ selection) instead of a prompt.
func (c *CLI) Generate(ctx context.Context, prompt, choose, selection string) (Envelope, error) {
	args := []string{"strategies", "generate"}
	if choose != "" {
		args = append(args, "--choose", choose)
		if selection != "" {
			args = append(args, "--selection", selection)
		}
	} else {
		args = append(args, prompt)
	}
	return c.Run(ctx, args...)
}

// StrategyURL is a deep link to a strategy in the Miramarket app.
func (c *CLI) StrategyURL(id string) string {
	if c.self != nil {
		return c.self.base + "/v1/strategies/" + id
	}
	return strings.TrimRight(c.cfg.WebURL, "/") + "/strategies/" + id
}

// Passthrough runs the CLI interactively with the terminal attached
// (`miradesk miramarket login|logout|account …`).
func (c *CLI) Passthrough(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if c.self != nil {
		return errors.New("a self-hosted Miramarket has no CLI to run: drive it from MiraDesk, or run `docker compose exec miramarket miramarket <command>` for its operator commands")
	}
	if err := c.Available(); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, c.argv[0], append(append([]string{}, c.argv[1:]...), args...)...)
	cmd.Env = c.env()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	return cmd.Run()
}

// Watch asks a self-hosted Miramarket to observe these assets, so its feeds
// subscribe them and its archive records their ticks. The hosted product
// watches only what a strategy arms, so there this is a no-op that reports 0.
func (c *CLI) Watch(ctx context.Context, venue string, assetIDs []string) (int, error) {
	if c.self == nil || len(assetIDs) == 0 {
		return 0, nil
	}
	n, ae, err := c.self.watch(ctx, venue, assetIDs)
	if err != nil {
		return 0, err
	}
	if ae != nil {
		return 0, ae
	}
	return n, nil
}
