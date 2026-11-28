package opps

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

var sportsTags = map[string]bool{"sports": true, "esports": true, "games": true, "soccer": true, "nba": true, "nfl": true, "mlb": true, "nhl": true,
	"tennis": true, "cfb": true, "cbb": true, "basketball": true, "football": true, "baseball": true, "hockey": true, "golf": true, "ufc": true,
	"mma": true, "boxing": true, "cricket": true, "f1": true, "counter-strike-2": true, "league-of-legends": true, "dota-2": true, "valorant": true}

func isSports(e *polymarket.Event) bool {
	for _, t := range e.Tags {
		if sportsTags[strings.ToLower(t)] {
			return true
		}
	}
	return false
}

// tradable: an open binary market with a two-sided book.
func tradable(m *polymarket.Market) bool {
	return !m.Closed && len(m.Outcomes) == 2 && len(m.TokenIDs) == 2 && m.BestAsk > 0 && m.BestBid > 0 && m.BestAsk < 1 &&
		!strings.Contains(strings.ToLower(m.Question), "up or down")
}

// ---- sum to one ----

// SumToOne checks mutually exclusive (neg-risk) events. Buying every YES
// pays exactly $1 when the listed outcomes are exhaustive (not augmented);
// buying every NO pays n−1 dollars whenever at most one listed outcome wins.
func SumToOne(events []polymarket.Event, fee float64, now time.Time) []Opportunity {
	var out []Opportunity
	for i := range events {
		e := &events[i]
		if !e.NegRisk {
			continue
		}
		var ms []*polymarket.Market
		decided := false
		for j := range e.Markets {
			m := &e.Markets[j]
			if m.Closed {
				if len(m.Prices) > 0 && m.Prices[0] >= 0.99 {
					decided = true // an outcome already won
				}
				continue
			}
			if !tradable(m) {
				continue
			}
			ms = append(ms, m)
		}
		if decided || len(ms) < 2 {
			continue
		}
		// Every outcome still open must be tradable, or the basket isn't complete.
		open := 0
		for j := range e.Markets {
			if !e.Markets[j].Closed {
				open++
			}
		}
		complete := open == len(ms)
		if o := yesBasket(e, ms, fee, now); o != nil && complete && !e.Augmented {
			out = append(out, *o)
		}
		if o := noBasket(e, ms, fee, now); o != nil {
			out = append(out, *o)
		}
	}
	return out
}

func yesBasket(e *polymarket.Event, ms []*polymarket.Market, fee float64, now time.Time) *Opportunity {
	var legs []Leg
	sum := 0.0
	for _, m := range ms {
		legs = append(legs, marketLeg(m, 0, m.BestAsk))
		sum += m.BestAsk
	}
	return ArbFromLegs(KindSumToOne, e, legs, 1, fee, now,
		fmt.Sprintf("YES asks on %d exclusive, exhaustive outcomes sum to %.3f: buying every YES pays $1 whatever wins.", len(legs), sum),
		"Buy YES on every outcome in proportion to price (basket spec attached).")
}

func noBasket(e *polymarket.Event, ms []*polymarket.Market, fee float64, now time.Time) *Opportunity {
	var legs []Leg
	bids := 0.0
	for _, m := range ms {
		legs = append(legs, marketLeg(m, 1, 1-m.BestBid))
		bids += m.BestBid
	}
	payout := float64(len(legs) - 1) // at most one listed outcome wins
	return ArbFromLegs(KindSumToOne, e, legs, payout, fee, now,
		fmt.Sprintf("YES bids on %d exclusive outcomes sum to %.3f > 1: buying every NO costs less than the $%.0f it is guaranteed to pay.", len(legs), bids, payout),
		"Buy NO on every outcome in proportion to price (basket spec attached).")
}

// marketLeg is a basket leg that carries the market's fee schedule, so
// ArbFromLegs prices the market instead of assuming the platform rate.
func marketLeg(m *polymarket.Market, outcome int, price float64) Leg {
	return Leg{MarketID: m.ID, Question: m.Question, Outcome: m.Outcomes[outcome], Price: price, TokenID: m.TokenIDs[outcome],
		FeeRate: m.FeeRate, FeeExponent: m.FeeExponent, FeeKnown: m.FeeKnown}
}

// Polymarket's fee schedule, for pricing a basket leg by leg. The platform
// charges rate × p(1−p) per share — rate × (1 − p) of what the leg costs —
// and Miramarket adds its own builder fee on every fill. PolymarketFeeRate is
// only the fallback when the market's own schedule could not be read.
const (
	PolymarketFeeRate        = 0.07
	PolymarketBuilderFeeRate = polymarket.BuilderFeeRate
)

// ArbFromLegs prices a basket with a guaranteed payout per set, after fees,
// and returns it when it clears a 0.5% edge.
func ArbFromLegs(kind string, e *polymarket.Event, inLegs []Leg, payout, fee float64, now time.Time, why, action string) *Opportunity {
	legs := make([]Leg, len(inLegs))
	copy(legs, inLegs)
	cost := 0.0
	loFee, hiFee := 0.0, 0.0
	known := 0
	for i := range legs {
		l := &legs[i]
		// A leg built before the schedule was known (or reconstructed from a
		// saved row) can still borrow it from the event's markets.
		if !l.FeeKnown {
			for j := range e.Markets {
				if m := &e.Markets[j]; m.ID == l.MarketID && m.FeeKnown {
					l.FeeRate, l.FeeExponent, l.FeeKnown = m.FeeRate, m.FeeExponent, true
					break
				}
			}
		}
		// The market's own schedule when it was read, including a genuine
		// fee-free market; otherwise the platform-rate fallback with the
		// caller's flat estimate as a floor, so a cheap leg with no readable
		// schedule is never under-charged. The builder fee is always charged.
		taker := PolymarketFeeRate * (1 - l.Price)
		if l.FeeKnown {
			taker = (polymarket.Market{FeeRate: l.FeeRate, FeeExponent: l.FeeExponent}).TakerFee(l.Price)
			known++
		}
		f := taker + PolymarketBuilderFeeRate
		if !l.FeeKnown {
			f = math.Max(fee, f)
		}
		if i == 0 || f < loFee {
			loFee = f
		}
		if f > hiFee {
			hiFee = f
		}
		cost += l.Price * (1 + f)
	}
	edge := payout - cost
	if cost <= 0 || edge/cost < 0.005 {
		return nil
	}
	feeSource := "assumed"
	switch {
	case known == len(legs):
		feeSource = "market"
	case known > 0:
		feeSource = "mixed"
	}
	o := &Opportunity{Kind: kind, Venue: "polymarket", EventID: e.ID, EventTitle: e.Title, URL: e.URL, Legs: legs,
		Subject: subjectOf(e.Title, eventTags(e), ""),
		Edge:    round(edge, 4), ReturnPct: round(edge/cost*100, 2), Liquidity: e.Liquidity, Why: why, Action: action}
	keys := []string{}
	for _, l := range legs {
		keys = append(keys, l.MarketID+"/"+l.Outcome)
		if o.DaysLeft == 0 {
			for _, m := range e.Markets {
				if m.ID == l.MarketID {
					o.DaysLeft = daysLeft(m.EndDate, now)
				}
			}
		}
	}
	o.ID = oppID(kind, keys...)
	sets := minSets(legs)
	o.MinUSD = round(sets*cost, 2)
	o.Title = fmt.Sprintf("%s: %+.1f%% after fees (%d legs)", short(e.Title, 70), o.ReturnPct, len(legs))
	o.Details = map[string]any{"payout_per_set": payout, "cost_per_set_after_fees": round(cost, 4), "fee_per_side": round(fee, 4), "min_sets": sets,
		"fee_per_side_effective": fmt.Sprintf("%.2f%%–%.2f%%", loFee*100, hiFee*100), "fee_source": feeSource}
	if o.DaysLeft > 0 {
		o.Details["annualized_pct"] = round(annualize(edge/cost, o.DaysLeft), 1)
	}
	o.Score = round(clamp(1000*edge/cost*sizeW(o.MinUSD*4), 0, 100), 1)
	o.Spec = basketSpec("Arb: "+e.Title, legs, o.MinUSD)
	return o
}

// ---- ladders ----

var (
	numRe    = regexp.MustCompile(`([<>≥≤↑↓]?)\s*\$?\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*([kKmMbB]?)`)
	rangeRe  = regexp.MustCompile(`\d\s*[-–]\s*\d`)
	dateLays = []string{"January 2, 2006", "January 2 2006", "Jan 2, 2006", "January 2", "Jan 2", "2006-01-02", "January 2006", "January"}
)

type rung struct {
	m     *polymarket.Market
	key   float64 // unix time or strike
	label string
}

// Ladders finds nested markets in one event priced out of order. For nested
// events A ⊂ B (A implies B), P(A) ≤ P(B); when A's YES bid exceeds B's YES
// ask, buying YES B and NO A costs under $1 and pays at least $1. One hit
// per ladder: its best pair.
func Ladders(events []polymarket.Event, fee float64, now time.Time) []Opportunity {
	var out []Opportunity
	for i := range events {
		e := &events[i]
		if e.NegRisk || isSports(e) {
			continue // exclusive outcomes are sum-to-one territory; sports groups mix lines
		}
		for _, ladder := range buildLadders(e, now) {
			var best *Opportunity
			violations := 0
			// ladder is ordered from the narrowest event (A) to the widest.
			for a := 0; a < len(ladder); a++ {
				for b := a + 1; b < len(ladder); b++ {
					A, B := ladder[a].m, ladder[b].m
					if A.BestBid <= B.BestAsk {
						continue
					}
					violations++
					legs := []Leg{
						marketLeg(B, 0, B.BestAsk),
						marketLeg(A, 1, 1-A.BestBid),
					}
					why := fmt.Sprintf("%q implies %q, so it can't be more likely, yet its YES bid %.3f is above the other's YES ask %.3f. YES on the wider market plus NO on the narrower one pays at least $1.",
						short(A.Question, 90), short(B.Question, 90), A.BestBid, B.BestAsk)
					o := ArbFromLegs(KindLadder, e, legs, 1, fee, now, why, "Buy YES on the wider rung and NO on the narrower rung (spec attached).")
					if o == nil || best != nil && o.ReturnPct <= best.ReturnPct {
						continue
					}
					o.Title = fmt.Sprintf("%s: %s vs %s, %+.1f%% after fees", short(e.Title, 60), ladder[a].label, ladder[b].label, o.ReturnPct)
					o.Details["narrow"], o.Details["wide"] = ladder[a].label, ladder[b].label
					best = o
				}
			}
			if best != nil {
				best.Details["violating_pairs"] = violations
				out = append(out, *best)
			}
		}
	}
	return out
}

// wordRe caches compiled word patterns; scanners run concurrently.
var wordRe sync.Map // string -> *regexp.Regexp

// hasWord matches whole words or phrases, so "Sunderland" isn't "under".
func hasWord(s string, words ...string) bool {
	for _, w := range words {
		v, ok := wordRe.Load(w)
		if !ok {
			v, _ = wordRe.LoadOrStore(w, regexp.MustCompile(`(?i)(^|[^\pL])`+regexp.QuoteMeta(w)+`($|[^\pL])`))
		}
		if v.(*regexp.Regexp).MatchString(s) {
			return true
		}
	}
	return false
}

// template is a market's question with its rung label taken out, so rungs
// of one ladder share it and unrelated markets in the event don't.
func template(m *polymarket.Market) string {
	q := m.Question
	label := strings.TrimSpace(strings.TrimLeft(m.GroupItem, "↑↓<>≥≤ "))
	if label != "" && strings.Contains(q, label) {
		return strings.Replace(q, label, "#", 1)
	}
	return ""
}

// buildLadders returns the event's nested rungs, narrowest first: date
// ladders ("by …" widens with time; "through …" narrows) and strike ladders
// (↑/above: higher strikes are narrower; ↓/below: lower strikes are
// narrower). Rungs must share a question template.
func buildLadders(e *polymarket.Event, now time.Time) [][]rung {
	type group struct{ dates, up, down, plain []rung }
	groups := map[string]*group{}
	var order []string
	for j := range e.Markets {
		m := &e.Markets[j]
		if !tradable(m) || m.GroupItem == "" || rangeRe.MatchString(m.GroupItem) {
			continue
		}
		// A rung past its end date may settle at any moment: its quote is a
		// resting order in a market in resolution limbo, not a tradeable leg.
		if daysLeft(m.EndDate, now) < 0 {
			continue
		}
		tpl := template(m)
		if tpl == "" {
			continue
		}
		g := groups[tpl]
		if g == nil {
			g = &group{}
			groups[tpl] = g
			order = append(order, tpl)
		}
		if t, ok := parseDate(m.GroupItem, now); ok {
			g.dates = append(g.dates, rung{m, float64(t.Unix()), m.GroupItem})
			continue
		}
		mm := numRe.FindStringSubmatch(m.GroupItem)
		if mm == nil || strings.TrimSpace(numRe.ReplaceAllString(m.GroupItem, "")) != "" {
			continue // labels must be just a number (with an arrow or unit)
		}
		v, err := strconv.ParseFloat(strings.ReplaceAll(mm[2], ",", ""), 64)
		if err != nil {
			continue
		}
		switch strings.ToLower(mm[3]) {
		case "k":
			v *= 1e3
		case "m":
			v *= 1e6
		case "b":
			v *= 1e9
		}
		r := rung{m, v, m.GroupItem}
		switch mm[1] {
		case "↑", ">", "≥":
			g.up = append(g.up, r)
		case "↓", "<", "≤":
			g.down = append(g.down, r)
		default:
			g.plain = append(g.plain, r)
		}
	}
	var out [][]rung
	asc := func(rs []rung) []rung {
		sort.Slice(rs, func(i, j int) bool { return rs[i].key < rs[j].key })
		return rs
	}
	desc := func(rs []rung) []rung {
		sort.Slice(rs, func(i, j int) bool { return rs[i].key > rs[j].key })
		return rs
	}
	for _, tpl := range order {
		g := groups[tpl]
		text := e.Title + " " + tpl
		if len(g.dates) >= 2 {
			switch {
			case hasWord(text, "through", "until", "continue", "continues", "remain", "remains", "still", "last until"):
				out = append(out, desc(g.dates)) // surviving to a later date is narrower
			case hasWord(text, "by", "before"):
				out = append(out, asc(g.dates)) // happening by an earlier date is narrower
			}
		}
		if len(g.up) >= 2 {
			out = append(out, desc(g.up))
		}
		if len(g.down) >= 2 {
			out = append(out, asc(g.down))
		}
		if len(g.plain) >= 2 {
			switch {
			case hasWord(text, "above", "over", "greater than", "more than", "at least", "reach", "hit", "exceed"):
				out = append(out, desc(g.plain))
			case hasWord(text, "below", "under", "less than", "dip", "fall to", "drop to"):
				out = append(out, asc(g.plain))
			}
		}
	}
	return out
}

func containsAny(s string, subs ...string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

// parseDate reads ladder labels such as "October 31", "December 31, 2026"
// or "June 30, 2027"; a label without a year is the next such date.
func parseDate(s string, now time.Time) (time.Time, bool) {
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "?"))
	for _, l := range dateLays {
		t, err := time.Parse(l, s)
		if err != nil {
			continue
		}
		if !strings.Contains(l, "2006") {
			t = t.AddDate(now.Year()-t.Year(), 0, 0)
			if t.Before(now.AddDate(0, 0, -2)) {
				t = t.AddDate(1, 0, 0)
			}
		}
		if l == "January" || l == "January 2006" { // a month: its last day
			t = t.AddDate(0, 1, -1)
		}
		return t, true
	}
	return time.Time{}, false
}

// ---- longshots ----

// Longshots lists cheap YES markets near their deadline that aren't rising:
// NO pays a high yield if the status quo holds. Longshots are overpriced on
// average (the favourite–longshot bias) but each needs a thesis check.
func Longshots(events []polymarket.Event, fee float64, now time.Time) []Opportunity {
	var out []Opportunity
	crypto := map[string]bool{}
	for _, e := range CryptoEvents(events) {
		crypto[e.ID] = true // priced by the volatility model instead
	}
	for i := range events {
		e := &events[i]
		if isSports(e) || crypto[e.ID] {
			continue
		}
		for j := range e.Markets {
			m := &e.Markets[j]
			if !tradable(m) || m.Liquidity < 10000 {
				continue
			}
			mid := (m.BestBid + m.BestAsk) / 2
			days := daysLeft(m.EndDate, now)
			if mid > 0.12 || mid < 0.005 || days < 1 || days > 60 || m.Change1w > 0.02 || m.Change1d > 0.01 {
				continue
			}
			noCost := (1 - m.BestBid) * (1 + fee)
			if noCost >= 1 {
				continue
			}
			ret := (1 - noCost) / noCost
			ann := annualize(ret, days)
			if ann < 15 {
				continue
			}
			o := Opportunity{ID: oppID(KindLongshot, m.ID), Kind: KindLongshot, Venue: "polymarket", EventID: e.ID, EventTitle: e.Title, URL: m.URL,
				MarketID: m.ID, Subject: subjectOf(e.Title+" "+m.Question, e.Tags, ""), Edge: round(1-noCost, 4), ReturnPct: round(ret*100, 2), DaysLeft: days, Liquidity: m.Liquidity,
				Title:   fmt.Sprintf("NO on %s at %.3f: %+.1f%% in %.0f days (%s annualized)", short(m.Question, 70), 1-m.BestBid, ret*100, days, annStr(ann)),
				Why:     fmt.Sprintf("YES trades at %.1f%% with %.0f days left and hasn't risen this week (%+.1f pts). If the status quo holds, NO returns %.1f%% after fees.", mid*100, days, m.Change1w*100, ret*100),
				Action:  "Run thesis_forecast on this market: the yield only counts if the blind forecast agrees YES is overpriced.",
				Legs:    []Leg{{MarketID: m.ID, Question: m.Question, Outcome: m.Outcomes[1], Price: 1 - m.BestBid}},
				Details: map[string]any{"yes_mid": round(mid, 4), "change_1w": m.Change1w, "annualized_pct": round(ann, 1), "volume_24h": m.Volume24h}}
			o.Score = round(clamp(100*math.Min(1, ann/200)*liqW(m.Liquidity)*0.4, 0, 100), 1)
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	if len(out) > 15 {
		out = out[:15]
	}
	return out
}

func annStr(ann float64) string {
	if ann > 1000 {
		return ">1000%"
	}
	return fmt.Sprintf("%.0f%%", ann)
}

// ---- news lag ----

const (
	// newsPerCategory is the sweep's budget in each subject: the top markets
	// by 24h volume within a category. Four covers a subject's leading
	// questions without letting any one subject fill the sweep.
	newsPerCategory = 4
	// newsCandidatesMax is the most markets one sweep may search. The news
	// backend is external and rate-limited, so the sweep stops here even if
	// the board offers more: it is a sample of the whole board's subjects,
	// not a ranking of the whole board.
	newsCandidatesMax = 32
	// newsCatalystBoost is how many markets with a live catalyst lead are
	// searched before the categorical picks. A scheduled event is where
	// fresh news most plausibly reprices a flat price, but the cap keeps
	// the news sweep from becoming the catalyst scanner.
	newsCatalystBoost = 8
	// newsConcurrency is the number of news searches in flight per scan;
	// the backend is rate-limited.
	newsConcurrency = 3
)

// newsCategory is one subject bucket of the sweep. The tag slugs mirror the
// keys of polymarket.Categories; the words are a title fallback for a
// listing that carries no tag the desk knows. rank orders classification by
// specificity: a market tagged both politics and geopolitics is swept once,
// under geopolitics, so the broad subject cannot empty the narrow one.
type newsCategory struct {
	name     string
	rank     int
	tags     []string
	prefixes []string
	suffixes []string
	words    []string
}

// newsCategories are the subjects the sweep spends its budget on, in the
// order they are filled and therefore the order budget truncation hits. They
// are the Polymarket category slugs (polymarket.Categories: politics, sports,
// crypto, finance, tech, pop-culture, geopolitics, economy, weather, ...)
// folded into the six subjects the desk has news for. Tags are read off the
// live Gamma board — every event in a 200-event read carried them — so a
// tagged market is classified by its tags and a title is only consulted when
// no known tag matches. Weather, science and pure tech events are not news
// subjects the desk trades on a lag, so they are deliberately absent: their
// budget is not spent and no other category inherits it.
var newsCategories = []newsCategory{
	{
		name: "politics", rank: 3,
		tags: []string{"politics", "election", "elections", "global-elections", "world-elections", "main-election",
			"us-presidential-election", "senate-elections", "house-elections", "midterms", "trump", "cabinet-shakeup", "resign"},
		suffixes: []string{"-election", "-elections", "-midterm", "-midterms", "-primary", "-primaries", "-caucus"},
		words: []string{"election", "elections", "electoral", "president", "presidential", "senate", "congress",
			"parliament", "prime minister", "minister", "chancellor", "governor", "mayor", "referendum", "vote",
			"votes", "impeach", "cabinet", "trump", "biden", "vance", "democrat", "democrats", "republican",
			"republicans", "midterm", "midterms", "caucus", "primary"},
	},
	{
		name: "geopolitics", rank: 2,
		tags:  []string{"geopolitics", "iran", "israel", "israel-x-iran", "trump-iran", "middle-east", "diplomacy-ceasefire", "peace-deal", "venezuela", "russia", "ukraine", "china", "taiwan", "north-korea", "gaza", "lebanon", "syria", "nato", "war", "sanctions", "military"},
		words: []string{"war", "ceasefire", "invasion", "airstrike", "sanctions", "nato", "nuclear", "diplomatic", "diplomacy", "treaty", "peace deal", "hostage", "blockade", "annex", "regime", "coup", "missile", "iran", "israel", "ukraine", "russia", "china", "taiwan", "venezuela", "north korea", "gaza", "lebanon", "syria"},
	},
	{
		name: "economy", rank: 4,
		tags:  []string{"economy", "finance", "business", "stocks", "equities", "ipos", "ipo", "commodities", "oil", "gas", "gold", "macro", "earnings", "inflation", "fed", "rates", "tariff", "tariffs", "trade", "recession", "gdp", "jobs", "unemployment", "treasury", "bonds"},
		words: []string{"inflation", "cpi", "gdp", "recession", "fed", "interest rate", "rate cut", "rate hike", "unemployment", "jobs report", "earnings", "ipo", "stock", "stocks", "s&p", "nasdaq", "dow", "oil", "gold", "tariff", "tariffs", "trade deal", "debt", "deficit", "treasury", "yield"},
	},
	{
		name: "sports", rank: 0,
		tags:  []string{"sports", "games", "esports"},
		words: []string{"vs", "championship", "grand prix", "world cup", "super bowl", "playoff", "playoffs"},
	},
	{
		name: "crypto", rank: 1,
		tags:     []string{"bitcoin", "ethereum", "solana", "xrp", "dogecoin", "altcoins", "defi", "stablecoins", "memecoins", "nft", "nfts"},
		prefixes: []string{"crypto"},
		words:    []string{"bitcoin", "btc", "ethereum", "eth", "solana", "crypto", "cryptocurrency", "stablecoin", "memecoin", "dogecoin", "xrp", "defi", "nft", "blockchain"},
	},
	{
		name: "culture", rank: 5,
		tags:  []string{"pop-culture", "culture", "movies", "movie", "celebrities", "celebrity", "box-office", "music", "tv", "television", "awards", "oscars", "grammys", "entertainment", "film", "films"},
		words: []string{"movie", "movies", "film", "box office", "actor", "actress", "album", "song", "grammy", "grammys", "oscar", "oscars", "emmy", "emmys", "celebrity", "celebrities", "music", "tv", "television", "netflix", "taylor swift", "series", "awards"},
	},
}

// newsBySpecificity is newsCategories ordered for classification: the narrow
// subject claims a market before the broad one. Budget filling keeps the
// declaration order above, so a subject's share of the sweep does not depend
// on this order.
var newsBySpecificity = func() []newsCategory {
	cs := append([]newsCategory(nil), newsCategories...)
	sort.SliceStable(cs, func(i, j int) bool { return cs[i].rank < cs[j].rank })
	return cs
}()

// newsEligible is a market the news sweep can act on: an open binary market
// with a two-sided book, not already decided or a coin flip, with a day left
// to reprice and enough liquidity for the news to matter.
func newsEligible(m *polymarket.Market, now time.Time) bool {
	mid := (m.BestBid + m.BestAsk) / 2
	return tradable(m) && mid > 0.05 && mid < 0.95 && daysLeft(m.EndDate, now) >= 1 && m.Liquidity >= 20000
}

// newsTags collects an event's tag slugs, falling back to its markets' tags
// when the listing omitted them.
func newsTags(e *polymarket.Event) map[string]bool {
	tags := map[string]bool{}
	for _, t := range e.Tags {
		tags[strings.ToLower(t)] = true
	}
	if len(tags) == 0 {
		for i := range e.Markets {
			for _, t := range e.Markets[i].Tags {
				tags[strings.ToLower(t)] = true
			}
		}
	}
	return tags
}

func tagsAny(tags map[string]bool, want ...string) bool {
	for _, w := range want {
		if tags[w] {
			return true
		}
	}
	return false
}

func tagsAnyPrefix(tags map[string]bool, prefixes ...string) bool {
	for t := range tags {
		for _, p := range prefixes {
			if strings.HasPrefix(t, p) {
				return true
			}
		}
	}
	return false
}

func tagsAnySuffix(tags map[string]bool, suffixes ...string) bool {
	for t := range tags {
		for _, s := range suffixes {
			if strings.HasSuffix(t, s) {
				return true
			}
		}
	}
	return false
}

// newsCategoryOf names the subject a market's event belongs to, "" when it
// belongs to none of the swept categories. Tags decide first, in category
// order, and only a board with no matching tag falls back to the title: a
// question mentioning "election" inside an economy event is still economy.
func newsCategoryOf(e *polymarket.Event) string {
	tags := newsTags(e)
	sports := isSports(e) || tagsAny(tags, "sports", "games", "esports")
	for _, c := range newsBySpecificity {
		if c.name == "sports" && sports {
			return c.name
		}
		if tagsAny(tags, c.tags...) || tagsAnyPrefix(tags, c.prefixes...) || tagsAnySuffix(tags, c.suffixes...) {
			return c.name
		}
	}
	for _, c := range newsBySpecificity {
		if hasWord(e.Title, c.words...) {
			return c.name
		}
	}
	return ""
}

// NewsCandidates picks the markets the news sweep searches: up to
// newsPerCategory liquid binary markets by 24h volume in each news category,
// with the markets in catalystIDs (catalyst leads, best first) ahead of them,
// capped at newsCatalystBoost, and never more than maxTotal in all (0 means
// newsCandidatesMax). The order is deterministic — catalysts in the order
// given, then the categorical picks by 24h volume with the market id breaking
// ties — so two scans of one board pick the same set in the same order.
func NewsCandidates(events []polymarket.Event, now time.Time, catalystIDs []string, maxTotal int) []polymarket.Market {
	ms, _ := newsSweep(events, now, catalystIDs, maxTotal)
	return ms
}

// newsSweep is NewsCandidates plus the number of eligible markets on the
// board, so the scanner can tell a quiet sweep from a short one.
func newsSweep(events []polymarket.Event, now time.Time, catalystIDs []string, maxTotal int) (picked []polymarket.Market, eligible int) {
	if maxTotal <= 0 {
		maxTotal = newsCandidatesMax
	}
	byID := map[string]polymarket.Market{}
	byCat := map[string][]polymarket.Market{}
	for i := range events {
		e := &events[i]
		cat := newsCategoryOf(e)
		for j := range e.Markets {
			m := e.Markets[j]
			if !newsEligible(&m, now) {
				continue
			}
			if _, dup := byID[m.ID]; dup {
				continue // one market, one search
			}
			// Every eligible market is indexed, so a catalyst lead outside
			// the six categories (a tech or AI event) is still boostable;
			// only categorised markets can be drawn by the budget.
			byID[m.ID] = m
			if cat == "" {
				continue
			}
			byCat[cat] = append(byCat[cat], m)
			eligible++
		}
	}

	seen := map[string]bool{}
	add := func(m polymarket.Market) {
		picked = append(picked, m)
		seen[m.ID] = true
	}

	// Catalyst markets first, in the catalyst scanner's own score order.
	boost := 0
	for _, id := range catalystIDs {
		if len(picked) >= maxTotal || boost >= newsCatalystBoost {
			break
		}
		m, ok := byID[id]
		if !ok || seen[id] {
			continue
		}
		add(m)
		boost++
	}

	// Then the top of each category by 24h volume. A thin category contributes
	// what it has; its leftover budget is not spent elsewhere.
	for _, c := range newsCategories {
		if len(picked) >= maxTotal {
			break
		}
		ms := byCat[c.name]
		sort.Slice(ms, func(i, j int) bool {
			if ms[i].Volume24h != ms[j].Volume24h {
				return ms[i].Volume24h > ms[j].Volume24h
			}
			return ms[i].ID < ms[j].ID
		})
		taken := 0
		for _, m := range ms {
			if taken >= newsPerCategory || len(picked) >= maxTotal {
				break
			}
			if seen[m.ID] {
				continue
			}
			add(m)
			taken++
		}
	}
	// The categorical picks read as one ranking by 24h volume (the id breaks
	// ties); which markets were picked is still the per-category budget above.
	sort.Slice(picked[boost:], func(i, j int) bool {
		a, b := picked[boost:][i], picked[boost:][j]
		if a.Volume24h != b.Volume24h {
			return a.Volume24h > b.Volume24h
		}
		return a.ID < b.ID
	})
	return picked, eligible
}

// NewsQuery turns a market question into a news search.
func NewsQuery(q string) string {
	q = strings.TrimSuffix(strings.TrimSpace(q), "?")
	for _, p := range []string{"Will ", "will "} {
		q = strings.TrimPrefix(q, p)
	}
	return q
}

// NewsLag flags a burst of news (at least four stories in six hours and
// twice the market's usual six-hour rate over the prior 18 hours) while the
// price barely moved: the news may not be priced yet. Perennial topics with
// a steady stream of stories don't count.
func NewsLag(ms []polymarket.Market, news map[string][]research.Item, now time.Time) []Opportunity {
	var out []Opportunity
	for i := range ms {
		m := &ms[i]
		var fresh []research.Item
		before := 0
		for _, it := range news[m.ID] {
			if it.Time.IsZero() {
				continue
			}
			switch age := now.Sub(it.Time); {
			case age <= 6*time.Hour && age >= -time.Hour:
				fresh = append(fresh, it)
			case age > 6*time.Hour && age <= 24*time.Hour:
				before++
			}
		}
		baseline := float64(before) / 3 // stories per 6 hours before the window
		if len(fresh) < 4 || float64(len(fresh)) < 2*baseline || math.Abs(m.Change1h) > 0.01 || math.Abs(m.Change1d) > 0.03 {
			continue
		}
		research.SortNewest(fresh)
		var heads []map[string]string
		for k, it := range fresh {
			if k == 3 {
				break
			}
			heads = append(heads, map[string]string{"title": it.Title, "url": it.URL, "source": it.Source, "time": it.Time.UTC().Format("01-02 15:04")})
		}
		mid := (m.BestBid + m.BestAsk) / 2
		o := Opportunity{ID: oppID(KindNewsLag, m.ID), Kind: KindNewsLag, Venue: "polymarket", EventID: m.EventID, EventTitle: m.EventTitle, URL: m.URL,
			MarketID: m.ID, Subject: subjectOf(m.Question+" "+m.EventTitle, m.Tags, ""), DaysLeft: daysLeft(m.EndDate, now), Liquidity: m.Liquidity,
			Title:   fmt.Sprintf("%d stories in 6h, price flat: %s", len(fresh), short(m.Question, 80)),
			Why:     fmt.Sprintf("%d news items in the last 6 hours, but YES (%.1f%%) moved only %+.1f pts in 1h and %+.1f pts in 24h.", len(fresh), mid*100, m.Change1h*100, m.Change1d*100),
			Action:  "Read the headlines; if they change the odds, run thesis_forecast before the market catches up.",
			Details: map[string]any{"fresh_items": len(fresh), "baseline_per_6h": round(baseline, 1), "headlines": heads, "yes_mid": round(mid, 4)}}
		o.Score = round(clamp(100*math.Min(1, float64(len(fresh))/10)*liqW(m.Liquidity)*0.5, 0, 100), 1)
		out = append(out, o)
	}
	return out
}
