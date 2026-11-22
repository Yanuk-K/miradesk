// Package links finds prediction-market questions that are logically tied,
// on Polymarket across events and between Polymarket and Kalshi. Candidate
// pairs come from an IDF-weighted word index with a date check; an LLM then
// labels each pair once (same, opposite, implies, exclusive, unrelated) and
// the label is cached for good, so prices can be checked against the
// relation on every scan without new model calls.
package links

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/llm"
	"github.com/Yanuk-K/miradesk/internal/store"
)

const (
	Same      = "same"        // YES in exactly the same cases
	Opposite  = "opposite"    // A YES exactly when B NO
	AImpliesB = "a_implies_b" // A YES ⇒ B YES (A narrower)
	BImpliesA = "b_implies_a"
	Exclusive = "exclusive" // never both YES
	Unrelated = "unrelated"
)

// Doc is one question.
type Doc struct {
	Key    string    // "pm:<market id>" or "k:<ticker>"
	Title  string    // what the index matches on
	Detail string    // resolution rules / description excerpt for the labeler
	Ends   time.Time // resolution estimate (zero = unknown)
	Group  string    // event id: candidates from the same group are skipped
}

// ---- candidate index ----

var wordRe = regexp.MustCompile(`[\pL\pN][\pL\pN'.]*`)

var stop = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`a an the of and or to in on at by for from with as is are be been will would can could
		should does do did this that these those it its than then there their what which who whom whose when where how get got
		yes no not more less above below over under before after between during end ending ends market markets price
		win wins winner happen happens occur reach reaches hit hits least most any all each other new next first last
		january february march april may june july august september october november december jan feb mar apr jun jul aug sep sept oct nov dec
		2025 2026 2027 2028 2029 2030 st nd rd th et pt utc est`) {
		stop[w] = true
	}
}

// synonyms map the venues' different phrasings of the same thing to one
// word ("Fed maintains rate" and "no change in Fed interest rates").
var synonyms = []struct {
	re *regexp.Regexp
	to string
}{
	{regexp.MustCompile(`\bfederal reserve\b|\bfomc\b`), "fed"},
	{regexp.MustCompile(`\binterest rates?\b|\brate\b`), "rates"},
	{regexp.MustCompile(`\bno change\b|\bunchanged\b|\bmaintains?\b|\bpause[sd]?\b|\bholds?\b|\b0 ?bps\b`), "hold"},
	{regexp.MustCompile(`\bcuts?\b|\bdecreases?\b|\blowers?\b`), "cut"},
	{regexp.MustCompile(`\bhikes?\b|\braises?\b|\bincreases?\b`), "hike"},
	{regexp.MustCompile(`\bbitcoin\b`), "btc"},
	{regexp.MustCompile(`\bethereum\b`), "eth"},
	{regexp.MustCompile(`\bu\.s\.(a\.)?|\bunited states\b|\busa\b`), "us"},
}

// Tokens are the distinct content words of s (stopwords, months and years
// dropped; numbers kept; synonyms merged).
func Tokens(s string) []string {
	s = strings.ToLower(s)
	for _, sy := range synonyms {
		s = sy.re.ReplaceAllString(s, sy.to)
	}
	seen := map[string]bool{}
	var out []string
	for _, w := range wordRe.FindAllString(s, -1) {
		w = strings.Trim(w, "'.")
		w = strings.TrimSuffix(w, "'s")
		if len(w) < 2 || stop[w] || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
	}
	return out
}

type Index struct {
	Docs []Doc
	idf  map[string]float64
	post map[string][]int
	norm []float64
}

func NewIndex(docs []Doc) *Index {
	ix := &Index{Docs: docs, idf: map[string]float64{}, post: map[string][]int{}, norm: make([]float64, len(docs))}
	df := map[string]int{}
	toks := make([][]string, len(docs))
	for i, d := range docs {
		toks[i] = Tokens(d.Title)
		for _, t := range toks[i] {
			df[t]++
			ix.post[t] = append(ix.post[t], i)
		}
	}
	n := float64(len(docs)) + 1
	for t, c := range df {
		ix.idf[t] = math.Log(n / float64(c))
	}
	for i := range docs {
		s := 0.0
		for _, t := range toks[i] {
			s += ix.idf[t] * ix.idf[t]
		}
		ix.norm[i] = math.Sqrt(s)
	}
	return ix
}

type Hit struct {
	Doc   Doc
	Score float64
}

// Similar returns the k best docs for q by cosine similarity of
// IDF-weighted word sets, above min, that keep passes.
func (ix *Index) Similar(q Doc, k int, min float64, keep func(Doc) bool) []Hit {
	qt := Tokens(q.Title)
	dot := map[int]float64{}
	qn := 0.0
	for _, t := range qt {
		w, ok := ix.idf[t]
		if !ok {
			w = math.Log(float64(len(ix.Docs)) + 1) // unseen word: as rare as it gets
		}
		qn += w * w
		if len(ix.post[t]) > max(len(ix.Docs)/5, 50) {
			continue // too common to find candidates with
		}
		for _, i := range ix.post[t] {
			dot[i] += w * w
		}
	}
	if qn == 0 {
		return nil
	}
	var hits []Hit
	for i, d := range dot {
		s := d / (math.Sqrt(qn) * ix.norm[i])
		if s < min || (keep != nil && !keep(ix.Docs[i])) {
			continue
		}
		hits = append(hits, Hit{ix.Docs[i], s})
	}
	sort.Slice(hits, func(a, b int) bool { return hits[a].Score > hits[b].Score })
	if len(hits) > k {
		hits = hits[:k]
	}
	return hits
}

// CloseDates reports whether two resolution estimates are compatible:
// within tol, widened for questions more than a year out.
func CloseDates(a, b time.Time, tol time.Duration, now time.Time) bool {
	if a.IsZero() || b.IsZero() {
		return true
	}
	d := a.Sub(b)
	if d < 0 {
		d = -d
	}
	if a.Sub(now) > 365*24*time.Hour && b.Sub(now) > 365*24*time.Hour {
		tol *= 4
	}
	return d <= tol
}

// ---- labeling ----

type Label struct {
	A          string    `json:"a"`
	B          string    `json:"b"`
	Relation   string    `json:"relation"`
	Confidence float64   `json:"confidence"`
	Reason     string    `json:"reason"`
	Model      string    `json:"model"`
	At         time.Time `json:"at"`
}

type Pair struct{ A, B Doc }

// Stats counts what a labelling pass did with its candidate pairs. The
// totals add up: Pairs == Cached + Fresh + Pending + Failed.
type Stats struct {
	Pairs     int `json:"pairs"`
	Cached    int `json:"cached"`    // already in the store
	Fresh     int `json:"fresh"`     // labelled by the model in this pass
	Attempted int `json:"attempted"` // pairs actually sent to the model (fresh + failed + omitted)
	Pending   int `json:"pending"`   // over budget, no LLM, busy, or omitted by the model
	Failed    int `json:"failed"`    // batches whose model call errored
}

// Add accumulates another pass's counts.
func (s *Stats) Add(o Stats) {
	s.Pairs += o.Pairs
	s.Cached += o.Cached
	s.Fresh += o.Fresh
	s.Attempted += o.Attempted
	s.Pending += o.Pending
	s.Failed += o.Failed
}

func key(a, b string) string { return "link:" + a + "|" + b }

type Labeler struct {
	LLM   *llm.Client
	Model string
	Store *store.Store
	// Batch is the number of pairs per model call (default 8); Parallel
	// calls run at once (default 3).
	Batch    int
	Parallel int

	once sync.Once
	busy chan struct{} // labelling passes in progress
}

// Cached returns the stored label of a pair, if any.
func (l *Labeler) Cached(ctx context.Context, a, b string) (Label, bool) {
	raw, err := l.Store.Get(ctx, key(a, b))
	if err != nil || raw == "" {
		return Label{}, false
	}
	var lb Label
	if json.Unmarshal([]byte(raw), &lb) != nil {
		return Label{}, false
	}
	return lb, true
}

// Label returns labels for the pairs: cached ones as they are, and up to
// budget new ones from the model. Pairs over budget are left out (labelled
// on a later call). It is LabelStats without the counts.
func (l *Labeler) Label(ctx context.Context, pairs []Pair, budget int) (map[string]Label, error) {
	out, _, err := l.LabelStats(ctx, pairs, budget)
	return out, err
}

// LabelStats is Label plus a count of where each label came from. Callers
// that report how many model calls a scan cost (xvenue) use the counts; the
// cached/fresh split is per pass, not per pair.
func (l *Labeler) LabelStats(ctx context.Context, pairs []Pair, budget int) (map[string]Label, Stats, error) {
	out := map[string]Label{}
	stats := Stats{Pairs: len(pairs)}
	var todo []Pair
	for _, p := range pairs {
		if lb, ok := l.Cached(ctx, p.A.Key, p.B.Key); ok {
			out[key(p.A.Key, p.B.Key)] = lb
			stats.Cached++
		} else if len(todo) < budget {
			todo = append(todo, p)
		} else {
			stats.Pending++
		}
	}
	if len(todo) == 0 {
		return out, stats, nil
	}
	if l.LLM == nil || !l.LLM.Configured() {
		stats.Pending += len(todo)
		return out, stats, nil
	}
	// Two passes at a time (the scanner's two kinds); a caller that finds
	// both slots taken gets the cached labels now rather than waiting
	// minutes behind them.
	l.once.Do(func() { l.busy = make(chan struct{}, 2) })
	select {
	case l.busy <- struct{}{}:
		defer func() { <-l.busy }()
	case <-time.After(2 * time.Second):
		stats.Pending += len(todo)
		return out, stats, nil
	case <-ctx.Done():
		stats.Pending += len(todo)
		return out, stats, nil
	}
	stats.Attempted = len(todo)
	n, par := l.Batch, l.Parallel
	if n <= 0 {
		n = 8
	}
	if par <= 0 {
		par = 3
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	var firstErr error
	failed := map[string]bool{}
	sem := make(chan struct{}, par)
	for i := 0; i < len(todo); i += n {
		batch := todo[i:min(i+n, len(todo))]
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			labels, err := l.ask(ctx, batch)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				slog.Warn("link labels", "pairs", len(batch), "err", err)
				for _, p := range batch {
					failed[key(p.A.Key, p.B.Key)] = true
				}
				if firstErr == nil {
					firstErr = err
				}
				return
			}
			for _, lb := range labels {
				out[key(lb.A, lb.B)] = lb
				if js, err := json.Marshal(lb); err == nil {
					_ = l.Store.Put(ctx, key(lb.A, lb.B), string(js))
				}
			}
		}()
	}
	wg.Wait()
	// Count after the batches: a pair is fresh only if it came back, so a
	// failed batch and a model omission stay distinguishable.
	for _, p := range todo {
		k := key(p.A.Key, p.B.Key)
		if _, ok := out[k]; ok {
			stats.Fresh++
		} else if failed[k] {
			stats.Failed++
		} else {
			stats.Pending++
		}
	}
	return out, stats, firstErr
}

const labelSystem = `You compare prediction-market questions and say how their resolutions are logically related. You output strict JSON only.`

const labelPrompt = `For each pair, decide how question A and question B resolve relative to each other, using the wording, deadlines, thresholds and resolution rules.

Relations:
- same: A and B resolve YES in exactly the same situations (same event, same deadline, same threshold, compatible resolution sources). Small wording differences are fine.
- opposite: A resolves YES exactly when B resolves NO.
- a_implies_b: whenever A resolves YES, B must resolve YES too (A is narrower: an earlier deadline for the same event, a higher bar, a specific person versus their party), but not the reverse.
- b_implies_a: whenever B resolves YES, A must resolve YES too, but not the reverse.
- exclusive: A and B can never both resolve YES, but both can resolve NO.
- unrelated: anything else.

Be strict: a wrong "same" or "implies" loses money. Answer unrelated when deadlines, thresholds, measurement dates or resolution sources differ in a way that could break the relation, or when you are unsure. Confidence is your probability that the relation is exactly right.

Pairs:
%s
Answer: {"pairs":[{"i":1,"relation":"same|opposite|a_implies_b|b_implies_a|exclusive|unrelated","confidence":0.0,"reason":"one short sentence"}]}`

func describe(d Doc) string {
	s := d.Title
	if !d.Ends.IsZero() {
		s += " | resolves around " + d.Ends.UTC().Format("2006-01-02")
	}
	if d.Detail != "" {
		s += " | rules: " + clip(oneLine(d.Detail), 420)
	}
	return s
}

func (l *Labeler) ask(ctx context.Context, batch []Pair) ([]Label, error) {
	var b strings.Builder
	for i, p := range batch {
		fmt.Fprintf(&b, "%d. A: %s\n   B: %s\n", i+1, describe(p.A), describe(p.B))
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	txt, err := l.LLM.Complete(ctx, l.Model, labelSystem, fmt.Sprintf(labelPrompt, b.String()), true)
	if err != nil {
		return nil, err
	}
	var res struct {
		Pairs []struct {
			I          int     `json:"i"`
			Relation   string  `json:"relation"`
			Confidence float64 `json:"confidence"`
			Reason     string  `json:"reason"`
		} `json:"pairs"`
	}
	if err := json.Unmarshal([]byte(extractJSON(txt)), &res); err != nil {
		return nil, fmt.Errorf("link labels: %w", err)
	}
	var out []Label
	now := time.Now().UTC()
	for _, r := range res.Pairs {
		if r.I < 1 || r.I > len(batch) {
			continue
		}
		rel := strings.ToLower(strings.TrimSpace(r.Relation))
		switch rel {
		case Same, Opposite, AImpliesB, BImpliesA, Exclusive, Unrelated:
		default:
			rel = Unrelated
		}
		p := batch[r.I-1]
		out = append(out, Label{A: p.A.Key, B: p.B.Key, Relation: rel, Confidence: math.Max(0, math.Min(1, r.Confidence)), Reason: clip(r.Reason, 240),
			Model: l.Model, At: now})
	}
	return out, nil
}

func extractJSON(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	if i, j := strings.Index(s, "{"), strings.LastIndex(s, "}"); i >= 0 && j > i {
		return s[i : j+1]
	}
	return s
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
