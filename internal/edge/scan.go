package edge

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// Opportunity kinds. Each is a complete-set basket (or a nested pair) with a
// guaranteed payout at resolution, so its EV is arithmetic, not a forecast.
const (
	KindSumToOneYes = "sum_to_one_yes"
	KindSumToOneNo  = "sum_to_one_no"
	KindLadderPair  = "ladder_pair"
)

// ActionShadow is what the scanner records: it never auto-posts.
const ActionShadow = "shadow"

// Leg is one bought outcome in an opportunity, with the exact VWAP walk.
type Leg struct {
	MarketID      string  `json:"market_id"`
	TokenID       string  `json:"token_id"`
	Outcome       string  `json:"outcome"` // YES | NO
	Question      string  `json:"question,omitempty"`
	Ask           float64 `json:"ask"` // best ask
	VWAP          float64 `json:"vwap"`
	Qty           float64 `json:"qty"` // shares bought (= sets)
	Shares        float64 `json:"shares"`
	CostUSD       float64 `json:"cost_usd"`
	FeeUSD        float64 `json:"fee_usd"`
	MarketFeeUSD  float64 `json:"market_fee_usd,omitempty"`
	BuilderFeeUSD float64 `json:"builder_fee_usd,omitempty"`
	FeeRate       float64 `json:"fee_rate,omitempty"`
	FeeExponent   float64 `json:"fee_exponent,omitempty"`
	FeeKnown      bool    `json:"fee_known,omitempty"`
}

// Opportunity is one arithmetic edge found on a macro ladder.
type Opportunity struct {
	ID             string  `json:"id"`
	Kind           string  `json:"kind"`
	Venue          string  `json:"venue"`
	EventID        string  `json:"event_id"`
	EventTitle     string  `json:"event_title,omitempty"`
	EventSlug      string  `json:"event_slug,omitempty"`
	Legs           []Leg   `json:"legs"`
	Sets           float64 `json:"sets"`
	MinSets        float64 `json:"min_sets,omitempty"`
	FillableSets   float64 `json:"fillable_sets,omitempty"`
	PayoutPerSet   float64 `json:"payout_per_set"`
	VWAPCostUSD    float64 `json:"vwap_cost_usd"`
	TotalFeeUSD    float64 `json:"total_fee_usd"`
	CostUSD        float64 `json:"cost_usd"`   // all-in: VWAP + fees
	FeeSource      string  `json:"fee_source"` // market
	GrossPayoutUSD float64 `json:"gross_payout_usd"`
	NetEVUSD       float64 `json:"net_ev_usd"`
	NetPct         float64 `json:"net_pct"`
	DaysLeft       float64 `json:"days_left"`
	APR            float64 `json:"apr_pct"`
	MarginalCost   float64 `json:"marginal_cost_usd"`
	DepthRatio     float64 `json:"depth_ratio"`
	Action         string  `json:"action"`
}

// Rejection records an arithmetic candidate that did not qualify, with the
// action the ledger should carry (rejected_<reason>).
type Rejection struct {
	EventID    string `json:"event_id"`
	EventTitle string `json:"event_title,omitempty"`
	Kind       string `json:"kind"`
	Reason     string `json:"reason"`
	Detail     string `json:"detail,omitempty"`
	Action     string `json:"action"`
}

// ScanOptions configures the deterministic scanner thresholds.
type ScanOptions struct {
	MinNetUSD  float64 // absolute net-EV floor in USD (default 0)
	MinNetPct  float64 // net EV / all-in cost percent floor (default 1.0)
	MinAPRPct  float64 // annualized net return percent floor (default 15.0)
	UnitUSD    float64 // optional per-basket budget cap (0 = depth-capped only)
	TargetSets float64 // optional target sets (0 = solve by depth/budget)
	Now        time.Time
}

func (o ScanOptions) withDefaults() ScanOptions {
	if o.MinNetPct <= 0 {
		o.MinNetPct = 1.0
	}
	if o.MinAPRPct <= 0 {
		o.MinAPRPct = 15.0
	}
	if o.MinNetUSD < 0 {
		o.MinNetUSD = 0
	}
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	return o
}

// BookFunc returns a token's full ask book.
type BookFunc func(ctx context.Context, tokenID string) ([]polymarket.Level, error)

// Result is one scan pass.
type Result struct {
	At            string        `json:"at"`
	EventsScanned int           `json:"events_scanned"`
	Opportunities []Opportunity `json:"opportunities"`
	Rejections    []Rejection   `json:"rejections,omitempty"`
}

// ScanEvents scans already-fetched (or fixture) events and returns every
// qualifying opportunity plus the rejected candidates.
func ScanEvents(ctx context.Context, events []polymarket.Event, book BookFunc, opts ScanOptions) Result {
	opts = opts.withDefaults()
	res := Result{At: opts.Now.UTC().Format(time.RFC3339), EventsScanned: len(events), Opportunities: []Opportunity{}}
	for i := range events {
		os, rej := ScanEvent(ctx, events[i], book, opts, opts.Now)
		res.Opportunities = append(res.Opportunities, os...)
		res.Rejections = append(res.Rejections, rej...)
	}
	sort.SliceStable(res.Opportunities, func(i, j int) bool {
		if res.Opportunities[i].NetEVUSD == res.Opportunities[j].NetEVUSD {
			return res.Opportunities[i].ID < res.Opportunities[j].ID
		}
		return res.Opportunities[i].NetEVUSD > res.Opportunities[j].NetEVUSD
	})
	return res
}

type rung struct {
	m          polymarket.Market
	iv         Interval
	yesToken   string
	noToken    string
	yesOutcome string
	noOutcome  string
	label      string
}

type candidateLeg struct {
	r       *rung
	outcome string // YES | NO
	tokenID string
	label   string
}

// ScanEvent evaluates one event: YES buy-all (complete, non-augmented,
// negRisk), NO buy-all (negRisk, exclusive; n-1 payout), and nested cumulative
// threshold pairs YES(B)+NO(A) where A ⊂ B.
func ScanEvent(ctx context.Context, ev polymarket.Event, book BookFunc, opts ScanOptions, now time.Time) ([]Opportunity, []Rejection) {
	if now.IsZero() {
		now = opts.Now
	}
	if now.IsZero() {
		now = time.Now()
	}
	opts = opts.withDefaults()
	var opps []Opportunity
	var rejs []Rejection
	rej := func(kind, reason, detail string) {
		rejs = append(rejs, Rejection{EventID: ev.ID, EventTitle: ev.Title, Kind: kind, Reason: reason,
			Detail: detail, Action: "rejected_" + reason})
	}
	rungs, problem := prepareRungs(&ev)
	if problem != "" {
		rej("event", problem, ev.Title)
		return opps, rejs
	}
	days, dprob := daysToResolution(ev, now)
	if dprob != "" {
		rej("event", dprob, ev.Title)
		return opps, rejs
	}
	exclusive, complete := partitionFlags(rungs)

	cache := map[string]bookFetch{}
	getBook := func(tokenID string) ([]polymarket.Level, error) {
		if r, ok := cache[tokenID]; ok {
			return r.levels, r.err
		}
		var r bookFetch
		if strings.TrimSpace(tokenID) == "" {
			r.err = fmt.Errorf("missing token id")
		} else if book == nil {
			r.err = fmt.Errorf("no book source configured")
		} else {
			r.levels, r.err = book(ctx, tokenID)
		}
		cache[tokenID] = r
		return r.levels, r.err
	}

	eval := func(kind string, legs []candidateLeg, payoutPerSet float64) {
		books := make([]LegBook, 0, len(legs))
		for _, cl := range legs {
			asks, err := getBook(cl.tokenID)
			if err != nil {
				rej(kind, "book_error", fmt.Sprintf("%s %s: %v", cl.r.m.ID, cl.outcome, err))
				return
			}
			if len(asks) == 0 {
				rej(kind, "empty_book", fmt.Sprintf("%s %s has no asks", cl.r.m.ID, cl.outcome))
				return
			}
			books = append(books, LegBook{MarketID: cl.r.m.ID, TokenID: cl.tokenID, Outcome: cl.outcome,
				Label: cl.label, Asks: asks, FeeRate: cl.r.m.FeeRate, FeeExponent: cl.r.m.FeeExponent, FeeKnown: cl.r.m.FeeKnown})
		}
		q, err := SolveSets(books, opts.TargetSets, opts.UnitUSD)
		if err != nil {
			rej(kind, "depth_error", err.Error())
			return
		}
		if !q.Feasible {
			reason := q.Reason
			if reason == "" {
				reason = "infeasible"
			}
			rej(kind, reason, fmt.Sprintf("min_sets=%g fillable=%g", q.MinSets, q.FillableSets))
			return
		}
		gross := payoutPerSet * q.Sets
		net := gross - q.TotalCostUSD
		netPct := 0.0
		if q.TotalCostUSD > 0 {
			netPct = net / q.TotalCostUSD * 100
		}
		apr := 0.0
		if days > 0 {
			apr = netPct * 365 / days
		}
		switch {
		case net <= 0 || net < opts.MinNetUSD || netPct < opts.MinNetPct || apr < opts.MinAPRPct:
			reason := "below_threshold"
			if kind == KindLadderPair {
				reason = "monotonic"
			}
			rej(kind, reason, fmt.Sprintf("net=$%.4f net_pct=%.2f%% apr=%.1f%% days=%.2f", net, netPct, apr, days))
			return
		}
		legOut := make([]Leg, 0, len(books))
		keys := make([]string, 0, len(books))
		for i, b := range books {
			f := q.Legs[i]
			legOut = append(legOut, Leg{MarketID: b.MarketID, TokenID: b.TokenID, Outcome: b.Outcome,
				Question: clQuestion(legs[i]), Ask: f.BestAsk, VWAP: f.VWAP, Qty: f.Sets, Shares: f.Sets,
				CostUSD: f.CostUSD, FeeUSD: f.FeeUSD, MarketFeeUSD: f.MarketFeeUSD, BuilderFeeUSD: f.BuilderFeeUSD,
				FeeRate: b.FeeRate, FeeExponent: normalizeExponent(b.FeeExponent), FeeKnown: b.FeeKnown})
			keys = append(keys, b.MarketID+"/"+b.Outcome)
		}
		opp := Opportunity{ID: kind + ":" + ev.ID + ":" + strings.Join(keys, "+"), Kind: kind, Venue: "polymarket",
			EventID: ev.ID, EventTitle: ev.Title, EventSlug: ev.Slug, Legs: legOut, Sets: q.Sets,
			MinSets: q.MinSets, FillableSets: q.FillableSets, PayoutPerSet: round(payoutPerSet, 6),
			VWAPCostUSD: round(q.VWAPCostUSD, 6), TotalFeeUSD: round(q.TotalFeeUSD, 6), CostUSD: round(q.TotalCostUSD, 6),
			FeeSource: "market", GrossPayoutUSD: round(gross, 6), NetEVUSD: round(net, 6), NetPct: round(netPct, 4),
			DaysLeft: round(days, 4), APR: round(apr, 2), MarginalCost: round(q.MarginalCost, 6),
			DepthRatio: q.DepthRatio, Action: ActionShadow}
		opps = append(opps, opp)
	}

	// YES buy-all: pays exactly $1 on an exhaustive, mutually exclusive,
	// non-augmented negRisk partition.
	switch {
	case !ev.NegRisk:
		rej(KindSumToOneYes, "missing_neg_risk", "event does not report negRisk")
	case ev.Augmented:
		rej(KindSumToOneYes, "augmented", "augmented negRisk events are not exhaustive")
	case !exclusive:
		rej(KindSumToOneYes, "overlapping_partition", "rungs overlap")
	case !complete:
		rej(KindSumToOneYes, "incomplete_partition", "rungs do not cover every outcome")
	default:
		legs := make([]candidateLeg, 0, len(rungs))
		for i := range rungs {
			r := &rungs[i]
			legs = append(legs, candidateLeg{r: r, outcome: "YES", tokenID: r.yesToken, label: r.label})
		}
		eval(KindSumToOneYes, legs, 1.0)
	}

	// NO buy-all: on any exclusive negRisk event (even augmented), at most one
	// listed rung wins, so n−1 NOs pay at least $n−1 per set.
	switch {
	case !ev.NegRisk:
		rej(KindSumToOneNo, "missing_neg_risk", "event does not report negRisk")
	case !exclusive:
		rej(KindSumToOneNo, "overlapping_partition", "rungs overlap")
	case !complete && !ev.Augmented:
		rej(KindSumToOneNo, "incomplete_partition", "rungs do not cover every outcome")
	default:
		legs := make([]candidateLeg, 0, len(rungs))
		for i := range rungs {
			r := &rungs[i]
			legs = append(legs, candidateLeg{r: r, outcome: "NO", tokenID: r.noToken, label: r.label})
		}
		eval(KindSumToOneNo, legs, float64(len(rungs)-1))
	}

	// Monotonicity: on nested cumulative thresholds A ⊂ B, YES(B)+NO(A) pays
	// at least $1 in every state (and $2 when B happens without A).
	for i := 0; i < len(rungs); i++ {
		for j := i + 1; j < len(rungs); j++ {
			a, b := i, j
			if intervalSubset(rungs[b].iv, rungs[a].iv) {
				a, b = j, i
			} else if !intervalSubset(rungs[a].iv, rungs[b].iv) {
				continue
			}
			A, B := &rungs[a], &rungs[b] // A ⊂ B
			if !isThreshold(A.iv) || !isThreshold(B.iv) {
				continue
			}
			legs := []candidateLeg{
				{r: B, outcome: "YES", tokenID: B.yesToken, label: B.label},
				{r: A, outcome: "NO", tokenID: A.noToken, label: A.label},
			}
			eval(KindLadderPair, legs, 1.0)
		}
	}
	return opps, rejs
}

func clQuestion(cl candidateLeg) string {
	if q := strings.TrimSpace(cl.r.m.Question); q != "" {
		return q
	}
	return cl.label
}

type bookFetch struct {
	levels []polymarket.Level
	err    error
}

// prepareRungs validates the event's markets and parses their numeric
// interval labels. Any structural problem rejects the whole event.
func prepareRungs(ev *polymarket.Event) ([]rung, string) {
	if ev == nil || len(ev.Markets) < 2 {
		return nil, "too_few_rungs"
	}
	out := make([]rung, 0, len(ev.Markets))
	for _, m := range ev.Markets {
		if m.Closed {
			return nil, "closed_market"
		}
		if strings.TrimSpace(m.UMAStatus) != "" {
			return nil, "uma_status"
		}
		if !m.FeeKnown {
			return nil, "fee_unknown"
		}
		yesTok, noTok, yesOut, noOut, ok := yesNoTokens(m)
		if !ok {
			return nil, "malformed_market"
		}
		label := strings.TrimSpace(m.GroupItem)
		if label == "" {
			label = strings.TrimSpace(m.Question)
		}
		iv, ok := parseInterval(label)
		if !ok {
			return nil, "unparsable_rung"
		}
		out = append(out, rung{m: m, iv: iv, yesToken: yesTok, noToken: noTok,
			yesOutcome: yesOut, noOutcome: noOut, label: label})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].iv.Lo == out[j].iv.Lo {
			if out[i].iv.Hi == out[j].iv.Hi {
				return out[i].m.ID < out[j].m.ID
			}
			return out[i].iv.Hi < out[j].iv.Hi
		}
		return out[i].iv.Lo < out[j].iv.Lo
	})
	return out, ""
}

func yesNoTokens(m polymarket.Market) (yesTok, noTok, yesOut, noOut string, ok bool) {
	if len(m.Outcomes) != 2 || len(m.TokenIDs) != 2 {
		return "", "", "", "", false
	}
	yi, ni := -1, -1
	for i, o := range m.Outcomes {
		switch strings.ToUpper(strings.TrimSpace(o)) {
		case "YES", "Y", "TRUE":
			yi = i
		case "NO", "N", "FALSE":
			ni = i
		}
	}
	if yi < 0 {
		yi = 0
	}
	if ni < 0 {
		ni = 1
	}
	if yi == ni || strings.TrimSpace(m.TokenIDs[yi]) == "" || strings.TrimSpace(m.TokenIDs[ni]) == "" {
		return "", "", "", "", false
	}
	if strings.EqualFold(strings.TrimSpace(m.TokenIDs[yi]), strings.TrimSpace(m.TokenIDs[ni])) {
		return "", "", "", "", false
	}
	return m.TokenIDs[yi], m.TokenIDs[ni], m.Outcomes[yi], m.Outcomes[ni], true
}

func daysToResolution(ev polymarket.Event, now time.Time) (float64, string) {
	cands := []string{ev.EndDate}
	for _, m := range ev.Markets {
		cands = append(cands, m.EndDate)
	}
	for _, s := range cands {
		if strings.TrimSpace(s) == "" {
			continue
		}
		t, ok := polymarket.ParseTime(s)
		if !ok {
			continue
		}
		days := t.Sub(now).Hours() / 24
		if days <= 0 {
			return 0, "past_end"
		}
		return days, ""
	}
	return 0, "missing_end_date"
}

// ---- numeric interval parsing ----

// Interval is one rung's numeric range. Infinite bounds mean an open tail.
type Interval struct {
	Lo, Hi   float64
	Point    bool // a single exact number, not a range
	Decimals int
	Raw      string
}

func (iv Interval) String() string {
	return fmt.Sprintf("[%g,%g] point=%v", iv.Lo, iv.Hi, iv.Point)
}

var (
	numRe       = regexp.MustCompile(`([-+]?(?:\d[\d,]*(?:\.\d+)?))\s*([kKmMbB]?)`)
	dashRangeRe = regexp.MustCompile(`(\d[\d,]*(?:\.\d+)?%?)\s*-\s*(\d[\d,]*(?:\.\d+)?)`)
)

func normalizeLabel(s string) string {
	r := strings.NewReplacer("−", "-", "–", " to ", "—", " to ", "≥", " >=", "≤", " <=", "\u00a0", " ")
	s = r.Replace(s)
	// A hyphen between digits is a range separator; a leading minus on a
	// number is not.
	s = dashRangeRe.ReplaceAllString(s, "$1 to $2")
	s = strings.ToLower(s)
	// between x and y -> x to y
	if strings.Contains(s, "between") {
		s = strings.Replace(s, " and ", " to ", 1)
	}
	return s
}

type numTok struct {
	v      float64
	suffix string
	pct    bool
	dec    int
	start  int
	end    int
}

func parseNumberTokens(s string) []numTok {
	idxs := numRe.FindAllStringSubmatchIndex(s, -1)
	var all []numTok
	for _, m := range idxs {
		raw := s[m[2]:m[3]]
		suf := s[m[4]:m[5]]
		clean := strings.ReplaceAll(raw, ",", "")
		v, err := strconv.ParseFloat(clean, 64)
		if err != nil {
			continue
		}
		dec := 0
		if dot := strings.IndexByte(clean, '.'); dot >= 0 {
			dec = len(clean) - dot - 1
		}
		after := strings.TrimLeft(s[m[1]:], " ")
		all = append(all, numTok{v: v, suffix: strings.ToLower(suf), pct: strings.HasPrefix(after, "%"), dec: dec, start: m[0], end: m[1]})
	}
	hasPct, hasSuffix := false, false
	for _, t := range all {
		if t.pct {
			hasPct = true
		}
		if t.suffix != "" {
			hasSuffix = true
		}
	}
	filter := func(fn func(numTok) bool) []numTok {
		out := make([]numTok, 0, len(all))
		for _, t := range all {
			if fn(t) {
				out = append(out, t)
			}
		}
		return out
	}
	nearRange := func(t numTok) bool {
		before := strings.TrimRight(s[:t.start], " ")
		after := strings.TrimLeft(s[t.end:], " ")
		return strings.HasSuffix(before, "to") || strings.HasPrefix(after, "to ")
	}
	toks := all
	if hasPct {
		toks = filter(func(t numTok) bool { return t.pct || nearRange(t) })
	} else if hasSuffix {
		toks = filter(func(t numTok) bool { return t.suffix != "" || nearRange(t) })
	}
	for i := range toks {
		switch toks[i].suffix {
		case "k":
			toks[i].v *= 1e3
		case "m":
			toks[i].v *= 1e6
		case "b":
			toks[i].v *= 1e9
		}
	}
	return toks
}

// parseInterval reads a rung label such as "≤3.0%", "3.1%-3.2%",
// "between 1.0% and 1.4%", "4.5%+", "≥2.5%" or "3.0%" (an exact point).
func parseInterval(label string) (Interval, bool) {
	raw := strings.TrimSpace(label)
	if raw == "" {
		return Interval{}, false
	}
	s := normalizeLabel(raw)
	toks := parseNumberTokens(s)
	if len(toks) == 0 {
		return Interval{}, false
	}
	dec := 0
	for _, t := range toks {
		if t.dec > dec {
			dec = t.dec
		}
	}
	isRange := strings.Contains(s, " to ") && len(toks) >= 2
	if isRange {
		lo, hi := toks[0].v, toks[1].v
		if lo > hi {
			lo, hi = hi, lo
		}
		return Interval{Lo: lo, Hi: hi, Decimals: dec, Raw: raw}, true
	}
	lower := hasAny(s, ">=", ">", "or more", "or higher", "or above", "at least", "above", "over", "greater than", "more than") || strings.HasSuffix(strings.TrimSpace(s), "+")
	upper := hasAny(s, "<=", "<", "or less", "or lower", "or below", "at most", "below", "under", "less than")
	v := toks[0].v
	switch {
	case lower && !upper:
		return Interval{Lo: v, Hi: math.Inf(1), Decimals: dec, Raw: raw}, true
	case upper && !lower:
		return Interval{Lo: math.Inf(-1), Hi: v, Decimals: dec, Raw: raw}, true
	case lower && upper:
		// Malformed both-sided comparison without a range: treat as point.
		return Interval{}, false
	default:
		return Interval{Lo: v, Hi: v, Point: true, Decimals: dec, Raw: raw}, true
	}
}

func hasAny(s string, subs ...string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

// partitionFlags checks whether sorted rungs are mutually exclusive and cover
// the whole line (with a tolerance derived from the labels' decimal precision,
// because macro ladders label rounded bins like 1.0–1.4%, 1.5–1.9%).
func partitionFlags(rungs []rung) (exclusive, complete bool) {
	if len(rungs) < 2 {
		return false, false
	}
	maxDec := 0
	ivs := make([]Interval, len(rungs))
	for i, r := range rungs {
		ivs[i] = r.iv
		if r.iv.Decimals > maxDec {
			maxDec = r.iv.Decimals
		}
	}
	tol := math.Pow(10, -float64(maxDec))
	if maxDec == 0 {
		tol = 1
	}
	exclusive = true
	for i := 0; i < len(ivs) && exclusive; i++ {
		for j := i + 1; j < len(ivs); j++ {
			if intervalsOverlap(ivs[i], ivs[j]) {
				exclusive = false
				break
			}
		}
	}
	sorted := append([]Interval(nil), ivs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Lo == sorted[j].Lo {
			return sorted[i].Hi < sorted[j].Hi
		}
		return sorted[i].Lo < sorted[j].Lo
	})
	complete = math.IsInf(sorted[0].Lo, -1) && math.IsInf(sorted[len(sorted)-1].Hi, 1)
	if complete {
		for i := 1; i < len(sorted); i++ {
			gap := sorted[i].Lo - sorted[i-1].Hi
			if gap > tol+1e-9 || gap < -(tol+1e-9) {
				complete = false
				break
			}
		}
	}
	return exclusive, complete
}

func intervalsOverlap(a, b Interval) bool {
	if a.Point && b.Point {
		return math.Abs(a.Lo-b.Lo) <= 1e-9
	}
	if a.Point {
		return a.Lo >= b.Lo-1e-9 && a.Lo <= b.Hi+1e-9
	}
	if b.Point {
		return b.Lo >= a.Lo-1e-9 && b.Lo <= a.Hi+1e-9
	}
	lo, hi := math.Max(a.Lo, b.Lo), math.Min(a.Hi, b.Hi)
	return hi-lo > 1e-9
}

// intervalSubset reports whether a is a strict subset of b (ignoring openness
// at shared finite endpoints: a rung equal to the other is not a subset pair).
func intervalSubset(a, b Interval) bool {
	if a.Point && b.Point {
		return false
	}
	if a.Lo < b.Lo-1e-9 || a.Hi > b.Hi+1e-9 {
		return false
	}
	if math.Abs(a.Lo-b.Lo) <= 1e-9 && math.Abs(a.Hi-b.Hi) <= 1e-9 {
		return false
	}
	return true
}

func isThreshold(iv Interval) bool {
	return math.IsInf(iv.Lo, -1) || math.IsInf(iv.Hi, 1)
}

// ---- live targets ----

// Target is one configured macro family the scanner will look for.
type Target struct {
	Name     string   `json:"name"`
	Keywords []string `json:"keywords"`
}

// DefaultTargets is the configured macro ladder list: US CPI, PPI, PCE,
// payrolls and UK CPI. It is deliberately a short list, not the whole universe.
func DefaultTargets() []Target {
	return []Target{
		{Name: "us_cpi", Keywords: []string{"inflation us", "us annual inflation", "cpi mom", "cpi yoy", "core cpi", "consumer price index"}},
		{Name: "ppi", Keywords: []string{"ppi yoy", "ppi mom", "producer price"}},
		{Name: "pce", Keywords: []string{"pce"}},
		{Name: "payrolls", Keywords: []string{"payroll", "nonfarm", "non-farm", "jobs report"}},
		{Name: "uk_cpi", Keywords: []string{"u.k. annual inflation", "uk annual inflation", "uk cpi", "u.k. cpi", "united kingdom inflation"}},
	}
}

// EventMatches reports whether an event matches any target keyword over its
// title, slug, tags and series.
func EventMatches(ev polymarket.Event, targets []Target) bool {
	hay := strings.ToLower(ev.Title + " " + ev.Slug + " " + strings.Join(ev.Tags, " ") + " " + strings.Join(ev.Series, " "))
	for _, t := range targets {
		for _, kw := range t.Keywords {
			if kw = strings.ToLower(strings.TrimSpace(kw)); kw != "" && strings.Contains(hay, kw) {
				return true
			}
		}
	}
	return false
}

// QueryForTargets turns the target list into one bounded Gamma query.
func QueryForTargets(targets []Target) polymarket.EventQuery {
	if len(targets) == 0 {
		targets = DefaultTargets()
	}
	var kw []string
	for _, t := range targets {
		kw = append(kw, t.Keywords...)
	}
	return polymarket.EventQuery{TagIDs: []int{polymarket.Categories["economy"], polymarket.Categories["finance"]},
		Keywords: kw, Limit: 100}
}
