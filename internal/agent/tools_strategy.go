package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/backtest"
	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/protocol"
	"github.com/Yanuk-K/miradesk/internal/quant"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/strategy"
)

const condSpecSchema = `{"type":"object","properties":{
 "venue":{"type":"string","enum":["polymarket","hyperliquid","base_stocks"]},
 "market":{"type":"string","description":"Polymarket id/slug/URL, perp coin (ETH), or stock (TSLA/TSLAc)"},
 "outcome":{"type":"string","description":"Polymarket outcome label (Yes/No/…); LONG/SHORT for perps; LONG for stocks"},
 "signal":{"type":"string","enum":["probability","price","before_close","at_time","resolved"]},
 "op":{"type":"string","enum":["above","below"]},
 "threshold":{"type":"number","description":"probability 0-1 (Polymarket) or USD price (perps/stocks)"},
 "seconds_before_close":{"type":"integer"},
 "at":{"type":"string","description":"RFC3339 time for at_time"}},
 "required":["venue","market","signal"]}`

const exitSchema = `{"type":"object","properties":{"op":{"type":"string","enum":["above","below"]},"threshold":{"type":"number"},"close_pct":{"type":"number","description":"% of remaining position to close (default 100)"},"auto_floor":{"type":"boolean","description":"Opt into the old floor rule when threshold is 0: p/2 for a stop, (p+1)/2 for a take-profit. Off by default for stops."}},"required":["threshold"]}`

var legSchema = `{"type":"object","properties":{
   "venue":{"type":"string","enum":["polymarket","hyperliquid","base_stocks"]},
   "market":{"type":"string","description":"Polymarket id/slug/URL (or a clear description), perp coin (ETH), or stock (TSLA/TSLAc)"},
   "outcome":{"type":"string","description":"Yes/No/<label> for Polymarket, LONG/SHORT for perps, LONG for stocks"},
   "allocation_pct":{"type":"number","description":"Share of the capital at this point for this leg; legs must sum to 100 (default equal split)"},
   "leverage":{"type":"integer","description":"Hyperliquid only, 1-50 (clamped to the coin's max)"},
   "limit_price":{"type":"number","description":"Rest the entry on the venue's own book at this price instead of taking the touch: a fraction of a dollar on Polymarket (0.42 = 42c) or dollars per coin on a Hyperliquid perp. The order fills only when the market trades at or through it, so a fill is a maker fill. Omit to buy at the touch."},
   "limit_expiry_seconds":{"type":"integer","description":"Cancel the resting order this many seconds after it is placed, if unfilled."},
   "limit_expires_at_day_end":{"type":"boolean","description":"Cancel the resting order at the next 12am Pacific after it is placed, if unfilled."},
   "entry_tiers":{"type":"array","description":"Entry ladder on the leg's own market: buy pct% of the leg's capital each time it crosses a level (in order). Omit to buy immediately.","items":{"type":"object","properties":{"op":{"type":"string","enum":["above","below"]},"threshold":{"type":"number"},"pct":{"type":"number"}},"required":["op","threshold","pct"]}},
   "take_profits":{"type":"array","description":"Ordered tiers on the leg's own market. Defaults: op=above for Yes/LONG, below for SHORT. Polymarket threshold 0 = auto floor rule ((p+1)/2)","items":` + exitSchema + `},
   "stop_loss":{"type":"object","description":"Downside exit on the leg's own market. A zero threshold emits NO stop unless auto_floor is set: never manufacture p/2. Put the level outside the noise band, or omit it and hold to resolution.","properties":{"op":{"type":"string","enum":["above","below"]},"threshold":{"type":"number"},"close_pct":{"type":"number"},"auto_floor":{"type":"boolean"}},"required":["threshold"]},
   "time_exit":` + condSpecSchema + `,
   "exit_when":{"type":"array","description":"Extra exits on ANY market that close the whole remaining position (thesis-break exits, e.g. a driver market crossing a level)","items":` + condSpecSchema + `}},
  "required":["venue","market","outcome"]}`

var specSchema = `{"type":"object","description":"Compact strategy spec compiled into Miramarket's graph. Use legs (+ optional entry_conditions) OR branches.","properties":{
 "name":{"type":"string"},
 "principal_usd":{"type":"number"},
 "demo":{"type":"boolean","description":"paper-trading strategy"},
 "entry_conditions":{"type":"array","description":"Sequential gates that must ALL trigger, in order, before entering. Omit to enter immediately. Can watch a different venue than the legs (e.g. long ETH when a Polymarket probability crosses 0.7).","items":` + condSpecSchema + `},
 "legs":{"type":"array","items":` + legSchema + `},
 "entry_join":{"type":"object","description":"Entry as a join: every condition in 'when' must hold (op 'all') or any one (op 'any'). Use instead of entry_conditions when one leg needs two gates together, e.g. 'buy when the Fed market is above 0.6 AND CPI below 0.3'. mode 'latched' (AND only) accepts legs that were each true at some point since arming.","properties":{"op":{"type":"string","enum":["all","any"]},"mode":{"type":"string","enum":["state","latched"]},"when":{"type":"array","items":` + condSpecSchema + `}},"required":["op","when"]},
 "branches":{"type":"array","description":"Either/or entry: each branch's 'when' races; the first to fire buys its legs with the full principal and cancels the others (e.g. Fed-cut odds > 0.6 -> buy X, < 0.3 -> buy hedge Y).","items":{"type":"object","properties":{"when":` + condSpecSchema + `,"legs":{"type":"array","items":` + legSchema + `}},"required":["when","legs"]}}},
 "required":["name","principal_usd"]}`

func strategyTools() []*Tool {
	return []*Tool{
		{
			Name: "strategy_create", Label: "Building Miramarket strategy",
			Description: "Create (or replace) a Miramarket strategy and save it locally as a draft. Prefer `spec` (compact: entry gates, legs, tiered take-profits, stop-loss, time exit) which compiles into a valid ConditionalActionStrategy graph with real market ids. Use `graph` only for advanced hand-built graphs. `principal_usd` is required: take it from the thesis_forecast for this market, whose `sizing.usd` is the quarter-Kelly size on a shrunk probability (capped at 10% of bankroll and 10% of the market's liquidity), not a fixed default. If the user asks to post without a forecast, run thesis_forecast first, and never post when its sizing is skipped. Returns the strategy id, a plain-English flow, validation errors/warnings and estimated capital per action.",
			Schema: schema(nil, map[string]string{"spec": specSchema, "graph": `{"type":"object","description":"Raw ConditionalActionStrategy JSON (advanced)"}`,
				"name": "string|Display name (defaults to spec.name)", "replace_id": "string|Existing local strategy id to overwrite",
				"user_request": "string|The user's own words describing the strategy (used to resolve free-text markets with Jev and to critic-check the result)",
				"thesis_id":    "string|Thesis this strategy implements (th_…): links them and checks that the exits cover the thesis's invalidations"}),
			Handler: strategyCreate, Timeout: 60 * time.Second,
		},
		{
			Name: "strategy_backtest", Label: "Backtesting strategy",
			Description: "Replay a saved strategy over historical data with Miramarket execution semantics (sibling race, BUY forwards $0, HOLD re-slicing, perps leverage/funding/liquidation, Polymarket minimums). Shows metrics, equity curve vs buy & hold and a trade log; saves the run. `fill_model=maker` rests BUY entries at the touch behind `queue_ahead` and fills them only when the tick tape consumes that queue, with feed 250ms / order 1500ms defaults; exits stay taker. Every result states its fill model and as_of.",
			Schema: schema([]string{"strategy_id"}, map[string]string{"strategy_id": "string|Local strategy id (stg_…)", "days": "number|Lookback window in days (default 30)",
				"start": "string|RFC3339 start (overrides days)", "end": "string|RFC3339 end (default now)",
				"as_of":            "string|RFC3339 causal cutoff (default now; data or a window after it is rejected)",
				"fill_model":       "string(taker,maker)|Execution model (default taker; maker rests BUY entries at the touch and pays no taker fee)",
				"queue_ahead":      "number|Maker model: shares resting ahead of our order at the touch (default 0)",
				"feed_latency_ms":  "number|Maker model: feed latency in ms (default 250)",
				"order_latency_ms": "number|Maker model: order latency in ms (default 1500)",
				"fee_bps":          `{"type":"object","description":"Per-venue taker fee bps override, keys POLYMARKET/HYPERLIQUID/BASE_STOCKS","additionalProperties":{"type":"number"}}`,
				"slippage_bps":     `{"type":"object","description":"Per-venue slippage bps override","additionalProperties":{"type":"number"}}`,
				"stock_source":     "string(token,underlying)|Price source for stocks (default token for ≤40d, else underlying)",
				"calibrated":       "boolean|Use the fees and slippage measured on the account's live fills where available (default true; see strategy_runs action=calibration)"}),
			Handler: strategyBacktest, Timeout: 120 * time.Second,
		},
		{
			Name: "strategy_sweep", Label: "Sweeping strategy parameter",
			Description: "Backtest a strategy repeatedly while varying one condition's threshold (e.g. stop-loss level, take-profit level or entry trigger). Data is loaded once. Returns a comparison table and chart to pick robust levels (prefer plateaus over single best values).",
			Schema: schema([]string{"strategy_id", "node_id", "values"}, map[string]string{"strategy_id": "string|Local strategy id", "node_id": "string|CONDITION node id to vary (see strategy_get)",
				"values": "number[]|Thresholds to test (2-25)", "days": "number|Lookback window (default 30)",
				"as_of": "string|RFC3339 causal cutoff (default now; data or a window after it is rejected)"}),
			Handler: strategySweep, Timeout: 150 * time.Second,
		},
		{
			Name: "strategy_get", Label: "Loading strategies",
			Description: "Without strategy_id: list saved local strategies. With strategy_id: its flow, a Mermaid diagram, node ids, raw graph JSON, validation and recent backtests.",
			Schema:      schema(nil, map[string]string{"strategy_id": "string|Local strategy id", "include_graph": "boolean|Include raw graph JSON (default true)"}),
			Handler:     strategyGet,
		},
	}
}

// Validation is the verdict shown to the agent: the official miramarket-cli
// validator (the one `post` and the server run) decides validity; the
// built-in port adds runtime lint for footguns the CLI accepts but that
// execute wrongly (allocation_pct on every action, ROI_PCT only under the BUY
// it measures). Without the CLI, the built-in port is used alone.
type Validation struct {
	Valid     bool     `json:"valid"`
	Validator string   `json:"validator"`
	Errors    []string `json:"errors"`
	Warnings  []string `json:"warnings"`
}

func validateStrategy(c *Call, s *strategy.Strategy, name string) Validation {
	local := strategy.Validate(s)
	raw, _ := json.Marshal(s)
	cli, err := c.A.d.Miramarket.Validate(c.Ctx, raw, name)
	if err != nil {
		return Validation{Valid: local.Valid, Validator: "built-in port (miramarket-cli unavailable: " + short(err.Error(), 160) + ")", Errors: local.Errors, Warnings: local.Warnings}
	}
	v := Validation{Valid: cli.Valid, Validator: "miramarket-cli", Errors: append([]string{}, cli.Errors...), Warnings: append(cli.Warnings, local.Warnings...)}
	// A miramarket-cli built before HIP-3 support (prediction_market #419)
	// rejects hl:<dex>:<COIN>; Miramarket's server takes it. Keep the draft
	// for backtests and pre-flight, and say what posting needs.
	if !cli.Valid && local.Valid {
		var rest []string
		for _, e := range v.Errors {
			if !staleHIP3Error(e) {
				rest = append(rest, e)
			}
		}
		if len(rest) == 0 {
			v.Valid, v.Errors = true, []string{}
			v.Warnings = append(v.Warnings, "Your miramarket-cli predates HIP-3 perps and rejects hl:<dex>:<COIN> ids, so this draft can be backtested and pre-flighted here but not posted until the CLI is rebuilt (prediction_market: npm --prefix services/miramarket-cli run build).")
		}
	}
	if cli.Valid && !local.Valid {
		// The CLI accepts it, but the runtime would execute it wrongly.
		v.Valid = false
		for _, e := range local.Errors {
			v.Errors = append(v.Errors, "runtime lint: "+e)
		}
	}
	return v
}

// staleHIP3Error is an old CLI's complaint about a HIP-3 perp id.
func staleHIP3Error(e string) bool {
	return strings.Contains(e, "which is not a Hyperliquid perp id") && hip3IDRe.MatchString(e)
}

var hip3IDRe = regexp.MustCompile(`names hl:[a-z0-9]{1,8}:[A-Za-z0-9]{1,16},`)

type savedStrategy struct {
	row    *store.StrategyRow
	s      *strategy.Strategy
	labels map[string]string
}

func loadStrategy(c *Call, id string) (*savedStrategy, error) {
	row, err := c.A.d.Store.GetStrategy(c.Ctx, id)
	if err != nil {
		return nil, err
	}
	s, err := strategy.Parse(row.Graph)
	if err != nil {
		return nil, err
	}
	labels := map[string]string{}
	_ = json.Unmarshal(row.Labels, &labels)
	return &savedStrategy{row: row, s: s, labels: labels}, nil
}

func strategyCreate(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Spec        *strategy.Spec  `json:"spec"`
		Graph       json.RawMessage `json:"graph"`
		Name        string          `json:"name"`
		ReplaceID   string          `json:"replace_id"`
		UserRequest string          `json:"user_request"`
		ThesisID    string          `json:"thesis_id"`
	}](args)
	if err != nil {
		return nil, err
	}
	var s *strategy.Strategy
	labels := map[string]string{}
	var specJSON []byte
	switch {
	case a.Spec != nil:
		var resolved map[string]*strategy.ResolvedMarket
		s, resolved, err = strategy.Compile(markets.WithRequest(c.Ctx, a.UserRequest), *a.Spec, c.A.d.Markets)
		if err != nil {
			return nil, fmt.Errorf("compile spec: %w", err)
		}
		labels = strategy.MarketLabels(resolved)
		specJSON, _ = json.Marshal(a.Spec)
		if a.Name == "" {
			a.Name = a.Spec.Name
		}
	case len(a.Graph) > 0:
		s, err = strategy.Parse(a.Graph)
		if err != nil {
			return nil, err
		}
		labels = graphLabels(c, s)
	default:
		return nil, errors.New("provide spec (preferred) or graph")
	}
	if a.Name == "" {
		a.Name = s.StrategyID
	}
	rep := validateStrategy(c, s, a.Name)
	desc := strategy.Describe(s, labels)
	if !rep.Valid {
		return map[string]any{"saved": false, "validator": rep.Validator, "errors": rep.Errors, "warnings": rep.Warnings, "flow": desc,
			"hint": "Fix the errors and call strategy_create again."}, nil
	}
	graph, _ := json.Marshal(s)
	row := &store.StrategyRow{ID: a.ReplaceID, Name: a.Name, Spec: specJSON, Graph: graph, Summary: desc, Validation: mustJSON(rep), Labels: mustJSON(labels)}
	if a.ReplaceID != "" {
		if old, err := c.A.d.Store.GetStrategy(c.Ctx, a.ReplaceID); err == nil {
			row.CreatedAt = old.CreatedAt
		} else {
			row.ID = ""
		}
	}
	if err := c.A.d.Store.SaveStrategy(c.Ctx, row); err != nil {
		return nil, err
	}
	var capRows []map[string]any
	nodes := s.NodeMap()
	for _, f := range strategy.EstimateCapital(s) {
		n := nodes[f.NodeID]
		capRows = append(capRows, map[string]any{"node": f.NodeID, "action": n.Action.ActionType, "capital_if_reached_usd": r(f.CapitalUSD, 2)})
	}
	_ = c.Out.Table(c.Name("Strategy flow: "+short(a.Name, 40)), desc, flowRows(s, labels))
	// Say what this is, not just that it saved. A leg with a take-profit passes
	// every gate and still behaves like a bet, so the shape travels with the
	// draft and the agent has to see it before it posts.
	shape := strategy.ClassifyStrategy(s)
	out := map[string]any{"saved": true, "strategy_id": row.ID, "name": a.Name, "shape": shape.String(),
		"shape_note": shapeNote(shape), "flow": desc, "validator": rep.Validator, "warnings": rep.Warnings,
		"capital_estimate": capRows, "nodes": nodeIndex(s), "next": "Backtest with strategy_backtest; push to Miramarket only when the user asks (miramarket_push)."}
	if a.ThesisID != "" && c.A.d.Theses != nil {
		if t, err := c.A.d.Theses.Get(c.Ctx, a.ThesisID); err != nil {
			out["thesis_error"] = err.Error()
		} else if link, err := linkThesis(c, t, row.ID, s); err == nil {
			out["thesis"] = link
		}
	}
	if cr := critic(c, a.UserRequest, desc, s.PrincipalUSD); cr != nil {
		out["jev_critic"] = cr
		if v, ok := cr["matches_request"].(float64); ok && v < 0.5 {
			out["critic_warning"] = "Jev thinks this strategy may not match the request; review possible_issues and fix with replace_id."
		}
	}
	return out, nil
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// graphLabels resolves human labels for a hand-built graph (best effort).
func graphLabels(c *Call, s *strategy.Strategy) map[string]string {
	labels := map[string]string{}
	if c.A.d.Markets == nil {
		return labels
	}
	for _, n := range s.Nodes {
		var venue, market string
		if n.Condition != nil {
			venue, market = n.Condition.Watch.Venue, n.Condition.Watch.MarketID
		} else if n.Action != nil && n.Action.Target.Market != nil {
			venue, market = n.Action.Target.Venue, n.Action.Target.Market.MarketID
		}
		if venue == "" || market == "" || labels[venue+"|"+market] != "" {
			continue
		}
		if m, err := c.A.d.Markets.ResolveMarket(c.Ctx, venue, market, ""); err == nil {
			labels[venue+"|"+market] = m.Label
		}
	}
	return labels
}

func flowRows(s *strategy.Strategy, labels map[string]string) []map[string]any {
	var rows []map[string]any
	for _, line := range strings.Split(strings.TrimRight(strategy.Describe(s, labels), "\n"), "\n")[1:] {
		depth := (len(line) - len(strings.TrimLeft(line, " "))) / 2
		rows = append(rows, map[string]any{"depth": depth, "step": strings.TrimSpace(line)})
	}
	return rows
}

func nodeIndex(s *strategy.Strategy) []map[string]any {
	var out []map[string]any
	for _, n := range s.Nodes {
		m := map[string]any{"node_id": n.NodeID, "type": n.Type, "level": n.Level}
		if n.Condition != nil {
			m["signal"], m["trigger"], m["threshold"] = n.Condition.Signal, n.Condition.Trigger, n.Condition.Threshold
		}
		if n.Action != nil {
			m["action"], m["allocation_pct"] = n.Action.ActionType, n.Action.Alloc()
		}
		out = append(out, m)
	}
	return out
}

type btArgs struct {
	Calibrated     *bool              `json:"calibrated"`
	StrategyID     string             `json:"strategy_id"`
	Days           float64            `json:"days"`
	Start          string             `json:"start"`
	End            string             `json:"end"`
	AsOf           string             `json:"as_of"`
	FillModel      string             `json:"fill_model"`
	QueueAhead     float64            `json:"queue_ahead"`
	FeedLatencyMs  int64              `json:"feed_latency_ms"`
	OrderLatencyMs int64              `json:"order_latency_ms"`
	FeeBps         map[string]float64 `json:"fee_bps"`
	SlippageBps    map[string]float64 `json:"slippage_bps"`
	StockSource    string             `json:"stock_source"`
}

// window resolves the replay window and the causal cutoff. AsOf defaults to
// now (the decision is being made now), and a window that ends after it is
// rejected here as well as in the loader and engine.
func (a btArgs) window() (time.Time, time.Time, time.Time, error) {
	asOf := time.Now().UTC()
	if a.AsOf != "" {
		t, err := time.Parse(time.RFC3339, a.AsOf)
		if err != nil {
			return time.Time{}, time.Time{}, time.Time{}, fmt.Errorf("as_of: %w", err)
		}
		asOf = t.UTC()
	}
	end := asOf
	if a.End != "" {
		t, err := time.Parse(time.RFC3339, a.End)
		if err != nil {
			return time.Time{}, time.Time{}, time.Time{}, fmt.Errorf("end: %w", err)
		}
		end = t.UTC()
	}
	days := a.Days
	if days <= 0 {
		days = 30
	}
	start := end.Add(-time.Duration(days * 24 * float64(time.Hour)))
	if a.Start != "" {
		t, err := time.Parse(time.RFC3339, a.Start)
		if err != nil {
			return time.Time{}, time.Time{}, time.Time{}, fmt.Errorf("start: %w", err)
		}
		start = t.UTC()
	}
	if !end.After(start) {
		return start, end, asOf, errors.New("end must be after start")
	}
	if end.After(asOf) {
		return start, end, asOf, backtest.LookAheadError("window end", end, asOf)
	}
	return start, end, asOf, nil
}

func (a btArgs) params(start, end, asOf time.Time) (backtest.Params, error) {
	p := backtest.DefaultParams()
	p.Start, p.End, p.AsOf, p.TimeOrigin = start, end, asOf, time.Now()
	switch strings.ToLower(strings.TrimSpace(a.FillModel)) {
	case "", "taker":
		p.FillModel = backtest.TakerFillModel{}
	case "maker":
		feed, order := backtest.DefaultFeedLatency, backtest.DefaultOrderLatency
		if a.FeedLatencyMs > 0 {
			feed = time.Duration(a.FeedLatencyMs) * time.Millisecond
		}
		if a.OrderLatencyMs > 0 {
			order = time.Duration(a.OrderLatencyMs) * time.Millisecond
		}
		p.FillModel = backtest.MakerFillModel{FeedLatency: feed, OrderLatency: order}
		p.MakerQueueAhead = a.QueueAhead
	default:
		return p, fmt.Errorf("unknown fill_model %q (want taker or maker)", a.FillModel)
	}
	for k, v := range a.FeeBps {
		vk := strategy.NormalizeVenue(k)
		p.FeeBps[vk] = v
		if vk == strategy.VenuePolymarket {
			// An explicit Polymarket fee is the caller's model: charge it flat
			// instead of the price-dependent schedule.
			p.PolymarketFeeRate = 0
		}
	}
	for k, v := range a.SlippageBps {
		p.SlippageBps[strategy.NormalizeVenue(k)] = v
	}
	return p, nil
}

func strategyBacktest(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[btArgs](args)
	if err != nil {
		return nil, err
	}
	ss, err := loadStrategy(c, a.StrategyID)
	if err != nil {
		return nil, err
	}
	start, end, asOf, err := a.window()
	if err != nil {
		return nil, err
	}
	p, err := a.params(start, end, asOf)
	if err != nil {
		return nil, err
	}
	c.Status("Loading price history")
	data, notes, err := c.A.d.Markets.LoadBacktestData(c.Ctx, ss.s, markets.LoadOptions{Start: start, End: end, AsOf: asOf,
		// Every fill model needs the tape now: the maker rests on it, and the taker
		// checks its fill against it instead of trusting the bar's close.
		NeedTape: true, StockSource: a.StockSource})
	if err != nil {
		return nil, err
	}
	notes = append(notes, calibrate(c, &p, a)...)
	res, err := backtest.Run(ss.s, data, p)
	if err != nil {
		return nil, err
	}
	res.Notes = append(notes, res.Notes...)
	id, err := c.A.d.Store.SaveBacktest(c.Ctx, ss.row.ID, map[string]any{"start": start, "end": end, "as_of": asOf,
		"fill_model": p.FillModel.Mode(), "queue_ahead": p.MakerQueueAhead,
		"feed_latency_ms": a.FeedLatencyMs, "order_latency_ms": a.OrderLatencyMs,
		"fee_bps": p.FeeBps, "slippage_bps": p.SlippageBps, "stock_source": a.StockSource}, res.Metrics, res)
	if err != nil {
		return nil, err
	}
	emitBacktest(c, ss, res, data)
	events := res.Events
	if len(events) > 25 {
		events = append(events[:12], events[len(events)-12:]...)
	}
	trades := res.Trades
	if len(trades) > 30 {
		trades = trades[:30]
	}
	// Whether the result could be luck. The equity curve is the sample; the
	// trial count is how many strategies the desk has saved, because that is
	// how many ideas were in the pool this one was picked from.
	trials := 1
	if rows, err := c.A.d.Store.ListStrategies(c.Ctx, 5000); err == nil && len(rows) > trials {
		trials = len(rows)
	}
	honesty := honestyOf(res, trials)
	if honesty.Note != "" {
		res.Notes = append(res.Notes, "Honesty: "+honesty.Note+".")
	} else {
		// PSR and the deflated Sharpe assume a roughly symmetric return
		// distribution. A binary payoff is not symmetric, so on Polymarket legs
		// these are reported as diagnostics only; the closed-trade count and the
		// Wilson bound on the win rate are what a verdict should rest on.
		res.Notes = append(res.Notes, fmt.Sprintf("Honesty: %d closed trades, PSR %.2f and deflated %.2f against %d saved ideas (diagnostics only on binary legs), ES %.2f%% per bar, %.0f%% of the time under water, longest drawdown %.1f%%.",
			res.Metrics.ClosedTrades, honesty.PSR, honesty.Deflated, honesty.Trials, honesty.ExpectedShortfall*100, honesty.TimeUnderWater*100, honesty.MaxDrawdown*100))
	}

	return map[string]any{"backtest_id": id, "strategy_id": ss.row.ID, "as_of": res.AsOf, "fills": res.Fills,
		"metrics": res.Metrics, "honesty": honesty, "events": events, "trades": trades, "notes": res.Notes,
		"shown_to_user": "metrics table, equity chart, trade log"}, nil
}

// honestyOf turns a backtest's equity curve into per-bar returns and asks the
// statistics whether the result is distinguishable from luck.
func honestyOf(res *backtest.Result, trials int) quant.Honesty {
	eq := res.Equity
	if len(eq) < 3 {
		return quant.Honesty{Trials: max(trials, 1), Note: "no equity curve to test"}
	}
	ret := make([]float64, 0, len(eq)-1)
	for i := 1; i < len(eq); i++ {
		prev := eq[i-1].Equity
		if prev == 0 {
			continue
		}
		ret = append(ret, eq[i].Equity/prev-1)
	}
	h := quant.Summarize(ret, trials)
	// One bar is not one day: the curve is sampled at bar frequency, so the
	// annualised Sharpe would be wrong by the square root of the bar count per
	// day. Report the per-bar figure and let the caller compare like with like.
	h.SharpeAnnual = 0
	return h
}

func emitBacktest(c *Call, ss *savedStrategy, res *backtest.Result, data backtest.Data) {
	m := res.Metrics
	metrics := []map[string]any{
		{"metric": "Total return %", "value": m.TotalReturnPct}, {"metric": "Buy & hold % (" + m.BenchmarkLabel + ")", "value": m.BenchmarkPct},
		{"metric": "Final equity $", "value": m.FinalEquity}, {"metric": "Max drawdown %", "value": m.MaxDrawdownPct},
		{"metric": "Sharpe (ann.)", "value": m.Sharpe}, {"metric": "Entries", "value": m.Trades}, {"metric": "Closed trades", "value": m.ClosedTrades},
		{"metric": "Win rate %", "value": m.WinRatePct}, {"metric": "Fees $", "value": m.FeesUSD}, {"metric": "Funding $", "value": m.FundingUSD},
		{"metric": "Time in market %", "value": m.ExposurePct}, {"metric": "Liquidations", "value": m.Liquidations},
		{"metric": "Skipped buys (min size)", "value": m.SkippedBuys}, {"metric": "Open at end", "value": m.OpenAtEnd},
		{"metric": "Window", "value": m.StartTime + " → " + m.EndTime},
		{"metric": "As of", "value": res.AsOf}, {"metric": "Fills", "value": res.Fills},
	}
	_ = c.Out.Table(c.Name("Backtest: "+short(ss.row.Name, 40)), "Backtest metrics", metrics)
	// Equity vs buy & hold of the first BUY market.
	var bh *backtest.Series
	var bhShort bool
	var bhLev float64 = 1
	for _, n := range ss.s.Nodes {
		if n.Action != nil && n.Action.ActionType == strategy.ActBuy && n.Action.Target.Market != nil {
			bh = data.Series[n.Action.Target.Market.TokenID]
			bhShort = strings.EqualFold(n.Action.Target.Market.OutcomeToken, "SHORT")
			bhLev = float64(max(n.Action.Target.Leverage, 1))
			break
		}
	}
	var rows []map[string]any
	var p0 float64
	if bh != nil && len(res.Equity) > 0 {
		p0, _ = bh.PriceAt(res.Equity[0].T)
	}
	for _, i := range quant.Downsample(len(res.Equity), 500) {
		pt := res.Equity[i]
		row := map[string]any{"time": pt.Time, "strategy_equity": pt.Equity}
		if bh != nil && p0 > 0 {
			if px, ok := bh.PriceAt(pt.T); ok {
				ret := (px/p0 - 1) * bhLev
				if bhShort {
					ret = -ret
				}
				row["buy_and_hold"] = r(m.Principal*math.Max(1+ret, 0), 2)
			}
		}
		rows = append(rows, row)
	}
	_ = c.Out.Chart(c.Name("Equity: "+short(ss.row.Name, 40)), "Strategy equity vs buy & hold", rows,
		protocol.ChartParams{ChartType: "line", XKey: "time", YKey: []string{"strategy_equity", "buy_and_hold"}})
	if len(res.Trades) > 0 {
		var tr []map[string]any
		for _, t := range res.Trades {
			tr = append(tr, map[string]any{"time": t.Time, "node": t.Node, "side": t.Side, "market": short(t.Market, 50), "price": t.Price, "qty": t.Qty,
				"notional_usd": t.Notional, "fee_usd": t.Fee, "pnl_usd": t.PnL})
		}
		_ = c.Out.Table(c.Name("Trades: "+short(ss.row.Name, 40)), "Simulated fills", tr)
	}
}

func strategySweep(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		StrategyID string    `json:"strategy_id"`
		NodeID     string    `json:"node_id"`
		Values     []float64 `json:"values"`
		Days       float64   `json:"days"`
		AsOf       string    `json:"as_of"`
	}](args)
	if err != nil {
		return nil, err
	}
	if len(a.Values) < 2 || len(a.Values) > 25 {
		return nil, errors.New("values must have 2-25 entries")
	}
	ss, err := loadStrategy(c, a.StrategyID)
	if err != nil {
		return nil, err
	}
	node := ss.s.NodeMap()[a.NodeID]
	if node == nil || node.Condition == nil {
		return nil, fmt.Errorf("node %s is not a CONDITION in %s; see strategy_get for node ids", a.NodeID, a.StrategyID)
	}
	bt := btArgs{Days: a.Days, AsOf: a.AsOf}
	start, end, asOf, err := bt.window()
	if err != nil {
		return nil, err
	}
	data, _, err := c.A.d.Markets.LoadBacktestData(c.Ctx, ss.s, markets.LoadOptions{Start: start, End: end, AsOf: asOf})
	if err != nil {
		return nil, err
	}
	orig := node.Condition.Threshold
	p, err := bt.params(start, end, asOf)
	if err != nil {
		return nil, err
	}
	calNotes := calibrate(c, &p, bt)
	var rows []map[string]any
	for _, v := range a.Values {
		node.Condition.Threshold = v
		if rep := strategy.Validate(ss.s); !rep.Valid {
			rows = append(rows, map[string]any{"threshold": v, "error": strings.Join(rep.Errors, "; ")})
			continue
		}
		res, err := backtest.Run(ss.s, data, p)
		if err != nil {
			rows = append(rows, map[string]any{"threshold": v, "error": err.Error()})
			continue
		}
		m := res.Metrics
		rows = append(rows, map[string]any{"threshold": v, "return_pct": m.TotalReturnPct, "max_dd_pct": m.MaxDrawdownPct, "sharpe": m.Sharpe,
			"closed_trades": m.ClosedTrades, "win_rate_pct": m.WinRatePct, "fired": m.ConditionsFired, "liquidations": m.Liquidations})
	}
	node.Condition.Threshold = orig
	sort.SliceStable(rows, func(i, j int) bool { return toF(rows[i]["threshold"]) < toF(rows[j]["threshold"]) })
	_ = c.Out.Table(c.Name(fmt.Sprintf("Sweep %s on %s", a.NodeID, short(ss.row.Name, 30))), "Threshold sweep", rows)
	var chart []map[string]any
	for _, row := range rows {
		if _, bad := row["error"]; !bad {
			chart = append(chart, map[string]any{"threshold": fmt.Sprint(row["threshold"]), "return_pct": row["return_pct"], "max_dd_pct": row["max_dd_pct"]})
		}
	}
	if len(chart) > 1 {
		_ = c.Out.Chart(c.Name("Sweep returns: "+a.NodeID), "Return and drawdown by threshold", chart,
			protocol.ChartParams{ChartType: "bar", XKey: "threshold", YKey: []string{"return_pct", "max_dd_pct"}})
	}
	return map[string]any{"node": a.NodeID, "original_threshold": orig, "window": []string{start.Format(time.RFC3339), end.Format(time.RFC3339)}, "results": rows,
		"costs": calNotes, "note": "In-sample results; beware overfitting. To adopt a level, recreate the strategy with strategy_create (replace_id)."}, nil
}

func toF(v any) float64 {
	f, _ := v.(float64)
	return f
}

func strategyGet(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		StrategyID   string `json:"strategy_id"`
		IncludeGraph *bool  `json:"include_graph"`
	}](args)
	if err != nil {
		return nil, err
	}
	if a.StrategyID == "" {
		rows, err := c.A.d.Store.ListStrategies(c.Ctx, 30)
		if err != nil {
			return nil, err
		}
		var out []map[string]any
		for _, r := range rows {
			out = append(out, map[string]any{"id": r.ID, "name": r.Name, "updated": r.UpdatedAt.Format("2006-01-02 15:04"), "miramarket_id": r.MiramarketID,
				"summary": short(r.Summary, 300)})
		}
		if len(out) > 0 {
			_ = c.Out.Table(c.Name("Saved strategies"), "Local strategy drafts", out)
		}
		return map[string]any{"strategies": out}, nil
	}
	ss, err := loadStrategy(c, a.StrategyID)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"id": ss.row.ID, "name": ss.row.Name, "flow": strategy.Describe(ss.s, ss.labels), "nodes": nodeIndex(ss.s),
		"validation": ss.row.Validation, "miramarket_id": ss.row.MiramarketID, "miramarket_status": ss.row.MiramarketStatus,
		// A Mermaid flowchart of the same document: an either/or group and an
		// AND look alike in JSON, and the owner wants to see the shape.
		"diagram": ss.s.Mermaid()}
	if a.IncludeGraph == nil || *a.IncludeGraph {
		out["graph"] = ss.row.Graph
	}
	if len(ss.row.Spec) > 0 {
		out["spec"] = ss.row.Spec
	}
	if bts, err := c.A.d.Store.ListBacktests(c.Ctx, ss.row.ID, 5); err == nil {
		var list []map[string]any
		for _, b := range bts {
			list = append(list, map[string]any{"id": b.ID, "at": b.CreatedAt.Format("2006-01-02 15:04"), "metrics": b.Metrics})
		}
		out["recent_backtests"] = list
	}
	return out, nil
}

// calibrate sets backtest fees and slippage per venue to what the account's
// live fills paid (fee rate from ≥1 leg, median slippage from ≥3 fills),
// unless the caller overrode them or turned calibration off.
func calibrate(c *Call, p *backtest.Params, a btArgs) []string {
	if c.A.d.Runs == nil || (a.Calibrated != nil && !*a.Calibrated) {
		return nil
	}
	if a.AsOf != "" {
		// The calibration is a snapshot of live fills up to now. Using it in a
		// backtest with a pinned decision date would leak future cost data, so
		// keep the default costs instead.
		return []string{"Calibration skipped: live fill costs are current, not pinned to as_of " + p.AsOf.UTC().Format(time.RFC3339) + "; default costs used."}
	}
	cal, err := c.A.d.Runs.Calibration(c.Ctx, c.A.d.Markets, false)
	if err != nil {
		return nil
	}
	overridden := func(m map[string]float64, venue string) bool {
		for k := range m {
			if strategy.NormalizeVenue(k) == venue {
				return true
			}
		}
		return false
	}
	var notes []string
	for venue, key := range map[string]string{strategy.VenuePolymarket: "polymarket", strategy.VenueHyperliquid: "hyperliquid", strategy.VenueBaseStocks: "base_stocks"} {
		vc := cal.Venue(key)
		if vc.FeeLegs >= 1 && !overridden(a.FeeBps, venue) {
			p.FeeBps[venue] = vc.FeeRate * 1e4
			notes = append(notes, fmt.Sprintf("%s fee %.2f%% per side, as paid on %d live leg(s).", key, vc.FeeRate*100, vc.FeeLegs))
		}
		if vc.Fills >= 3 && !overridden(a.SlippageBps, venue) {
			p.SlippageBps[venue] = math.Max(vc.MedianBps, 0)
			notes = append(notes, fmt.Sprintf("%s slippage %.0f bps: median of %d live fills against the price at intent.", key, math.Max(vc.MedianBps, 0), vc.Fills))
		}
	}
	sort.Strings(notes)
	return notes
}

// shapeNote is the one sentence a draft's shape earns.
func shapeNote(sh strategy.Shape) string {
	switch sh.Class {
	case strategy.ShapeDirectionalBracket:
		return "Plain directional bracket: one BUY with only its own exits (even with a cross-market thesis-break exit). Preflight rejects it; add a real entry gate, branches, a limit_price maker entry, or a genuinely hedging/basket leg."
	case strategy.ShapeConditionalStrategy:
		return "Conditional strategy: it waits on a real entry gate, branches, or a limit_price maker entry before buying."
	case strategy.ShapeHedgedPair:
		return "Hedged pair: opposing exposure on one market or a cross-venue pair."
	case strategy.ShapeArbBasket:
		return "Arbitrage basket: payoff-bounded legs carried to resolution."
	case strategy.ShapeDirectionalMultiRung:
		return "Directional multi-rung: same-direction legs, not a hedge. Treat it as a directional bet, not a hedged strategy."
	}
	return ""
}
