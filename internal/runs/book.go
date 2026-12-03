package runs

import (
	"context"
	"errors"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/strategy"
	"github.com/Yanuk-K/miradesk/internal/miramarket"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
	"github.com/Yanuk-K/miradesk/internal/viz"
)

// Book keeps the account's run history. Finished runs never change, so their
// `show --verbose` payloads are cached in SQLite; the first sync walks every
// strategy once in the background (the CLI takes ~1.5 s per call and is
// serialized), later ones only fetch new or still-running runs.
type Book struct {
	CLI    *miramarket.CLI
	Store  *store.Store
	PM     *polymarket.Client
	Quotes Quotes // prices open legs for the marked P&L; nil = every open leg unpriced

	mu      sync.Mutex
	list    []miramarket.StrategyItem
	listAt  time.Time
	syncing bool
	done    int
	total   int
	lastErr string
	live    map[string]liveEntry // non-terminal runs, refreshed every few minutes
	cal     *Calibration
}

type liveEntry struct {
	a  *Analysis
	at time.Time
}

// labelVersion bumps when labelling improves, so cached runs get relabelled.
// 3 carries the market's fee schedule, needed to model missing fill fees.
const labelVersion = 3

type cached struct {
	Version   int               `json:"version"`
	RunID     string            `json:"run_id"`
	RunStatus string            `json:"run_status"`
	Detail    json.RawMessage   `json:"detail"`
	Labels    map[string]Market `json:"labels"`
	LabeledAt time.Time         `json:"labeled_at"`
}

// Row is one strategy's latest run, for tables and the track record.
type Row struct {
	StrategyID      string  `json:"strategy_id"`
	Name            string  `json:"name"`
	Mode            string  `json:"mode"`
	RunStatus       string  `json:"run_status"`
	Source          string  `json:"source"`
	Runs            int     `json:"runs"`
	StartedAt       string  `json:"started_at"`
	EndedAt         string  `json:"ended_at"`
	DurationMin     float64 `json:"duration_min"`
	PrincipalUSD    float64 `json:"principal_usd"`
	PnLUSD          float64 `json:"pnl_usd"` // gross: recorded fees are already in it
	PnLNetUSD       float64 `json:"pnl_net_usd"`
	SettledUSD      float64 `json:"settled_pnl_usd"` // realized only, no open legs
	SettledNetUSD   float64 `json:"settled_net_pnl_usd"`
	OpenPnLUSD      float64 `json:"open_pnl_usd"` // marked at the current mid, priced legs only
	PricedLegs      int     `json:"priced_legs"`
	UnpricedLegs    int     `json:"unpriced_legs"`
	Marks           string  `json:"marks,omitempty"` // marked | partial | unpriced
	ReturnPct       float64 `json:"return_pct"`
	FeesUSD         float64 `json:"fees_usd"` // recorded + modelled
	RecordedFeesUSD float64 `json:"recorded_fees_usd"`
	ModelledFeesUSD float64 `json:"modelled_fees_usd"`
	FeeSource       string  `json:"fee_source,omitempty"` // recorded | modelled | mixed | none
	Venues          string  `json:"venues"`
	Markets         string  `json:"markets"`
	Trades          int     `json:"trades"`
	FailureCategory string  `json:"failure_category,omitempty"`
	Failure         string  `json:"failure,omitempty"`
	Loaded          bool    `json:"loaded"`
}

type Progress struct {
	Syncing bool   `json:"syncing"`
	Done    int    `json:"done"`
	Total   int    `json:"total"`
	Error   string `json:"error,omitempty"`
}

const (
	listTTL   = 60 * time.Second
	liveTTL   = 3 * time.Minute
	relabelAt = 6 * time.Hour
)

func key(strategyID string) string { return "mm_run:" + strategyID }

// errNoStore is returned when the desk has no store to keep a marker in.
var errNoStore = errors.New("no store")

// resetKey holds the moment the book last started fresh.
const resetKey = "mm_book_reset_at"

// Since keeps the rows whose run started at or after t; a zero t keeps every
// row. A row whose start time cannot be read is kept -- it is more honest to
// show an undated run than to hide it.
func Since(rows []Row, t time.Time) []Row {
	if t.IsZero() {
		return rows
	}
	out := make([]Row, 0, len(rows))
	for _, r := range rows {
		started, err := time.ParseInLocation("2006-01-02 15:04:05", r.StartedAt, time.UTC)
		if err != nil || !started.Before(t.UTC().Truncate(time.Second)) {
			out = append(out, r)
		}
	}
	return out
}

// ResetAt is when the book last started fresh (zero when it never has).
func (b *Book) ResetAt(ctx context.Context) time.Time {
	if b.Store == nil {
		return time.Time{}
	}
	raw, err := b.Store.Get(ctx, resetKey)
	if err != nil || raw == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}
	}
	return t
}

// ResetBook starts the book fresh from `at`: everything that began before it
// stays readable as history but is out of the totals.
func (b *Book) ResetBook(ctx context.Context, at time.Time) error {
	if b.Store == nil {
		return errNoStore
	}
	return b.Store.Put(ctx, resetKey, at.UTC().Format(time.RFC3339))
}

func (b *Book) strategies(ctx context.Context, refresh bool) ([]miramarket.StrategyItem, error) {
	b.mu.Lock()
	if !refresh && b.list != nil && time.Since(b.listAt) < listTTL {
		l, at := b.list, b.listAt
		b.mu.Unlock()
		httpx.Note(ctx, at)
		return l, nil
	}
	b.mu.Unlock()
	l, err := b.CLI.Strategies(ctx)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	b.list, b.listAt = l, time.Now()
	b.mu.Unlock()
	return l, nil
}

func (b *Book) load(ctx context.Context, it miramarket.StrategyItem) (*cached, bool) {
	raw, err := b.Store.Get(ctx, key(it.ID))
	if err != nil || raw == "" {
		return nil, false
	}
	var c cached
	if json.Unmarshal([]byte(raw), &c) != nil || c.RunID != it.RunID || c.RunStatus != it.RunStatus {
		return nil, false
	}
	return &c, true
}

// Rows returns every strategy's latest run. Runs not synced yet come back
// with Loaded=false while a background sync fills them in.
func (b *Book) Rows(ctx context.Context, refresh bool) ([]Row, Progress, error) {
	items, err := b.strategies(ctx, refresh)
	if err != nil {
		return nil, b.Progress(), err
	}
	var rows []Row
	missing := 0
	for _, it := range items {
		if it.RunID == "" {
			continue // never started
		}
		row := Row{StrategyID: it.ID, Name: it.Name, Mode: it.LiveMode, RunStatus: it.RunStatus, Source: it.Source, Runs: it.RunCount}
		if a := b.cachedAnalysis(ctx, it); a != nil {
			row = rowOf(a, it)
			marked, priced, unpriced := MarkLegs(ctx, a, b.Quotes)
			row.OpenPnLUSD, row.PricedLegs, row.UnpricedLegs = marked, priced, unpriced
			row.Marks = MarkState(priced, unpriced)
		} else {
			missing++
		}
		rows = append(rows, row)
	}
	if missing > 0 || refresh {
		b.startSync(items)
	}
	return rows, b.Progress(), nil
}

func (b *Book) cachedAnalysis(ctx context.Context, it miramarket.StrategyItem) *Analysis {
	if miramarket.Terminal(it.RunStatus) {
		if c, ok := b.load(ctx, it); ok {
			d, err := miramarket.ParseDetail(c.Detail)
			if err == nil {
				return b.analyze(ctx, d, c.Labels)
			}
		}
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if e, ok := b.live[it.ID]; ok && time.Since(e.at) < liveTTL && e.a.RunID == it.RunID {
		return e.a
	}
	return nil
}

// analyze prices open legs: the run's own mark when it has one, else the same
// current market price the rest of the desk marks positions with.
func (b *Book) analyze(ctx context.Context, d *miramarket.StrategyDetail, labels map[string]Market) *Analysis {
	q := b.Quotes
	if b.PM != nil {
		fallback := q
		if fallback == nil {
			fallback = HubQuotes{PM: b.PM}
		}
		// Prefer the price-history point Stats uses for closing_price, then
		// the CLOB/Gamma mid, so an open demo leg is not left at zero.
		q = HistoryQuotes{PM: b.PM, Fallback: fallback}
	}
	return AnalyzeWithMarks(ctx, d, labels, q, b.perpSides(ctx, d))
}

// perpSides reads the run's own strategy graph and says which way each perp leg
// was opened. Empty when the graph cannot be read: assuming a side is what let
// seven BTC shorts be valued as longs, and the book report $28.50 of profit that
// did not exist.
func (b *Book) perpSides(ctx context.Context, d *miramarket.StrategyDetail) map[string]string {
	if b.Store == nil && b.CLI == nil {
		return nil
	}
	raw, err := b.Graph(ctx, &Analysis{StrategyID: d.ID, RunID: d.RunID, RunStatus: d.RunStatus})
	if err != nil {
		return nil
	}
	g, err := strategy.Parse(raw)
	if err != nil || g == nil {
		return nil
	}
	sides := map[string]string{}
	for _, n := range g.Nodes {
		if n.Action == nil || n.Action.Target.Market == nil {
			continue
		}
		m := n.Action.Target.Market
		if !strings.HasPrefix(m.TokenID, "hl:") {
			continue
		}
		side := "long"
		if strings.EqualFold(m.OutcomeToken, "SHORT") {
			side = "short"
		}
		sides[m.TokenID] = side
	}
	return sides
}

func rowOf(a *Analysis, it miramarket.StrategyItem) Row {
	var mk []string
	for _, l := range a.Legs {
		mk = append(mk, l.Label)
	}
	r := Row{StrategyID: a.StrategyID, Name: a.Name, Mode: a.Mode, RunStatus: a.RunStatus, Source: a.Source, Runs: a.RunCount,
		StartedAt: a.StartedAt, EndedAt: a.EndedAt, DurationMin: a.DurationMin, PrincipalUSD: a.PrincipalUSD,
		PnLUSD: round(a.PnLUSD, 4), PnLNetUSD: round(a.PnLNetUSD, 4),
		SettledUSD: round(a.SettledPnLUSD, 4), SettledNetUSD: round(a.SettledPnLUSD-a.ModelledFeesUSD, 4),
		ReturnPct: a.ReturnPct, FeesUSD: round(a.FeesUSD, 4), RecordedFeesUSD: round(a.RecordedFeesUSD, 4),
		ModelledFeesUSD: round(a.ModelledFeesUSD, 4), FeeSource: a.FeeSource, Venues: strings.Join(a.Venues, ", "),
		Markets: short(strings.Join(mk, " | "), 160), Trades: len(a.Trades), Loaded: true}
	if r.Name == "" {
		r.Name = it.Name
	}
	if a.Failure != nil {
		r.FailureCategory, r.Failure = a.Failure.Category, a.Failure.Message
	}
	return r
}

func (b *Book) Progress() Progress {
	b.mu.Lock()
	defer b.mu.Unlock()
	return Progress{Syncing: b.syncing, Done: b.done, Total: b.total, Error: b.lastErr}
}

func (b *Book) startSync(items []miramarket.StrategyItem) {
	b.mu.Lock()
	if b.syncing {
		b.mu.Unlock()
		return
	}
	b.syncing, b.done, b.total, b.lastErr = true, 0, 0, ""
	b.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		var todo []miramarket.StrategyItem
		for _, it := range items {
			if it.RunID == "" {
				continue
			}
			if c, ok := b.load(ctx, it); ok && miramarket.Terminal(it.RunStatus) && !b.needsRelabel(c) {
				continue
			}
			todo = append(todo, it)
		}
		b.mu.Lock()
		b.total = len(todo)
		b.mu.Unlock()
		for _, it := range todo {
			if _, err := b.fetch(ctx, it); err != nil {
				slog.Warn("run sync", "strategy", it.ID, "err", err)
				b.mu.Lock()
				b.lastErr = err.Error()
				b.mu.Unlock()
				if ctx.Err() != nil {
					break
				}
			}
			b.mu.Lock()
			b.done++
			b.mu.Unlock()
		}
		b.mu.Lock()
		b.syncing = false
		b.mu.Unlock()
	}()
}

// needsRelabel: a cached run on a Polymarket market that hadn't resolved
// when cached gets its labels refreshed now and then, to pick up the outcome.
func (b *Book) needsRelabel(c *cached) bool {
	if c.Version < labelVersion {
		return true
	}
	if time.Since(c.LabeledAt) < relabelAt {
		return false
	}
	for _, m := range c.Labels {
		if m.Venue == "polymarket" && m.Resolved == nil {
			return true
		}
	}
	return false
}

// fetch loads one strategy's latest run from the CLI (or relabels a cached
// one), caches finished runs and returns the analysis.
func (b *Book) fetch(ctx context.Context, it miramarket.StrategyItem) (*Analysis, error) {
	var d *miramarket.StrategyDetail
	var raw []byte
	if c, ok := b.load(ctx, it); ok && miramarket.Terminal(it.RunStatus) {
		var err error
		if d, err = miramarket.ParseDetail(c.Detail); err != nil {
			return nil, err
		}
		raw = c.Detail
	} else {
		var err error
		if d, raw, err = b.CLI.Detail(ctx, it.ID); err != nil {
			return nil, err
		}
	}
	labels := b.label(ctx, Refs(d))
	a := b.analyze(ctx, d, labels)
	if miramarket.Terminal(d.RunStatus) {
		c := cached{Version: labelVersion, RunID: d.RunID, RunStatus: d.RunStatus, Detail: raw, Labels: labels, LabeledAt: time.Now()}
		if js, err := json.Marshal(c); err == nil {
			_ = b.Store.Put(ctx, key(it.ID), string(js))
		}
	} else {
		b.mu.Lock()
		if b.live == nil {
			b.live = map[string]liveEntry{}
		}
		b.live[it.ID] = liveEntry{a: a, at: time.Now()}
		b.mu.Unlock()
	}
	return a, nil
}

// Analysis returns one strategy's latest run, fetching it now if needed.
// ref is a strategy id or (part of) its name.
func (b *Book) Analysis(ctx context.Context, ref string) (*Analysis, error) {
	items, err := b.strategies(ctx, false)
	if err != nil {
		return nil, err
	}
	it, err := find(items, ref)
	if err != nil {
		return nil, err
	}
	if it.RunID == "" {
		return nil, fmt.Errorf("strategy %q has never run", it.Name)
	}
	if a := b.cachedAnalysis(ctx, it); a != nil {
		return a, nil
	}
	return b.fetch(ctx, it)
}

func find(items []miramarket.StrategyItem, ref string) (miramarket.StrategyItem, error) {
	ref = strings.TrimSpace(ref)
	for _, it := range items {
		if it.ID == ref || it.RunID == ref {
			return it, nil
		}
	}
	var hits []miramarket.StrategyItem
	for _, it := range items {
		if ref != "" && strings.Contains(strings.ToLower(it.Name), strings.ToLower(ref)) {
			hits = append(hits, it)
		}
	}
	switch {
	case len(hits) == 1:
		return hits[0], nil
	case len(hits) > 1:
		var names []string
		for i, h := range hits {
			if i == 6 {
				break
			}
			names = append(names, fmt.Sprintf("%s (%s)", h.Name, h.ID))
		}
		return miramarket.StrategyItem{}, fmt.Errorf("%d strategies match %q; use an id: %s", len(hits), ref, strings.Join(names, "; "))
	}
	return miramarket.StrategyItem{}, fmt.Errorf("no Miramarket strategy matches %q", ref)
}

// label resolves Polymarket markets (question, outcome, resolution) in one
// Gamma call; stocks and perps are labelled from their ids.
func (b *Book) label(ctx context.Context, refs []TokenRef) map[string]Market {
	out := map[string]Market{}
	var ids, loose []string
	byID := map[string][]string{} // market id -> tokens
	for _, r := range refs {
		v := VenueOf(r.MarketID, r.TokenID)
		switch v {
		case "base_stocks":
			out[r.TokenID] = Market{Venue: v, MarketID: r.TokenID, Label: stockLabel(r.TokenID)}
		case "hyperliquid":
			out[r.TokenID] = Market{Venue: v, MarketID: r.TokenID, Label: strings.TrimPrefix(r.TokenID, "hl:") + "-PERP"}
		case "polymarket":
			if r.MarketID != "" {
				if _, ok := byID[r.MarketID]; !ok {
					ids = append(ids, r.MarketID)
				}
				byID[r.MarketID] = append(byID[r.MarketID], r.TokenID)
			} else {
				loose = append(loose, r.TokenID)
			}
		}
	}
	if b.PM == nil {
		return out
	}
	if len(ids) > 0 {
		ms, err := b.PM.MarketsByIDAny(ctx, ids)
		if err != nil {
			slog.Debug("label markets", "err", err)
		}
		for i := range ms {
			for _, tok := range byID[ms[i].ID] {
				out[tok] = pmMarket(&ms[i], tok)
			}
		}
	}
	for _, tok := range loose { // tokens seen only in trades
		if _, ok := out[tok]; ok {
			continue
		}
		ms, _ := b.PM.MarketsByToken(ctx, []string{tok})
		for i := range ms {
			if slices.Contains(ms[i].TokenIDs, tok) {
				out[tok] = pmMarket(&ms[i], tok)
			}
		}
	}
	return out
}

func pmMarket(m *polymarket.Market, token string) Market {
	out := Market{Venue: "polymarket", MarketID: m.ID, Label: short(m.Question, 70), URL: m.URL,
		FeeRate: m.FeeRate, FeeExponent: m.FeeExponent, FeeKnown: true}
	for i, t := range m.TokenIDs {
		if t != token || i >= len(m.Outcomes) {
			continue
		}
		out.Outcome = m.Outcomes[i]
		out.Label += " · " + m.Outcomes[i]
		if m.Closed && i < len(m.Prices) && (m.Prices[i] >= 0.99 || m.Prices[i] <= 0.01) {
			r := math.Round(m.Prices[i])
			out.Resolved = &r
		}
	}
	return out
}

// ---- track record ----

type Bucket struct {
	Key       string  `json:"key"`
	Runs      int     `json:"runs"`
	PnLUSD    float64 `json:"pnl_usd"`
	PnLNetUSD float64 `json:"pnl_net_usd"`
	Principal float64 `json:"principal_usd"`
	Wins      int     `json:"wins"`
	Losses    int     `json:"losses"`
	Failed    int     `json:"failed"`
	FeesUSD   float64 `json:"fees_usd"`
}

type Record struct {
	Runs            int      `json:"runs"`
	Loaded          int      `json:"loaded"`
	PnLUSD          float64  `json:"pnl_usd"`         // gross: recorded fees are already in it
	PnLNetUSD       float64  `json:"pnl_net_usd"`     // minus the fees modelled from the market's schedule
	SettledUSD      float64  `json:"settled_pnl_usd"` // realized only, no open legs
	SettledNetUSD   float64  `json:"settled_net_pnl_usd"`
	PrincipalUSD    float64  `json:"principal_usd"`
	FeesUSD         float64  `json:"fees_usd"` // recorded + modelled
	RecordedFeesUSD float64  `json:"recorded_fees_usd"`
	ModelledFeesUSD float64  `json:"modelled_fees_usd"`
	FeeSource       string   `json:"fee_source"` // recorded | modelled | mixed | none
	WinRatePct      float64  `json:"win_rate_pct"`
	ProfitFactor    *float64 `json:"profit_factor,omitempty"` // nil without losses
	AvgWinUSD       float64  `json:"avg_win_usd"`
	AvgLossUSD      float64  `json:"avg_loss_usd"`
	FailRatePct     float64  `json:"fail_rate_pct"`
	Best            *Row     `json:"best,omitempty"`
	Worst           *Row     `json:"worst,omitempty"`
	ByMode          []Bucket `json:"by_mode"`
	ByVenue         []Bucket `json:"by_venue"`
	ByStatus        []Bucket `json:"by_status"`
	BySource        []Bucket `json:"by_source"`
	Failures        []Bucket `json:"failure_categories"`
	Note            string   `json:"note,omitempty"`
	// ResetAt says the book was started fresh here: rows that began earlier are
	// history and are not in these totals.
	ResetAt string `json:"reset_at,omitempty"`
}

// Summarize builds the track record over rows (already filtered by mode).
// Win rate, profit factor and best/worst use PnL net of modelled fees; the
// gross totals stay alongside so the difference is visible.
func Summarize(rows []Row) Record { return SummarizeSince(rows, time.Time{}) }

// SummarizeSince is Summarize over the rows that began at or after `since`
// (zero time: all of them), so a reset book measures from its own start instead
// of inheriting a record nobody believes in any more.
func SummarizeSince(rows []Row, since time.Time) Record {
	rows = Since(rows, since)
	rec := Record{}
	if !since.IsZero() {
		rec.ResetAt = since.UTC().Format("2006-01-02T15:04:05Z")
	}
	buckets := map[string]map[string]*Bucket{"mode": {}, "venue": {}, "status": {}, "source": {}, "fail": {}}
	add := func(dim, k string, r Row) {
		if k == "" {
			k = "unknown"
		}
		bk := buckets[dim][k]
		if bk == nil {
			bk = &Bucket{Key: k}
			buckets[dim][k] = bk
		}
		net := r.PnLUSD - r.ModelledFeesUSD
		bk.Runs++
		bk.PnLUSD += r.PnLUSD
		bk.PnLNetUSD += net
		bk.Principal += r.PrincipalUSD
		bk.FeesUSD += r.FeesUSD
		// A still-running run has no win/loss outcome yet: its modelled entry
		// fee can make net negative, but that is not a closed result.
		counted := net != 0 && (r.PnLUSD != 0 || miramarket.Terminal(r.RunStatus))
		switch {
		case r.RunStatus == "failed":
			bk.Failed++
		case counted && net > 0:
			bk.Wins++
		case counted && net < 0:
			bk.Losses++
		}
	}
	var netWin, netLoss float64
	var bestNet, worstNet float64
	wins, losses, failed := 0, 0, 0
	for i := range rows {
		r := rows[i]
		net := r.PnLUSD - r.ModelledFeesUSD
		rec.Runs++
		if !r.Loaded {
			add("status", r.RunStatus, r)
			add("mode", r.Mode, r)
			continue
		}
		rec.Loaded++
		rec.PnLUSD += r.PnLUSD
		rec.PnLNetUSD += net
		rec.SettledUSD += r.SettledUSD
		rec.SettledNetUSD += r.SettledUSD - r.ModelledFeesUSD
		rec.PrincipalUSD += r.PrincipalUSD
		rec.FeesUSD += r.FeesUSD
		rec.RecordedFeesUSD += r.RecordedFeesUSD
		rec.ModelledFeesUSD += r.ModelledFeesUSD
		counted := net != 0 && (r.PnLUSD != 0 || miramarket.Terminal(r.RunStatus))
		switch {
		case counted && net > 0:
			wins++
			netWin += net
		case counted && net < 0:
			losses++
			netLoss -= net
		}
		if r.RunStatus == "failed" {
			failed++
			add("fail", r.FailureCategory, r)
		}
		if r.Trades > 0 && (rec.Best == nil || net > bestNet) {
			rec.Best, bestNet = &rows[i], net
		}
		if r.Trades > 0 && (rec.Worst == nil || net < worstNet) {
			rec.Worst, worstNet = &rows[i], net
		}
		add("mode", r.Mode, r)
		add("status", r.RunStatus, r)
		add("source", r.Source, r)
		for _, v := range strings.Split(r.Venues, ", ") {
			if v != "" {
				add("venue", v, r)
			}
		}
		if r.Venues == "" {
			add("venue", "no fills", r)
		}
	}
	if wins+losses > 0 {
		rec.WinRatePct = round(float64(wins)/float64(wins+losses)*100, 1)
	}
	if wins > 0 {
		rec.AvgWinUSD = round(netWin/float64(wins), 4)
	}
	if losses > 0 {
		rec.AvgLossUSD = round(-netLoss/float64(losses), 4)
	}
	if netLoss > 0 {
		pf := round(netWin/netLoss, 3)
		rec.ProfitFactor = &pf
	}
	if rec.Loaded > 0 {
		rec.FailRatePct = round(float64(failed)/float64(rec.Loaded)*100, 1)
	}
	if wins+losses < 10 {
		rec.Note = fmt.Sprintf("Only %d runs with PnL: win rate and profit factor are not meaningful yet.", wins+losses)
	}
	rec.FeeSource = combineFeeSource(rows)
	if rec.ModelledFeesUSD > 0 {
		s := fmt.Sprintf("$%.2f of fees were modelled from the market's schedule, so net PnL is an estimate.", rec.ModelledFeesUSD)
		if rec.Note != "" {
			rec.Note += " "
		}
		rec.Note += s
	}
	rec.PnLUSD, rec.PnLNetUSD, rec.PrincipalUSD, rec.FeesUSD = round(rec.PnLUSD, 4), round(rec.PnLNetUSD, 4), round(rec.PrincipalUSD, 2), round(rec.FeesUSD, 4)
	rec.RecordedFeesUSD, rec.ModelledFeesUSD = round(rec.RecordedFeesUSD, 4), round(rec.ModelledFeesUSD, 4)
	rec.SettledUSD, rec.SettledNetUSD = round(rec.SettledUSD, 4), round(rec.SettledNetUSD, 4)
	list := func(dim string) []Bucket {
		var out []Bucket
		for _, bk := range buckets[dim] {
			bk.PnLUSD, bk.PnLNetUSD, bk.Principal, bk.FeesUSD = round(bk.PnLUSD, 4), round(bk.PnLNetUSD, 4), round(bk.Principal, 2), round(bk.FeesUSD, 4)
			out = append(out, *bk)
		}
		sort.Slice(out, func(i, j int) bool {
			return out[i].Runs > out[j].Runs || out[i].Runs == out[j].Runs && out[i].Key < out[j].Key
		})
		return out
	}
	rec.ByMode, rec.ByVenue, rec.ByStatus, rec.BySource, rec.Failures = list("mode"), list("venue"), list("status"), list("source"), list("fail")
	return rec
}

// combineFeeSource rolls per-run fee sources into one label for the record.
func combineFeeSource(rows []Row) string {
	var recorded, modelled bool
	for _, r := range rows {
		if !r.Loaded {
			continue
		}
		switch r.FeeSource {
		case FeeSourceModelled:
			modelled = true
		case FeeSourceMixed:
			recorded, modelled = true, true
		case FeeSourceRecorded:
			recorded = true
		case FeeSourceNone:
		default:
			// Older rows may not carry the label; the numbers still tell.
			recorded = recorded || r.RecordedFeesUSD > 0 || r.FeesUSD > r.ModelledFeesUSD
			modelled = modelled || r.ModelledFeesUSD > 0
		}
	}
	switch {
	case modelled && recorded:
		return FeeSourceMixed
	case modelled:
		return FeeSourceModelled
	case recorded:
		return FeeSourceRecorded
	default:
		return FeeSourceNone
	}
}

// Filter keeps rows of one mode ("live", "demo"; anything else = all).
func Filter(rows []Row, mode string) []Row {
	if mode != "live" && mode != "demo" {
		return rows
	}
	var out []Row
	for _, r := range rows {
		if r.Mode == mode {
			out = append(out, r)
		}
	}
	return out
}

// Cumulative returns rows with a running PnL total by end time (for the
// track-record curve).
func Cumulative(rows []Row) []map[string]any {
	var done []Row
	for _, r := range rows {
		if r.Loaded && r.EndedAt != "" {
			done = append(done, r)
		}
	}
	sort.Slice(done, func(i, j int) bool { return done[i].EndedAt < done[j].EndedAt })
	cum := map[string]float64{}
	var out []map[string]any
	for _, r := range done {
		cum[r.Mode] += r.PnLUSD
		cum["all"] += r.PnLUSD
		// live_usd / demo_usd carry each mode's running total on every row.
		out = append(out, map[string]any{"time": r.EndedAt, "mode": r.Mode, "strategy": r.Name, "pnl_usd": r.PnLUSD,
			"cum_mode_usd": round(cum[r.Mode], 4), "cum_all_usd": round(cum["all"], 4),
			"live_usd": round(cum["live"], 4), "demo_usd": round(cum["demo"], 4)})
	}
	return out
}

// CumulativeSpec charts Cumulative rows: one mode, or live (left axis) and
// demo (right axis) since their principals differ by orders of magnitude.
func CumulativeSpec(rows []map[string]any, mode string) viz.Spec {
	sp := viz.Spec{Title: "Cumulative realized PnL (gross)", Type: "step", Data: rows, X: "time", YTitle: "USD"}
	switch mode {
	case "live", "demo":
		sp.Y = []string{mode + "_usd"}
	default:
		sp.Y, sp.Y2, sp.YTitle, sp.Y2Title = []string{"live_usd"}, []string{"demo_usd"}, "live USD", "demo USD"
	}
	return sp
}

// FeeRate is the fee per side observed on the account's live fills for a
// venue (fees ÷ traded notional), from cached runs only. n is the number of
// legs it is based on; 0 means no data.
func (b *Book) FeeRate(ctx context.Context, venue string) (rate float64, n int) {
	items, err := b.strategies(ctx, false)
	if err != nil {
		return 0, 0
	}
	var fees, notional float64
	for _, it := range items {
		if it.LiveMode != "live" || !miramarket.Terminal(it.RunStatus) {
			continue
		}
		a := b.cachedAnalysis(ctx, it)
		if a == nil {
			continue
		}
		for _, l := range a.Legs {
			if l.Venue == venue && l.FeesUSD > 0 {
				fees += l.FeesUSD
				notional += l.BoughtUSD + l.SoldUSD + l.SettledUSD
				n++
			}
		}
	}
	if notional == 0 {
		return 0, 0
	}
	return fees / notional, n
}

func graphKey(strategyID, runID string) string { return "mm_graph:" + strategyID + ":" + runID }

// Graph returns the strategy graph behind a run, pulled from Miramarket and
// cached per run (the pull is the strategy as it is now; for a finished run
// that is the graph that ran unless it was edited afterwards).
func (b *Book) Graph(ctx context.Context, an *Analysis) (json.RawMessage, error) {
	k := graphKey(an.StrategyID, an.RunID)
	if raw, err := b.Store.Get(ctx, k); err == nil && raw != "" {
		return json.RawMessage(raw), nil
	}
	env, err := b.CLI.Pull(ctx, an.StrategyID)
	if err != nil {
		return nil, err
	}
	if err := env.Err(); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(env["strategy"])
	if err != nil {
		return nil, err
	}
	if miramarket.Terminal(an.RunStatus) {
		_ = b.Store.Put(ctx, k, string(raw))
	}
	return raw, nil
}
