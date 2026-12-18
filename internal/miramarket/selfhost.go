package miramarket

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// selfHost answers the CLI's commands from a self-hosted Miramarket service
// (one container, `docker compose up`) over its HTTP API instead of running
// miramarket-cli against the hosted product. Each command returns the
// envelope the CLI would print, so every caller works unchanged.
//
// The service decides what a run is: in simulate mode every run is
// simulated, whatever the strategy says, and an envelope's "demo" reports
// that. In live mode a demo (paper) run is refused rather than started live.
type selfHost struct {
	base  string
	token string
	hc    *http.Client
}

func newSelfHost(base, token string) *selfHost {
	return &selfHost{base: strings.TrimRight(base, "/"), token: token, hc: &http.Client{Timeout: 60 * time.Second}}
}

// apiError is the service's `{"error": {"code", "message"}}`.
type apiError struct {
	status        int
	code, message string
}

func (e *apiError) Error() string { return e.code + ": " + e.message }

func (s *selfHost) do(ctx context.Context, method, path string, body any) (map[string]any, *apiError, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.base+path, rd)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.hc.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("self-hosted Miramarket at %s: %w", s.base, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, nil, fmt.Errorf("self-hosted Miramarket %s %s: %w", method, path, err)
	}
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, nil, fmt.Errorf("self-hosted Miramarket %s %s answered %d with %s", method, path, resp.StatusCode, clip(strings.TrimSpace(string(raw)), 200))
	}
	if resp.StatusCode >= 300 {
		e, _ := v["error"].(map[string]any)
		ae := &apiError{status: resp.StatusCode}
		ae.code, _ = e["code"].(string)
		ae.message, _ = e["message"].(string)
		if ae.message == "" {
			ae.message = fmt.Sprintf("%s %s answered %d", method, path, resp.StatusCode)
		}
		return v, ae, nil
	}
	return v, nil, nil
}

// failed is the CLI's failure envelope for an API error.
func failed(command string, e *apiError) Envelope {
	code := strings.ToUpper(e.code)
	switch {
	case e.status == http.StatusUnauthorized:
		code = "SELFHOST_TOKEN_REFUSED"
	case e.status == http.StatusNotFound && strings.HasPrefix(command, "strategies"):
		code = "STRATEGY_NOT_FOUND"
	}
	return Envelope{"ok": false, "command": command, "error": e.message, "code": code}
}

func unsupported(command, why string) Envelope {
	return Envelope{"ok": false, "command": command, "error": why, "code": "UNSUPPORTED"}
}

// cliArgs splits argv into positionals and --flags (boolean flags take no
// value).
func cliArgs(args []string) (pos []string, flags map[string]string) {
	boolean := map[string]bool{"demo": true, "no-start": true, "verbose": true, "json": true}
	flags = map[string]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "--") {
			pos = append(pos, a)
			continue
		}
		name := strings.TrimPrefix(a, "--")
		if k, v, ok := strings.Cut(name, "="); ok {
			flags[k] = v
		} else if boolean[name] || i+1 >= len(args) {
			flags[name] = "true"
		} else {
			flags[name] = args[i+1]
			i++
		}
	}
	return pos, flags
}

func (s *selfHost) run(ctx context.Context, args []string) (Envelope, error) {
	pos, flags := cliArgs(args)
	arg := func(i int) string {
		if i < len(pos) {
			return pos[i]
		}
		return ""
	}
	switch strings.TrimSpace(arg(0) + " " + arg(1)) {
	case "auth status":
		return s.authStatus(ctx)
	case "account status":
		return s.accountStatus(ctx)
	case "strategies list":
		return s.list(ctx)
	case "strategies show":
		return s.show(ctx, arg(2), flags["verbose"] == "true")
	case "strategies pull":
		return s.pull(ctx, arg(2))
	case "strategies runs":
		limit, _ := strconv.Atoi(flags["limit"])
		return s.runs(ctx, arg(2), limit)
	case "strategies generate":
		return s.generate(ctx, arg(2), flags["choose"], flags["selection"])
	case "strategies update":
		return s.update(ctx, arg(2), arg(3))
	case "strategies cancel":
		return s.cancel(ctx, flags["strategy-id"])
	case "strategies exit":
		return s.exit(ctx, arg(2))
	}
	switch arg(0) {
	case "validate":
		return s.validate(ctx, arg(1))
	case "post":
		return s.post(ctx, arg(1), flags["name"], flags["demo"] == "true", flags["no-start"] != "true")
	case "portfolio":
		return s.portfolio(ctx)
	case "preview":
		return unsupported("preview", "preview is not available on a self-hosted Miramarket; validate checks the strategy"), nil
	}
	return unsupported(strings.Join(pos, " "), fmt.Sprintf("`%s` is not available on a self-hosted Miramarket", strings.Join(args, " "))), nil
}

func (s *selfHost) status(ctx context.Context) (map[string]any, *apiError, error) {
	return s.do(ctx, http.MethodGet, "/v1/status", nil)
}

func (s *selfHost) authStatus(ctx context.Context) (Envelope, error) {
	_, ae, err := s.status(ctx)
	if err != nil {
		return nil, err
	}
	if ae != nil && ae.status == http.StatusUnauthorized {
		return Envelope{"ok": true, "command": "auth status", "authenticated": false,
			"requiredAction": ErrSelfHostedToken.Error()}, nil
	}
	if ae != nil {
		return failed("auth status", ae), nil
	}
	return Envelope{"ok": true, "command": "auth status", "authenticated": true, "did": "self-hosted " + s.base}, nil
}

// venueAllowed reads the market allowlist the service reports: "*",
// "<venue>:*", or market and asset ids (which may be on any venue).
func venueAllowed(allowlist []any, venue string) (bool, string) {
	ids := false
	for _, x := range allowlist {
		e, _ := x.(string)
		switch {
		case e == "*" || e == venue+":*":
			return true, ""
		case !strings.HasSuffix(e, ":*"):
			ids = true
		}
	}
	if ids {
		return true, "only the markets on the service's allowlist"
	}
	return false, "not on the service's market allowlist"
}

func (s *selfHost) accountStatus(ctx context.Context) (Envelope, error) {
	st, ae, err := s.status(ctx)
	if err != nil {
		return nil, err
	}
	if ae != nil {
		return failed("account status", ae), nil
	}
	mode, _ := st["mode"].(string)
	limits, _ := st["limits"].(map[string]any)
	allowlist, _ := limits["marketAllowlist"].([]any)
	providers := map[string]any{}
	for _, v := range []string{"polymarket", "hyperliquid", "base_stocks"} {
		ok, reason := venueAllowed(allowlist, v)
		if ok && mode == "simulate" {
			reason = strings.TrimSuffix("simulated, no funds move; "+reason, "; ")
		}
		providers[v] = map[string]any{"available": ok, "reason": reason}
	}
	blockers := []any{}
	if k, _ := st["killSwitch"].(map[string]any); k["engaged"] == true {
		msg := "The kill switch is engaged: nothing trades and no run starts."
		if r, _ := k["reason"].(string); r != "" {
			msg += " Reason: " + r
		}
		blockers = append(blockers, map[string]any{"code": "KILL_SWITCH", "message": msg,
			"requiredAction": "The operator releases it on the service's machine: miramarket kill-switch off", "humanRequired": true})
	}
	wallet, _ := st["wallet"].(string)
	return Envelope{
		"ok": true, "command": "account status", "ready": len(blockers) == 0, "blockers": blockers, "mode": mode, "limits": limits,
		"checks": map[string]any{
			"geo":    map[string]any{"ok": true, "providers": providers},
			"wallet": map[string]any{"ok": true, "depositWalletAddress": wallet},
		},
	}, nil
}

func readStrategyFile(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func (s *selfHost) validate(ctx context.Context, path string) (Envelope, error) {
	raw, err := readStrategyFile(path)
	if err != nil {
		return nil, err
	}
	v, ae, err := s.do(ctx, http.MethodPost, "/v1/strategies/validate", map[string]any{"name": strings.TrimSuffix(filepath.Base(path), ".json"), "rawJson": raw})
	if err != nil {
		return nil, err
	}
	if ae != nil {
		if ae.status == http.StatusBadRequest {
			return Envelope{"ok": false, "command": "validate", "valid": false, "errors": []any{map[string]any{"message": ae.message}}, "warnings": []any{}}, nil
		}
		return failed("validate", ae), nil
	}
	valid, _ := v["valid"].(bool)
	errs, _ := v["errors"].([]any)
	if errs == nil {
		errs = []any{}
	}
	out := Envelope{"ok": valid, "command": "validate", "strategyPath": path, "valid": valid, "errors": errs, "warnings": []any{}}
	// The engine names the graph's shape ("single-leg bet", "single-leg with a
	// thesis break", "hedged(N legs)", "basket(N legs)") and warns on a
	// bracket. Pass both through: hiding them is how a book of limit-order
	// brackets passed for a book of strategies.
	if shape, ok := v["shape"].(string); ok && shape != "" {
		out["shape"] = shape
	}
	if ws, ok := v["warnings"].([]any); ok {
		out["warnings"] = ws
	}
	return out, nil
}

func (s *selfHost) post(ctx context.Context, path, name string, demo, start bool) (Envelope, error) {
	raw, err := readStrategyFile(path)
	if err != nil {
		return nil, err
	}
	st, ae, err := s.status(ctx)
	if err != nil {
		return nil, err
	}
	if ae != nil {
		return failed("post", ae), nil
	}
	simulated := st["mode"] == "simulate"
	if start && demo && !simulated {
		return Envelope{"ok": false, "command": "post", "code": "DEMO_NEEDS_SIMULATE",
			"error": "This Miramarket service trades live, so it cannot run a demo (paper) strategy. Nothing was saved. Run a second service in simulate mode for paper runs."}, nil
	}
	v, ae, err := s.do(ctx, http.MethodPost, "/v1/strategies", map[string]any{"name": name, "rawJson": raw})
	if err != nil {
		return nil, err
	}
	if ae != nil {
		return failed("post", ae), nil
	}
	id, _ := v["strategyId"].(string)
	out := Envelope{"ok": true, "command": "post", "posted": true, "strategyId": id, "started": false, "demo": simulated, "name": name}
	if shape, ok := v["shape"].(string); ok && shape != "" {
		out["shape"] = shape
	}
	if ws, ok := v["warnings"].([]any); ok && len(ws) > 0 {
		out["warnings"] = ws
	}
	if !start {
		return out, nil
	}
	// A demo buy fills at the current observed quote of its token. The engine
	// only watches what it was asked to watch, and a BUY at the root is not a
	// trigger, so without this the start fails instantly with "Demo buy
	// requires a current orderbook price for <token>". Watch the strategy's
	// tokens and wait for a first quote before starting.
	if waiting := s.warmQuotes(ctx, []byte(raw)); waiting > 0 {
		out["tokensWithoutQuote"] = waiting
	}
	v, ae, err = s.do(ctx, http.MethodPost, "/v1/strategies/"+url.PathEscape(id)+"/start", map[string]any{})
	if err != nil {
		return nil, fmt.Errorf("Strategy saved (id=%s) but run failed to start: %w", id, err)
	}
	if ae != nil {
		return Envelope{"ok": false, "command": "post", "code": strings.ToUpper(ae.code),
			"error": fmt.Sprintf("Strategy saved (id=%s) but run failed to start: %s", id, ae.message)}, nil
	}
	out["started"], out["runId"] = true, v["runId"]
	return out, nil
}

func (s *selfHost) list(ctx context.Context) (Envelope, error) {
	v, ae, err := s.do(ctx, http.MethodGet, "/v1/strategies", nil)
	if err != nil {
		return nil, err
	}
	if ae != nil {
		return failed("strategies list", ae), nil
	}
	items, _ := v["strategies"].([]any)
	rows := make([]any, 0, len(items))
	for _, x := range items {
		m, _ := x.(map[string]any)
		run, _ := m["latestRun"].(map[string]any)
		rows = append(rows, map[string]any{
			"id": m["_id"], "name": m["name"], "status": m["status"], "source": orDefault(m["source"], "app"),
			"liveMode": m["liveMode"], "runStatus": orDefault(run["status"], "no-run"), "runId": run["_id"],
			"runCount": m["allRunsCount"], "activeMarket": m["activeMarketLabel"],
		})
	}
	return Envelope{"ok": true, "command": "strategies list", "count": len(rows), "strategies": rows}, nil
}

func orDefault(v any, d any) any {
	if v == nil {
		return d
	}
	return v
}

// isoTime renders an epoch-milliseconds field as the CLI does (null when absent).
func isoTime(v any) any {
	ms, ok := v.(float64)
	if !ok || ms == 0 {
		return nil
	}
	return time.UnixMilli(int64(ms)).UTC().Format("2006-01-02T15:04:05.000Z")
}

func (s *selfHost) details(ctx context.Context, command, id string) (map[string]any, Envelope, error) {
	if id == "" {
		return nil, Envelope{"ok": false, "command": command, "error": "a strategy id is required", "code": "INPUT_ERROR"}, nil
	}
	v, ae, err := s.do(ctx, http.MethodGet, "/v1/strategies/"+url.PathEscape(id), nil)
	if err != nil {
		return nil, nil, err
	}
	if ae != nil {
		if ae.status == http.StatusNotFound {
			ae.message = "Strategy not found: " + id
		}
		return nil, failed(command, ae), nil
	}
	return v, nil, nil
}

func (s *selfHost) show(ctx context.Context, id string, verbose bool) (Envelope, error) {
	d, fail, err := s.details(ctx, "strategies show", id)
	if d == nil {
		return fail, err
	}
	run, _ := d["latestRun"].(map[string]any)
	runs, _ := d["runs"].([]any)
	limitOrders := []any{}
	if run != nil {
		if o, ae, err := s.do(ctx, http.MethodGet, "/v1/orders?runId="+url.QueryEscape(fmt.Sprint(run["_id"]))+"&status=all", nil); err == nil && ae == nil {
			if l, ok := o["limitOrders"].([]any); ok {
				limitOrders = l
			}
		}
	}
	out := Envelope{
		"ok": true, "command": "strategies show", "id": d["_id"], "name": d["name"], "status": d["status"],
		"source": orDefault(d["source"], "app"), "settlementPolicy": orDefault(d["settlementPolicy"], "redeem_and_hold"),
		"initialPrincipalUsd": d["initialPrincipalUsd"], "runId": nil, "runStatus": "no-run", "runCount": len(runs),
		"realizedPnlUsd": nil, "openValueUsd": nil, "unrealizedPnlUsd": nil, "limitOrders": limitOrders, "paused": d["paused"],
	}
	if run == nil {
		return out, nil
	}
	out["runId"], out["runStatus"], out["realizedPnlUsd"] = run["_id"], run["status"], run["realizedPnlUsd"]
	out["openValueUsd"], out["unrealizedPnlUsd"] = run["openValueUsd"], run["unrealizedPnlUsd"]
	if !verbose {
		return out, nil
	}
	list := func(k string) any {
		if v, ok := run[k].([]any); ok {
			return v
		}
		return []any{}
	}
	out["run"] = map[string]any{
		"isDemo": run["isDemo"] == true, "startedAt": isoTime(run["startedAt"]), "completedAt": isoTime(run["completedAt"]),
		"settledAt": isoTime(run["settledAt"]), "activeNodeKeys": list("activeNodeKeys"), "lastExecutedNodeKey": run["lastExecutedNodeKey"],
		"finalNodeKeys": list("finalNodeKeys"), "failedNodeKey": run["failedNodeKey"], "skippedNodes": list("skippedNodes"), "error": run["error"],
	}
	out["nodeResults"] = orDefault(run["nodeResults"], map[string]any{})
	out["executedTrades"], out["settlement"], out["openPositions"] = list("executedTrades"), list("settlement"), list("openPositions")
	return out, nil
}

func (s *selfHost) runs(ctx context.Context, id string, limit int) (Envelope, error) {
	d, fail, err := s.details(ctx, "strategies runs", id)
	if d == nil {
		return fail, err
	}
	if limit <= 0 {
		limit = 20
	}
	all, _ := d["runs"].([]any)
	out := []any{}
	for _, x := range all {
		if len(out) == limit {
			break
		}
		r, _ := x.(map[string]any)
		trades, _ := r["executedTrades"].([]any)
		settlement, _ := r["settlement"].([]any)
		out = append(out, map[string]any{
			"id": r["_id"], "status": r["status"], "isDemo": r["isDemo"] == true, "startedAt": isoTime(r["startedAt"]),
			"completedAt": isoTime(r["completedAt"]), "settledAt": isoTime(r["settledAt"]), "realizedPnlUsd": r["realizedPnlUsd"],
			"openValueUsd": r["openValueUsd"], "unrealizedPnlUsd": r["unrealizedPnlUsd"], "openPositions": orDefault(r["openPositions"], []any{}),
			"failedNodeKey": r["failedNodeKey"], "error": r["error"], "tradeCount": len(trades), "settlementCount": len(settlement),
		})
	}
	return Envelope{"ok": true, "command": "strategies runs", "strategyId": id, "count": len(out), "totalRunCount": len(all), "runs": out}, nil
}

func (s *selfHost) pull(ctx context.Context, id string) (Envelope, error) {
	if id == "" {
		return Envelope{"ok": false, "command": "strategies pull", "error": "a strategy id is required", "code": "INPUT_ERROR"}, nil
	}
	v, ae, err := s.do(ctx, http.MethodGet, "/v1/strategies/"+url.PathEscape(id)+"/pull", nil)
	if err != nil {
		return nil, err
	}
	if ae != nil {
		return failed("strategies pull", ae), nil
	}
	out := Envelope{"ok": true, "command": "strategies pull"}
	for k, x := range v {
		out[k] = x
	}
	return out, nil
}

// update replaces a running strategy's graph (PATCH). A refusal (409) is
// the engine's own sentence and code, passed on as they are.
func (s *selfHost) update(ctx context.Context, id, path string) (Envelope, error) {
	if id == "" || path == "" {
		return Envelope{"ok": false, "command": "strategies update", "error": "a strategy id and a strategy file are required", "code": "INPUT_ERROR"}, nil
	}
	raw, err := readStrategyFile(path)
	if err != nil {
		return nil, err
	}
	v, ae, err := s.do(ctx, http.MethodPatch, "/v1/strategies/"+url.PathEscape(id), map[string]any{"rawJson": raw})
	if err != nil {
		return nil, err
	}
	if ae != nil {
		return failed("strategies update", ae), nil
	}
	return Envelope{"ok": true, "command": "strategies update", "strategyId": id, "runId": v["runId"], "amended": orDefault(v["amended"], []any{}),
		"lockedNodeKeys": orDefault(v["lockedNodeKeys"], []any{}), "waitingConditionKeys": orDefault(v["waitingConditionKeys"], []any{})}, nil
}

// cancel ends every run of the strategy that is under way. The CLI names a
// run; the service ends a strategy's runs, so it takes --strategy-id.
func (s *selfHost) cancel(ctx context.Context, id string) (Envelope, error) {
	if id == "" {
		return Envelope{"ok": false, "command": "strategies cancel", "error": "a self-hosted Miramarket cancels by strategy: pass --strategy-id", "code": "INPUT_ERROR"}, nil
	}
	v, ae, err := s.do(ctx, http.MethodPost, "/v1/strategies/"+url.PathEscape(id)+"/cancel", map[string]any{})
	if err != nil {
		return nil, err
	}
	if ae != nil {
		return failed("strategies cancel", ae), nil
	}
	runs, _ := v["cancelledRuns"].([]any)
	return Envelope{"ok": true, "command": "strategies cancel", "strategyId": id, "cancelledRuns": orDefault(v["cancelledRuns"], []any{}),
		"message": fmt.Sprintf("Cancelled %d run(s); whatever they held is being closed in the background.", len(runs))}, nil
}

func (s *selfHost) exit(ctx context.Context, id string) (Envelope, error) {
	if id == "" {
		return Envelope{"ok": false, "command": "strategies exit", "error": "a strategy id is required", "code": "INPUT_ERROR"}, nil
	}
	v, ae, err := s.do(ctx, http.MethodPost, "/v1/strategies/"+url.PathEscape(id)+"/exit", map[string]any{})
	if err != nil {
		return nil, err
	}
	if ae != nil {
		return failed("strategies exit", ae), nil
	}
	return Envelope{"ok": true, "command": "strategies exit", "strategyId": id, "message": v["message"]}, nil
}

// generate runs text to strategy. A build that takes longer than the
// service's first answer comes back as "working" with a job id; it is
// followed until it ends or ctx does.
func (s *selfHost) generate(ctx context.Context, prompt, choose, selection string) (Envelope, error) {
	const command = "strategies generate"
	body := map[string]any{"request": prompt}
	if choose != "" {
		if selection == "" {
			return Envelope{"ok": false, "command": command, "code": "INPUT_ERROR",
				"error": "Answering a market question needs the selection it came with (selection_id)."}, nil
		}
		body = map[string]any{"choose": map[string]any{"selection": selection, "market": choose}}
	}
	v, ae, err := s.do(ctx, http.MethodPost, "/v1/generate", body)
	for err == nil && ae == nil && v["result"] == "working" {
		job, _ := v["job_id"].(string)
		seen, _ := v["seen"].(float64)
		if job == "" {
			return nil, errors.New("self-hosted Miramarket: a working build came without a job id")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
		v, ae, err = s.do(ctx, http.MethodGet, "/v1/generate/"+url.PathEscape(job)+"?seen="+strconv.Itoa(int(seen)), nil)
	}
	if err != nil {
		return nil, err
	}
	if ae != nil {
		if ae.code == "generator_off" {
			ae.message = "Text to strategy is off on this Miramarket service: " + ae.message
		}
		return failed(command, ae), nil
	}
	out := Envelope{"ok": true, "command": command}
	for k, x := range v {
		out[k] = x
	}
	if v["result"] == "market_selection" {
		out["selectionId"] = v["selection"]
	}
	return out, nil
}

// portfolio reports the service's wallet. Simulated runs hold nothing on
// chain: their positions are the service's records (GET /v1/positions).
func (s *selfHost) portfolio(ctx context.Context) (Envelope, error) {
	st, ae, err := s.status(ctx)
	if err != nil {
		return nil, err
	}
	if ae != nil {
		return failed("portfolio", ae), nil
	}
	wallet, _ := st["wallet"].(string)
	if wallet == "" {
		return Envelope{"ok": false, "command": "portfolio", "code": "NO_WALLET",
			"error": "This Miramarket service simulates and has no wallet; its simulated positions are under Strategies and runs."}, nil
	}
	return Envelope{"ok": true, "command": "portfolio", "walletAddress": wallet, "stockWalletAddress": wallet,
		"balances": []any{}, "openOrders": []any{}, "stockPositions": []any{}, "cash": map[string]any{"cashAtomic": 0, "lockedLiquidAtomic": 0}}, nil
}

// SimulatedBook is what a self-hosted service in simulate mode holds: its
// runs' open positions and their trades, newest first. Nothing of it is on
// chain.
type SimulatedBook struct {
	Positions []map[string]any
	Trades    []map[string]any
}

// Simulated returns the service's simulated book, or nil when the service
// trades live (its holdings are then the wallet's) or this is not a
// self-hosted service.
func (c *CLI) Simulated(ctx context.Context) (*SimulatedBook, error) {
	if c.self == nil {
		return nil, nil
	}
	s := c.self
	st, ae, err := s.status(ctx)
	if err != nil {
		return nil, err
	}
	if ae != nil {
		return nil, failed("status", ae).Err()
	}
	if st["mode"] != "simulate" {
		return nil, nil
	}
	maps := func(v any) []map[string]any {
		list, _ := v.([]any)
		out := make([]map[string]any, 0, len(list))
		for _, x := range list {
			if m, ok := x.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	p, ae, err := s.do(ctx, http.MethodGet, "/v1/positions", nil)
	if err == nil && ae != nil {
		err = failed("positions", ae).Err()
	}
	if err != nil {
		return nil, err
	}
	o, ae, err := s.do(ctx, http.MethodGet, "/v1/orders?status=all&limit=200", nil)
	if err == nil && ae != nil {
		err = failed("orders", ae).Err()
	}
	if err != nil {
		return nil, err
	}
	return &SimulatedBook{Positions: maps(p["positions"]), Trades: maps(o["trades"])}, nil
}

// watch asks the self-hosted engine to observe these assets: its feed plugin
// subscribes them, the tick archive fills, and the router has a price when a
// strategy later watches one. Returns how many the service is watching.
func (s *selfHost) watch(ctx context.Context, venue string, assetIDs []string) (int, *apiError, error) {
	v, ae, err := s.do(ctx, http.MethodPost, "/v1/observations/watch", map[string]any{"venue": venue, "assetIds": assetIDs})
	if err != nil || ae != nil {
		return 0, ae, err
	}
	n, _ := v["watching"].(float64)
	return int(n), nil, nil
}

// tokensForWatch is every token the strategy names, per venue, first-seen
// order: buy/sell targets and condition watches carry a venue and a token_id.
// The engine's feeds are asked in lower case ("polymarket", "hyperliquid",
// "base_stocks"); the strategy spells venues in upper case.
func tokensForWatch(raw []byte) map[string][]string {
	var doc any
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	out := map[string][]string{}
	seen := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			venue, _ := x["venue"].(string)
			venue = strings.ToLower(strings.TrimSpace(venue))
			if venue != "" {
				for _, key := range []string{"token_id", "tokenId"} {
					id, _ := x[key].(string)
					id = strings.TrimSpace(id)
					if id == "" || seen[venue+"\x00"+id] {
						continue
					}
					seen[venue+"\x00"+id] = true
					out[venue] = append(out[venue], id)
				}
			}
			for _, sub := range x {
				walk(sub)
			}
		case []any:
			for _, sub := range x {
				walk(sub)
			}
		}
	}
	walk(doc)
	return out
}

// warmQuotes asks the engine to watch every token the strategy names and
// waits (up to quoteWait) for each to have a current quote, so a root BUY can
// price at start. It reports how many tokens were waiting when it stopped;
// a missing feed or a slow quote is not an error here — the start itself
// reports what is still missing.
func (s *selfHost) warmQuotes(ctx context.Context, raw []byte) (waiting int) {
	tokens := tokensForWatch(raw)
	if len(tokens) == 0 {
		return 0
	}
	for venue, ids := range tokens {
		_, _, _ = s.watch(ctx, venue, ids)
	}
	deadline := time.Now().Add(quoteWait)
	for {
		waiting = 0
		for _, ids := range tokens {
			for _, id := range ids {
				if !s.observed(ctx, id) {
					waiting++
				}
			}
		}
		if waiting == 0 || ctx.Err() != nil || time.Now().After(deadline) {
			return waiting
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// quoteWait is how long a post waits for a first quote before starting anyway.
const quoteWait = 15 * time.Second

// observed says whether the engine has at least one quote for the asset.
func (s *selfHost) observed(ctx context.Context, assetID string) bool {
	v, ae, err := s.do(ctx, http.MethodGet, "/v1/observations?assetId="+url.QueryEscape(assetID)+"&limit=1", nil)
	return err == nil && ae == nil && v["latest"] != nil
}
