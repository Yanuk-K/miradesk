package opps

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/links"
	"github.com/Yanuk-K/miradesk/internal/venues/kalshi"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// Linked questions (see internal/links): Polymarket against Kalshi on the
// same question, and Polymarket markets in different events that constrain
// each other. Relations are LLM-labelled once per pair and cached.

const (
	minLinkConfidence = 0.8
	minCrossEdge      = 0.03 // $ per $1 payout after Polymarket fees
)

// MinLinkConfidence is the floor a relation label must clear before the
// scanners treat it as a real constraint.
const MinLinkConfidence = minLinkConfidence

// relation phrases for "why" text, from A's point of view.
var relText = map[string]string{
	links.Same: "asks the same question as", links.Opposite: "is the opposite of", links.AImpliesB: "implies",
	links.BImpliesA: "is implied by", links.Exclusive: "can't both happen with",
}

// ---- Polymarket ↔ Kalshi ----

type CrossPair struct {
	PM    *polymarket.Market
	Event *polymarket.Event
	K     kalshi.Market
	Score float64
}

func pmDoc(m *polymarket.Market, e *polymarket.Event) links.Doc {
	end, _ := time.Parse(time.RFC3339, m.EndDate)
	d := links.Doc{Key: "pm:" + m.ID, Title: m.Question, Detail: m.Description, Ends: end}
	if e != nil {
		d.Group = e.ID
	}
	return d
}

func kDoc(m kalshi.Market) links.Doc {
	return links.Doc{Key: "k:" + m.Ticker, Title: strings.TrimSpace(m.EventTitle + " " + m.Title + " " + m.YesLabel), Detail: m.Rules,
		Ends: m.Resolves(), Group: m.EventTicker}
}

func linkable(m *polymarket.Market, e *polymarket.Event) bool {
	return tradable(m) && !m.Sports && !isSports(e)
}

// The Kalshi word index is rebuilt only when the crawl changes.
var kIndex struct {
	sync.Mutex
	at    time.Time
	n     int
	ix    *links.Index
	byKey map[string]kalshi.Market
}

func kalshiIndex(ks []kalshi.Market, at time.Time) (*links.Index, map[string]kalshi.Market) {
	kIndex.Lock()
	defer kIndex.Unlock()
	if kIndex.ix != nil && kIndex.at.Equal(at) && kIndex.n == len(ks) && !at.IsZero() {
		return kIndex.ix, kIndex.byKey
	}
	docs := make([]links.Doc, len(ks))
	byKey := make(map[string]kalshi.Market, len(ks))
	for i, m := range ks {
		docs[i] = kDoc(m)
		byKey[docs[i].Key] = m
	}
	kIndex.ix, kIndex.byKey, kIndex.at, kIndex.n = links.NewIndex(docs), byKey, at, len(ks)
	return kIndex.ix, kIndex.byKey
}

// kalshiFor finds Kalshi questions similar to one Polymarket market.
func kalshiFor(ix *links.Index, byKey map[string]kalshi.Market, m *polymarket.Market, e *polymarket.Event, k int, now time.Time) []CrossPair {
	q := pmDoc(m, e)
	var out []CrossPair
	for _, h := range ix.Similar(q, k, 0.45, func(d links.Doc) bool { return links.CloseDates(q.Ends, d.Ends, 31*24*time.Hour, now) }) {
		km := byKey[h.Doc.Key]
		if km.YesBid <= 0 && km.YesAsk <= 0 && km.Last <= 0 {
			continue
		}
		out = append(out, CrossPair{PM: m, Event: e, K: km, Score: h.Score})
	}
	return out
}

// CrossCandidates pairs Polymarket markets with similar Kalshi markets that
// resolve around the same time (two best per market), prices that disagree
// first. at identifies the Kalshi crawl (for index reuse).
func CrossCandidates(events []polymarket.Event, ks []kalshi.Market, at, now time.Time) []CrossPair {
	ix, byKey := kalshiIndex(ks, at)
	var out []CrossPair
	for i := range events {
		e := &events[i]
		for j := range e.Markets {
			m := &e.Markets[j]
			if !linkable(m, e) {
				continue
			}
			out = append(out, kalshiFor(ix, byKey, m, e, 2, now)...)
		}
	}
	// Disagreeing prices first: only they can be opportunities.
	gap := func(p CrossPair) float64 {
		pm, k := (p.PM.BestBid+p.PM.BestAsk)/2, p.K.Mid()
		return math.Max(math.Min(math.Abs(pm-k), math.Abs(pm-(1-k))), 0) * p.Score
	}
	sort.SliceStable(out, func(a, b int) bool { return gap(out[a]) > gap(out[b]) })
	return out
}

// crossQuote is a Kalshi quote seen as the price of Polymarket's YES.
func crossQuote(rel string, k kalshi.Market) (bid, ask float64) {
	bid, ask = k.YesBid, k.YesAsk
	if rel == links.Opposite {
		bid, ask = 1-k.YesAsk, 1-k.YesBid
	}
	return bid, ask
}

// CrossVenue prices labelled pairs. pb/pa are Polymarket's YES bid/ask.
// It returns a lead (not an arbitrage: Kalshi can't be traded here) when
// buying a Polymarket side is cheap against what Kalshi's quotes and the
// relation imply, after fees.
func CrossVenue(p CrossPair, lb links.Label, pb, pa, fee float64, now time.Time) *Opportunity {
	if lb.Confidence < minLinkConfidence || pb <= 0 || pa <= 0 || pa >= 1 {
		return nil
	}
	kb, ka := crossQuote(lb.Relation, p.K)
	if kb <= 0 || ka <= 0 || ka-kb > 0.10 {
		return nil // one-sided or stale Kalshi book
	}
	var side string
	var price, edge, fair float64
	buyYes := func(bound float64) { // YES worth at least bound
		if e := bound - pa*(1+fee); e > edge {
			side, price, edge, fair = "Yes", pa, e, bound
		}
	}
	buyNo := func(bound float64) { // NO worth at least bound
		if e := bound - (1-pb)*(1+fee); e > edge {
			side, price, edge, fair = "No", 1-pb, e, bound
		}
	}
	switch lb.Relation {
	case links.Same, links.Opposite:
		buyYes(kb)
		buyNo(1 - ka)
	case links.AImpliesB: // P(PM) ≤ P(K) ≤ ka
		buyNo(1 - ka)
	case links.BImpliesA: // P(PM) ≥ P(K) ≥ kb
		buyYes(kb)
	case links.Exclusive: // P(PM) ≤ 1 − P(K): NO worth at least kb
		buyNo(kb)
	default:
		return nil
	}
	if edge < minCrossEdge {
		return nil
	}
	m, e := p.PM, p.Event
	token := m.TokenIDs[0]
	if side == "No" {
		token = m.TokenIDs[1]
	}
	cost := price * (1 + fee)
	o := &Opportunity{ID: oppID(KindCross, m.ID, p.K.Ticker), Kind: KindCross, Venue: "polymarket", EventID: e.ID, EventTitle: e.Title,
		URL: e.URL, MarketID: m.ID, Subject: subjectOf(e.Title+" "+m.Question, e.Tags, ""),
		Edge: round(edge, 4), ReturnPct: round(edge/cost*100, 2), DaysLeft: daysLeft(m.EndDate, now), Liquidity: m.Liquidity,
		Legs: []Leg{{MarketID: m.ID, Question: m.Question, Outcome: side, Price: price, TokenID: token}}}
	o.Title = fmt.Sprintf("%s: Polymarket %s at %.2f vs Kalshi-implied ≥ %.2f", short(m.Question, 70), side, price, fair)
	o.Why = fmt.Sprintf("Kalshi's %q (%s) %s this market by the labeller's reading (%.0f%% confident: %s). Kalshi quotes YES %.2f/%.2f, which puts this market's %s at %.2f or more; Polymarket sells it at %.2f.",
		short(p.K.Title, 90), p.K.Ticker, relText[lb.Relation], lb.Confidence*100, lb.Reason, p.K.YesBid, p.K.YesAsk, side, fair, price)
	if lb.Relation == links.Same || lb.Relation == links.Opposite {
		o.Why = fmt.Sprintf("Kalshi's %q (%s) %s this market (%.0f%% confident: %s). Kalshi quotes YES %.2f/%.2f; Polymarket's %s is %.2f, cheaper than Kalshi's side by %.1f pts after fees.",
			short(p.K.Title, 90), p.K.Ticker, relText[lb.Relation], lb.Confidence*100, lb.Reason, p.K.YesBid, p.K.YesAsk, side, price, edge*100)
	}
	o.Action = fmt.Sprintf("Read both rulebooks, then forecast it (thesis_forecast with opportunity_id) or buy %s on Polymarket. Kalshi can't be traded from Miramarket, so this is a relative-value lead, not a locked arbitrage.", side)
	o.Details = map[string]any{"kalshi_ticker": p.K.Ticker, "kalshi_title": p.K.Title, "kalshi_event": p.K.EventTitle, "kalshi_yes_bid": p.K.YesBid,
		"kalshi_yes_ask": p.K.YesAsk, "kalshi_volume_24h": p.K.Volume24h, "kalshi_open_interest": p.K.OpenInterest, "kalshi_url": p.K.URL(),
		"relation": lb.Relation, "label_confidence": lb.Confidence, "label_reason": lb.Reason, "polymarket_yes_bid": pb, "polymarket_yes_ask": pa,
		"edge_pts": round(edge*100, 2), "match_score": round(p.Score, 2), "fee_per_side": fee}
	depth := math.Log10(math.Max(p.K.OpenInterest, 1)) / 5
	o.Score = round(clamp(edge*100*6*lb.Confidence*clamp(depth, 0.3, 1)*sizeW(m.Liquidity), 0, 100), 1)
	return o
}

// crossVenue runs the Kalshi comparison: candidates, labels (cached, a few
// new ones per scan), then fresh quotes on both venues for anything priced
// through the relation.
func (s *Scanner) crossVenue(ctx context.Context, events []polymarket.Event, fee float64, now time.Time) ([]Opportunity, error) {
	ks, err := s.Kalshi.Open(ctx, 3*time.Hour)
	if err != nil {
		return nil, err
	}
	pairs := CrossCandidates(events, ks, s.Kalshi.IndexedAt(), now)
	if len(pairs) > 400 {
		pairs = pairs[:400]
	}
	lp := make([]links.Pair, len(pairs))
	for i, p := range pairs {
		lp[i] = links.Pair{A: pmDoc(p.PM, p.Event), B: kDoc(p.K)}
	}
	labels, lerr := s.Links.Label(ctx, lp, s.linkBudget())
	var out []Opportunity
	for i, p := range pairs {
		lb, ok := labels["link:"+lp[i].A.Key+"|"+lp[i].B.Key]
		if !ok || lb.Relation == links.Unrelated || lb.Confidence < minLinkConfidence {
			continue
		}
		// Quick check on listing prices, then confirm on fresh quotes.
		if CrossVenue(p, lb, p.PM.BestBid, p.PM.BestAsk, fee, now) == nil {
			continue
		}
		if k, err := s.Kalshi.Market(ctx, p.K.Ticker); err == nil {
			k.SeriesTicker, k.EventTitle, k.Category = p.K.SeriesTicker, p.K.EventTitle, p.K.Category
			p.K = *k
		}
		b, err := s.Markets.PM.Book(ctx, p.PM.TokenIDs[0])
		if err != nil || b.BestBid <= 0 || b.BestAsk <= 0 {
			continue
		}
		if o := CrossVenue(p, lb, b.BestBid, b.BestAsk, fee, now); o != nil {
			out = append(out, *o)
		}
	}
	if lerr != nil && len(out) == 0 {
		return out, fmt.Errorf("labelling: %w", lerr)
	}
	return out, nil
}

func (s *Scanner) linkBudget() int {
	if s.LinkBudget > 0 {
		return s.LinkBudget
	}
	return 30
}

// ---- Polymarket ↔ Polymarket across events ----

type PMPair struct {
	A, B   *polymarket.Market
	EA, EB *polymarket.Event
	Score  float64
}

// LogicalCandidates pairs markets in different events whose questions are
// about the same thing (deadlines may differ: that's what nesting looks
// like). Ladders inside one event are the ladder scanner's job.
func LogicalCandidates(events []polymarket.Event) []PMPair {
	type ref struct {
		m *polymarket.Market
		e *polymarket.Event
	}
	var docs []links.Doc
	refs := map[string]ref{}
	for i := range events {
		e := &events[i]
		for j := range e.Markets {
			m := &e.Markets[j]
			if !linkable(m, e) {
				continue
			}
			d := pmDoc(m, e)
			docs = append(docs, d)
			refs[d.Key] = ref{m, e}
		}
	}
	ix := links.NewIndex(docs)
	seen := map[string]bool{}
	var out []PMPair
	for _, q := range docs {
		for _, h := range ix.Similar(q, 3, 0.55, func(d links.Doc) bool { return d.Group != q.Group }) {
			a, b := q.Key, h.Doc.Key
			if a > b {
				a, b = b, a
			}
			if seen[a+b] {
				continue
			}
			seen[a+b] = true
			ra, rb := refs[a], refs[b]
			out = append(out, PMPair{A: ra.m, B: rb.m, EA: ra.e, EB: rb.e, Score: h.Score})
		}
	}
	// Cheapest possible basket first: only pairs with some combination under
	// $1 can be arbitrage under any relation.
	sort.SliceStable(out, func(i, j int) bool { return minCombo(out[i]) < minCombo(out[j]) })
	return out
}

func minCombo(p PMPair) float64 {
	ya, na := p.A.BestAsk, 1-p.A.BestBid
	yb, nb := p.B.BestAsk, 1-p.B.BestBid
	return math.Min(math.Min(ya+nb, na+yb), math.Min(na+nb, ya+yb))
}

// LogicalArb turns a labelled pair into a basket that pays at least $1
// whatever happens, when the books price it under $1 after fees.
func LogicalArb(p PMPair, lb links.Label, fee float64, now time.Time) *Opportunity {
	if lb.Confidence < minLinkConfidence {
		return nil
	}
	A, B := p.A, p.B
	yes := func(m *polymarket.Market) Leg {
		return Leg{MarketID: m.ID, Question: m.Question, Outcome: m.Outcomes[0], Price: m.BestAsk, TokenID: m.TokenIDs[0]}
	}
	no := func(m *polymarket.Market) Leg {
		return Leg{MarketID: m.ID, Question: m.Question, Outcome: m.Outcomes[1], Price: 1 - m.BestBid, TokenID: m.TokenIDs[1]}
	}
	var options [][]Leg
	switch lb.Relation {
	case links.AImpliesB: // NO A or YES B always pays
		options = [][]Leg{{yes(B), no(A)}}
	case links.BImpliesA:
		options = [][]Leg{{yes(A), no(B)}}
	case links.Exclusive: // at least one NO pays
		options = [][]Leg{{no(A), no(B)}}
	case links.Same: // exactly one of YES A / NO B pays
		options = [][]Leg{{yes(A), no(B)}, {no(A), yes(B)}}
	case links.Opposite: // exactly one YES pays; exactly one NO pays
		options = [][]Leg{{yes(A), yes(B)}, {no(A), no(B)}}
	default:
		return nil
	}
	e := &polymarket.Event{ID: p.EA.ID + "+" + p.EB.ID, Title: short(p.EA.Title, 50) + " ↔ " + short(p.EB.Title, 50), URL: p.EA.URL,
		Liquidity: math.Min(p.EA.Liquidity, p.EB.Liquidity), Markets: []polymarket.Market{*A, *B}}
	why := fmt.Sprintf("%q %s %q (LLM-labelled, %.0f%% confident: %s). The basket below pays at least $1 whichever way they resolve, yet costs less after fees. Check both rulebooks before trading: the edge is only as good as the relation.",
		short(A.Question, 90), relText[lb.Relation], short(B.Question, 90), lb.Confidence*100, lb.Reason)
	var best *Opportunity
	for _, legs := range options {
		o := ArbFromLegs(KindLogical, e, legs, 1, fee, now, why, "Buy both legs (spec attached) after confirming the relation in the market rules.")
		if o != nil && (best == nil || o.ReturnPct > best.ReturnPct) {
			best = o
		}
	}
	if best != nil {
		best.Title = fmt.Sprintf("%s ↔ %s: %+.1f%% after fees", short(A.Question, 45), short(B.Question, 45), best.ReturnPct)
		best.Details["relation"], best.Details["label_confidence"], best.Details["label_reason"] = lb.Relation, lb.Confidence, lb.Reason
		best.Details["match_score"] = round(p.Score, 2)
	}
	return best
}

func (s *Scanner) logical(ctx context.Context, events []polymarket.Event, fee float64, now time.Time) ([]Opportunity, error) {
	pairs := LogicalCandidates(events)
	if len(pairs) > 300 {
		pairs = pairs[:300]
	}
	lp := make([]links.Pair, len(pairs))
	for i, p := range pairs {
		lp[i] = links.Pair{A: pmDoc(p.A, p.EA), B: pmDoc(p.B, p.EB)}
	}
	labels, lerr := s.Links.Label(ctx, lp, s.linkBudget())
	var out []Opportunity
	for i, p := range pairs {
		lb, ok := labels["link:"+lp[i].A.Key+"|"+lp[i].B.Key]
		if !ok {
			continue
		}
		if o := LogicalArb(p, lb, fee, now); o != nil {
			out = append(out, *o)
		}
	}
	if lerr != nil && len(out) == 0 {
		return out, fmt.Errorf("labelling: %w", lerr)
	}
	return s.verifyArbs(ctx, out, fee, now), nil
}

// Match is one Kalshi question compared with a Polymarket market.
type Match struct {
	Kalshi kalshi.Market `json:"kalshi"`
	Score  float64       `json:"match_score"`
	Label  *links.Label  `json:"label,omitempty"`
	PMBid  float64       `json:"polymarket_yes_bid"`
	PMAsk  float64       `json:"polymarket_yes_ask"`
	// GapPts: Kalshi mid minus Polymarket mid on the same side (when the
	// relation is same/opposite), in points.
	GapPts *float64     `json:"gap_pts,omitempty"`
	Lead   *Opportunity `json:"lead,omitempty"`
}

// mergeKalshiFresh keeps the crawl's event metadata on a market fetched for
// fresh quotes: the single-market endpoint returns the market, not its event.
func mergeKalshiFresh(fresh, crawl kalshi.Market) kalshi.Market {
	fresh.SeriesTicker, fresh.EventTitle, fresh.Category = crawl.SeriesTicker, crawl.EventTitle, crawl.Category
	fresh.Exclusive = crawl.Exclusive
	if fresh.EventTicker == "" {
		fresh.EventTicker = crawl.EventTicker
	}
	return fresh
}

// KalshiMatches compares one Polymarket market with Kalshi: similar
// questions, their relation (labelling at most budget new pairs) and the
// price gap. It is KalshiMatchesStats without the label counts.
func KalshiMatches(ctx context.Context, kc *kalshi.Client, lab *links.Labeler, pm *polymarket.Client, m *polymarket.Market, e *polymarket.Event, fee float64, budget int, now time.Time) ([]Match, error) {
	out, _, err := KalshiMatchesStats(ctx, kc, lab, pm, m, e, fee, budget, now)
	return out, err
}

// KalshiMatchesStats is KalshiMatches with the cached/fresh label split, so
// a caller can show what a scan cost in model calls. Labelling failures are
// counted in stats and do not discard the matches already priced.
func KalshiMatchesStats(ctx context.Context, kc *kalshi.Client, lab *links.Labeler, pm *polymarket.Client, m *polymarket.Market, e *polymarket.Event, fee float64, budget int, now time.Time) ([]Match, links.Stats, error) {
	ks, err := kc.Open(ctx, 3*time.Hour)
	if err != nil {
		return nil, links.Stats{}, err
	}
	if e == nil {
		e = &polymarket.Event{ID: m.EventID, Title: m.EventTitle, URL: m.URL}
	}
	ix, byKey := kalshiIndex(ks, kc.IndexedAt())
	pairs := kalshiFor(ix, byKey, m, e, 5, now)
	var labels map[string]links.Label
	stats := links.Stats{Pairs: len(pairs)}
	if lab != nil && len(pairs) > 0 {
		lp := make([]links.Pair, len(pairs))
		for i, p := range pairs {
			lp[i] = links.Pair{A: pmDoc(p.PM, p.Event), B: kDoc(p.K)}
		}
		labels, stats, _ = lab.LabelStats(ctx, lp, budget)
	} else if lab == nil {
		stats.Pending = len(pairs)
	}
	pb, pa := m.BestBid, m.BestAsk
	if len(m.TokenIDs) > 0 {
		if b, err := pm.Book(ctx, m.TokenIDs[0]); err == nil && b.BestBid > 0 && b.BestAsk > 0 {
			pb, pa = b.BestBid, b.BestAsk
		}
	}
	out := make([]Match, 0, len(pairs))
	for _, p := range pairs {
		if k, err := kc.Market(ctx, p.K.Ticker); err == nil {
			p.K = mergeKalshiFresh(*k, p.K)
		}
		mt := Match{Kalshi: p.K, Score: round(p.Score, 2), PMBid: pb, PMAsk: pa}
		if lb, ok := labels["link:"+pmDoc(p.PM, p.Event).Key+"|"+kDoc(p.K).Key]; ok {
			mt.Label = &lb
			if lb.Relation == links.Same || lb.Relation == links.Opposite {
				kb, ka := crossQuote(lb.Relation, p.K)
				g := round(((kb+ka)/2-(pb+pa)/2)*100, 1)
				mt.GapPts = &g
			}
			mt.Lead = CrossVenue(p, lb, pb, pa, fee, now)
		}
		out = append(out, mt)
	}
	return out, stats, nil
}
