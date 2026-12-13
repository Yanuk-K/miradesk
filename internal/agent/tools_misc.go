package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/miramarket"
	"github.com/Yanuk-K/miradesk/internal/preflight"
	"github.com/Yanuk-K/miradesk/internal/protocol"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/strategy"
)

func miscTools() []*Tool {
	return []*Tool{
		{
			Name: "report_save", Label: "Saving research report",
			Description: "Save a Markdown research report written in plain language. It is shown to the user as a card in the chat and in the 'Research Reports' widget. For each strategy, put {{strategy:<stg_id>}} on its own line where it belongs: it is replaced with a plain-English description generated from the saved strategy (budget, when it buys and for how much, when it sells, what happens if nothing triggers, risk notes), its latest backtest in plain words and its Miramarket status. strategy_ids not placed in the text get a 'The strategy in plain English' section before Sources. Use for deep-research answers or when the user asks for a report.",
			Schema: schema([]string{"title", "markdown"}, map[string]string{"title": "string|Report title", "markdown": "string|Full report in Markdown, with {{strategy:<stg_id>}} placeholders",
				"strategy_ids": "string[]|Local strategy ids (stg_…) to describe", "tags": "string|Comma-separated tags"}),
			Handler: reportSave, MaxChars: 2000,
		},
		{
			Name: "report_get", Label: "Loading reports",
			Description: "Without id: list saved reports. With id: the full markdown of a report.",
			Schema:      schema(nil, map[string]string{"id": "string|Report id (rpt_…)"}),
			Handler:     reportGet, MaxChars: 30000,
		},
		{
			Name: "watchlist", Label: "Updating watchlist",
			Description: "Manage subjects tracked by the background sentiment scanner (runs periodically, building sentiment history). action: add | remove | list.",
			Schema: schema([]string{"action"}, map[string]string{"action": "string(add,remove,list)|", "subject": "string|e.g. 'Bitcoin price rising'",
				"symbol": "string|StockTwits symbol (TSLA, BTC.X)", "crypto": "boolean|Include crypto outlets"}),
			Handler: watchlistTool,
		},
		{
			Name: "miramarket_account", Label: "Checking Miramarket account",
			Description: "The user's Miramarket account via the official miramarket-cli. action=status: login + trading readiness (per-venue region availability, wallet delegation, policies, capital, blockers); relay its summary, which covers every venue, and do not guess what the restrictions leave unaffected. action=connect: start the CLI's device login and return a URL + code for the USER to open and approve (never ask for passwords or keys). action=list: strategies in the account. action=show: one strategy's status (needs strategy_id). action=pull: download a posted strategy as JSON and save it locally so it can be backtested (needs strategy_id). action=portfolio: holdings across BOTH account wallets (Miramarket trades Polymarket through a CLOB V2 deposit/proxy wallet; the owner wallet holds stocks, perps and older positions): cash, open positions with PnL, resolved positions awaiting redemption, realized PnL, recent fills, each tagged proxy/owner.",
			Schema:      schema([]string{"action"}, map[string]string{"action": "string(status,connect,list,show,pull,portfolio)|", "strategy_id": "string|Miramarket strategy id for show/pull"}),
			Handler:     miramarketAccount, Timeout: 60 * time.Second,
		},
		{
			Name: "miramarket_push", Label: "Posting to Miramarket",
			Description: "Post a saved local strategy to the user's Miramarket account. By default it is imported as a DRAFT with `miramarket-cli post --no-start` (nothing executes; the user reviews and starts it in the Miramarket app). Only when the user has switched on Live in the MiraDesk agent dock does it start a REAL-MONEY run right away (unless the pre-flight fails, which keeps it a draft); a leg with no take-profit is refused outright (posted=false, gate=take_profit_required) and never reaches the venue, demo or live. A Polymarket leg in the paused short-dated touch/longshot class is also refused (posted=false, gate=class_calibration) until that class has at least 20 resolved, positively-skilled forecasts; do not retry it. The tool result says which happened. Only call when the user explicitly asks to push/upload/post the strategy. demo_run=true starts a simulated paper run, and only for demo strategies.",
			Schema: schema([]string{"strategy_id"}, map[string]string{"strategy_id": "string|Local strategy id (stg_…)",
				"demo_run": "boolean|For demo strategies only: also start a simulated paper run"}),
			Handler: miramarketPush, Timeout: 120 * time.Second,
		},
		{
			Name: "miramarket_generate", Label: "Generating with Miramarket's builder",
			Description: "Run Miramarket's own text-to-strategy pipeline (`miramarket-cli strategies generate`, the same one behind the in-app assistant) on a plain-English request, then save the result locally for backtesting. Needs a connected account. If it answers with a market question, call again with choose (+ selection) instead of a prompt.",
			Schema: schema(nil, map[string]string{"prompt": "string|Plain-English strategy request including amounts and exits",
				"choose": "string|Answer to a pending market question: a candidate market id or its number", "selection": "string|selectionId returned with the question"}),
			Handler: miramarketGenerate, Timeout: 240 * time.Second,
		},
		{
			Name: "dashboard_widget_read", Label: "Reading dashboard widget", ClientOnly: true,
			Description: "Read the current data of a widget on the user's open MiraDesk tab (listed in <dashboard_widgets>). Optionally override its parameters. The data arrives in the next step.",
			Schema: schema([]string{"widget"}, map[string]string{"widget": "string|Widget uuid or exact name from <dashboard_widgets>",
				"params": `{"type":"object","description":"Parameter overrides, e.g. {\"symbol\":\"TSLA\"}","additionalProperties":true}`}),
			Handler: dashboardWidgetRead,
		},
	}
}

func reportSave(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Title, Markdown, Tags string
		StrategyIDs           idList `json:"strategy_ids"`
	}](args)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(a.Markdown) == "" {
		return nil, errors.New("markdown is empty")
	}
	md, described, err := withStrategyCards(c, a.Markdown, a.StrategyIDs)
	if err != nil {
		return nil, fmt.Errorf("%w (fix the id or drop it, then save again)", err)
	}
	id, err := c.A.d.Store.SaveReport(c.Ctx, a.Title, md, a.Tags)
	if err != nil {
		return nil, err
	}
	_ = c.Out.Artifact(protocol.Artifact{Type: "text", Name: c.Name("Report: " + short(a.Title, 60)), Description: "Research report " + id, Content: "# " + a.Title + "\n\n" + md})
	out := map[string]any{"report_id": id, "title": a.Title, "shown_to_user": true, "url": c.A.d.PublicURL + "/reports/" + id,
		"view": "Shown in the chat as a card; also in the 'Research Reports' widget (Miramarket Research app). Reply with a short summary and the link, not the report again."}
	if len(described) > 0 {
		out["strategies_described"] = described
	}
	return out, nil
}

func reportGet(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct{ ID string }](args)
	if err != nil {
		return nil, err
	}
	if a.ID == "" {
		rs, err := c.A.d.Store.ListReports(c.Ctx, 30)
		if err != nil {
			return nil, err
		}
		return map[string]any{"reports": rs}, nil
	}
	return c.A.d.Store.GetReport(c.Ctx, a.ID)
}

func watchlistTool(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Action, Subject, Symbol string
		Crypto                  bool
	}](args)
	if err != nil {
		return nil, err
	}
	st := c.A.d.Store
	switch a.Action {
	case "add":
		if a.Subject == "" {
			return nil, errors.New("subject required")
		}
		if err := st.AddWatch(c.Ctx, store.WatchItem{Subject: a.Subject, Symbol: a.Symbol, Crypto: a.Crypto}); err != nil {
			return nil, err
		}
	case "remove":
		if err := st.RemoveWatch(c.Ctx, a.Subject); err != nil {
			return nil, err
		}
	}
	ws, err := st.Watchlist(c.Ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"watchlist": ws}, nil
}

func miramarketAccount(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Action     string `json:"action"`
		StrategyID string `json:"strategy_id"`
	}](args)
	if err != nil {
		return nil, err
	}
	mm := c.A.d.Miramarket
	switch a.Action {
	case "portfolio":
		return accountPortfolio(c)
	case "connect":
		if mm.Connected(c.Ctx) {
			return map[string]any{"connected": true}, nil
		}
		dl, err := mm.StartLogin(c.Ctx)
		if err != nil {
			return nil, err
		}
		if dl.Status == "approved" {
			return map[string]any{"connected": true}, nil
		}
		return map[string]any{"connected": false, "status": dl.Status, "open_this_url": dl.VerificationURL, "code": dl.UserCode,
			"tell_user": "Open the link, check the code matches, and approve the login. Then ask me to check the status. Afterwards, run `miramarket-cli account status` once to see whether wallet setup or policy acceptance is still needed."}, nil
	case "list":
		env, err := mm.ListStrategies(c.Ctx)
		if err != nil {
			return nil, err
		}
		if err := env.Err(); err != nil {
			return nil, err
		}
		if list, ok := env["strategies"].([]any); ok && len(list) > 0 {
			var rows []map[string]any
			for _, x := range list {
				if m, ok := x.(map[string]any); ok {
					rows = append(rows, m)
				}
			}
			_ = c.Out.Table(c.Name("Miramarket strategies"), "Strategies in your Miramarket account", rows)
		}
		return env, nil
	case "show":
		if a.StrategyID == "" {
			return nil, errors.New("strategy_id required")
		}
		env, err := mm.ShowStrategy(c.Ctx, a.StrategyID)
		if err != nil {
			return nil, err
		}
		return env, env.Err()
	case "pull":
		if a.StrategyID == "" {
			return nil, errors.New("strategy_id required")
		}
		env, err := mm.Pull(c.Ctx, a.StrategyID)
		if err != nil {
			return nil, err
		}
		if err := env.Err(); err != nil {
			return nil, err
		}
		raw, _ := json.Marshal(env["strategy"])
		out, err := saveExternalStrategy(c, raw, env.Str("name"), nil)
		if err != nil {
			return nil, err
		}
		out["miramarket_strategy_id"] = a.StrategyID
		out["run_status"] = env["runStatus"]
		out["editable_node_keys"] = env["editableNodeKeys"]
		return out, nil
	default:
		auth, err := mm.Auth(c.Ctx)
		if err != nil {
			return nil, err
		}
		out := map[string]any{"connected": auth.Authenticated, "did": auth.DID}
		if st := mm.LoginStatus(); st != nil {
			out["last_login"] = st
		}
		if auth.Authenticated {
			st, err := mm.AccountStatus(c.Ctx)
			if err != nil {
				out["account_status_error"] = err.Error()
				return out, nil
			}
			for k, v := range accountReadiness(st) {
				out[k] = v
			}
		}
		return out, nil
	}
}

// miradeskVenues are the CLI geo providers MiraDesk has market data and
// strategy support for, in display order.
var miradeskVenues = []struct{ id, name string }{
	{"polymarket", "Polymarket"}, {"hyperliquid", "Hyperliquid"}, {"base_stocks", "Base tokenized stocks"},
}

// accountReadiness turns `account status` into per-venue readiness plus a
// plain-English summary. The CLI's REGION_RESTRICTED blocker only reflects
// Polymarket, so region is reported per venue from the geo check instead.
func accountReadiness(st *miramarket.AccountStatus) map[string]any {
	var sb strings.Builder
	blockers := []miramarket.Blocker{}
	for _, b := range st.Blockers {
		if b.Code != "REGION_RESTRICTED" || st.Venues == nil {
			blockers = append(blockers, b)
		}
	}
	region := st.Region
	if region == "" {
		region = "your region"
	}
	// A self-hosted service has no region check; it trades live or simulates.
	trading := "live trading"
	if st.Mode != "" {
		region = "this self-hosted service"
	}
	if st.Mode == "simulate" {
		trading = "simulated trading"
		sb.WriteString("This self-hosted Miramarket simulates: every run is simulated on live prices and no funds move. ")
	}

	tradable := []string{}
	var venues []map[string]any
	if st.Venues == nil {
		fmt.Fprintf(&sb, "Venue availability is unknown: the region check failed (%s). ", st.CheckErrors["geo"])
	} else {
		byID := map[string]miramarket.VenueAccess{}
		for _, v := range st.Venues {
			byID[v.Venue] = v
		}
		var open, closed []string
		for _, mv := range miradeskVenues {
			v, ok := byID[mv.id]
			if !ok {
				continue
			}
			venues = append(venues, map[string]any{"venue": mv.id, "name": mv.name, "available": v.Available, "reason": v.Reason, "supported_by_miradesk": true})
			if v.Available {
				open = append(open, mv.name)
				if len(blockers) == 0 {
					tradable = append(tradable, mv.id)
				}
			} else {
				closed = append(closed, fmt.Sprintf("%s (%s)", mv.name, strings.TrimSpace(v.Reason)))
			}
		}
		var other []string
		for _, v := range st.Venues {
			supported := false
			for _, mv := range miradeskVenues {
				supported = supported || mv.id == v.Venue
			}
			if supported {
				continue
			}
			venues = append(venues, map[string]any{"venue": v.Venue, "available": v.Available, "reason": v.Reason, "supported_by_miradesk": false})
			if v.Available {
				other = append(other, v.Venue)
			}
		}
		switch {
		case len(open) == 0 && len(closed) > 0:
			fmt.Fprintf(&sb, "%s from %s is blocked on every venue MiraDesk supports: %s. ", strings.ToUpper(trading[:1])+trading[1:], region, strings.Join(closed, "; "))
		case len(closed) > 0:
			fmt.Fprintf(&sb, "From %s, %s is available on %s but blocked on %s. ", region, trading, strings.Join(open, ", "), strings.Join(closed, "; "))
		case len(open) > 0:
			fmt.Fprintf(&sb, "From %s, %s is available on %s. ", region, trading, strings.Join(open, ", "))
		}
		if len(other) > 0 {
			fmt.Fprintf(&sb, "Also available to this account, but not supported by MiraDesk: %s. ", strings.Join(other, ", "))
		}
	}
	for _, b := range blockers {
		fmt.Fprintf(&sb, "Blocker %s: %s", b.Code, strings.TrimSuffix(b.Message, "."))
		if b.RequiredAction != "" {
			fmt.Fprintf(&sb, " (fix: %s)", strings.TrimSuffix(b.RequiredAction, "."))
		}
		sb.WriteString(". ")
	}
	if st.WalletDelegated != nil && *st.WalletDelegated {
		sb.WriteString("Wallet delegated. ")
	}
	if st.PoliciesAccepted != nil && *st.PoliciesAccepted {
		sb.WriteString("Policies accepted. ")
	}
	if st.CashUSD != nil {
		fmt.Fprintf(&sb, "Cash $%.2f", *st.CashUSD)
		if st.LockedUSD != nil && *st.LockedUSD > 0 {
			fmt.Fprintf(&sb, ", $%.2f locked", *st.LockedUSD)
		}
		if st.PendingWithdrawalUSD != nil && *st.PendingWithdrawalUSD > 0 {
			fmt.Fprintf(&sb, ", $%.2f pending withdrawal", *st.PendingWithdrawalUSD)
		}
		sb.WriteString(". ")
	}
	for _, name := range []string{"policies", "wallet", "capital"} {
		if e := st.CheckErrors[name]; e != "" {
			fmt.Fprintf(&sb, "Could not check %s: %s. ", name, e)
		}
	}

	ready := len(tradable) > 0
	if st.Venues == nil {
		ready = st.Ready
	}
	summary := strings.TrimSpace(sb.String())
	if !ready {
		summary = "Not ready to trade " + strings.TrimSuffix(trading, " trading") + ". " + summary
	}
	out := map[string]any{"ready_to_trade": ready, "tradable_venues": tradable, "summary": summary,
		"blockers": blockers, "region": st.Region, "venues": venues}
	if st.Mode != "" {
		out["self_hosted_mode"] = st.Mode
	}
	if st.DepositWallet != "" {
		out["deposit_wallet"] = st.DepositWallet
	}
	if st.CashUSD != nil {
		out["cash_usd"] = *st.CashUSD
	}
	return out
}

// saveExternalStrategy stores a strategy JSON produced by the CLI (generate
// or pull) in the local store so it can be described and backtested.
func saveExternalStrategy(c *Call, raw []byte, name string, labels map[string]string) (map[string]any, error) {
	s, err := strategy.Parse(raw)
	if err != nil {
		return nil, err
	}
	if labels == nil {
		labels = graphLabels(c, s)
	}
	if name == "" {
		name = s.StrategyID
	}
	val := validateStrategy(c, s, name)
	desc := strategy.Describe(s, labels)
	graph, _ := json.Marshal(s)
	row := &store.StrategyRow{Name: name, Graph: graph, Summary: desc, Validation: mustJSON(val), Labels: mustJSON(labels)}
	if err := c.A.d.Store.SaveStrategy(c.Ctx, row); err != nil {
		return nil, err
	}
	_ = c.Out.Table(c.Name("Strategy flow: "+short(name, 40)), desc, flowRows(s, labels))
	return map[string]any{"strategy_id": row.ID, "name": name, "flow": desc, "validation": val, "nodes": nodeIndex(s)}, nil
}

func miramarketPush(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		StrategyID string `json:"strategy_id"`
		DemoRun    bool   `json:"demo_run"`
	}](args)
	if err != nil {
		return nil, err
	}
	mm := c.A.d.Miramarket
	if !mm.Connected(c.Ctx) {
		return nil, miramarket.ErrNotLoggedIn
	}
	ss, err := loadStrategy(c, a.StrategyID)
	if err != nil {
		return nil, err
	}
	// The desk's exposure rule runs before anything is sent to the venue: two
	// open legs per underlying, never two in the same expiry family, and no
	// unclassifiable underlying. A refusal is structured so the caller can
	// journal why, and it never becomes a generic error or a silent skip.
	exp, legs := postExposure(c, ss.s, ss.labels)
	if !exp.Allowed {
		return map[string]any{"posted": false, "allowed": false, "reason": exp.Reason, "exposure": exp}, nil
	}
	// X-ray the draft against today's books first; the result travels with
	// the post so the user sees blocking issues before starting it.
	pre := preflight.Run(c.Ctx, ss.s, ss.row.Name, ss.labels, preflight.Inputs{Markets: c.A.d.Markets, Fees: c.feeFunc()})
	// A take-profit is not optional. Everything else in a failing pre-flight
	// only downgrades a live run to a draft, but a position with no
	// take-profit can only round-trip (eth-1900 hit +154% MFE and gave it all
	// back because resolution was its only exit), so the post is refused
	// outright — demo, live and draft alike. A raw graph cannot skip the gate
	// the compiler and pre-flight enforce.
	legName := map[string]string{}
	for _, l := range pre.Legs {
		legName[l.Node] = l.Label
	}
	var missingTP []string
	for _, chk := range pre.Checks {
		if chk.Level == preflight.Fail && chk.Code == "no_take_profit" {
			name := legName[chk.Node]
			if name == "" {
				name = chk.Node
			}
			missingTP = append(missingTP, name)
		}
	}
	if len(missingTP) > 0 {
		reason := "Every directional position needs a take-profit; these legs have none: " + strings.Join(missingTP, ", ") +
			". Add a take-profit (roi_pct, +20% on perps/stocks and +25% on Polymarket), or set hold_to_resolution on a multi-leg basket that is meant to settle."
		emitPreflight(c, pre)
		return map[string]any{"posted": false, "allowed": false, "gate": "take_profit_required", "reason": reason,
			"preflight": preflightBrief(pre)}, nil
	}
	// The class gate is deliberately after the mandatory take-profit check:
	// a missing take-profit is the more basic defect and keeps its own gate.
	// It still runs before anything is sent to the venue, for demo and live.
	pol := postPolicy(c, legs)
	if !pol.Allowed {
		return map[string]any{"posted": false, "allowed": false, "gate": pol.Gate, "reason": pol.Reason, "policy": pol}, nil
	}
	// Live mode (the dock's switch) starts real-money runs, but never past a
	// failing pre-flight: that one is imported as a draft instead.
	live := c.In.Live && !ss.s.IsDemo
	var held string
	if live && pre.Verdict == preflight.Fail {
		live, held = false, "Live posting is on, but the pre-flight failed, so this was imported as a draft and nothing started. Fix the failing checks and push again, or start it in the Miramarket app."
	}
	raw, _ := json.Marshal(ss.s)
	res, env, err := mm.Post(c.Ctx, raw, ss.row.Name, ss.s.IsDemo, live || (a.DemoRun && ss.s.IsDemo))
	if err != nil && (res == nil || res.StrategyID == "") {
		out := map[string]any{"posted": false, "error": err.Error()}
		if env != nil {
			out["cli_result"] = env
		}
		return out, nil
	}
	ss.row.MiramarketID, ss.row.MiramarketStatus = res.StrategyID, "draft"
	switch {
	case res.Started && res.Demo:
		ss.row.MiramarketStatus = "demo_running"
	case res.Started:
		ss.row.MiramarketStatus = "live_running"
	}
	_ = c.A.d.Store.SaveStrategy(c.Ctx, ss.row)
	out := map[string]any{"posted": true, "miramarket_strategy_id": res.StrategyID, "status": ss.row.MiramarketStatus, "open_in_app": mm.StrategyURL(res.StrategyID),
		"exposure": exp}
	switch {
	case err != nil:
		out["started"] = false
		out["start_error"] = err.Error()
		out["note"] = "Imported as a draft, but the live run did not start (see start_error). miramarket_account action=status shows blockers (region, wallet delegation, policies, USDC); once they're resolved the user can start it from the Miramarket app."
	case res.Started && !res.Demo:
		out["started"] = true
		out["live_run_id"] = res.RunID
		out["note"] = "LIVE: a real-money run started on Miramarket. The user can watch, pause or cancel it in the Miramarket app."
	case res.Started:
		out["started"] = true
		out["note"] = "Demo strategy posted and a simulated paper run started."
	case held != "":
		out["note"] = held
	default:
		out["note"] = "Posted as a draft — review and start it in the Miramarket app. Live runs need account setup, policy acceptance and enough USDC (miramarket_account action=status shows blockers)."
	}
	if a.DemoRun && !ss.s.IsDemo {
		out["demo_run"] = "skipped: not a demo strategy (create it with spec.demo=true)"
	}
	if res.RunID != "" && res.Demo {
		out["demo_run_id"] = res.RunID
	}
	out["preflight"] = preflightBrief(pre)
	if pre.Verdict != preflight.OK {
		emitPreflight(c, pre)
		if res.Started && !res.Demo {
			out["preflight_note"] = "Tell the user about the pre-flight warnings on this live run."
		} else {
			out["preflight_note"] = "Tell the user about the pre-flight findings before they start this draft in the app."
		}
	}
	c.CiteWeb("Miramarket strategy "+ss.row.Name, mm.StrategyURL(res.StrategyID))
	return out, nil
}

// preflightBrief is the pre-flight shape every push reply carries.
func preflightBrief(pre *preflight.Report) map[string]any {
	return map[string]any{"verdict": pre.Verdict, "summary": pre.Summary,
		"est_cost_pct_of_principal": pre.CostPct, "checks": pre.Checks}
}

func miramarketGenerate(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct{ Prompt, Choose, Selection string }](args)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(a.Prompt) == "" && a.Choose == "" {
		return nil, errors.New("prompt (or choose for a pending market question) is required")
	}
	mm := c.A.d.Miramarket
	if !mm.Connected(c.Ctx) {
		return nil, miramarket.ErrNotLoggedIn
	}
	env, err := mm.Generate(c.Ctx, a.Prompt, a.Choose, a.Selection)
	if err != nil {
		return nil, err
	}
	if err := env.Err(); err != nil {
		return nil, err
	}
	switch env.Str("result") {
	case "strategy":
	case "market_selection":
		return map[string]any{"ok": false, "result": "market_selection", "question": env["question"], "candidates": env["candidates"],
			"selection_id": env["selectionId"], "resumable": env["resumable"], "reason": env["reason"],
			"hint": "Ask the user which market they mean (or pick the clear match), then call miramarket_generate with choose=<market id> and selection=<selection_id>."}, nil
	default:
		return env, nil
	}
	raw, _ := json.Marshal(env["strategy"])
	labels := map[string]string{}
	if ms, ok := env["markets"].([]any); ok {
		for _, x := range ms {
			if m, ok := x.(map[string]any); ok {
				venue, _ := m["venue"].(string)
				id, _ := m["market_id"].(string)
				title, _ := m["title"].(string)
				labels[strategy.NormalizeVenue(venue)+"|"+id] = title
			}
		}
	}
	name := a.Prompt
	if name == "" {
		name = "miramarket-generated"
	}
	out, err := saveExternalStrategy(c, raw, short(name, 60), labels)
	if err != nil {
		return nil, err
	}
	out["notices"], out["unmatched"], out["stats"] = env["notices"], env["unmatched"], env["stats"]
	return out, nil
}

func dashboardWidgetRead(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Widget string         `json:"widget"`
		Params map[string]any `json:"params"`
	}](args)
	if err != nil {
		return nil, err
	}
	w := findWidget(c.In.Widgets, a.Widget)
	if w == nil {
		return nil, fmt.Errorf("widget %q is not on the dashboard; see <dashboard_widgets>", a.Widget)
	}
	input := map[string]any{}
	for _, p := range w.Params {
		switch {
		case p.CurrentValue != nil:
			input[p.Name] = p.CurrentValue
		case p.DefaultValue != nil && p.DefaultValue != "<<UNDEFINED>>":
			input[p.Name] = p.DefaultValue
		}
	}
	for k, v := range a.Params {
		input[k] = v
	}
	c.Cite(protocol.Citation{SourceInfo: protocol.SourceInfo{Type: "widget", UUID: w.UUID, Origin: w.Origin, WidgetID: w.WidgetID, Name: w.Name,
		Metadata: map[string]any{"input_args": input}, Citable: true}})
	return nil, c.Suspend([]protocol.DataSourceRequest{{WidgetUUID: w.UUID, Origin: w.Origin, ID: w.WidgetID, InputArgs: input}})
}

func findWidget(wc *protocol.WidgetCollection, key string) *protocol.Widget {
	if wc == nil {
		return nil
	}
	for _, list := range [][]protocol.Widget{wc.Primary, wc.Secondary} {
		for i := range list {
			if list[i].UUID == key || strings.EqualFold(list[i].Name, key) || list[i].WidgetID == key {
				return &list[i]
			}
		}
	}
	return nil
}

func accountPortfolio(c *Call) (any, error) {
	if c.A.d.Account == nil {
		return nil, errors.New("account view is not configured")
	}
	sn, err := c.A.d.Account.Snapshot(c.Ctx, true)
	if err != nil {
		return nil, err
	}
	var rows []map[string]any
	for _, p := range sn.Positions {
		if p.Status != "open" && p.Status != "redeemable" {
			continue
		}
		rows = append(rows, map[string]any{"wallet": p.Wallet, "venue": p.Venue, "market": p.Market, "underlying": p.Underlying,
			"underlying_note": p.UnderlyingNote, "outcome": p.Outcome, "size": p.Size,
			"avg_price": p.AvgPrice, "price": p.Price, "value_usd": p.ValueUSD, "pnl_usd": p.PnLUSD, "pnl_pct": p.PnLPct, "status": p.Status})
	}
	if len(rows) > 0 {
		_ = c.Out.Table(c.Name("Account positions"), "Open positions across the proxy and owner wallets", rows)
	}
	act := sn.Activity
	if len(act) > 15 {
		act = act[:15]
	}
	settled := sn.Settled
	if len(settled) > 15 {
		settled = settled[:15]
	}
	return map[string]any{"shown_to_user": len(rows) > 0, "wallets": sn.Wallets, "cash_usd": sn.CashUSD, "balances": sn.Balances,
		"positions_value_usd": sn.PositionsUSD, "open_pnl_usd": sn.OpenPnLUSD, "redeemable_usd": sn.RedeemableUSD, "realized_pnl_usd": sn.RealizedUSD,
		"by_wallet": sn.ByWallet, "positions": rows, "recent_activity": act, "recent_settled": settled, "perps": sn.Perps, "notes": sn.Notes}, nil
}
