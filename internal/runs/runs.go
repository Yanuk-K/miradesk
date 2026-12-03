// Package runs analyses strategies that already ran on Miramarket (live or
// demo): cash-flow PnL per leg, fees, timing, failures and plain-English
// findings, plus a cached track record across every run in the account.
// Data comes from `miramarket-cli strategies show --verbose`.
package runs

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/miramarket"
	"github.com/Yanuk-K/miradesk/internal/venues/basestocks"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// Fee-source values on an Analysis, Row and Record. A run whose fills carried
// no fee is charged a modelled one, and must say so wherever its PnL is shown.
const (
	FeeSourceRecorded = "recorded"
	FeeSourceModelled = "modelled"
	FeeSourceMixed    = "mixed"
	FeeSourceNone     = "none"
)

// Mark-source values on an open leg: the run's own last mark, a current
// market quote, or no obtainable mark. An unpriced leg is never assumed flat.
const (
	MarkSourceRun    = "run"
	MarkSourceMarket = "market"
	MarkSourceNone   = "none"
)

// Market describes the instrument behind a token.
type Market struct {
	Venue    string `json:"venue"` // polymarket | hyperliquid | base_stocks
	MarketID string `json:"market_id,omitempty"`
	Label    string `json:"label"`             // "TSLAc", "Will X…? · Yes", "ETH-PERP"
	Outcome  string `json:"outcome,omitempty"` // Polymarket outcome bought
	// Resolved is the payout (1 or 0) once a Polymarket market has closed.
	Resolved *float64 `json:"resolved,omitempty"`
	URL      string   `json:"url,omitempty"`
	// Polymarket's own taker schedule for this market. FeeKnown separates
	// "fee-free" from "we never fetched the market": both have FeeRate 0, but
	// only the unknown one needs the conservative builder-only assumption.
	FeeRate     float64 `json:"fee_rate,omitempty"`
	FeeExponent float64 `json:"fee_exponent,omitempty"`
	FeeKnown    bool    `json:"fee_known,omitempty"`
}

// Labeler looks up markets for (marketID, tokenID) pairs in bulk.
type Labeler interface {
	Markets(ctx context.Context, refs []TokenRef) map[string]Market // keyed by token id
}

type TokenRef struct{ MarketID, TokenID string }

// VenueOf infers the venue from Miramarket's id conventions.
func VenueOf(marketID, tokenID string) string {
	id := tokenID
	if id == "" {
		id = marketID
	}
	switch {
	case strings.HasPrefix(id, "hl:"):
		return "hyperliquid"
	case strings.HasPrefix(strings.ToLower(id), "0x") && len(id) == 42:
		return "base_stocks"
	case id != "":
		return "polymarket"
	}
	return ""
}

func stockLabel(addr string) string {
	for _, t := range basestocks.Catalog {
		if strings.EqualFold(t.Address, addr) {
			return t.Symbol
		}
	}
	return short(addr, 12)
}

type Trade struct {
	At       string  `json:"at"`
	AtMs     int64   `json:"-"`
	Node     string  `json:"node"`
	Leg      string  `json:"leg"`
	Venue    string  `json:"venue"`
	Side     string  `json:"side"`
	Status   string  `json:"status"`
	Price    float64 `json:"price"`
	Shares   float64 `json:"shares"`
	USD      float64 `json:"usd"` // cost for buys, proceeds for sells
	FeeUSD   float64 `json:"fee_usd"`
	LatencyS float64 `json:"latency_s,omitempty"` // intent → fill
	Note     string  `json:"note,omitempty"`
	// FeeModelled is true when the fill recorded no fee and one was modelled
	// from the market's schedule; FeeAssumed marks an unknown schedule, where
	// only the builder fee could be charged.
	FeeModelled bool `json:"fee_modelled,omitempty"`
	FeeAssumed  bool `json:"fee_assumed,omitempty"`
}

type Leg struct {
	Token      string   `json:"token"`
	Venue      string   `json:"venue"`
	Label      string   `json:"label"`
	Nodes      []string `json:"nodes"`
	BoughtUSD  float64  `json:"bought_usd"`
	SoldUSD    float64  `json:"sold_usd"`
	SettledUSD float64  `json:"settled_usd"`
	FeesUSD    float64  `json:"fees_usd"` // recorded fees only
	OpenValue  float64  `json:"open_value_usd"`
	// MarkSource says where OpenValue came from: the run's own last mark
	// ("run"), a current market quote ("market"), or no mark at all ("none").
	MarkSource string `json:"mark_source"`
	// CashFlowPnLUSD is realized cash flow only (sold + settled - bought -
	// recorded fees); OpenPnLUSD is the mark-to-market part on the shares
	// still held, and OpenCostUSD is their cost basis. PnLUSD is the sum of
	// the two, so a pending/open buy is never mistaken for a realized loss.
	CashFlowPnLUSD float64  `json:"cash_flow_pnl_usd"`
	OpenPnLUSD     float64  `json:"open_pnl_usd,omitempty"`
	OpenCostUSD    float64  `json:"open_cost_usd,omitempty"`
	PnLUSD         float64  `json:"pnl_usd"` // gross of modelled fees
	ReturnPct      float64  `json:"return_pct"`
	EntryPrice     float64  `json:"avg_entry"`
	ExitPrice      float64  `json:"avg_exit,omitempty"`
	MovePct        float64  `json:"price_move_pct,omitempty"`
	Shares         float64  `json:"shares_bought"`
	Exit           string   `json:"exit"` // sold | rotated (sold to fund the next leg) | auto_sell / redeem (settled when the run ended) | open | none
	HoldMinutes    float64  `json:"hold_minutes,omitempty"`
	Resolved       *float64 `json:"resolved,omitempty"`
	// EdgeAtEntry = resolution payout - entry price (Polymarket, resolved).
	EdgeAtEntry *float64 `json:"edge_at_entry,omitempty"`
	// ModelledFeesUSD is the part of the leg's cost that was estimated from
	// the market's fee schedule because the fills recorded none. PnLNetUSD
	// subtracts it from the gross PnL above.
	ModelledFeesUSD float64 `json:"modelled_fees_usd,omitempty"`
	PnLNetUSD       float64 `json:"pnl_net_usd"`
	firstAt         int64
	lastAt          int64
	soldShares      float64
	soldValue       float64 // Σ fill price × shares sold
	entryValue      float64 // Σ fill price × shares bought
	entryShares     float64
	// unknownShares: a buy's share count is missing, so prices per share
	// can't be derived.
	unknownShares bool
	feeRate       float64
	feeExp        float64
	feeKnown      bool
}

type Failure struct {
	Node     string `json:"node"`
	Category string `json:"category"`
	Message  string `json:"message"`
}

type Analysis struct {
	StrategyID       string   `json:"strategy_id"`
	Name             string   `json:"name"`
	Mode             string   `json:"mode"` // live | demo
	RunID            string   `json:"run_id"`
	RunStatus        string   `json:"run_status"`
	RunCount         int      `json:"run_count"`
	Source           string   `json:"source"`
	SettlementPolicy string   `json:"settlement_policy,omitempty"`
	StartedAt        string   `json:"started_at,omitempty"`
	EndedAt          string   `json:"ended_at,omitempty"`
	DurationMin      float64  `json:"duration_min"`
	PrincipalUSD     float64  `json:"principal_usd"`
	RealizedPnLUSD   *float64 `json:"realized_pnl_usd"` // Miramarket's figure
	CashFlowPnLUSD   float64  `json:"cash_flow_pnl_usd"`
	OpenValueUSD     float64  `json:"open_value_usd"`
	PnLUSD           float64  `json:"pnl_usd"` // realized (Miramarket's when given) + open value at last mark
	// SettledPnLUSD is realized P&L only: open legs' cost stays with the
	// position instead of being counted as a loss.
	SettledPnLUSD    float64  `json:"settled_pnl_usd"`
	ReturnPct        float64  `json:"return_pct"`
	FeesUSD          float64  `json:"fees_usd"` // recorded + modelled
	RecordedFeesUSD  float64  `json:"recorded_fees_usd"`
	ModelledFeesUSD  float64  `json:"modelled_fees_usd"`
	FeeSource        string   `json:"fee_source"` // recorded | modelled | mixed | none
	FeeAssumed       int      `json:"fee_assumed_fills,omitempty"`
	PnLNetUSD        float64  `json:"pnl_net_usd"` // PnLUSD minus modelled fees
	FeesPctPrincipal float64  `json:"fees_pct_of_principal"`
	Venues           []string `json:"venues"`
	Legs             []Leg    `json:"legs"`
	Trades           []Trade  `json:"trades"`
	Failure          *Failure `json:"failure,omitempty"`
	Findings         []string `json:"findings"`
}

func f(p *float64) float64 {
	if p == nil || math.IsNaN(*p) {
		return 0
	}
	return *p
}

func msTime(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format("2006-01-02 15:04:05")
}

func isoTime(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, s)
	return t, err == nil
}

// Refs lists the instruments a run touched, for the labeler.
func Refs(d *miramarket.StrategyDetail) []TokenRef {
	seen := map[string]bool{}
	var out []TokenRef
	add := func(m, t string) {
		if t == "" || seen[t] {
			return
		}
		seen[t] = true
		out = append(out, TokenRef{MarketID: m, TokenID: t})
	}
	for _, n := range d.NodeResults {
		add(n.MarketID, n.TokenID)
	}
	for _, t := range d.Trades {
		add("", t.TokenID)
	}
	return out
}

// Analyze turns one `show --verbose` payload into an Analysis. labels may be
// nil; venues and stock symbols are still inferred. An optional Quotes source
// prices open legs the payload left unmarked (see AnalyzeWithMarks).
func Analyze(d *miramarket.StrategyDetail, labels map[string]Market, quotes ...Quotes) *Analysis {
	var q Quotes
	if len(quotes) > 0 {
		q = quotes[0]
	}
	return AnalyzeWithMarks(context.Background(), d, labels, q)
}

// AnalyzeWithMarks is Analyze plus a current-price source for open legs whose
// run payload carries no mark (a demo fill's lastMarkPriceUsd is zero). The
// quote is the same current-market-price notion leg_stats uses for its
// closing_price; a leg with no quote is marked "none", never valued at zero
// silently.
func AnalyzeWithMarks(ctx context.Context, d *miramarket.StrategyDetail, labels map[string]Market, q Quotes, perpSides ...map[string]string) *Analysis {
	// sides says, per token, which way a perp leg was opened ("short"). A perp
	// marked as if it were long reports the opposite P&L: seven BTC shorts on
	// this book read +$14.98 where the truth was -$13.62.
	var sides map[string]string
	if len(perpSides) > 0 {
		sides = perpSides[0]
	}
	if ctx == nil {
		ctx = context.Background()
	}
	a := &Analysis{StrategyID: d.ID, Name: d.Name, RunID: d.RunID, RunStatus: d.RunStatus, RunCount: d.RunCount, Source: d.Source,
		SettlementPolicy: d.SettlementPolicy, PrincipalUSD: d.PrincipalUSD, RealizedPnLUSD: d.RealizedPnlUSD, Mode: "live",
		Legs: []Leg{}, Trades: []Trade{}, Findings: []string{}, Venues: []string{}}
	run := d.Run
	if run == nil {
		run = &miramarket.RunInfo{}
	}
	if run.IsDemo {
		a.Mode = "demo"
	}
	start, okS := isoTime(run.StartedAt)
	end, okE := isoTime(run.SettledAt)
	if !okE {
		end, okE = isoTime(run.CompletedAt)
	}
	if okS {
		a.StartedAt = start.UTC().Format("2006-01-02 15:04:05")
	}
	if okE {
		a.EndedAt = end.UTC().Format("2006-01-02 15:04:05")
	}
	if okS && okE {
		a.DurationMin = round(end.Sub(start).Minutes(), 1)
	}

	// Market metadata per token: labeler first, then id conventions.
	market := func(marketID, token string) Market {
		if m, ok := labels[token]; ok && m.Label != "" {
			return m
		}
		m := Market{Venue: VenueOf(marketID, token), MarketID: marketID}
		switch m.Venue {
		case "base_stocks":
			m.Label = stockLabel(token)
		case "hyperliquid":
			m.Label = strings.TrimPrefix(token, "hl:") + "-PERP"
		default:
			m.Label = "market " + marketID
			if marketID == "" {
				m.Label = "token " + short(token, 10)
			}
		}
		return m
	}
	nodeMarket := map[string]string{} // token -> market id
	for _, n := range d.NodeResults {
		if n.TokenID != "" && n.MarketID != "" {
			nodeMarket[n.TokenID] = n.MarketID
		}
	}

	legs := map[string]*Leg{}
	var order []string
	leg := func(token string) *Leg {
		l := legs[token]
		if l == nil {
			m := market(nodeMarket[token], token)
			l = &Leg{Token: token, Venue: m.Venue, Label: m.Label, Exit: "none", Resolved: m.Resolved,
				MarkSource: MarkSourceNone, feeRate: m.FeeRate, feeExp: m.FeeExponent, feeKnown: m.FeeKnown || m.FeeRate > 0}
			legs[token] = l
			order = append(order, token)
		}
		return l
	}
	addNode := func(l *Leg, node string) {
		node = strings.TrimSuffix(node, "__autosell")
		if !slices.Contains(l.Nodes, node) {
			l.Nodes = append(l.Nodes, node)
		}
	}

	trades := append([]miramarket.RunTrade(nil), d.Trades...)
	sort.SliceStable(trades, func(i, j int) bool { return trades[i].At < trades[j].At })
	// A buy left "pending" whose token was sold later did fill (a recovery
	// sold the shares): count the USDC it was sent with as its cost.
	soldLater := map[string]int64{}
	for _, t := range trades {
		if t.Side == "sell" && t.Status == "completed" {
			soldLater[t.TokenID] = t.At
		}
	}
	var pending, failed []miramarket.RunTrade
	assumedCost := 0
	autosold := []string{}
	recordedFeeLines, modelledFills, assumedFeeFills := 0, 0, 0
	for _, t := range trades {
		l := leg(t.TokenID)
		tr := Trade{At: msTime(t.At), AtMs: t.At, Node: t.NodeKey, Leg: l.Label, Venue: l.Venue, Side: t.Side, Status: t.Status,
			Price: round(f(t.FillPriceUSD), 6), Shares: round(t.ShareSize, 6), FeeUSD: round(f(t.FeePaidUSD), 5)}
		if t.IntentAt > 0 && t.At > t.IntentAt {
			tr.LatencyS = round(float64(t.At-t.IntentAt)/1000, 1)
		}
		if strings.HasSuffix(t.NodeKey, "__autosell") {
			tr.Note = "auto-sold to fund the next leg"
		}
		if msg := firstLine(t.Error + " " + t.FailureReason); msg != "" {
			tr.Note = strings.TrimSpace(tr.Note + " " + msg)
		}
		switch t.Status {
		case "completed", "filled", "":
		case "pending":
			if amt, ok := atomicUSD(t.IntentAmountAtomic); ok && t.Side == "buy" && soldLater[t.TokenID] > t.At {
				t.CostBasisUSD = &amt
				tr.Note = strings.TrimSpace(tr.Note + " still pending, but its shares were sold later: cost taken from the order amount")
				assumedCost++
				break
			}
			pending = append(pending, t)
			a.Trades = append(a.Trades, tr)
			continue
		default:
			failed = append(failed, t)
			a.Trades = append(a.Trades, tr)
			continue
		}
		addNode(l, t.NodeKey)
		if l.firstAt == 0 {
			l.firstAt = t.At
		}
		l.lastAt = t.At
		recorded := f(t.FeePaidUSD)
		l.FeesUSD += recorded
		if recorded != 0 {
			recordedFeeLines++
		} else if fee, wasAssumed, ok := l.fillFee(f(t.FillPriceUSD), t.ShareSize); ok {
			// The demo executor records no fee. Price it from the market's own
			// schedule, or the conservative builder-only rate when it is unknown.
			tr.FeeUSD, tr.FeeModelled, tr.FeeAssumed = round(fee, 5), true, wasAssumed
			l.ModelledFeesUSD += fee
			modelledFills++
			if wasAssumed {
				assumedFeeFills++
			}
		}
		if t.Side == "sell" {
			tr.USD = round(f(t.ProceedsUSD), 6)
			l.SoldUSD += f(t.ProceedsUSD)
			l.soldShares += t.ShareSize
			l.soldValue += f(t.FillPriceUSD) * t.ShareSize
			l.Exit = "sold"
			if strings.HasSuffix(t.NodeKey, "__autosell") {
				l.Exit = "rotated" // sold to fund the next leg
				autosold = append(autosold, l.Label)
			}
		} else {
			tr.USD = round(f(t.CostBasisUSD), 6)
			l.BoughtUSD += f(t.CostBasisUSD)
			l.Shares += t.ShareSize
			// Cost basis is margin on a leveraged perp; the fill price is the
			// real entry, so use it for marking and price-move figures.
			if t.ShareSize > 0 && f(t.FillPriceUSD) > 0 {
				l.entryValue += f(t.FillPriceUSD) * t.ShareSize
				l.entryShares += t.ShareSize
			}
			if t.ShareSize == 0 && f(t.CostBasisUSD) > 0 {
				l.unknownShares = true
			}
		}
		a.Trades = append(a.Trades, tr)
	}
	for _, s := range d.Settlement {
		l := leg(s.TokenID)
		addNode(l, s.NodeKey)
		l.SettledUSD += f(s.ProceedsUSD)
		settledFee := f(s.FeePaidUSD)
		l.FeesUSD += settledFee
		if settledFee != 0 {
			recordedFeeLines++
		}
		switch held := l.Shares - l.soldShares; {
		case l.soldShares > 0:
		case s.FillPriceUSD != nil:
			l.ExitPrice = *s.FillPriceUSD
		case s.Method == "redeem" && l.Resolved != nil:
			l.ExitPrice = *l.Resolved
		case held > 0 && s.ProceedsUSD != nil: // price before the settlement fee
			l.ExitPrice = (f(s.ProceedsUSD) + f(s.FeePaidUSD)) / held
		}
		if s.Method != "" {
			l.Exit = s.Method
		}
	}
	// Open positions: shares still held at the last mark. A run can also end
	// with positions held and no mark at all (redeem_and_hold), so the node's
	// shares — not its last mark — decide whether the leg is open; the mark is
	// only used when it exists. A demo fill records lastMarkPriceUsd = 0, so
	// fall back to a current market quote before calling the leg unpriced.
	marked := map[string]bool{}
	for key, n := range d.NodeResults {
		if f(n.Shares) <= 0 || (n.Side != "buy" && n.Side != "sell") || strings.HasSuffix(key, "__autosell") {
			continue
		}
		l := leg(n.TokenID)
		if heldShares(l) <= 0 {
			continue
		}
		if l.Exit == "none" {
			l.Exit = "open"
		}
		if marked[l.Token] || (l.Exit != "open" && l.Exit != "sold") {
			continue
		}
		if px := f(n.LastMarkPriceUSD); px > 0 {
			l.OpenValue = heldShares(l) * px
			l.MarkSource = MarkSourceRun
			marked[l.Token] = true
		}
	}
	for _, tok := range order {
		l := legs[tok]
		if l.Exit == "none" && l.Shares > 0 && heldShares(l) > 0 {
			l.Exit = "open"
		}
		held := openShares(l)
		if held <= 0 {
			continue
		}
		if !marked[tok] && q != nil {
			if px, ok := quote(ctx, q, l); ok && px > 0 {
				if l.Venue == "hyperliquid" {
					// A perp's value is its margin plus (or, short, minus) the
					// move on every coin held -- never shares x price, which is
					// notional and counts leverage as profit.
					side := strings.ToLower(sides[tok])
					// EntryPrice is only set after this pass, so read the fill
					// price the trades recorded (entryValue / entryShares).
					entry := 0.0
					if l.entryShares > 0 {
						entry = l.entryValue / l.entryShares
					} else if held > 0 {
						entry = l.entryValue / held
					}
					if side != "" && entry > 0 {
						cost := l.BoughtUSD
						if l.Shares > 0 {
							cost = l.BoughtUSD * (held / l.Shares)
						}
						move := px - entry
						if side == "short" {
							move = -move
						}
						l.OpenValue = cost + move*held
						l.MarkSource = MarkSourceMarket
						marked[tok] = true
					} else {
						// No side known: a number here would be a guess about
						// which way the position is, and has been reported as
						// profit before. Leave it unmarked.
						l.MarkSource = MarkSourceNone
					}
				} else {
					l.OpenValue = held * px
					l.MarkSource = MarkSourceMarket
					marked[tok] = true
				}
			}
		}
		if !marked[tok] {
			l.MarkSource = MarkSourceNone
		}
	}

	venues := map[string]bool{}
	for _, tok := range order {
		l := legs[tok]
		if l.BoughtUSD == 0 && l.SoldUSD == 0 && l.SettledUSD == 0 && l.OpenValue == 0 {
			continue // only failed/pending activity
		}
		if l.entryShares > 0 {
			l.EntryPrice = l.entryValue / l.entryShares
		} else if l.Shares > 0 && l.BoughtUSD > 0 && !l.unknownShares {
			l.EntryPrice = l.BoughtUSD / l.Shares
		}
		if l.soldShares > 0 {
			l.ExitPrice = l.soldValue / l.soldShares
		}
		if l.Resolved != nil && l.EntryPrice > 0 {
			e := round(*l.Resolved-l.EntryPrice, 4)
			l.EdgeAtEntry = &e
		}
		if l.EntryPrice > 0 && l.ExitPrice > 0 {
			l.MovePct = round((l.ExitPrice/l.EntryPrice-1)*100, 2)
		}
		l.CashFlowPnLUSD = l.SoldUSD + l.SettledUSD - l.BoughtUSD - l.FeesUSD
		l.OpenCostUSD = 0
		if held := openShares(l); held > 0 && l.Shares > 0 {
			// Cost basis, not notional: a perp's BoughtUSD is the margin tied up.
			l.OpenCostUSD = l.BoughtUSD * (held / l.Shares)
		}
		if l.MarkSource == MarkSourceNone && openShares(l) > 0 {
			// No mark: the open value is unknown, not zero. Keep the cost in
			// cash flow and leave the mark-to-market part unset.
			l.OpenPnLUSD = 0
		} else {
			l.OpenPnLUSD = l.OpenValue - l.OpenCostUSD
		}
		l.PnLUSD = l.CashFlowPnLUSD + l.OpenValue
		l.PnLNetUSD = l.PnLUSD - l.ModelledFeesUSD
		if l.BoughtUSD > 0 {
			if l.MarkSource == MarkSourceNone && openShares(l) > 0 {
				// There is no mark, so a return on the open position cannot be
				// computed. Zero says "unknown"; it is not a -100% loss.
				l.ReturnPct = 0
			} else {
				l.ReturnPct = round(l.PnLUSD/l.BoughtUSD*100, 2)
			}
		}
		if l.firstAt > 0 && l.lastAt > l.firstAt {
			l.HoldMinutes = round(float64(l.lastAt-l.firstAt)/60000, 1)
		}
		a.CashFlowPnLUSD += l.CashFlowPnLUSD
		a.OpenValueUSD += l.OpenValue
		a.FeesUSD += l.FeesUSD + l.ModelledFeesUSD
		a.RecordedFeesUSD += l.FeesUSD
		a.ModelledFeesUSD += l.ModelledFeesUSD
		for _, p := range []*float64{&l.BoughtUSD, &l.SoldUSD, &l.SettledUSD, &l.FeesUSD, &l.OpenValue, &l.CashFlowPnLUSD, &l.OpenCostUSD, &l.OpenPnLUSD, &l.PnLUSD, &l.ModelledFeesUSD, &l.PnLNetUSD, &l.EntryPrice, &l.ExitPrice} {
			*p = round(*p, 6)
		}
		l.Shares = round(l.Shares, 6)
		venues[l.Venue] = true
		a.Legs = append(a.Legs, *l)
	}
	for v := range venues {
		a.Venues = append(a.Venues, v)
	}
	sort.Strings(a.Venues)
	a.CashFlowPnLUSD = round(a.CashFlowPnLUSD, 6)
	a.OpenValueUSD = round(a.OpenValueUSD, 6)
	a.FeesUSD = round(a.FeesUSD, 6)
	a.RecordedFeesUSD = round(a.RecordedFeesUSD, 6)
	a.ModelledFeesUSD = round(a.ModelledFeesUSD, 6)
	// What the still-open legs cost, so their mark can be added without the
	// stake being counted as profit too.
	var openCost float64
	for i := range a.Legs {
		openCost += a.Legs[i].OpenCostUSD
	}
	a.PnLUSD = a.CashFlowPnLUSD + a.OpenValueUSD
	if d.RealizedPnlUSD != nil {
		// Realized covers only what closed; an open leg's mark therefore has to
		// arrive net of its own cost. Adding the raw open value booked a fresh
		// $10.88 position as +98% profit on an $11 stake.
		a.PnLUSD = *d.RealizedPnlUSD + (a.OpenValueUSD - openCost)
	}
	// PnL net of the fees we had to model: the recorded figure is gross of
	// them (recorded fees are already in the cash flow, modelled ones are not).
	a.FeeSource = feeSource(recordedFeeLines, modelledFills)
	a.FeeAssumed = assumedFeeFills
	// Settled P&L excludes the open legs' unrealized part. Their cost stays
	// with the position, so cash spent on a still-open leg never reads as a
	// realized loss.
	if d.RealizedPnlUSD != nil {
		a.SettledPnLUSD = round(*d.RealizedPnlUSD, 6)
	} else {
		a.SettledPnLUSD = round(a.PnLUSD-(a.OpenValueUSD-openCost), 6)
	}
	a.PnLUSD = round(a.PnLUSD, 6)
	a.PnLNetUSD = round(a.PnLUSD-a.ModelledFeesUSD, 6)
	if a.PrincipalUSD > 0 {
		a.ReturnPct = round(a.PnLUSD/a.PrincipalUSD*100, 2)
		a.FeesPctPrincipal = round(a.FeesUSD/a.PrincipalUSD*100, 2)
	}

	if run.FailedNodeKey != "" || d.RunStatus == "failed" {
		msg := cleanError(run.Error)
		for _, t := range failed {
			if m := firstLine(t.Error + " " + t.FailureReason); m != "" && msg == "" {
				msg = m
			}
		}
		a.Failure = &Failure{Node: run.FailedNodeKey, Message: msg, Category: Classify(msg)}
	}
	a.Findings = findings(a, pending, failed, autosold)
	if assumedCost > 0 {
		a.Findings = append(a.Findings, fmt.Sprintf("%d buy(s) never confirmed but their shares were sold later. Their cost is taken from the order amount, so this PnL is an estimate.", assumedCost))
	}
	return a
}

// fillFee returns the USD fee for one Polymarket fill: shares × rate ×
// p(1−p)^exponent from the market's own schedule, plus Miramarket's builder
// fee on the notional. It reuses polymarket.Market.TakerFee, the helper
// preflight and backtest price a market with. ok is false when the fill has no
// usable price/shares or is not a Polymarket fill; assumed reports that the
// schedule was unknown, so only the conservative builder rate could be charged.
func (l *Leg) fillFee(price, shares float64) (fee float64, assumed, ok bool) {
	if l.Venue != "polymarket" || price <= 0 || shares <= 0 {
		return 0, false, false
	}
	notional := price * shares
	pm := polymarket.Market{FeeRate: l.feeRate, FeeExponent: l.feeExp}
	fee = notional*pm.TakerFee(price) + notional*polymarket.BuilderFeeRate
	return fee, !l.feeKnown, true
}

// feeSource classifies how a run's fees were obtained. A run with fills but
// no recorded fee and no model (a non-Polymarket venue) says "none": there is
// no fee information, and nothing claims to have estimated one.
func feeSource(recorded, modelled int) string {
	switch {
	case modelled > 0 && recorded > 0:
		return FeeSourceMixed
	case modelled > 0:
		return FeeSourceModelled
	case recorded > 0:
		return FeeSourceRecorded
	default:
		return FeeSourceNone
	}
}

func atomicUSD(s string) (float64, bool) {
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v <= 0 {
		return 0, false
	}
	return v / 1e6, true
}

var recovered = regexp.MustCompile(`;?\s*recovered:\S+`)

// cleanError keeps the first meaningful line of a runtime error.
func cleanError(s string) string {
	s = recovered.ReplaceAllString(s, "")
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), ";"))
	s = strings.TrimPrefix(s, "Error: ")
	s = strings.TrimPrefix(s, "Uncaught Error: ")
	return firstLine(s)
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return short(strings.TrimSpace(s), 240)
}

// Classify buckets a failure message.
func Classify(msg string) string {
	m := strings.ToLower(msg)
	switch {
	case m == "":
		return "unknown"
	case containsAny(m, "region", "geoblock", "restricted", "not available in"):
		return "region"
	case containsAny(m, "minimum", "min size", "min_size", "too small", "notional"):
		return "order minimums"
	case containsAny(m, "insufficient", "balance", "not enough", "allowance", "capital"):
		return "balance / allowance"
	case containsAny(m, "privy", "transaction hash", "nonce", "gas", "revert", "rpc", "signature", "delegat", "in flight", "not mined", "has not mined", "never broadcast"):
		return "wallet / transaction"
	case containsAny(m, "liquidity", "no orders", "orderbook", "order book", "slippage", "fok", "no match"):
		return "liquidity"
	case containsAny(m, "timeout", "timed out", "rate limit", "429", "503", "502", "fetch failed", "econn"):
		return "infrastructure"
	case containsAny(m, "closed", "resolved", "not accepting", "inactive", "expired"):
		return "market closed"
	}
	return "other"
}

func containsAny(s string, subs ...string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

func findings(a *Analysis, pending, failed []miramarket.RunTrade, autosold []string) []string {
	var out []string
	usd := func(v float64) string {
		if math.Abs(v) < 1 {
			return fmt.Sprintf("$%.3f", v)
		}
		return fmt.Sprintf("$%.2f", v)
	}
	if a.Mode == "demo" {
		out = append(out, "Demo (paper) run: fills are simulated from live prices, so slippage and failures can differ live.")
	}
	if a.Failure != nil {
		s := fmt.Sprintf("The run failed (%s)", a.Failure.Category)
		if a.Failure.Message != "" {
			s += ": " + a.Failure.Message
		}
		out = append(out, s+".")
		if a.Failure.Category == "wallet / transaction" {
			out = append(out, "Wallet/transaction failures are infrastructure, not strategy logic. Check the Miramarket app for the order's real state before re-running.")
		}
	}
	if len(pending) > 0 {
		out = append(out, fmt.Sprintf("%d trade(s) never confirmed (status pending); they may or may not have been submitted.", len(pending)))
	}
	if len(failed) > 0 && a.Failure == nil {
		out = append(out, fmt.Sprintf("%d trade(s) failed during the run.", len(failed)))
	}
	net := a.PnLNetUSD
	if a.FeesUSD > 0 && a.PrincipalUSD > 0 {
		s := fmt.Sprintf("Fees were %s (%.1f%% of principal)", usd(a.FeesUSD), a.FeesPctPrincipal)
		switch {
		case net < 0 && a.FeesUSD >= -net*0.5:
			s += fmt.Sprintf(", %.0f%% of the loss: before fees the run was %s", math.Min(100, a.FeesUSD/-net*100), signed(net+a.FeesUSD))
		case net > 0:
			s += fmt.Sprintf(", %.0f%% of gross profit", a.FeesUSD/(net+a.FeesUSD)*100)
		}
		out = append(out, s+".")
		if a.FeesPctPrincipal > 3 && a.PrincipalUSD < 20 {
			out = append(out, "On a small principal, fees and per-order minimums dominate. Fewer, larger orders cut that drag.")
		}
	}
	switch a.FeeSource {
	case FeeSourceModelled:
		out = append(out, fmt.Sprintf("The fills recorded no fee, so %s was modelled from the market's schedule at the fill price; net PnL subtracts it.", usd(a.ModelledFeesUSD)))
	case FeeSourceMixed:
		out = append(out, fmt.Sprintf("Some fills recorded no fee, so %s was modelled from the market's schedule at the fill price; net PnL subtracts it.", usd(a.ModelledFeesUSD)))
	}
	if a.FeeAssumed > 0 {
		out = append(out, fmt.Sprintf("%d fill(s) were on a market with no known fee schedule; the fee is assumed to be the 0.1%% builder fee only, so the cost may be understated.", a.FeeAssumed))
	}
	if len(autosold) > 0 {
		out = append(out, fmt.Sprintf("Capital moved between legs: %s was auto-sold to fund the next leg, which adds a round trip of fees and spread.", strings.Join(dedupe(autosold), ", ")))
	}
	quick := 0
	for _, l := range a.Legs {
		if l.Exit != "open" && l.Exit != "none" && l.HoldMinutes > 0 && l.HoldMinutes < 3 {
			quick++
		}
	}
	if quick > 0 {
		out = append(out, "A position was entered and exited within minutes. If that was not intended, a trigger was probably already true when it armed (CROSS_* and threshold conditions fire immediately), or the next node fired on the first tick.")
	}
	for _, l := range a.Legs {
		switch {
		case l.EdgeAtEntry != nil:
			res := "NO"
			if *l.Resolved >= 0.5 {
				res = "YES"
			}
			out = append(out, fmt.Sprintf("%s resolved %s for this outcome: entry %.3f → payout %.0f, edge at entry %+.3f.", l.Label, res, l.EntryPrice, *l.Resolved, *l.EdgeAtEntry))
		case l.MovePct != 0 && l.Venue != "polymarket":
			out = append(out, fmt.Sprintf("%s moved %+.2f%% between entry %.4g and exit %.4g.", l.Label, l.MovePct, l.EntryPrice, l.ExitPrice))
		case l.MovePct != 0:
			out = append(out, fmt.Sprintf("%s: bought at %.3f, exited at %.3f (%+.1f pts).", l.Label, l.EntryPrice, l.ExitPrice, (l.ExitPrice-l.EntryPrice)*100))
		}
	}
	var unpriced []string
	for i := range a.Legs {
		l := &a.Legs[i]
		if l.MarkSource == MarkSourceNone && openShares(l) > 0 {
			unpriced = append(unpriced, fmt.Sprintf("%s (%.4g shares, %s cost)", l.Label, openShares(l), usd(l.OpenCostUSD)))
		}
	}
	if len(unpriced) > 0 {
		out = append(out, fmt.Sprintf("No mark is available for %s (mark_source none), so the open position's value is unknown rather than zero: no -100%% return is reported. Cash flow keeps the cost, and settled PnL excludes it.", strings.Join(unpriced, ", ")))
	}
	if a.RealizedPnLUSD != nil {
		// Cash flow counts the cost of legs that are still open; realized does
		// not. Comparing them raw made every fresh position look like an
		// accounting hole ("fills add up to -11.00"), when the money is simply
		// still in the position.
		var openCost float64
		for i := range a.Legs {
			openCost += a.Legs[i].OpenCostUSD
		}
		expected := a.CashFlowPnLUSD + openCost
		// An open leg with no mark cannot be reconciled even when the arithmetic
		// balances, because its value is unknown rather than zero.
		if math.Abs(*a.RealizedPnLUSD-expected) > 0.01+0.01*math.Abs(*a.RealizedPnLUSD) || len(unpriced) > 0 {
			missing := "the fills do not price it"
			var causes []string
			if len(pending) > 0 {
				causes = append(causes, fmt.Sprintf("%d pending trade(s) not confirmed", len(pending)))
			}
			if len(unpriced) > 0 {
				causes = append(causes, fmt.Sprintf("%d open leg(s) with no mark", len(unpriced)))
			}
			if n := unknownShareLegs(a); n > 0 {
				causes = append(causes, fmt.Sprintf("%d leg(s) whose buy recorded no share count", n))
			}
			if len(causes) > 0 {
				missing = strings.Join(causes, " and ")
			}
			out = append(out, fmt.Sprintf("Miramarket reports realized PnL %s, but fills and settlements add up to %s once the %s still held in open legs is excluded. The difference is %s.", signed(*a.RealizedPnLUSD), signed(expected), usd(openCost), missing))
		}
	}
	if a.OpenValueUSD > 0 {
		out = append(out, fmt.Sprintf("Still holding positions worth %s at the latest mark (the run's own mark, or a current market price when the run had none).", usd(a.OpenValueUSD)))
	}
	return out
}

func unknownShareLegs(a *Analysis) int {
	n := 0
	for _, l := range a.Legs {
		if l.unknownShares {
			n++
		}
	}
	return n
}

func signed(v float64) string {
	if math.Abs(v) < 1 {
		return fmt.Sprintf("%+.3f USD", v)
	}
	return fmt.Sprintf("%+.2f USD", v)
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

func round(v float64, p int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	m := math.Pow(10, float64(p))
	return math.Round(v*m) / m
}

func short(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
