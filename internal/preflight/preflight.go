// Package preflight X-rays a strategy draft against live markets before it
// is posted: it walks each BUY's order book for the capital that BUY would
// receive (average and worst fill, slippage, unfilled size), checks spreads
// and exit depth, order minimums, market state and timing, triggers that are
// already true, missing take-profits, exits or stops, leverage and
// liquidation distance, funding, and what fees and slippage cost relative to
// the principal.
//
// Live data shows small principals lose most of their PnL to fees and
// minimums; this catches that (and the other footguns) before posting.
package preflight

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/backtest"
	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/strategy"
	"github.com/Yanuk-K/miradesk/internal/venues/basestocks"
	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

const (
	OK   = "ok"
	Info = "info"
	Warn = "warn"
	Fail = "fail"
)

// Where a leg's per-side fee rate came from. Polymarket legs are "market"
// when the market's own schedule was read (a schedule of 0 is a real
// fee-free answer, not a missing one), "assumed" when it could not be, and
// "observed" when the rate came from the account's live fills. A Polymarket
// leg with no usable price has no source, because its price-dependent
// schedule cannot be applied. Perp and stock legs have no market schedule,
// so they are "observed" or "default".
const (
	feeSourceAssumed  = "assumed"
	feeSourceMarket   = "market"
	feeSourceObserved = "observed"
	feeSourceDefault  = "default"
)

const (
	// polymarketAssumedFeeRate is what a Polymarket leg is billed when the
	// market's fee schedule cannot be read. Rates observed on live markets
	// run 0.01–0.04, so this sits inside that range. Billing the platform cap
	// instead priced a guess as the worst case: an unreadable market made a
	// legitimate trade read as unprofitable, and the report never said why.
	polymarketAssumedFeeRate = 0.025
	// polymarketFeeCap is a hard ceiling on the rate used for a leg (the
	// platform cap, also backtest.PolymarketFeeRate): a schedule above it is
	// clamped, never honoured.
	polymarketFeeCap = 0.07
)

type Check struct {
	Level  string `json:"level"` // fail | warn | info | ok
	Code   string `json:"code"`
	Node   string `json:"node,omitempty"`
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
}

// Leg is one BUY action priced against the live book.
type Leg struct {
	Node        string  `json:"node"`
	Venue       string  `json:"venue"`
	Label       string  `json:"label"`
	Side        string  `json:"side"` // outcome (Yes/No/…) or LONG/SHORT
	CapitalUSD  float64 `json:"capital_usd"`
	NotionalUSD float64 `json:"notional_usd"` // capital × leverage
	Mid         float64 `json:"mid"`
	SpreadBps   float64 `json:"spread_bps"`
	AvgFill     float64 `json:"avg_fill,omitempty"`
	WorstFill   float64 `json:"worst_fill,omitempty"`
	SlippageBps float64 `json:"slippage_bps"`
	UnfilledUSD float64 `json:"unfilled_usd,omitempty"`
	ExitSlipBps float64 `json:"exit_slippage_bps,omitempty"` // selling the position into today's bids
	Shares      float64 `json:"shares,omitempty"`
	FeeUSD      float64 `json:"est_round_trip_fees_usd"`
	FeeSource   string  `json:"fee_source,omitempty"` // assumed | market | observed | default
	Leverage    float64 `json:"leverage,omitempty"`
	LiqDistPct  float64 `json:"liquidation_distance_pct,omitempty"`
	FundingAPR  float64 `json:"funding_apr_pct,omitempty"`
	EndDate     string  `json:"end_date,omitempty"`
	Exits       string  `json:"exits"` // e.g. "take-profit, stop", "none (held to resolution)"
	// StopLevel is the threshold of the nearest downside exit on this leg's
	// own market, when one exists.
	StopLevel float64 `json:"stop_level,omitempty"`
}

type Report struct {
	Name         string   `json:"name"`
	PrincipalUSD float64  `json:"principal_usd"`
	Verdict      string   `json:"verdict"` // ok | warn | fail
	Summary      string   `json:"summary"`
	CostUSD      float64  `json:"est_cost_usd"` // round-trip fees + entry/exit slippage
	CostPct      float64  `json:"est_cost_pct_of_principal"`
	Legs         []Leg    `json:"legs"`
	Checks       []Check  `json:"checks"`
	FeeRates     []string `json:"fee_rates"`
	At           string   `json:"at"`
}

// FeeFunc returns the observed fee per side for a venue ("polymarket",
// "hyperliquid", "base_stocks") and how many legs it is based on.
type FeeFunc func(ctx context.Context, venue string) (rate float64, n int)

type Inputs struct {
	Markets *markets.Hub
	Fees    FeeFunc // optional
	Now     time.Time
	// EnforceShape makes a single-leg bet a blocking failure: one BUY at the
	// market with only same-market TP/stop/time exits is a plain directional
	// bracket, and an already-true root entry gate fires immediately instead of
	// waiting for a condition. A genuine conditional single leg (entry gate,
	// GATE join, branches, or limit_price maker entry) passes. The agent-facing
	// preflight sets it; library callers and unit tests keep the old verdict
	// unless they ask.
	EnforceShape bool
}

// prices gathered once per report.
type live struct {
	pmMarkets map[string]*polymarket.Market // by gamma id
	pmBooks   map[string]*polymarket.Book   // by token
	pmReview  map[string]*polymarket.Review // by gamma id, markets under UMA review
	hlPerps   map[string]hyperliquid.Perp   // by lower-case coin
	hlBooks   map[string]*hyperliquid.Book
	hlAtCap   map[string]bool             // lower-case coins at their open-interest cap
	stocks    map[string]basestocks.Quote // by lower-case address
	errs      []string
}

func venueKey(v string) string {
	switch v {
	case strategy.VenueHyperliquid:
		return "hyperliquid"
	case strategy.VenueBaseStocks:
		return "base_stocks"
	}
	return "polymarket"
}

func Run(ctx context.Context, s *strategy.Strategy, name string, labels map[string]string, in Inputs) *Report {
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	rep := &Report{Name: name, PrincipalUSD: s.PrincipalUSD, Legs: []Leg{}, Checks: []Check{}, At: now.UTC().Format("2006-01-02 15:04 UTC")}
	add := func(level, code, node, title, detail string) {
		rep.Checks = append(rep.Checks, Check{Level: level, Code: code, Node: node, Title: title, Detail: detail})
	}
	nodes := s.NodeMap()
	lv := gather(ctx, s, in.Markets)
	for _, e := range lv.errs {
		add(Info, "data", "", "Some live data was unavailable", e)
	}

	// Fee per side by venue: observed on the account's live fills when
	// available, else the backtest defaults. Polymarket is price-dependent
	// (rate × p(1−p) per share, i.e. rate × (1 − p) of the spend), so its
	// effective rate is computed per leg from the leg's own price and the
	// market's own schedule below.
	def := backtest.DefaultParams()
	feeRate := map[string]float64{}
	feeFrom := map[string]string{}
	for _, v := range []string{strategy.VenuePolymarket, strategy.VenueHyperliquid, strategy.VenueBaseStocks} {
		r := def.FeeBps[v] / 1e4
		src, observed := feeSourceDefault, 0
		if in.Fees != nil {
			if obs, n := in.Fees(ctx, venueKey(v)); n > 0 {
				r, src, observed = obs, feeSourceObserved, n
			}
		}
		feeRate[v], feeFrom[v] = r, src
		switch {
		case v == strategy.VenuePolymarket && def.PolymarketFeeRate > 0 && src == feeSourceDefault:
			// Polymarket's own schedule at the leg's price, plus Miramarket's
			// builder fee — but from the market's rate, not the platform cap:
			// most markets are fee-free and charging 7% to them blocks good
			// trades. A schedule that could not be read is assumed at a rate
			// inside the observed range, never above the cap.
			rep.FeeRates = append(rep.FeeRates, fmt.Sprintf(
				"%s fee_source=market: the market's own rate; fee_source=assumed: %.2f%% × p(1−p) per share when no schedule could be read (%.2f%% of spend at p=0.50, %.2f%% at p=0.90); either way capped at %.0f%%, plus %.2f%% builder, per leg",
				venueKey(v), polymarketAssumedFeeRate*100, polymarketAssumedFeeRate*0.5*100, polymarketAssumedFeeRate*0.1*100, polymarketFeeCap*100, backtest.PolymarketBuilderFeeRate*100))
		case observed > 0:
			rep.FeeRates = append(rep.FeeRates, fmt.Sprintf("%s %.2f%% per side (fee_source=observed, %d live legs)", venueKey(v), r*100, observed))
		default:
			rep.FeeRates = append(rep.FeeRates, fmt.Sprintf("%s %.2f%% per side (fee_source=default)", venueKey(v), r*100))
		}
	}

	label := func(venue, market string) string {
		if l := labels[venue+"|"+market]; l != "" {
			return l
		}
		return market
	}

	// Current price of a watched token, in the condition's units.
	current := func(w strategy.Watch) (float64, bool) {
		switch w.Venue {
		case strategy.VenuePolymarket:
			if b := lv.pmBooks[w.TokenID]; b != nil && b.Mid > 0 {
				return b.Mid, true
			}
			if m := lv.pmMarkets[w.MarketID]; m != nil {
				for i, t := range m.TokenIDs {
					if t == w.TokenID && i < len(m.Prices) {
						return m.Prices[i], true
					}
				}
			}
		case strategy.VenueHyperliquid:
			if p, ok := lv.hlPerps[perpKey(w.TokenID)]; ok {
				return p.MarkPx, true
			}
		case strategy.VenueBaseStocks:
			if q, ok := lv.stocks[strings.ToLower(w.TokenID)]; ok {
				if strings.Contains(strings.ToLower(q.PriceSource), "oracle") && q.OraclePrice > 0 {
					return q.OraclePrice, true
				}
				return q.TokenPrice, true
			}
		}
		return 0, false
	}

	// Conditions armed as soon as the strategy starts.
	armedAtStart := map[string]bool{}
	if root := nodes[s.RootNodeID]; root != nil {
		if root.Type == "CONDITION" {
			armedAtStart[root.NodeID] = true
		} else {
			for _, c := range s.Next(root.NodeID) {
				armedAtStart[c] = true
			}
		}
	}
	// Entry gates directly at the root: the root condition itself, or the
	// conditions of either/or branches racing under a root HOLD. A root GATE is
	// evaluated as a whole below.
	directEntryGate := map[string]bool{}
	var gateRoot *strategy.Node
	for _, rid := range s.Roots() {
		root := nodes[rid]
		if root == nil {
			continue
		}
		switch {
		case root.Type == "CONDITION":
			// The compiler's synthetic "start immediately" condition (a cross
			// above ~0) is not a real gate and must not be failed for already
			// being true.
			if root.Condition != nil && !startsAtOnce(root.Condition) {
				directEntryGate[root.NodeID] = true
			}
		case root.Type == strategy.NodeGate:
			gateRoot = root
		case root.Type == "ACTION" && root.Action != nil && strings.EqualFold(root.Action.ActionType, strategy.ActHold):
			for _, cid := range s.Next(root.NodeID) {
				if c := nodes[cid]; c != nil && c.Type == "CONDITION" {
					directEntryGate[cid] = true
				}
			}
		}
	}

	// Market end per Polymarket market id.
	endOf := func(marketID string) (time.Time, bool) {
		m := lv.pmMarkets[marketID]
		if m == nil || m.EndDate == "" {
			return time.Time{}, false
		}
		for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05Z", "2006-01-02"} {
			if t, err := time.Parse(layout, m.EndDate); err == nil {
				return t, true
			}
		}
		return time.Time{}, false
	}

	// ---- conditions: already true, timing ----
	for _, n := range s.Nodes {
		c := n.Condition
		if n.Type != "CONDITION" || c == nil {
			continue
		}
		conds := append([]strategy.Condition{*c}, c.Conjuncts...)
		for _, cc := range conds {
			switch cc.Signal {
			case strategy.SigProbability, strategy.SigPriceUSD:
				cur, ok := current(cc.Watch)
				if !ok {
					continue
				}
				above := cc.Trigger == "CROSS_ABOVE"
				if (above && cur > cc.Threshold) || (!above && cur < cc.Threshold) {
					op := "above"
					if !above {
						op = "below"
					}
					what := fmt.Sprintf("%s is %s now (%.4g vs threshold %.4g).", label(cc.Watch.Venue, cc.Watch.MarketID), op, cur, cc.Threshold)
					if armedAtStart[n.NodeID] {
						if in.EnforceShape && directEntryGate[n.NodeID] {
							add(Fail, "already_true", n.NodeID, "Root entry gate is already true: it fires the moment the strategy starts",
								what+" A root entry gate that already holds is not a conditional entry, so pre-flight refuses it.")
						} else {
							add(Warn, "already_true", n.NodeID, "Trigger is already true: it fires the moment the strategy starts", what+" CROSS_* conditions fire immediately when they arm already true.")
						}
					} else {
						add(Info, "already_true_later", n.NodeID, "Trigger would already be true if it armed now", what)
					}
				}
			case strategy.SigTime:
				if cc.Timing == nil {
					continue
				}
				switch cc.Timing.Mode {
				case "ABSOLUTE_TIME":
					at, err := time.Parse(time.RFC3339, cc.Timing.AbsoluteTimeISO)
					if err != nil {
						continue
					}
					if at.Before(now) {
						add(Warn, "time_past", n.NodeID, "Time condition is in the past", fmt.Sprintf("%s has passed; it fires as soon as it arms.", at.UTC().Format("2006-01-02 15:04 UTC")))
					}
				case "BEFORE_CLOSE":
					if end, ok := endOf(cc.Watch.MarketID); ok {
						fire := end.Add(-time.Duration(cc.Timing.SecondsBeforeClose) * time.Second)
						if fire.Before(now) {
							add(Warn, "time_past", n.NodeID, "Already inside the before-close window", fmt.Sprintf("The market ends %s; %s before that has already passed, so it fires as soon as it arms.",
								end.UTC().Format("2006-01-02 15:04"), time.Duration(cc.Timing.SecondsBeforeClose)*time.Second))
						}
					}
				}
			}
		}
	}
	if in.EnforceShape && gateRoot != nil && gateRoot.Gate != nil {
		if truth, known := gateHolds(gateRoot.Gate, nodes, current); known && truth {
			add(Fail, "already_true", gateRoot.NodeID, "Root entry gate is already true: it fires the moment the strategy starts",
				"Every input to this GATE holds at today's quotes, so the joined entry fires immediately instead of waiting for a condition to change.")
		}
	}

	// Conditions watching a market under resolution review: its end-date
	// clock and price no longer behave like an open market's.
	warned := map[string]bool{}
	for _, n := range s.Nodes {
		c := n.Condition
		if n.Type != "CONDITION" || c == nil {
			continue
		}
		for _, cc := range append([]strategy.Condition{*c}, c.Conjuncts...) {
			v := lv.pmReview[cc.Watch.MarketID]
			if cc.Watch.Venue != strategy.VenuePolymarket || v == nil || warned[n.NodeID+cc.Watch.MarketID] {
				continue
			}
			warned[n.NodeID+cc.Watch.MarketID] = true
			what := "watches a market under resolution review"
			if cc.Signal == strategy.SigResolution || (cc.Timing != nil && cc.Timing.Mode == "BEFORE_CLOSE") {
				what = "times itself off a market that is already being resolved"
			}
			add(Warn, "uma_watch", n.NodeID, "Trigger "+what, label(cc.Watch.Venue, cc.Watch.MarketID)+": "+v.Summary)
		}
	}

	// ---- BUY legs ----
	capital := map[string]float64{}
	for _, f := range strategy.EstimateCapital(s) {
		capital[f.NodeID] += f.CapitalUSD
	}
	byMarket := map[string]float64{}
	entryCapital := 0.0
	assumedFees := map[string]string{} // market id -> label, for markets billed the assumed rate
	// Basket legs are bought together as one SPLIT_100 hedge (sum-to-one,
	// ladders, logicals, basis). Closing one leg early unhedges the trade and
	// pays an exit spread that eats its 1–3% edge, so the compiler marks those
	// legs hold_to_resolution; in the graph that shows up as a BUY with no
	// take-profit of its own in a group of simultaneous BUYs.
	basketLegs := map[string]bool{}
	for _, g := range s.DecisionGroups {
		if g.Mode != "SPLIT_100" || len(g.ActionNodeIDs) < 2 {
			continue
		}
		// Every action in the split must be a Polymarket BUY: a group with a
		// HOLD/exit action is a ladder, not a basket, and a perp split is
		// still directional.
		allBuys := true
		for _, aid := range g.ActionNodeIDs {
			an := nodes[aid]
			if an == nil || an.Action == nil || an.Action.ActionType != strategy.ActBuy ||
				an.Action.Target.Venue != strategy.VenuePolymarket {
				allBuys = false
				break
			}
		}
		if allBuys {
			for _, aid := range g.ActionNodeIDs {
				basketLegs[aid] = true
			}
		}
	}
	for _, n := range s.Nodes {
		a := n.Action
		if n.Type != "ACTION" || a == nil || a.ActionType != strategy.ActBuy || a.Target.Market == nil {
			continue
		}
		m := a.Target.Market
		leg := Leg{Node: n.NodeID, Venue: venueKey(a.Target.Venue), Label: label(a.Target.Venue, m.MarketID), Side: m.OutcomeToken,
			CapitalUSD: round(capital[n.NodeID], 2)}
		lev := 1.0
		if a.Target.Venue == strategy.VenueHyperliquid {
			lev = float64(max(a.Target.Leverage, 1))
			leg.Leverage = lev
		}
		leg.NotionalUSD = round(leg.CapitalUSD*lev, 2)
		byMarket[leg.Label] += leg.CapitalUSD
		entryCapital += leg.CapitalUSD
		fee := feeRate[a.Target.Venue]
		// A leg with no downstream condition is held to resolution: the payout
		// is a redemption, not a sale, so it pays no exit spread and no exit fee.
		willExit := hasAnyExit(s, nodes, n.NodeID)
		short := strings.EqualFold(m.OutcomeToken, "SHORT")

		switch a.Target.Venue {
		case strategy.VenuePolymarket:
			pm := lv.pmMarkets[m.MarketID]
			if pm != nil {
				leg.EndDate = pm.EndDate
				switch {
				case pm.Closed:
					add(Fail, "market_closed", n.NodeID, "Market is closed", leg.Label+" no longer trades; the BUY would fail.")
				case !pm.Active:
					add(Warn, "market_inactive", n.NodeID, "Market is not active", leg.Label)
				}
				umaLegChecks(add, n.NodeID, leg.Label, pm, lv.pmReview[m.MarketID], m.TokenID)
				if end, ok := endOf(m.MarketID); ok {
					switch left := end.Sub(now); {
					case left < 0:
						add(Warn, "past_end", n.NodeID, "Market end date has passed", fmt.Sprintf("%s was due to end %s; it may resolve any moment.", leg.Label, end.UTC().Format("2006-01-02")))
					case left < 24*time.Hour:
						add(Info, "ends_soon", n.NodeID, "Market ends within a day", fmt.Sprintf("%s ends in %s.", leg.Label, left.Round(time.Minute)))
					}
				}
			}
			b := lv.pmBooks[m.TokenID]
			if b == nil || len(b.Asks) == 0 {
				add(Warn, "no_book", n.NodeID, "No asks in the order book", leg.Label+": nothing to buy from right now.")
				break
			}
			leg.Mid = b.Mid
			if b.Mid > 0 {
				leg.SpreadBps = round(b.Spread/b.Mid*1e4, 0)
				if b.Spread >= 0.03 {
					add(Warn, "spread", n.NodeID, fmt.Sprintf("Wide spread: %.1f pts", b.Spread*100), fmt.Sprintf("%s bid %.3f / ask %.3f. Crossing it costs %.1f%% on entry and again on exit.",
						leg.Label, b.BestBid, b.BestAsk, b.Spread/b.Mid*50))
				}
			}
			spend := leg.CapitalUSD * (1 - fee)
			w := walkUSD(levels(b.Asks), spend)
			// A stop inside the spread's own noise band will sell the
			// bottom. This is a warning, never a rejection: holding to
			// resolution is a legitimate choice.
			if lvl, ok := stopLevel(s, nodes, n.NodeID, m.TokenID, short); ok {
				leg.StopLevel = lvl
				tightStopChecks(add, &leg, n.NodeID, b.Spread, b.Mid, lvl, short)
			}
			fillChecks(add, &leg, w, b.Mid, n.NodeID)
			if w.Avg > 0 {
				leg.Shares = round(w.Qty, 4)
				// Exit: selling these shares into today's bids — only if the
				// strategy ever sells them.
				if willExit {
					x := walkQty(levels(b.Bids), w.Qty)
					if b.Mid > 0 && x.Qty > 0 {
						leg.ExitSlipBps = round((b.Mid-x.Avg)/b.Mid*1e4, 0)
					}
					if x.Unfilled > 0 {
						add(Warn, "exit_depth", n.NodeID, "Thin exit liquidity", fmt.Sprintf("Today's bids absorb only %.1f of the %.1f shares; an early exit would have to wait or walk the price down.", x.Qty, w.Qty))
					}
				}
			}
			px := w.Avg
			if px == 0 {
				px = m.CurrentPrice
			}
			switch {
			case leg.CapitalUSD < 1:
				add(Fail, "minimum", n.NodeID, "Below Polymarket's $1 minimum", fmt.Sprintf("This BUY gets ~$%.2f; the runtime skips buys under $1.", leg.CapitalUSD))
			case px > 0 && spend/px < 5:
				add(Fail, "minimum", n.NodeID, "Below Polymarket's 5-share minimum", fmt.Sprintf("~$%.2f at %.3f buys %.1f shares; the minimum is 5.", leg.CapitalUSD, px, spend/px))
			}
		case strategy.VenueHyperliquid:
			coin := strings.TrimPrefix(m.TokenID, "hl:")
			p, ok := lv.hlPerps[perpKey(coin)]
			if !ok {
				add(Fail, "unknown_perp", n.NodeID, "Perp not found", coin+" is not listed on Hyperliquid's main dex or on a USDC-margined HIP-3 dex.")
				break
			}
			coin = p.Coin
			fee *= p.FeeScale()
			leg.FundingAPR = round(p.FundingAPR, 1)
			hip3Checks(add, n.NodeID, p, lv.hlAtCap[strings.ToLower(p.Coin)], now)
			if p.MaxLeverage > 0 && lev > float64(p.MaxLeverage) {
				add(Fail, "leverage", n.NodeID, "Leverage above the coin's maximum", fmt.Sprintf("%s allows %dx; this asks for %.0fx.", coin, p.MaxLeverage, lev))
			}
			// Distance to liquidation at entry: equity hits maintenance margin
			// (half the initial margin at max leverage) after a 1/lev − mmr move.
			mmr := 0.5 / float64(max(p.MaxLeverage, 1))
			leg.LiqDistPct = round((1/lev-mmr)*100, 1)
			switch {
			case leg.LiqDistPct < 5:
				add(Warn, "liquidation", n.NodeID, fmt.Sprintf("Liquidation only %.1f%% away", leg.LiqDistPct), fmt.Sprintf("At %.0fx a %.1f%% adverse move liquidates the position. %s moves that much in a day often.", lev, leg.LiqDistPct, coin))
			case leg.LiqDistPct < 12:
				add(Info, "liquidation", n.NodeID, fmt.Sprintf("Liquidation %.1f%% away", leg.LiqDistPct), fmt.Sprintf("At %.0fx.", lev))
			}
			adverse := p.FundingAPR
			if short {
				adverse = -adverse
			}
			if adverse > 20 {
				add(Warn, "funding", n.NodeID, fmt.Sprintf("Paying %.0f%% APR funding", adverse), fmt.Sprintf("At today's rate this side pays ~$%.3f per day on $%.0f notional.", leg.NotionalUSD*adverse/100/365, leg.NotionalUSD))
			}
			b := lv.hlBooks[strings.ToLower(coin)]
			if b == nil {
				minimumCheck(add, n.NodeID, p, p.MidPx, leg.CapitalUSD, lev)
				break
			}
			leg.Mid, leg.SpreadBps = b.Mid, round(b.SpreadBps, 1)
			if b.SpreadBps > 10 {
				add(Warn, "spread", n.NodeID, fmt.Sprintf("Wide spread: %.0f bps", b.SpreadBps), coin+" is thinly quoted right now.")
			}
			side := hlLevels(b.Asks)
			if short {
				side = hlLevels(b.Bids)
			}
			w := walkUSD(side, leg.NotionalUSD)
			fillChecks(add, &leg, w, b.Mid, n.NodeID)
			if short && b.Mid > 0 && w.Avg > 0 {
				leg.SlippageBps = round((b.Mid-w.Avg)/b.Mid*1e4, 1)
			}
			minimumCheck(add, n.NodeID, p, b.Mid, leg.CapitalUSD, lev)
		case strategy.VenueBaseStocks:
			q, ok := lv.stocks[strings.ToLower(m.TokenID)]
			if !ok {
				add(Warn, "unknown_stock", n.NodeID, "No live quote for this stock token", leg.Label)
				break
			}
			leg.Mid = q.TokenPrice
			if !q.Tradable {
				add(Fail, "not_tradable", n.NodeID, "Stock token not tradable right now", leg.Label)
			}
			if math.Abs(q.PoolPremiumBps) > 100 {
				add(Warn, "premium", n.NodeID, fmt.Sprintf("Pool trades %+.0f bps vs the oracle", q.PoolPremiumBps), "The on-chain pool is away from the underlying; entry and exit pay that gap.")
			}
			leg.SlippageBps = def.SlippageBps[strategy.VenueBaseStocks]
		}
		// A leg with no exit is held to resolution: the payout is a redemption,
		// not a taker fill, so it pays one fee side and no exit spread.
		sides := 2.0
		if !willExit {
			sides = 1
			leg.ExitSlipBps = 0
		}
		leg.FeeSource = feeFrom[a.Target.Venue]
		switch {
		case a.Target.Venue == strategy.VenuePolymarket && def.PolymarketFeeRate > 0 && fee == 0 && leg.Mid > 0 && leg.Mid < 1:
			// The market's own schedule at this price, plus Miramarket's
			// builder fee; the assumed rate applies only when the schedule
			// could not be read, and the leg says so.
			polymarketFee(&leg, lv.pmMarkets[m.MarketID], sides)
			if leg.FeeSource == feeSourceAssumed {
				assumedFees[m.MarketID] = leg.Label
			}
		case a.Target.Venue == strategy.VenuePolymarket && fee == 0:
			// No price to apply Polymarket's price-dependent schedule to, so
			// nothing was priced and the 0 fee is not a market answer.
			leg.FeeSource = ""
			leg.FeeUSD = 0
		default:
			leg.FeeUSD = round(leg.NotionalUSD*fee*sides, 4)
		}
		leg.Exits = describeExits(s, nodes, n.NodeID, m.TokenID, a.Target.Venue, short)
		takeProfit := hasTakeProfit(s, nodes, n.NodeID, m.TokenID, short)
		// Baskets are Polymarket arb books; a multi-perp split is still
		// directional and still needs its take-profit.
		exempt := a.Target.Venue == strategy.VenuePolymarket && basketLegs[n.NodeID]
		if !exempt && !takeProfit && a.Target.Venue == strategy.VenuePolymarket {
			// The compiler omits the default take-profit when the entry leaves
			// less than 12% of headroom to the $1 payout. Both the live mid and
			// the price the graph was compiled at can say so: using only the
			// live mid would refuse a graph the compiler itself produced when
			// the market moved across the boundary.
			for _, px := range []float64{leg.Mid, m.CurrentPrice} {
				if _, ok := strategy.DefaultROIPct(a.Target.Venue, px); !ok {
					exempt = true
					break
				}
			}
		}
		exitChecks(add, &leg, n.NodeID, a.Target.Venue, takeProfit, exempt)
		rep.Legs = append(rep.Legs, leg)
		slip := leg.NotionalUSD * (math.Max(leg.SlippageBps, 0) + math.Max(leg.ExitSlipBps, 0)) / 1e4
		rep.CostUSD += leg.FeeUSD + slip
	}

	if len(assumedFees) > 0 {
		rep.Checks = append(rep.Checks, feeAssumedCheck(assumedFees))
	}

	// ---- portfolio-level ----
	if len(rep.Legs) == 0 {
		add(Warn, "no_buys", "", "No BUY actions", "This strategy never opens a position.")
	}
	if in.EnforceShape {
		// A plain single-leg bracket (one BUY with only its own same-market
		// exits, or a cross-market thesis-break exit) is still one directional
		// bet. Conditional single legs — a real root entry gate, GATE join,
		// branches, or limit_price maker entry — pass; multi-leg shapes pass
		// under their honest labels (see strategy.ClassifyStrategy).
		if sh := strategy.ClassifyStrategy(s); sh.Class == strategy.ShapeDirectionalBracket {
			add(Fail, "shape", "", fmt.Sprintf("Shape: %s — a plain directional bracket is not a conditional strategy", sh),
				"A single BUY with only its own take-profit/stop/time exits (even with a cross-market thesis-break exit) is a limit-order "+
					"bracket. Add a real entry gate (entry conditions or a GATE join), branches, a limit_price maker entry, or a second "+
					"leg that genuinely hedges or forms a payoff-bounded basket — or do not post.")
		}
	}
	if s.PrincipalUSD > 0 {
		rep.CostPct = round(rep.CostUSD/s.PrincipalUSD*100, 2)
		detail := fmt.Sprintf("Round-trip fees plus crossing the spread and walking today's books cost ~$%.2f, %.1f%% of the $%.2f principal, before any price move.", rep.CostUSD, rep.CostPct, s.PrincipalUSD)
		switch {
		case rep.CostPct > 10:
			add(Fail, "cost", "", fmt.Sprintf("Costs eat %.0f%% of principal", rep.CostPct), detail+" Most of that is per share (fees scale with notional, and crossing a spread on a cheap contract is a large share of it), so a bigger principal does not fix it: pick a market nearer 0.5, a side with a tighter spread, or a cheaper venue, and only trade it if the edge still clears this cost.")
		case rep.CostPct > 3:
			add(Warn, "cost", "", fmt.Sprintf("Costs are %.1f%% of principal", rep.CostPct), detail)
		default:
			add(OK, "cost", "", fmt.Sprintf("Costs ~%.1f%% of principal", rep.CostPct), detail)
		}
	}
	if len(byMarket) > 1 && entryCapital > 0 {
		var top string
		var topUSD float64
		for k, v := range byMarket {
			if v > topUSD {
				top, topUSD = k, v
			}
		}
		if share := topUSD / entryCapital; share > 0.6 {
			add(Info, "concentration", "", fmt.Sprintf("%.0f%% of the capital goes to one market", share*100), top)
		}
	}
	rep.CostUSD = round(rep.CostUSD, 4)

	order := map[string]int{Fail: 0, Warn: 1, Info: 2, OK: 3}
	sort.SliceStable(rep.Checks, func(i, j int) bool { return order[rep.Checks[i].Level] < order[rep.Checks[j].Level] })
	fails, warns := 0, 0
	for _, c := range rep.Checks {
		switch c.Level {
		case Fail:
			fails++
		case Warn:
			warns++
		}
	}
	switch {
	case fails > 0:
		rep.Verdict = Fail
		rep.Summary = fmt.Sprintf("%d blocking issue(s) and %d warning(s): fix before posting.", fails, warns)
	case warns > 0:
		rep.Verdict = Warn
		rep.Summary = fmt.Sprintf("%d warning(s): review before posting.", warns)
	default:
		rep.Verdict = OK
		rep.Summary = "No issues found against today's books."
	}
	return rep
}

// ---- Polymarket fees ----

// polymarketFee sets a Polymarket leg's fee source and estimated fee: rate ×
// (p(1−p))^exponent per share at the leg's mid, as a fraction of the spend,
// plus Miramarket's builder fee, charged on `sides` sides of the notional.
// pm is the market whose schedule is used. A nil market, or one that does not
// report a schedule (FeeKnown false), means the schedule could not be read:
// the assumed rate applies and FeeSource says "assumed". A market that
// reports fee-free (FeeKnown true, rate 0) is billed the builder fee only and
// says "market". Any rate above the platform cap is clamped.
//
// The caller must have leg.Mid in (0, 1).
func polymarketFee(leg *Leg, pm *polymarket.Market, sides float64) {
	rate, exp, source := polymarketAssumedFeeRate, 1.0, feeSourceAssumed
	if pm != nil && pm.FeeKnown {
		rate, source = pm.FeeRate, feeSourceMarket
		if pm.FeeExponent > 0 {
			exp = pm.FeeExponent
		}
	}
	if rate > polymarketFeeCap {
		rate = polymarketFeeCap
	}
	if rate < 0 { // bad data must not lower the cost gate
		rate = 0
	}
	perSide := rate*math.Pow(leg.Mid*(1-leg.Mid), exp)/leg.Mid + backtest.PolymarketBuilderFeeRate
	leg.FeeSource, leg.FeeUSD = source, round(leg.NotionalUSD*perSide*sides, 4)
}

// feeAssumedCheck makes an assumed cost visible: a gate that bills a guess
// must say so, and name the markets it could not read. markets is keyed by
// market id so two legs on one market count once; the values are labels.
func feeAssumedCheck(markets map[string]string) Check {
	names, seen := make([]string, 0, len(markets)), map[string]bool{}
	for _, label := range markets {
		if !seen[label] {
			seen[label] = true
			names = append(names, label)
		}
	}
	sort.Strings(names)
	return Check{Level: Info, Code: "fee_assumed", Title: fmt.Sprintf("Fee assumed for %d market(s) with no readable schedule", len(markets)),
		Detail: fmt.Sprintf("%s: Polymarket's fee schedule could not be read, so each leg is billed the assumed %.2f%% × p(1−p) per share (capped at %.0f%%) plus the %.1f%% builder fee. The real rate may be lower — many markets are fee-free — so the cost here may be overstated; check the schedule before rejecting the trade on cost.",
			strings.Join(names, ", "), polymarketAssumedFeeRate*100, polymarketFeeCap*100, backtest.PolymarketBuilderFeeRate*100)}
}

// ---- book walking ----

type lvl struct{ px, sz float64 }

func levels(ls []polymarket.Level) []lvl {
	out := make([]lvl, len(ls))
	for i, l := range ls {
		out[i] = lvl{l.Price, l.Size}
	}
	return out
}

func hlLevels(ls []hyperliquid.BookLevel) []lvl {
	out := make([]lvl, len(ls))
	for i, l := range ls {
		out[i] = lvl{l.Px, l.Sz}
	}
	return out
}

type walk struct {
	Qty, Spent, Avg, Best, Worst, Unfilled float64 // Unfilled: USD (walkUSD) or qty (walkQty)
}

// walkUSD spends usd across levels (best first).
func walkUSD(ls []lvl, usd float64) walk {
	var w walk
	left := usd
	for _, l := range ls {
		if left <= 1e-9 {
			break
		}
		if l.px <= 0 || l.sz <= 0 {
			continue
		}
		take := math.Min(left, l.px*l.sz)
		if w.Best == 0 {
			w.Best = l.px
		}
		w.Qty += take / l.px
		w.Spent += take
		w.Worst = l.px
		left -= take
	}
	if w.Qty > 0 {
		w.Avg = w.Spent / w.Qty
	}
	w.Unfilled = math.Max(left, 0)
	return w
}

// walkQty sells qty across levels (best first).
func walkQty(ls []lvl, qty float64) walk {
	var w walk
	left := qty
	for _, l := range ls {
		if left <= 1e-9 {
			break
		}
		if l.px <= 0 || l.sz <= 0 {
			continue
		}
		take := math.Min(left, l.sz)
		if w.Best == 0 {
			w.Best = l.px
		}
		w.Qty += take
		w.Spent += take * l.px
		w.Worst = l.px
		left -= take
	}
	if w.Qty > 0 {
		w.Avg = w.Spent / w.Qty
	}
	w.Unfilled = math.Max(left, 0)
	return w
}

func fillChecks(add func(level, code, node, title, detail string), leg *Leg, w walk, mid float64, node string) {
	leg.AvgFill, leg.WorstFill = round(w.Avg, 6), round(w.Worst, 6)
	if mid > 0 && w.Avg > 0 {
		leg.SlippageBps = round((w.Avg-mid)/mid*1e4, 1)
	}
	if w.Unfilled > 0.01 {
		leg.UnfilledUSD = round(w.Unfilled, 2)
		add(Fail, "book_depth", node, "Order book too thin for this size", fmt.Sprintf("%s: the visible book fills only $%.2f of $%.2f.", leg.Label, w.Spent, w.Spent+w.Unfilled))
		return
	}
	// Crossing the spread is the spread check's job; this flags orders that
	// walk past the best level.
	if mid <= 0 || w.Best <= 0 {
		return
	}
	impact := math.Abs(w.Avg-w.Best) / mid * 1e4
	detail := fmt.Sprintf("%s: average fill %.4g vs best %.4g (mid %.4g), worst level %.4g; %.1f%% from mid in all.", leg.Label, w.Avg, w.Best, mid, w.Worst, math.Abs(leg.SlippageBps)/100)
	switch {
	case impact > 400:
		add(Fail, "slippage", node, fmt.Sprintf("Order walks the book %.1f%% past the best price", impact/100), detail)
	case impact > 100:
		add(Warn, "slippage", node, fmt.Sprintf("Order walks the book %.1f%% past the best price", impact/100), detail)
	}
}

// hasAnyExit reports whether a BUY has any downstream condition, i.e. whether
// the position will ever be sold by the strategy rather than held to
// resolution. Used to decide whether an exit-side fee is charged.
func hasAnyExit(s *strategy.Strategy, nodes map[string]*strategy.Node, buy string) bool {
	seen := map[string]bool{}
	var walk func(string, int) bool
	walk = func(a string, depth int) bool {
		if depth > 32 {
			return false
		}
		for _, cid := range s.Next(a) {
			if seen[cid] {
				continue
			}
			seen[cid] = true
			if c, ok := nodes[cid]; ok && c != nil && c.Condition != nil {
				return true
			}
			if g := s.GroupFor(cid); g != nil {
				for _, aid := range g.ActionNodeIDs {
					if walk(aid, depth+1) {
						return true
					}
				}
			}
		}
		return false
	}
	return walk(buy, 0)
}

// describeExits lists the conditions downstream of a BUY that close or cut
// it, and whether one protects the downside.
func describeExits(s *strategy.Strategy, nodes map[string]*strategy.Node, buy, token, venue string, short bool) string {
	var parts []string
	seen := map[string]bool{}
	stop := false
	var walkFrom func(action string, depth int)
	walkFrom = func(action string, depth int) {
		if depth > 32 {
			return
		}
		for _, cid := range s.Next(action) {
			if seen[cid] {
				continue
			}
			seen[cid] = true
			c := nodes[cid]
			if c == nil || c.Condition == nil {
				continue
			}
			cc := c.Condition
			kind := "exit"
			switch cc.Signal {
			case strategy.SigTime:
				kind = "time exit"
			case strategy.SigResolution:
				kind = "on resolution"
			case strategy.SigProbability, strategy.SigPriceUSD:
				up := cc.Trigger == "CROSS_ABOVE"
				switch {
				case cc.Watch.TokenID != token:
					kind = "exit on another market"
				case up != short: // favourable direction
					kind = "take-profit"
				default:
					kind = "stop"
					stop = true
				}
			case strategy.SigROI:
				// A signed percent of the position's own cost: positive takes
				// profit, negative stops out. Naming the percent matters,
				// because a bare "take-profit" hides how far away it is. An
				// ROI on another token measures nothing of this position.
				switch {
				case cc.Watch.TokenID != token:
					kind = "exit on another market"
				case cc.Trigger == "CROSS_BELOW" || cc.Threshold < 0:
					kind = fmt.Sprintf("stop %+g%%", cc.Threshold)
					stop = true
				default:
					kind = fmt.Sprintf("take-profit %+g%%", cc.Threshold)
				}
			}
			parts = append(parts, kind)
			if g := s.GroupFor(cid); g != nil {
				for _, aid := range g.ActionNodeIDs {
					walkFrom(aid, depth+1)
				}
			}
		}
	}
	walkFrom(buy, 0)
	if len(parts) == 0 {
		if venue == strategy.VenuePolymarket {
			return "none (held to resolution)"
		}
		return "none"
	}
	out := strings.Join(dedupe(parts), ", ")
	if !stop {
		out += " (no stop)"
	}
	return out
}

// stopLevel finds the nearest downside exit on a leg's own token among the
// conditions directly downstream of its BUY. For a long that is the highest
// CROSS_BELOW threshold; for a short the lowest CROSS_ABOVE. It deliberately
// does not descend into later stages: a stop raised after a partial
// take-profit applies to the remaining position, not to the initial BUY at
// today's mid.
func stopLevel(s *strategy.Strategy, nodes map[string]*strategy.Node, buy, token string, short bool) (float64, bool) {
	var level float64
	found := false
	take := func(th float64) {
		if th <= 0 {
			return
		}
		if !found || (short && th < level) || (!short && th > level) {
			level, found = th, true
		}
	}
	for _, cid := range s.Next(buy) {
		c := nodes[cid]
		if c == nil || c.Condition == nil {
			continue
		}
		cc := c.Condition
		// Only a condition whose group actually sells is a stop. A
		// CROSS_BELOW on the same token that feeds another BUY is an
		// entry ladder, not a downside exit.
		closes := false
		if g := s.GroupFor(cid); g != nil {
			for _, aid := range g.ActionNodeIDs {
				if an := nodes[aid]; an != nil && an.Action != nil &&
					(an.Action.ActionType == strategy.ActToWallet || an.Action.ActionType == strategy.ActSell) {
					closes = true
					break
				}
			}
		}
		if !closes || (cc.Signal != strategy.SigProbability && cc.Signal != strategy.SigPriceUSD) || cc.Watch.TokenID != token {
			continue
		}
		up := cc.Trigger == "CROSS_ABOVE"
		if up == short { // adverse direction for this side
			take(cc.Threshold)
		}
	}
	return level, found
}

// tightStopChecks warns when a Polymarket stop is inside the spread's noise
// band: within max(2·spread, 0.05) of mid, or on a book whose spread is at
// least 5 cents. It never fails the strategy; holding to resolution is a
// legitimate answer to a noisy book.
func tightStopChecks(add func(level, code, node, title, detail string), leg *Leg, node string, spread, mid, stop float64, short bool) {
	if mid <= 0 || stop <= 0 {
		return
	}
	if spread < 0 {
		spread = 0
	}
	dist := mid - stop
	if short {
		dist = stop - mid
	}
	if dist <= 0 {
		// A stop already on the wrong side of mid is the "already true"
		// check's problem, not a tight-stop warning.
		return
	}
	band := math.Max(2*spread, 0.05)
	if spread < 0.05 && dist > band {
		return
	}
	add(Warn, "tight_stop", node, "Stop sits inside the noise band",
		fmt.Sprintf("%s: mid %.3f, stop %.3f, spread %.3f. A stop within max(2×spread, 0.05) of mid (or any stop on a book with a 5c+ spread) is likely to fire on noise and sell the bottom; hold to resolution or place the stop outside the band.",
			leg.Label, mid, stop, spread))
}

// hasTakeProfit reports whether a BUY has a favourable exit on its own token:
// a probability/price cross in the profit direction, or a positive ROI_PCT.
// It walks the same chain describeExits does, so a take-profit under a later
// HOLD stage (after a partial close) still counts.
func hasTakeProfit(s *strategy.Strategy, nodes map[string]*strategy.Node, buy, token string, short bool) bool {
	seen := map[string]bool{}
	var walk func(action string, depth int) bool
	walk = func(action string, depth int) bool {
		if depth > 32 {
			return false
		}
		for _, cid := range s.Next(action) {
			if seen[cid] {
				continue
			}
			seen[cid] = true
			c := nodes[cid]
			if c == nil || c.Condition == nil {
				continue
			}
			g := s.GroupFor(cid)
			if g == nil {
				continue
			}
			// Only a group that actually sells takes profit. A HOLD-only
			// group carves a slice off and keeps it open, and a group with no
			// exit does not close anything at all.
			closes := false
			for _, aid := range g.ActionNodeIDs {
				an := nodes[aid]
				if an == nil || an.Action == nil {
					continue
				}
				if an.Action.ActionType == strategy.ActToWallet || an.Action.ActionType == strategy.ActSell {
					closes = true
					break
				}
			}
			if closes {
				cc := c.Condition
				switch cc.Signal {
				case strategy.SigROI:
					if cc.Watch.TokenID == token && cc.Trigger == "CROSS_ABOVE" && cc.Threshold > 0 {
						return true
					}
				case strategy.SigProbability, strategy.SigPriceUSD:
					// A taker exit on the leg's own token in the profit direction.
					if cc.Watch.TokenID == token && (cc.Trigger == "CROSS_ABOVE") != short {
						return true
					}
				}
			}
			for _, aid := range g.ActionNodeIDs {
				an := nodes[aid]
				if an == nil || an.Action == nil {
					continue
				}
				// Do not walk past a sale (the position is gone) or into a
				// nested BUY's own exits.
				switch an.Action.ActionType {
				case strategy.ActBuy, strategy.ActSell, strategy.ActToWallet:
					continue
				}
				if walk(aid, depth+1) {
					return true
				}
			}
		}
		return false
	}
	return walk(buy, 0)
}

func exitChecks(add func(level, code, node, title, detail string), leg *Leg, node, venue string, takeProfit, exempt bool) {
	// A position with no take-profit can only round-trip: the eth-1900 run
	// reached +154% MFE and gave it all back because resolution was its only
	// exit. This is a blocking check, not a warning.
	if !takeProfit && !exempt {
		add(Fail, "no_take_profit", node, "No take-profit: a winner can round-trip to a loss",
			fmt.Sprintf("%s has no exit that locks in a gain, so its best run can go all the way back before resolution or before the strategy ends. Add a take-profit (%+.0f%% ROI on perps and stocks, +25%% on Polymarket), or set hold_to_resolution for a leg that is meant to settle.", leg.Label, 20.0))
	}
	switch {
	case strings.HasPrefix(leg.Exits, "none"):
		switch venue {
		case strategy.VenuePolymarket:
			add(Info, "no_exit", node, "No exit: held to resolution", leg.Label+" pays 1 or 0 at resolution; nothing sells it earlier.")
		case strategy.VenueHyperliquid:
			add(Warn, "no_exit", node, "Perp with no exit", leg.Label+": only liquidation or the strategy ending closes it.")
		default:
			add(Warn, "no_exit", node, "Position with no exit", leg.Label+" is only sold when the strategy finishes.")
		}
	case strings.HasSuffix(leg.Exits, "(no stop)") && venue == strategy.VenueHyperliquid && leg.Leverage > 1:
		add(Warn, "no_stop", node, "Leveraged perp without a stop", fmt.Sprintf("%s at %.0fx has exits (%s) but nothing caps the loss before liquidation.", leg.Label, leg.Leverage, strings.TrimSuffix(leg.Exits, " (no stop)")))
	}
}

// umaLegChecks judges a BUY on a market someone has proposed an outcome for.
// Buying the proposed side is settlement carry; buying the other side only
// pays if a dispute overturns the proposal; a disputed market waits days.
func umaLegChecks(add func(level, code, node, title, detail string), node, label string, pm *polymarket.Market, v *polymarket.Review, token string) {
	if v == nil || pm == nil {
		return
	}
	switch v.State {
	case "disputed":
		add(Fail, "uma_disputed", node, "Resolution is disputed", label+": "+v.Summary)
	case "proposed":
		idx := -1
		for i, t := range pm.TokenIDs {
			if t == token {
				idx = i
			}
		}
		switch {
		case v.ProposedIndex < 0:
			add(Warn, "uma_proposed", node, "An outcome has been proposed", label+": "+v.Summary)
		case idx == v.ProposedIndex:
			add(Warn, "uma_carry", node, "Outcome already proposed: this is a settlement-carry trade",
				label+": "+v.Summary+" Buying the proposed side collects the gap to $1 if nobody disputes; exits and stops on this market will barely have time to fire.")
		default:
			add(Fail, "uma_against", node, fmt.Sprintf("Buying against the proposed outcome (%s)", v.Proposed),
				label+": "+v.Summary+" Unless a dispute overturns the proposal, this side settles at 0.")
		}
	}
}

// perpKey is the lookup key of a perp id or coin: "hl:xyz:NVDA" → "xyz:nvda".
func perpKey(id string) string {
	if len(id) > 3 && strings.EqualFold(id[:3], "hl:") {
		id = id[3:]
	}
	return strings.ToLower(strings.TrimSpace(id))
}

// hip3Checks covers what differs on a builder-deployed dex (and on main-dex
// coins at their open-interest cap).
func hip3Checks(add func(level, code, node, title, detail string), node string, p hyperliquid.Perp, atCap bool, now time.Time) {
	if atCap {
		add(Fail, "oi_cap", node, "Perp is at its open-interest cap", fmt.Sprintf("%s is at the cap its deployer set: orders that add open interest are rejected until it falls, so this BUY would fail.", p.Coin))
	}
	if p.Dex == "" {
		return
	}
	name := p.DexName
	if name == "" || strings.EqualFold(name, p.Dex) {
		name = p.Dex
	} else {
		name = p.Dex + " (" + name + ")"
	}
	fee := fmt.Sprintf("%.2g bps", p.TakerFeeBps)
	if p.GrowthMode {
		fee += " in growth mode"
	}
	add(Info, "hip3", node, "HIP-3 perp: isolated margin on the "+p.Dex+" dex",
		fmt.Sprintf("%s trades on the %s dex. Miramarket moves this leg's margin onto that dex before the order and back after the close; the position can't draw on other margin. Taker fee %s (%.2gx the main dex's).",
			p.Coin, name, fee, p.FeeScale()))
	if p.Category == "stocks" || p.Category == "indices" {
		if !basestocks.USMarketOpen(now) {
			add(Info, "market_closed", node, "The underlying market is closed",
				fmt.Sprintf("Outside US trading hours %s trades on its own book, so its price can gap to the underlying at the next open; a stop or take-profit may fill there.", p.Coin))
		}
	}
}

// minimumCheck applies Hyperliquid's $10 order minimum after the size is
// floored to the asset's lot (Miramarket #420: $1 at 10x on XYZ100 floors
// to $9.13 and the exchange refuses it).
func minimumCheck(add func(level, code, node, title, detail string), node string, p hyperliquid.Perp, mid, margin, lev float64) {
	notional := margin * lev
	if mid <= 0 {
		if notional < 10 {
			add(Fail, "minimum", node, "Below Hyperliquid's $10 minimum", fmt.Sprintf("Notional ~$%.2f ($%.2f margin × %.0fx).", notional, margin, lev))
		}
		return
	}
	lot := math.Pow(10, -float64(p.SzDecimals))
	size := math.Floor(notional/mid/lot+1e-9) * lot
	if size*mid >= 10 {
		return
	}
	need := math.Ceil(10/mid/lot-1e-9) * lot * mid / lev
	detail := fmt.Sprintf("Notional ~$%.2f ($%.2f margin × %.0fx)", notional, margin, lev)
	if notional >= 10 {
		detail += fmt.Sprintf(" floors to %s %s ($%.2f) at the %g lot", trimF(size), p.Coin, size*mid, lot)
	}
	add(Fail, "minimum", node, "Below Hyperliquid's $10 minimum", fmt.Sprintf("%s. It needs about $%.2f of margin at %.0fx.", detail, need, lev))
}

func trimF(v float64) string {
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.6f", v), "0"), ".")
}

func dedupe(xs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// conditionHolds evaluates a probability/price condition at today's quotes.
// known is false when the quote or signal cannot be evaluated (for example a
// time/limit condition), so callers do not mistake "unknown" for "false".
func conditionHolds(c *strategy.Condition, current func(strategy.Watch) (float64, bool)) (holds, known bool) {
	if c == nil {
		return false, false
	}
	test := func(cc *strategy.Condition) (bool, bool) {
		switch cc.Signal {
		case strategy.SigProbability, strategy.SigPriceUSD:
			cur, ok := current(cc.Watch)
			if !ok {
				return false, false
			}
			above := cc.Trigger == "CROSS_ABOVE"
			return (above && cur > cc.Threshold) || (!above && cur < cc.Threshold), true
		}
		return false, false
	}
	holds, known = test(c)
	if !known {
		return false, false
	}
	for i := range c.Conjuncts {
		h, k := test(&c.Conjuncts[i])
		if !k {
			return false, false
		}
		holds = holds && h
	}
	return holds, true
}

// startsAtOnce mirrors the compiler's synthetic "start immediately" gate: a
// cross above a level the market is always over. It is not a real entry gate.
func startsAtOnce(c *strategy.Condition) bool {
	if c == nil || c.Trigger != "CROSS_ABOVE" || len(c.Conjuncts) > 0 {
		return false
	}
	return (c.Signal == strategy.SigProbability && c.Threshold <= 0.001) ||
		(c.Signal == strategy.SigPriceUSD && c.Threshold <= 0.000001)
}

// gateHolds evaluates a GATE at today's quotes. It returns known=true only
// when the gate's op can be decided from the inputs that have quotes.
func gateHolds(g *strategy.GateSpec, nodes map[string]*strategy.Node, current func(strategy.Watch) (float64, bool)) (holds, known bool) {
	if g == nil || len(g.Inputs) == 0 {
		return false, false
	}
	truth := make([]bool, len(g.Inputs))
	have := make([]bool, len(g.Inputs))
	for i, id := range g.Inputs {
		n := nodes[id]
		if n == nil || n.Type != "CONDITION" || n.Condition == nil {
			continue
		}
		truth[i], have[i] = conditionHolds(n.Condition, current)
	}
	if strings.EqualFold(g.Op, "OR") {
		allKnown := true
		for i := range truth {
			if have[i] && truth[i] {
				return true, true
			}
			if !have[i] {
				allKnown = false
			}
		}
		return false, allKnown
	}
	allKnown := true
	for i := range truth {
		if have[i] && !truth[i] {
			return false, true
		}
		if !have[i] {
			allKnown = false
		}
	}
	return allKnown, allKnown
}

// gather loads every market, book and quote the strategy touches, in
// parallel.
func gather(ctx context.Context, s *strategy.Strategy, h *markets.Hub) *live {
	lv := &live{pmMarkets: map[string]*polymarket.Market{}, pmBooks: map[string]*polymarket.Book{}, pmReview: map[string]*polymarket.Review{}, hlPerps: map[string]hyperliquid.Perp{},
		hlBooks: map[string]*hyperliquid.Book{}, hlAtCap: map[string]bool{}, stocks: map[string]basestocks.Quote{}}
	pmIDs, pmTokens, coins := map[string]bool{}, map[string]bool{}, map[string]bool{}
	needStocks := false
	note := func(w strategy.Watch, venue string) {
		switch venue {
		case strategy.VenuePolymarket:
			if w.MarketID != "" {
				pmIDs[w.MarketID] = true
			}
			if w.TokenID != "" {
				pmTokens[w.TokenID] = true
			}
		case strategy.VenueHyperliquid:
			coins[perpKey(w.TokenID)] = true
		case strategy.VenueBaseStocks:
			needStocks = true
		}
	}
	for _, n := range s.Nodes {
		if c := n.Condition; c != nil {
			note(c.Watch, c.Watch.Venue)
			for _, cc := range c.Conjuncts {
				note(cc.Watch, cc.Watch.Venue)
			}
		}
		if a := n.Action; a != nil && a.Target.Market != nil {
			m := a.Target.Market
			note(strategy.Watch{MarketID: m.MarketID, TokenID: m.TokenID}, a.Target.Venue)
		}
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	fail := func(what string, err error) {
		mu.Lock()
		lv.errs = append(lv.errs, fmt.Sprintf("%s: %s", what, short(err.Error(), 140)))
		mu.Unlock()
	}
	if len(pmIDs) > 0 && h.PM != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var ids []string
			for id := range pmIDs {
				ids = append(ids, id)
			}
			ms, err := h.PM.MarketsByIDAny(ctx, ids)
			if err != nil {
				fail("Polymarket markets", err)
			}
			mu.Lock()
			for i := range ms {
				lv.pmMarkets[ms[i].ID] = &ms[i]
			}
			mu.Unlock()
			for i := range ms { // the oracle state of markets someone has proposed on
				if ms[i].UMAStatus == "" || ms[i].Closed {
					continue
				}
				v, err := h.PM.Review(ctx, &ms[i], time.Now())
				if err != nil {
					fail("Polymarket resolution", err)
					continue
				}
				mu.Lock()
				lv.pmReview[ms[i].ID] = v
				mu.Unlock()
			}
		}()
	}
	for tok := range pmTokens {
		if h.PM == nil {
			break
		}
		wg.Add(1)
		go func(tok string) {
			defer wg.Done()
			b, err := h.PM.Book(ctx, tok)
			if err != nil {
				fail("Polymarket book", err)
				return
			}
			mu.Lock()
			lv.pmBooks[tok] = b
			mu.Unlock()
		}(tok)
	}
	if len(coins) > 0 && h.HL != nil {
		// The universe first: books and open-interest caps need the
		// exchange's spelling and the coin's dex.
		ps, err := h.HL.Perps(ctx)
		if err != nil {
			fail("Hyperliquid perps", err)
		}
		dexes := map[string]bool{}
		for _, p := range ps {
			k := strings.ToLower(p.Coin)
			lv.hlPerps[k] = p
			if coins[k] {
				dexes[p.Dex] = true
			}
		}
		for c := range coins {
			coin := c
			if p, ok := lv.hlPerps[c]; ok {
				coin = p.Coin
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				b, err := h.HL.L2Book(ctx, coin)
				if err != nil {
					fail("Hyperliquid book "+coin, err)
					return
				}
				mu.Lock()
				lv.hlBooks[c] = b
				mu.Unlock()
			}()
		}
		for d := range dexes {
			wg.Add(1)
			go func() {
				defer wg.Done()
				capped, err := h.HL.AtOICap(ctx, d)
				if err != nil {
					fail("Hyperliquid open-interest caps", err)
					return
				}
				mu.Lock()
				for k := range capped {
					lv.hlAtCap[k] = true
				}
				mu.Unlock()
			}()
		}
	}
	if needStocks && h.BS != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			qs, err := h.BS.Quotes(ctx)
			if err != nil {
				fail("stock quotes", err)
				return
			}
			mu.Lock()
			for _, q := range qs {
				lv.stocks[strings.ToLower(q.Address)] = q
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	return lv
}

func round(v float64, p int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	m := math.Pow(10, float64(p))
	return math.Round(v*m) / m
}

func short(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}
