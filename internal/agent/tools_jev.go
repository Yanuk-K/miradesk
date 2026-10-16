package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/thesis"
	"github.com/Yanuk-K/miradesk/internal/typesafe"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// Jev-backed judgments, modelled on Miramarket's text-to-strategy pipeline
// (apps/api/src/lib/jev-*.ts, market-relations.ts) and the mira_jev
// prototype: Jev answers typed questions, code owns policy and thresholds.

func jevTools() []*Tool {
	return []*Tool{
		{
			Name: "polymarket_judge", Label: "Judging market with Jev",
			Description: "Independent fair-value check for a Polymarket market using TypeSafe Jev: gathers news/social/comment evidence, keeps relevant items, then asks Jev for P(YES) WITHOUT showing it the market price, plus evidence direction, strength, mood, hype and recency. Code computes edge vs the market price and a trade decision with floor-rule take-profit/stop levels. Requires TYPESAFE_API_KEY.",
			Schema: schema([]string{"market"}, map[string]string{"market": "string|Market id/slug/URL or description", "evidence_query": "string|Search query for evidence (default: the market question)",
				"days": "integer|Evidence lookback (default 7)", "min_edge": "number|Edge needed to act (default 0.15)"}),
			Handler: polymarketJudge, Timeout: 120 * time.Second,
		},
		{
			Name: "market_drivers", Label: "Mapping market drivers with Jev",
			Description: "Relationship map for a Polymarket position using TypeSafe Jev: searches related markets (you supply related_topics), scores how much each would move the target, filters same-question/bracket duplicates, then builds a scenario table to estimate the driver-implied probability, each driver's effect and thesis-break risk. Suggests a hedge leg and a thesis-break exit_when for strategy_create. Requires TYPESAFE_API_KEY.",
			Schema: schema([]string{"market", "related_topics"}, map[string]string{"market": "string|Target market id/slug/URL or description",
				"related_topics": "string[]|2-4 topics whose markets could drive the target (e.g. 'Fed rate cut', 'CPI', 'recession')",
				"side":           "string(YES,NO)|Side the user holds or wants (default YES)"}),
			Handler: marketDrivers, Timeout: 120 * time.Second,
		},
	}
}

func requireJev(c *Call) (*typesafe.Client, error) {
	j := c.A.d.Jev
	if !j.Enabled() {
		return nil, errors.New("TypeSafe Jev is not configured (set TYPESAFE_API_KEY); reason from the evidence yourself instead")
	}
	return j, nil
}

func findPM(c *Call, ref string) (*polymarket.Market, error) {
	m, _, err := c.A.d.Markets.FindPolymarket(c.Ctx, ref)
	return m, err
}

// ---------- polymarket_judge ----------

func polymarketJudge(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Market        string  `json:"market"`
		EvidenceQuery string  `json:"evidence_query"`
		Days          int     `json:"days"`
		MinEdge       float64 `json:"min_edge"`
	}](args)
	if err != nil {
		return nil, err
	}
	jev, err := requireJev(c)
	if err != nil {
		return nil, err
	}
	if a.Days <= 0 {
		a.Days = 7
	}
	if a.MinEdge <= 0 {
		a.MinEdge = 0.15
	}
	m, err := findPM(c, a.Market)
	if err != nil {
		return nil, err
	}
	if len(m.Outcomes) != 2 {
		return nil, fmt.Errorf("polymarket_judge needs a binary market; %q has outcomes %v", m.Question, m.Outcomes)
	}
	q := a.EvidenceQuery
	if q == "" {
		q = m.Question
	}
	// Evidence: news + social + market comments, gathered in parallel.
	rh := c.A.d.Research
	var mu sync.Mutex
	var items []research.Item
	var wg sync.WaitGroup
	add := func(xs []research.Item, _ []string) { mu.Lock(); items = append(items, xs...); mu.Unlock() }
	wg.Add(3)
	go func() {
		defer wg.Done()
		add(rh.News(c.Ctx, q, research.NewsOptions{Days: a.Days, Limit: 30, Crypto: true}))
	}()
	go func() {
		defer wg.Done()
		add(rh.Social(c.Ctx, q, research.SocialOptions{Days: a.Days, Limit: 20, Sources: []string{"reddit", "bluesky", "hn"}}))
	}()
	go func() {
		defer wg.Done()
		if m.EventID == "" {
			return
		}
		cs, err := c.A.d.Markets.PM.Comments(c.Ctx, m.EventID, 15)
		if err != nil {
			return
		}
		var xs []research.Item
		for _, cm := range cs {
			t, _ := time.Parse(time.RFC3339, cm.Time)
			xs = append(xs, research.Item{Source: "polymarket_comments", Kind: "social", Text: cm.Body, Time: t})
		}
		add(xs, nil)
	}()
	wg.Wait()
	items = research.Dedupe(items)
	if len(items) > 40 {
		research.SortNewest(items)
		items = items[:40]
	}
	target := map[string]any{"question": m.Question, "event": m.EventTitle}

	// Pass 1: relevance of each item to how the market resolves.
	var evidence []map[string]any
	var kept []research.Item
	if len(items) > 0 {
		var list []map[string]any
		qs := map[string]typesafe.Question{}
		for i, it := range items {
			list = append(list, map[string]any{"text": short(it.Body(), 400), "source": it.Source, "published": dateOr(it.Time)})
			qs[fmt.Sprintf("rel_%d", i)] = typesafe.Noul(map[string]string{
				"question": fmt.Sprintf("Does the item at `items[%d]` report news, facts, or data that would help predict how `target.question` resolves?", i),
				"note":     "It must be about the same subject and the same kind of outcome as the target. A passing mention of a keyword in an unrelated story does not count.",
			}, "The item reports something that changes how likely the target's YES outcome is.", "The item is unrelated, off-topic, or only shares a keyword with the target.")
		}
		c.Status(fmt.Sprintf("Jev: checking relevance of %d evidence items", len(items)))
		resp, err := jev.Ask(c.Ctx, "evidence-relevance", map[string]any{"target": target, "items": list}, qs)
		if err != nil {
			return nil, fmt.Errorf("jev relevance: %w", err)
		}
		type scored struct {
			it  research.Item
			rel float64
		}
		var ss []scored
		for i, it := range items {
			if rel := resp.NoulOr(fmt.Sprintf("rel_%d", i), 0); rel >= 0.5 {
				ss = append(ss, scored{it, rel})
			}
		}
		sort.SliceStable(ss, func(i, j int) bool { return ss[i].rel > ss[j].rel })
		for i, s := range ss {
			if i >= 12 {
				break
			}
			kept = append(kept, s.it)
			evidence = append(evidence, map[string]any{"text": thesis.ScrubOdds(short(s.it.Body(), 500), s.it.Source == "polymarket_comments"), "source": s.it.Source, "published": dateOr(s.it.Time)})
		}
	}

	// Pass 2: judge the market with its price withheld.
	state := map[string]any{
		"market":   map[string]any{"title": m.EventTitle, "question": m.Question, "rules": short(m.Description, 700), "resolution_deadline": dateOnly(m.EndDate), "today": time.Now().UTC().Format("2006-01-02")},
		"evidence": evidence,
	}
	qs := map[string]typesafe.Question{
		"yes_probability": typesafe.Noul("Based on `evidence` and general knowledge, will `market.question` resolve YES under `market.rules` by `market.resolution_deadline`?",
			"The YES outcome described in `market.question` will happen.", "The YES outcome will not happen; the market resolves NO."),
		"direction": typesafe.Choice("Taken together, which outcome of `market.question` does `evidence` make more likely than someone with no news would assume?", map[string]string{
			"supports_yes": "The evidence points toward the YES outcome happening.",
			"supports_no":  "The evidence points toward the YES outcome NOT happening.",
			"neutral":      "The evidence is mixed, silent, or does not move the odds either way.",
		}),
		"strength": typesafe.Score("How strong is `evidence` as a basis for predicting `market.question`?",
			"Nothing in the evidence addresses the question.", "Only indirect hints, speculation, or tangential context.",
			"Some direct reporting on the question, but incomplete, dated, or from weak sources.", "Specific, recent, credible reporting that bears directly on the question."),
		"sentiment": typesafe.Score("What is the overall mood of `evidence` toward the subject of `market.question`?",
			"Very negative: fear, anger, or collapse narratives dominate.", "Somewhat negative or skeptical.", "Neutral, mixed, or purely factual.",
			"Somewhat positive or optimistic.", "Very positive: enthusiasm, hype, or celebration dominates."),
		"hype": typesafe.Noul("Is `evidence` mostly speculation, rumor, price-prediction hype, or promotion rather than reported facts?",
			"Most items are speculation, rumor, or promotional content.", "Most items report concrete facts, events, or data."),
		"recent": typesafe.Noul("Does `evidence` mostly describe developments from the past few days, rather than old background or evergreen content?",
			"Most items are about very recent developments.", "Most items are older background or timeless content."),
	}
	c.Status("Jev: judging the market (price withheld)")
	resp, err := jev.Ask(c.Ctx, "judge-market", state, qs)
	if err != nil {
		return nil, fmt.Errorf("jev judge: %w", err)
	}
	p := resp.NoulOr("yes_probability", math.NaN())
	dir, _ := resp.Get("direction")
	strength, _ := resp.Get("strength")
	mood, _ := resp.Get("sentiment")
	hype, recent := resp.NoulOr("hype", 0), resp.NoulOr("recent", 0)

	// Policy (code): edge per side vs live prices (mira_jev strategy.go decide()).
	yesPx, noPx := m.Prices[0], m.Prices[1]
	if m.BestAsk > 0 {
		yesPx = m.BestAsk // what a buyer actually pays
	}
	edgeYes, edgeNo := p-yesPx, (1-p)-noPx
	side, edge, entry := "YES", edgeYes, yesPx
	if edgeNo > edgeYes {
		side, edge, entry = "NO", edgeNo, noPx
	}
	var reasons []string
	act := true
	if math.IsNaN(p) {
		act = false
		reasons = append(reasons, "no probability returned")
	}
	if edge < a.MinEdge {
		act = false
		reasons = append(reasons, fmt.Sprintf("edge %.3f below %.2f", edge, a.MinEdge))
	}
	if strength.Score < 1.5 {
		act = false
		reasons = append(reasons, fmt.Sprintf("evidence strength %.2f < 1.5", strength.Score))
	}
	if hype > 0.7 {
		act = false
		reasons = append(reasons, fmt.Sprintf("evidence is mostly hype (%.2f)", hype))
	}
	if (side == "YES" && dir.Choice == "supports_no") || (side == "NO" && dir.Choice == "supports_yes") {
		act = false
		reasons = append(reasons, "evidence direction contradicts the edge")
	}
	if entry < 0.03 || entry > 0.97 {
		act = false
		reasons = append(reasons, "entry price outside 0.03-0.97")
	}
	tp, sl := typesafe.FloorThreshold(entry, true), typesafe.FloorThreshold(entry, false)

	rows := []map[string]any{
		{"judgment": "Jev P(YES) — price withheld", "value": r(p, 3)},
		{"judgment": "Market YES price (ask)", "value": r(yesPx, 3)},
		{"judgment": "Edge YES / NO", "value": fmt.Sprintf("%+.3f / %+.3f", edgeYes, edgeNo)},
		{"judgment": "Evidence direction", "value": fmt.Sprintf("%s (conf %.2f)", dir.Choice, dir.Confidence)},
		{"judgment": "Evidence strength (0-3)", "value": r(strength.Score, 2)},
		{"judgment": "Mood (0 very neg – 4 very pos)", "value": r(mood.Score, 2)},
		{"judgment": "Hype / Recent", "value": fmt.Sprintf("%.2f / %.2f", hype, recent)},
		{"judgment": "Relevant evidence items", "value": len(kept)},
		{"judgment": "Decision", "value": map[bool]string{true: "TRADE " + side, false: "PASS"}[act]},
	}
	_ = c.Out.Table(c.Name("Jev judgment: "+short(m.Question, 40)), m.Question, rows)
	for _, it := range kept {
		c.CiteWeb(short(it.Body(), 90), it.URL)
	}
	out := map[string]any{
		"market": m.Question, "market_id": m.ID, "url": m.URL,
		"jev_p_yes": r(p, 3), "market_yes_price": r(yesPx, 3), "market_no_price": r(noPx, 3),
		"edge_yes": r(edgeYes, 3), "edge_no": r(edgeNo, 3), "direction": dir.Choice, "direction_confidence": r(dir.Confidence, 2),
		"evidence_strength_0_3": r(strength.Score, 2), "mood_0_4": r(mood.Score, 2), "hype": r(hype, 2), "recent": r(recent, 2),
		"relevant_evidence": llmItems(kept, 12), "decision": map[bool]string{true: "trade", false: "pass"}[act], "side": side, "reasons": reasons,
		"note": "Jev's probability is one calibrated signal, not ground truth; combine with your own reading of the rules and sources.",
	}
	if act {
		out["suggested_leg"] = map[string]any{"venue": "polymarket", "market": m.ID, "outcome": m.Outcomes[map[string]int{"YES": 0, "NO": 1}[side]],
			"take_profits": []map[string]any{{"threshold": tp}}, "stop_loss": map[string]any{"threshold": sl}}
		out["levels_rule"] = "take-profit = halfway to 1, stop = half the entry (Miramarket floor rule)"
	}
	return out, nil
}

func dateOr(t time.Time) string {
	if t.IsZero() {
		return "unknown"
	}
	return t.Format("2006-01-02")
}

// ---------- market_drivers ----------

func marketDrivers(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Market        string   `json:"market"`
		RelatedTopics []string `json:"related_topics"`
		Side          string   `json:"side"`
	}](args)
	if err != nil {
		return nil, err
	}
	jev, err := requireJev(c)
	if err != nil {
		return nil, err
	}
	m, err := findPM(c, a.Market)
	if err != nil {
		return nil, err
	}
	side := strings.ToUpper(a.Side)
	if side != "NO" {
		side = "YES"
	}
	price := m.YesPrice
	if side == "NO" && len(m.Prices) > 1 {
		price = m.Prices[1]
	}
	// Candidate drivers: open markets from related-topic searches.
	var cands []polymarket.Market
	perEvent := map[string]int{}
	seen := map[string]bool{m.ID: true}
	for _, topic := range a.RelatedTopics[:min(len(a.RelatedTopics), 4)] {
		found, err := c.A.d.Markets.PM.Search(c.Ctx, topic, 10, false)
		if err != nil {
			continue
		}
		for _, x := range found {
			if seen[x.ID] || x.EventID == m.EventID || x.YesPrice < 0.1 || x.YesPrice > 0.9 || perEvent[x.EventID] >= 2 || len(x.TokenIDs) == 0 {
				continue
			}
			seen[x.ID] = true
			perEvent[x.EventID]++
			cands = append(cands, x)
			if len(cands) >= 24 {
				break
			}
		}
	}
	if len(cands) == 0 {
		return map[string]any{"drivers": []any{}, "note": "No open related markets found for these topics; try broader related_topics."}, nil
	}
	target := map[string]any{"question": m.Question, "event": m.EventTitle, "position": fmt.Sprintf("holds %s at %d%%", side, int(math.Round(price*100)))}
	var list []map[string]any
	qs := map[string]typesafe.Question{}
	for i, x := range cands {
		list = append(list, map[string]any{"event": x.EventTitle, "question": x.Question, "yes_price_pct": int(math.Round(x.YesPrice * 100))})
		qs[fmt.Sprintf("inf_%d", i)] = typesafe.Score(fmt.Sprintf("If the market at `candidates[%d]` resolved (either way), how much would that change the probability that `target.question` resolves YES?", i),
			"Unrelated: its outcome has no bearing on the target.", "Weak: same broad topic, but its outcome would barely move the target's odds.",
			"Moderate: its outcome would noticeably raise or lower the target's odds.", "Strong: its outcome largely determines, precludes, or is the same event as the target.")
		qs[fmt.Sprintf("same_%d", i)] = typesafe.Noul(fmt.Sprintf("Does the market at `candidates[%d]` ask about the same underlying thing as `target.question` -- the same asset's price, or the same institution's same kind of decision -- only at another level, count, meeting, or time window?", i),
			"It tracks the same underlying price or decision as the target.", "It tracks a different event, decision, institution, or asset whose outcome feeds into the target.")
		qs[fmt.Sprintf("bracket_%d", i)] = typesafe.Noul(fmt.Sprintf("Is the market at `candidates[%d]` one narrow range or exact value out of a set of mutually-exclusive ranges for one quantity on one date (a \"bracket\"), rather than a cumulative threshold or a yes/no event?", i),
			"It is one bracket of a partition.", "It is a cumulative threshold or a standalone yes/no event.")
	}
	c.Status(fmt.Sprintf("Jev: rating %d candidate drivers", len(cands)))
	resp, err := jev.Ask(c.Ctx, "rank-drivers", map[string]any{"target": target, "candidates": list}, qs)
	if err != nil {
		return nil, fmt.Errorf("jev drivers: %w", err)
	}
	type driver struct {
		m                  polymarket.Market
		inf, same, bracket float64
	}
	var all []driver
	for i, x := range cands {
		inf, _ := resp.Get(fmt.Sprintf("inf_%d", i))
		all = append(all, driver{x, inf.Score, resp.NoulOr(fmt.Sprintf("same_%d", i), 0), resp.NoulOr(fmt.Sprintf("bracket_%d", i), 0)})
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].inf > all[j].inf })
	var picked []driver
	usedEvent := map[string]bool{}
	var table []map[string]any
	for _, d := range all {
		ok := d.inf >= 1.5 && d.same < 0.5 && d.bracket < 0.5 && !usedEvent[d.m.EventID] && len(picked) < 2
		if ok {
			picked = append(picked, d)
			usedEvent[d.m.EventID] = true
		}
		if len(table) < 12 {
			table = append(table, map[string]any{"market": short(d.m.Question, 80), "yes_pct": r(d.m.YesPrice*100, 1), "influence_0_3": r(d.inf, 2),
				"same_question": r(d.same, 2), "bracket": r(d.bracket, 2), "driver": ok, "id": d.m.ID})
		}
	}
	_ = c.Out.Table(c.Name("Drivers of: "+short(m.Question, 40)), "Jev-rated related markets", table)
	out := map[string]any{"target": m.Question, "target_id": m.ID, "position": target["position"], "candidates": table}
	if len(picked) == 0 {
		out["note"] = "No strong, distinct drivers found (influence ≥ 1.5, not the same question, not a bracket)."
		return out, nil
	}

	// Scenario table: P(target YES | each YES/NO combination of drivers).
	var drivers []map[string]any
	for _, d := range picked {
		drivers = append(drivers, map[string]any{"question": d.m.Question, "event": d.m.EventTitle, "yes_price_pct": int(math.Round(d.m.YesPrice * 100))})
	}
	k := len(picked)
	sq := map[string]typesafe.Question{}
	keys := []string{}
	for mask := 0; mask < 1<<k; mask++ {
		key := ""
		assume := map[string]string{}
		for i := 0; i < k; i++ {
			if mask&(1<<i) != 0 {
				key += "Y"
				assume[fmt.Sprintf("drivers[%d]", i)] = "resolves YES"
			} else {
				key += "N"
				assume[fmt.Sprintf("drivers[%d]", i)] = "resolves NO"
			}
		}
		keys = append(keys, key)
		sq["s_"+key] = typesafe.Noul(map[string]any{"assume": assume, "question": "Taking `assume` as settled fact, will `target.question` resolve YES?"},
			"Under these assumptions the target's YES outcome happens.", "Under these assumptions the target resolves NO.")
	}
	sq["thesis_break_risk"] = typesafe.Noul("Is there a realistic path in which `target.position` loses because one of `drivers` resolves the way that works against it?",
		"Yes, a plausible sequence of events breaks the position through one of the drivers.", "No, the position is robust to the drivers.")
	c.Status("Jev: building scenario table")
	sr, err := jev.Ask(c.Ctx, "scenario-table", map[string]any{"target": target, "drivers": drivers}, sq)
	if err != nil {
		return nil, fmt.Errorf("jev scenarios: %w", err)
	}
	implied := 0.0
	var scen []map[string]any
	condP := map[string]float64{}
	for _, key := range keys {
		prior := 1.0
		for i, ch := range key {
			if ch == 'Y' {
				prior *= picked[i].m.YesPrice
			} else {
				prior *= 1 - picked[i].m.YesPrice
			}
		}
		pk := sr.NoulOr("s_"+key, 0.5)
		condP[key] = pk
		implied += prior * pk
		scen = append(scen, map[string]any{"scenario": key, "prior": r(prior, 3), "p_target_yes": r(pk, 3)})
	}
	effects := make([]float64, k)
	for i := range picked {
		var ySum, nSum float64
		var yN, nN int
		for key, pk := range condP {
			if key[i] == 'Y' {
				ySum, yN = ySum+pk, yN+1
			} else {
				nSum, nN = nSum+pk, nN+1
			}
		}
		effects[i] = ySum/float64(max(yN, 1)) - nSum/float64(max(nN, 1))
	}
	risk := sr.NoulOr("thesis_break_risk", 0)
	var drvOut []map[string]any
	strongest := 0
	for i, d := range picked {
		drvOut = append(drvOut, map[string]any{"market": d.m.Question, "id": d.m.ID, "yes_price": d.m.YesPrice, "influence_0_3": r(d.inf, 2), "effect_on_target_yes": r(effects[i], 3)})
		if math.Abs(effects[i]) > math.Abs(effects[strongest]) {
			strongest = i
		}
	}
	targetYes := m.YesPrice
	out["drivers"] = drvOut
	out["scenarios"] = scen
	out["driver_implied_p_yes"] = r(implied, 3)
	out["market_p_yes"] = r(targetYes, 3)
	out["gap_vs_market"] = r(implied-targetYes, 3)
	out["thesis_break_risk"] = r(risk, 2)

	// Suggestions (code policy, Miramarket market-relations.ts).
	d := picked[strongest]
	eff := effects[strongest]
	hurtsIfYes := (side == "YES" && eff < 0) || (side == "NO" && eff > 0)
	if risk >= 0.35 && d.inf >= 1.5 && math.Abs(eff) >= 0.1 {
		op := "below"
		if hurtsIfYes {
			op = "above"
		}
		out["suggested_exit_when"] = map[string]any{"venue": "polymarket", "market": d.m.ID, "outcome": "Yes", "signal": "probability", "op": op,
			"threshold": typesafe.FloorThreshold(d.m.YesPrice, op == "above")}
		hedgeOutcome := "No"
		if hurtsIfYes {
			hedgeOutcome = "Yes"
		}
		out["suggested_hedge_leg"] = map[string]any{"venue": "polymarket", "market": d.m.ID, "outcome": hedgeOutcome, "allocation_pct": 25}
	}
	return out, nil
}

// critic asks Jev whether a compiled strategy does what the user asked.
func critic(c *Call, userRequest, flow string, principal float64) map[string]any {
	jev := c.A.d.Jev
	if !jev.Enabled() || strings.TrimSpace(userRequest) == "" {
		return nil
	}
	state := map[string]any{"user_request": userRequest, "strategy": map[string]any{"flow": flow, "principal_usd": principal}}
	kinds := map[string]string{
		"wrong_market":      "Does `strategy.flow` trade or watch a different market, asset or event than the one `user_request` asks for?",
		"wrong_direction":   "Does `strategy.flow` take the opposite side (YES vs NO, long vs short, above vs below) of what `user_request` asks for?",
		"missing_exit":      "Does `user_request` ask for an exit, take-profit, stop-loss or deadline that `strategy.flow` does not contain?",
		"missing_condition": "Does `user_request` ask to wait for a condition or trigger before acting that `strategy.flow` does not contain?",
		"wrong_amount":      "Does `strategy.principal_usd` or the split between legs contradict an amount or percentage stated in `user_request`?",
		"extra_behavior":    "Does `strategy.flow` add trades or conditions that `user_request` did not ask for and that change its risk?",
	}
	qs := map[string]typesafe.Question{"matches": typesafe.Noul("Does `strategy.flow` do what `user_request` asks for, in substance?",
		"The strategy implements the request's markets, sides, conditions, exits and amounts.", "The strategy misses or contradicts something material in the request.")}
	for k, q := range kinds {
		qs[k] = typesafe.Noul(q, "Yes, this mismatch is present.", "No, this aspect matches the request.")
	}
	resp, err := jev.Ask(c.Ctx, "strategy-critic", state, qs)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	issues := []string{}
	for k := range kinds {
		if resp.NoulOr(k, 0) >= 0.5 {
			issues = append(issues, k)
		}
	}
	sort.Strings(issues)
	return map[string]any{"matches_request": r(resp.NoulOr("matches", 0), 2), "possible_issues": issues}
}
