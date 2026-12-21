package thesis

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/llm"
	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/typesafe"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// Completer is the LLM call the pipeline needs (llm.Client.Complete).
type Completer interface {
	Complete(ctx context.Context, model, system, user string, jsonMode bool) (string, error)
}

// Searcher gathers evidence (research.Hub).
type Searcher interface {
	News(ctx context.Context, query string, o research.NewsOptions) ([]research.Item, []string)
	WebSearch(ctx context.Context, query string, limit int, topic string, days int) ([]research.WebResult, string, error)
}

type Pipeline struct {
	LLM Completer
	// Models give the blind forecasts (each answers with an outside-view and
	// an inside-view prompt); FrameModel does the cheap framing step.
	Models     []string
	FrameModel string
	Search     Searcher
	Jev        *typesafe.Client // optional extra forecaster
	// Resolve finds a Polymarket market named by a red-team invalidation.
	Resolve func(ctx context.Context, ref string) (*polymarket.Market, error)
	// Anchor returns the deterministic barrier probability for a threshold
	// market and the volatility input behind it. ok=false means "this market
	// has no objective reference; use the LLM as-is".
	Anchor func(ctx context.Context, question string, endDate time.Time) (VolInput, bool)
	Status func(msg string)
	Now    func() time.Time
	// RetryDelay spaces sample retries (default 1 s).
	RetryDelay time.Duration
}

type Options struct {
	Claim   string  // the user's thesis in their words (optional)
	Days    int     // evidence lookback (default 14)
	Rounds  int     // samples per model and view (default 1)
	FeeRate float64 // per side
	// MinEdge is the legacy cents-only gate, in USD per share. When > 0 it
	// replaces both newer gates so an explicit override keeps the old
	// behaviour.
	MinEdge float64
	// MinEdgeCents is the absolute per-share floor (default 0.01) that keeps a
	// dust-price contract from qualifying on a meaningless ROI.
	MinEdgeCents float64
	// MinEdgeROI is the required return on the capital actually committed,
	// (p - ask - fees)/ask (default 0.08). Both gates must pass.
	MinEdgeROI float64
	// MinAnnualizedPct lets a short-dated trade clear the return bar on the
	// return it earns per unit of time (default 150%).
	MinAnnualizedPct float64
	Bankroll         float64
	Weight           float64  // blend weight override (0 = by liquidity)
	Lessons          []string // from earlier resolved theses on related markets
	Resolved         int      // resolved theses so far (calibration flag + blend/size caps)
	// PriorPBlind is the previous blind median when this forecast overwrites
	// an open thesis on the same market. The swing |PBlind - PriorPBlind| is
	// recorded and blocks sizing when it exceeds MaxReforecastSwing.
	PriorPBlind *float64
	// PremiumSeries is recent daily YES-premium closes (oldest first) when the
	// caller has them. A non-barrier thesis needs it (or its own
	// PremiumVolDaily) for VolStop; without one it holds to resolution.
	PremiumSeries []float64
}

// edgeGate applies the defaults and the legacy override.
func (o *Options) edgeGate() Gate {
	if o.MinEdge > 0 {
		return Gate{MinEdgeCents: o.MinEdge, LegacyCents: true} // explicit cents-only override
	}
	if o.MinEdgeCents <= 0 {
		o.MinEdgeCents = 0.01
	}
	if o.MinEdgeROI <= 0 {
		o.MinEdgeROI = 0.08
	}
	if o.MinAnnualizedPct <= 0 {
		o.MinAnnualizedPct = 150
	}
	return Gate{MinEdgeCents: o.MinEdgeCents, MinEdgeROI: o.MinEdgeROI, MinAnnualizedPct: o.MinAnnualizedPct}
}

func (p *Pipeline) status(msg string) {
	if p.Status != nil {
		p.Status(msg)
	}
}

func (p *Pipeline) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// Forecast runs framing → evidence → blind samples → aggregation → pricing
// → red team on a binary market. It never shows the market price to a model.
func (p *Pipeline) Forecast(ctx context.Context, m *polymarket.Market, o Options) (*Thesis, error) {
	if len(m.Outcomes) != 2 || len(m.Prices) != 2 {
		return nil, fmt.Errorf("theses need a binary market; %q has outcomes %v", m.Question, m.Outcomes)
	}
	if m.Closed {
		return nil, fmt.Errorf("%q is closed", m.Question)
	}
	p.Models = dedupe(p.Models)
	if len(p.Models) < 2 {
		return nil, fmt.Errorf("thesis_forecast needs at least two distinct forecast models (configure LLM_MODELS or LLM_FORECAST_MODELS); got %v", p.Models)
	}
	if o.Days <= 0 {
		o.Days = 14
	}
	if o.Rounds <= 0 {
		o.Rounds = 1
	}
	gate := o.edgeGate()
	now := p.now().UTC()
	t := &Thesis{Status: StatusForecast, Claim: strings.TrimSpace(o.Claim), MarketID: m.ID, Question: m.Question, EventID: m.EventID,
		EventTitle: m.EventTitle, URL: m.URL, Outcomes: m.Outcomes, TokenIDs: m.TokenIDs, EndDate: m.EndDate, FeeRate: o.FeeRate,
		ForecastAt: now.Format("2006-01-02 15:04"), Lessons: o.Lessons, Models: p.Models, Anchor: "none", PremiumSeries: o.PremiumSeries,
		ResolvedTheses: o.Resolved}
	end, endErr := time.Parse(time.RFC3339, m.EndDate)
	if endErr == nil {
		t.DaysLeft = round(end.Sub(now).Hours()/24, 1)
	}
	var frameMS, gatherMS, sampleMS, redMS int64
	defer func() {
		slog.Info("thesis forecast", "question", m.Question,
			"frame_ms", frameMS, "gather_ms", gatherMS, "sample_ms", sampleMS, "red_ms", redMS)
	}()

	// 1. Framing: resolution, status quo, reference class, queries.
	p.status("Framing the question (price withheld)")
	frameStart := time.Now()
	fr, err := p.frame(ctx, m, now)
	frameMS = time.Since(frameStart).Milliseconds()
	if err != nil {
		return nil, fmt.Errorf("framing: %w", err)
	}
	t.Resolution, t.ReferenceClass, t.BaseRate, t.SubQuestions = fr.Resolution, fr.ReferenceClass, fr.BaseRate, fr.SubQuestions
	if t.Claim == "" {
		t.Claim = m.Question
	}

	// 2. Evidence.
	p.status(fmt.Sprintf("Gathering evidence (%d queries)", len(fr.Queries)+1))
	gatherStart := time.Now()
	t.Evidence = p.gather(ctx, m, fr, o.Days)
	gatherMS = time.Since(gatherStart).Milliseconds()

	// 3. Blind samples.
	p.status(fmt.Sprintf("Forecasting blind: %d models × outside/inside view", len(p.Models)))
	sampleStart := time.Now()
	t.Samples = p.sample(ctx, t, o, now)
	sampleMS = time.Since(sampleStart).Milliseconds()
	med, iqr, ext, n := Aggregate(t.Samples)
	if n == 0 {
		return nil, fmt.Errorf("no forecast sample succeeded: %s", firstErr(t.Samples))
	}
	t.PBlind, t.IQR, t.PExt = round(med, 4), round(iqr, 4), round(ext, 4)

	// Anchor the blind prior to the deterministic barrier, when the market has
	// an objective threshold and a perp mark plus a volatility input (ATR for
	// touch markets, close vol for settlement) are available.
	t.PLLMRaw = t.PBlind
	if p.Anchor != nil && endErr == nil {
		p.status("Checking the deterministic barrier model")
		if v, ok := p.Anchor(ctx, m.Question, end); ok && !math.IsNaN(v.P) && v.P > 0 {
			t.PDet, t.Vol, t.Anchor = round(v.P, 4), round(v.Vol, 4), "barrier"
			t.VolSource, t.VolNote = v.Source, v.Note
			t.BarrierKind = v.Kind
			if t.VolSource == "" {
				t.VolSource = "close" // a callback that does not name its input
			}
			t.PBlind, t.Clamped = anchorBlind(t.PLLMRaw, v.P)
		}
	}
	if o.PriorPBlind != nil && *o.PriorPBlind > 0 && *o.PriorPBlind < 1 {
		t.PriorPBlind = round(*o.PriorPBlind, 4)
		t.PBlindSwing = round(math.Abs(t.PBlind-*o.PriorPBlind), 4)
	}

	// 4. Pricing in code.
	yes := m.Prices[0]
	t.AskYes, t.AskNo = m.BestAsk, 0
	if t.AskYes <= 0 {
		t.AskYes = yes
	}
	if m.BestBid > 0 {
		t.AskNo = 1 - m.BestBid
	} else {
		t.AskNo = 1 - yes
	}
	t.PMarket = yes
	if m.BestBid > 0 && m.BestAsk > 0 {
		t.PMarket = (m.BestBid + m.BestAsk) / 2
	}
	t.PMarket = round(t.PMarket, 4)
	if m.BestAsk > 0 && m.BestBid > 0 {
		t.Spread = round(m.BestAsk-m.BestBid, 4)
	}
	t.Liquidity, t.Volume24h = m.Liquidity, m.Volume24h
	t.BlendWeight = o.Weight
	if t.BlendWeight <= 0 || t.BlendWeight > 1 {
		t.BlendWeight = BlendWeightWithCalibration(m.Liquidity, t.PMarket, o.Resolved)
	}
	t.PBlend = round(t.BlendWeight*t.PBlind+(1-t.BlendWeight)*t.PMarket, 4)
	// Per-side cost of a Polymarket fill as a fraction of notional: the
	// market's own schedule is shares × rate × p(1−p), i.e. rate×(1−p) of the
	// spend on the YES side and rate×p on the NO side, plus the builder fee.
	// Charge the dearer of the two so an unknown side is never under-priced.
	// Most markets are fee-free (rate 0) and then this is the builder fee only.
	// Each side pays its OWN rate. The schedule is rate x (p(1-p))^exp per
	// share, which as a fraction of the spend is very different on a 0.13 ask
	// than on a 0.88 one; charging the dearer of the two to both sides billed
	// every NO trade at up to twice the fee it would actually pay.
	feeYes, feeNo := o.FeeRate, o.FeeRate
	if o.FeeRate <= 0 {
		feeYes, feeNo = polymarket.BuilderFeeRate, polymarket.BuilderFeeRate
		if m.FeeRate > 0 && t.AskYes > 0 && t.AskNo > 0 {
			exp := 1.0
			if m.FeeExponent > 0 {
				exp = m.FeeExponent
			}
			feeYes += m.FeeRate * math.Pow(t.AskYes*(1-t.AskYes), exp) / t.AskYes
			feeNo += m.FeeRate * math.Pow(t.AskNo*(1-t.AskNo), exp) / t.AskNo
		}
	}
	fee := math.Max(feeYes, feeNo)
	t.FeeYes, t.FeeNo = round(feeYes, 5), round(feeNo, 5)
	t.FeeSide, t.FeeSource = round(fee, 5), "market"
	if o.FeeRate > 0 {
		t.FeeSource = "observed"
	}
	pr := PriceWithSidesFees(t.PBlend, t.AskYes, t.AskNo, feeYes, feeNo, t.DaysLeft, gate)
	t.Side, t.EdgeYes, t.EdgeNo, t.Edge = pr.Side, round(pr.EdgeYes, 4), round(pr.EdgeNo, 4), round(pr.Edge, 4)
	t.EdgeCents, t.EdgeROI = round(pr.EdgeCents, 2), round(pr.EdgeROI, 4)
	t.MinEdgeCents, t.MinEdgeROI = gate.MinEdgeCents, gate.MinEdgeROI
	t.ReturnPct, t.AnnualizedPct, t.Kelly = round(pr.ReturnPct, 2), round(pr.AnnualizedPct, 1), round(pr.Kelly, 4)
	t.BankrollUSD = o.Bankroll
	// Stability gate: a dispersed forecast or a re-forecast that moved too far
	// is not a trading signal. Block sizing rather than only warning.
	switch {
	case t.IQR > MaxForecastIQR:
		t.SizingBlocked = fmt.Sprintf("sizing blocked: forecast IQR %.2f exceeds %.2f", t.IQR, MaxForecastIQR)
	case t.PBlindSwing > MaxReforecastSwing:
		t.SizingBlocked = fmt.Sprintf("sizing blocked: re-forecast blind swing %.2f exceeds %.2f (prior %.2f)", t.PBlindSwing, MaxReforecastSwing, t.PriorPBlind)
	}
	if t.SizingBlocked != "" {
		t.Side, t.Kelly = "PASS", 0
	}
	t.Flags = Flags(t, o.Resolved)
	if t.SizingBlocked != "" {
		t.Flags = append(t.Flags, t.SizingBlocked)
	}
	if pr.GateNote != "" {
		t.Flags = append(t.Flags, pr.GateNote)
	}
	if bad, note := t.Conflict(); bad {
		t.Flags = append(t.Flags, "CONFLICT with the deterministic barrier model: "+note)
	}
	if t.Side != "PASS" {
		// One sizing path. Size() was a second, more generous rule (2% of
		// liquidity, a $1 floor, full Kelly on an unshrunk probability) and the
		// two disagreed inside one response: size_usd $14.40 next to
		// sizing.usd 0, skipped for being under the $25 minimum. A skipped
		// sizing means do not post, and it must not leave a postable size
		// behind it for a caller to pick up.
		rec := Recommend(t, o.Bankroll)
		t.SizeUSD = round(rec.USD, 2)
		// Kelly is reported as the fraction actually staked, which is the raw
		// Kelly divided by the divisor and computed on the shrunk probability.
		t.Kelly = round(rec.Kelly/rec.KellyDivisor, 4)
		if rec.Reason != "" {
			t.Flags = append(t.Flags, rec.Reason)
		}
	}

	// 5. Red team: invalidations and catalysts (never re-votes p). A rejected
	// thesis (PASS or sized $0) has no trade to protect, so skip the extra
	// model call; its narrative fields are not needed for storage or scoring.
	if t.Side != "PASS" && t.SizeUSD > 0 {
		p.status("Red-teaming the thesis")
		redStart := time.Now()
		if err := p.redTeam(ctx, t, m); err != nil {
			t.Flags = append(t.Flags, "red team failed: "+err.Error())
		}
		redMS = time.Since(redStart).Milliseconds()
	}
	// No postable size means no postable strategy: a spec carrying $0 would be
	// rejected by the validator, and one carrying a size the sizing declined
	// would quietly undo the decision.
	if t.SizeUSD > 0 {
		t.SuggestedSpec = SuggestSpec(t, t.SizeUSD)
		if t.SuggestedSpec != nil && len(t.SuggestedSpec.Legs) > 0 && t.SuggestedSpec.Legs[0].StopLoss == nil {
			t.Flags = append(t.Flags, "no volatility-scaled stop: held to resolution unless an invalidation fires")
		}
	}
	return t, nil
}

func firstModel(ms []string) string {
	if len(ms) > 0 {
		return ms[0]
	}
	return ""
}

// anchorBlind clamps the LLM's blind median to half-to-double the
// deterministic barrier probability, then to [0.005, 0.995]. Half-to-double
// lets the model argue about volatility but not overturn the arithmetic.
func anchorBlind(pRaw, pDet float64) (p float64, clamped bool) {
	p = round(clamp(clamp(pRaw, pDet*0.5, pDet*2.0), 0.005, 0.995), 4)
	return p, p != pRaw
}

func dedupe(xs []string) []string {
	var out []string
	for _, x := range xs {
		if x != "" && !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

func firstErr(ss []Sample) string {
	for _, s := range ss {
		if s.Err != "" {
			return s.Err
		}
	}
	return "no samples"
}

// ---- 1. framing ----

type framing struct {
	Resolution     Resolution `json:"resolution"`
	ReferenceClass string     `json:"reference_class"`
	BaseRate       *float64   `json:"base_rate"`
	BaseRateQuery  string     `json:"base_rate_query"`
	SubQuestions   []string   `json:"sub_questions"`
	Queries        []string   `json:"search_queries"`
}

const frameSystem = `You frame forecasting questions for a research desk. You never see or discuss market prices or odds. Output strict JSON only.`

const framePrompt = `Question: %s
Event: %s
Resolution rules (verbatim from the market):
%s
Resolution deadline: %s
Today: %s

Return JSON:
{"resolution": {"criteria": "what exactly counts as YES, in one or two sentences", "source": "the resolution source of truth", "deadline": "YYYY-MM-DD", "edge_cases": ["ambiguous situations and how the rules treat them"], "status_quo": "what resolves if nothing changes before the deadline (YES or NO, and why)"},
 "reference_class": "the best reference class for an outside-view base rate",
 "base_rate": <number 0-1 from that reference class, or null if none is sensible>,
 "base_rate_query": "a web search query that would find that base rate",
 "sub_questions": ["2-4 sub-questions whose answers decide the outcome"],
 "search_queries": ["3-5 news/web search queries for recent evidence; no prediction-market sites"]}`

func (p *Pipeline) frame(ctx context.Context, m *polymarket.Market, now time.Time) (*framing, error) {
	model := p.FrameModel
	if model == "" && len(p.Models) > 0 {
		model = p.Models[0]
	}
	prompt := fmt.Sprintf(framePrompt, m.Question, m.EventTitle, short(ScrubOdds(m.Description, false), 2500), dateOnly(m.EndDate), now.Format("2006-01-02"))
	var f framing
	var err error
	// The cheap model first; the main model if it fails or answers badly.
	for _, mdl := range dedupe([]string{model, firstModel(p.Models)}) {
		var out string
		if out, err = p.LLM.Complete(ctx, mdl, frameSystem, prompt, true); err != nil {
			continue
		}
		f = framing{}
		if err = json.Unmarshal([]byte(llm.ExtractJSON(out)), &f); err != nil {
			err = fmt.Errorf("framing JSON from %s: %w", mdl, err)
			continue
		}
		break
	}
	if err != nil {
		return nil, err
	}
	if f.BaseRate != nil && (*f.BaseRate < 0 || *f.BaseRate > 1) {
		f.BaseRate = nil
	}
	if len(f.Queries) > 5 {
		f.Queries = f.Queries[:5]
	}
	if f.Resolution.Deadline == "" {
		f.Resolution.Deadline = dateOnly(m.EndDate)
	}
	return &f, nil
}

// ---- 2. evidence ----

const maxEvidence = 16

// gatherJobTimeout caps each concurrent search job so one hanging provider
// cannot hold the whole forecast. Tests shorten it.
var gatherJobTimeout = 10 * time.Second

func (p *Pipeline) gather(ctx context.Context, m *polymarket.Market, fr *framing, days int) []Evidence {
	if p.Search == nil {
		return nil
	}
	queries := append([]string{m.Question}, fr.Queries...)
	var mu sync.Mutex
	var ev []Evidence
	seen := map[string]bool{}
	add := func(e Evidence) {
		key := strings.ToLower(strings.TrimSpace(e.URL))
		if key == "" {
			key = strings.ToLower(e.Title)
		}
		if e.Title == "" || seen[key] || PredictionSite(e.URL) {
			return
		}
		seen[key] = true
		e.Title, e.Snippet = ScrubOdds(short(e.Title, 200), false), ScrubOdds(short(e.Snippet, 320), false)
		ev = append(ev, e)
	}
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	run := func(f func(context.Context)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			jctx, cancel := context.WithTimeout(ctx, gatherJobTimeout)
			defer cancel()
			f(jctx)
		}()
	}
	for _, q := range queries {
		run(func(jctx context.Context) {
			items, _ := p.Search.News(jctx, q, research.NewsOptions{Days: days, Limit: 12})
			mu.Lock()
			defer mu.Unlock()
			for _, it := range items {
				add(Evidence{Title: it.Title, URL: it.URL, Source: it.Source, Published: dateOr(it.Time), Snippet: it.Text})
			}
		})
	}
	for _, q := range fr.Queries[:min(2, len(fr.Queries))] {
		run(func(jctx context.Context) {
			rs, _, _ := p.Search.WebSearch(jctx, q, 6, "news", days)
			mu.Lock()
			defer mu.Unlock()
			for _, r := range rs {
				add(Evidence{Title: r.Title, URL: r.URL, Source: r.Provider, Published: r.Published, Snippet: r.Snippet})
			}
		})
	}
	var base []Evidence
	if fr.BaseRateQuery != "" {
		run(func(jctx context.Context) {
			rs, _, _ := p.Search.WebSearch(jctx, fr.BaseRateQuery, 4, "", 0)
			mu.Lock()
			defer mu.Unlock()
			for _, r := range rs {
				if !PredictionSite(r.URL) {
					base = append(base, Evidence{Title: ScrubOdds(short(r.Title, 200), false), URL: r.URL, Source: r.Provider, Snippet: ScrubOdds(short(r.Snippet, 320), false), BaseRate: true})
				}
			}
		})
	}
	wg.Wait()
	// Most relevant first: keyword overlap with the question, then recency.
	words := keywords(m.Question + " " + strings.Join(fr.Queries, " "))
	sort.SliceStable(ev, func(i, j int) bool {
		si, sj := overlap(words, ev[i].Title+" "+ev[i].Snippet), overlap(words, ev[j].Title+" "+ev[j].Snippet)
		if si != sj {
			return si > sj
		}
		return ev[i].Published > ev[j].Published
	})
	if len(ev) > maxEvidence {
		ev = ev[:maxEvidence]
	}
	if len(base) > 3 {
		base = base[:3]
	}
	return append(ev, base...)
}

var stop = map[string]bool{"will": true, "the": true, "of": true, "in": true, "on": true, "by": true, "to": true, "be": true,
	"before": true, "after": true, "and": true, "or": true, "for": true, "at": true, "is": true, "end": true, "than": true}

func keywords(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') }) {
		if len(w) > 2 && !stop[w] {
			out[w] = true
		}
	}
	return out
}

func overlap(words map[string]bool, text string) int {
	n := 0
	for w := range keywords(text) {
		if words[w] {
			n++
		}
	}
	return n
}

func dateOr(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02")
}

func dateOnly(s string) string {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC().Format("2006-01-02")
	}
	if len(s) >= 10 {
		return s[:10]
	}
	return s
}

// ---- 3. blind samples ----

const sampleSystem = `You are a calibrated superforecaster. You are never shown market prices or betting odds, and you must not guess or reference them. Give your own probability. Output strict JSON only.`

var views = map[string]string{
	"outside": `Use the OUTSIDE VIEW first: start from the base rate of the reference class and the status quo (most questions resolve the way things stand unless something has to change), then adjust only as far as the specific evidence justifies. Be wary of overreacting to dramatic headlines.`,
	"inside":  `Use the INSIDE VIEW: reason through the causal path to YES and to NO with the specific actors, deadlines and evidence, answer each sub-question, then combine. Check the resolution criteria and edge cases carefully; the status quo usually wins when time is short.`,
}

const samplePrompt = `%s

Question: %s
Resolution criteria: %s
Resolution source: %s
Edge cases: %s
Deadline: %s (today is %s, %.0f days left)
Status quo: %s
Reference class: %s%s
Sub-questions: %s
%s
Evidence (recent news and web results; odds and prices removed):
%s

Return JSON: {"probability": <P(YES) between 0.01 and 0.99>, "rationale": "<=80 words", "key_factors": ["3 short factors"]}`

func (p *Pipeline) sample(ctx context.Context, t *Thesis, o Options, now time.Time) []Sample {
	base := "none estimated"
	if t.BaseRate != nil {
		base = fmt.Sprintf("%.0f%%", *t.BaseRate*100)
	}
	var ev strings.Builder
	for i, e := range t.Evidence {
		tag := ""
		if e.BaseRate {
			tag = " [base rate]"
		}
		fmt.Fprintf(&ev, "%d. %s%s (%s, %s): %s\n", i+1, e.Title, tag, e.Source, e.Published, e.Snippet)
	}
	if ev.Len() == 0 {
		ev.WriteString("(no evidence found: rely on the base rate and status quo)\n")
	}
	lessons := ""
	if len(o.Lessons) > 0 {
		lessons = "Lessons from earlier forecasts on related markets:\n- " + strings.Join(o.Lessons, "\n- ") + "\n"
	}
	claim := ""
	if t.Claim != "" && t.Claim != t.Question {
		claim = "\nThe user's thesis (evaluate it, don't assume it): " + t.Claim
	}
	type job struct{ model, view string }
	var jobs []job
	for r := 0; r < o.Rounds; r++ {
		for _, m := range p.Models {
			jobs = append(jobs, job{m, "outside"}, job{m, "inside"})
		}
	}
	n := len(jobs)
	if p.Jev.Enabled() {
		n++ // the last slot is Jev's
	}
	out := make([]Sample, n)
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, j := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			prompt := fmt.Sprintf(samplePrompt, views[j.view], t.Question, t.Resolution.Criteria, t.Resolution.Source, strings.Join(t.Resolution.EdgeCases, "; "),
				t.Resolution.Deadline, now.Format("2006-01-02"), math.Max(t.DaysLeft, 0), t.Resolution.StatusQuo, t.ReferenceClass, "; base rate "+base+claim,
				strings.Join(t.SubQuestions, " | "), lessons, ev.String())
			// A failed sample (upstream error, reasoning that runs out of
			// tokens, bad JSON) is retried once on the same model, then on
			// another one; a median of two is too fragile.
			attempts := []string{j.model, j.model}
			for _, m := range p.Models {
				if m != j.model {
					attempts = append(attempts, m)
					break
				}
			}
			var s Sample
			for k, model := range attempts {
				if k > 0 && ctx.Err() == nil {
					d := p.RetryDelay
					if d == 0 {
						d = time.Second
					}
					time.Sleep(time.Duration(k) * d)
				}
				s = p.oneSample(ctx, model, j.view, prompt)
				if s.Err == "" {
					if model != j.model {
						s.Rationale = "(retry for " + j.model + ") " + s.Rationale
					}
					break
				}
			}
			out[i] = s
		}()
	}
	if p.Jev.Enabled() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[n-1] = p.jevSample(ctx, t, ev.String(), now)
		}()
	}
	wg.Wait()
	return out
}

func (p *Pipeline) oneSample(ctx context.Context, model, view, prompt string) Sample {
	s := Sample{Model: model, View: view}
	txt, err := p.LLM.Complete(ctx, model, sampleSystem, prompt, true)
	if err != nil {
		s.Err = clip(err.Error(), 160)
		return s
	}
	var v struct {
		Probability any      `json:"probability"`
		Rationale   string   `json:"rationale"`
		KeyFactors  []string `json:"key_factors"`
	}
	if err := json.Unmarshal([]byte(llm.ExtractJSON(txt)), &v); err != nil {
		s.Err = "bad JSON: " + clip(txt, 120)
	} else if pv, ok := prob(v.Probability); ok {
		s.P, s.Rationale, s.KeyFactors = round(clamp(pv, 0.01, 0.99), 4), clip(v.Rationale, 600), v.KeyFactors
	} else {
		s.Err = fmt.Sprintf("probability %v is not in 0-1", v.Probability)
	}
	return s
}

// prob reads 0.62, "0.62", 62 or "62%".
func prob(v any) (float64, bool) {
	var f float64
	switch x := v.(type) {
	case float64:
		f = x
	case string:
		s := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(x), "%"))
		if _, err := fmt.Sscanf(s, "%g", &f); err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	if f > 1 && f <= 100 {
		f /= 100
	}
	return f, f >= 0 && f <= 1
}

func (p *Pipeline) jevSample(ctx context.Context, t *Thesis, evidence string, now time.Time) Sample {
	s := Sample{Model: "jev", View: "jev"}
	state := map[string]any{"market": map[string]any{"question": t.Question, "rules": t.Resolution.Criteria, "edge_cases": t.Resolution.EdgeCases,
		"resolution_deadline": t.Resolution.Deadline, "status_quo": t.Resolution.StatusQuo, "today": now.Format("2006-01-02")}, "evidence": clip(evidence, 6000)}
	resp, err := p.Jev.Ask(ctx, "thesis-forecast", state, map[string]typesafe.Question{
		"yes_probability": typesafe.Noul("Based on `evidence` and general knowledge, will `market.question` resolve YES under `market.rules` by `market.resolution_deadline`?",
			"The YES outcome described in `market.question` will happen.", "The YES outcome will not happen; the market resolves NO."),
	})
	if err != nil {
		s.Err = clip(err.Error(), 160)
		return s
	}
	if v := resp.NoulOr("yes_probability", math.NaN()); !math.IsNaN(v) {
		s.P = round(clamp(v, 0.01, 0.99), 4)
	} else {
		s.Err = "no probability"
	}
	return s
}

// ---- 5. red team ----

const redSystem = `You are a skeptical risk manager. You do not re-estimate the probability; you find what would prove the thesis wrong and make it checkable. Output strict JSON only.`

const redPrompt = `Thesis: buy %s on "%s" (blended fair probability of YES %.2f; position held to resolution unless an exit fires).
Resolution: %s (deadline %s). Status quo: %s
Today: %s
Evidence summary:
%s

Return JSON:
{"risks": ["the 3 biggest ways this loses"],
 "kill_criteria": "one sentence: when to abandon the thesis",
 "invalidations": [
   {"kind": "price", "description": "...", "venue": "polymarket|hyperliquid|base_stocks", "market": "THIS for the thesis market, otherwise another Polymarket market question, a perp coin (BTC) or a stock ticker", "outcome": "Yes|No (Polymarket)", "op": "above|below", "threshold": <probability 0-1 for Polymarket, USD price otherwise>},
   {"kind": "date", "description": "...", "date": "YYYY-MM-DD"},
   {"kind": "news", "description": "a specific event that would break the thesis"}],
 "catalysts": [{"date": "YYYY-MM-DD", "event": "scheduled event that will move this market"}]}
Give 2-5 invalidations; only use price kinds for markets that clearly exist. Price invalidations on THIS market must be levels where the market has clearly priced out the thesis, not day-to-day noise: a premium stop that a normal volatility move reaches will be discarded, so place it beyond the noise band or use a news invalidation instead.`

func (p *Pipeline) redTeam(ctx context.Context, t *Thesis, m *polymarket.Market) error {
	side := t.Side
	if side == "PASS" {
		if t.EdgeYes >= t.EdgeNo {
			side = "YES"
		} else {
			side = "NO"
		}
	}
	var ev strings.Builder
	for i, e := range t.Evidence {
		if i == 10 {
			break
		}
		fmt.Fprintf(&ev, "- %s (%s)\n", e.Title, e.Published)
	}
	model := ""
	if len(p.Models) > 0 {
		model = p.Models[0]
	}
	out, err := p.LLM.Complete(ctx, model, redSystem, fmt.Sprintf(redPrompt, side, t.Question, t.PBlend, t.Resolution.Criteria, t.Resolution.Deadline,
		t.Resolution.StatusQuo, p.now().UTC().Format("2006-01-02"), ev.String()), true)
	if err != nil {
		return err
	}
	var v struct {
		Risks         []string       `json:"risks"`
		KillCriteria  string         `json:"kill_criteria"`
		Invalidations []Invalidation `json:"invalidations"`
		Catalysts     []Catalyst     `json:"catalysts"`
	}
	if err := json.Unmarshal([]byte(llm.ExtractJSON(out)), &v); err != nil {
		return fmt.Errorf("red team JSON: %w", err)
	}
	t.Risks, t.KillCriteria, t.Catalysts = v.Risks, v.KillCriteria, v.Catalysts
	for _, inv := range v.Invalidations {
		inv.Kind = strings.ToLower(strings.TrimSpace(inv.Kind))
		inv.Op = strings.ToLower(inv.Op)
		switch inv.Kind {
		case "price":
			p.resolveInvalidation(ctx, &inv, m)
		case "date":
			inv.Date = dateOnly(inv.Date)
			if _, err := time.Parse("2006-01-02", inv.Date); err != nil {
				inv.Kind = "news"
			}
		default:
			inv.Kind = "news"
		}
		// A hand-picked stop on THIS market inside the volatility noise band
		// is the mistake that sold the bottom. Drop it before it can compile
		// into a CROSS_BELOW exit; the auto stop (if any) is the only level
		// inside the band.
		if inv.Kind == "price" {
			if reason := t.stopDropReason(&inv, side); reason != "" {
				t.Flags = append(t.Flags, "dropped a red-team stop on this market: "+reason)
				continue
			}
		}
		t.Invalidations = append(t.Invalidations, inv)
	}
	return nil
}

func (p *Pipeline) resolveInvalidation(ctx context.Context, inv *Invalidation, m *polymarket.Market) {
	if inv.Venue == "" {
		inv.Venue = "polymarket"
	}
	if inv.Venue != "polymarket" {
		inv.Market = strings.ToUpper(strings.TrimSpace(inv.Market))
		inv.Label = inv.Market
		return
	}
	if inv.Threshold > 1 && inv.Threshold <= 100 {
		inv.Threshold /= 100
	}
	if inv.Outcome == "" {
		inv.Outcome = "Yes"
	}
	ref := strings.TrimSpace(inv.Market)
	if ref == "" || strings.EqualFold(ref, "this") || strings.EqualFold(ref, m.Question) || ref == m.ID {
		inv.MarketID, inv.Label = m.ID, m.Question
		inv.Outcome = matchOutcome(inv.Outcome, m.Outcomes)
		return
	}
	if p.Resolve != nil {
		if r, err := p.Resolve(ctx, ref); err == nil && r != nil && !r.Closed {
			inv.MarketID, inv.Label = r.ID, r.Question
			inv.Outcome = matchOutcome(inv.Outcome, r.Outcomes)
			return
		}
	}
	inv.Kind, inv.Unresolved = "news", true // can't compile an exit on a market we can't find
}

func matchOutcome(want string, outcomes []string) string {
	for _, o := range outcomes {
		if strings.EqualFold(o, want) {
			return o
		}
	}
	if len(outcomes) == 2 {
		if strings.EqualFold(want, "no") {
			return outcomes[1]
		}
		return outcomes[0]
	}
	return want
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
