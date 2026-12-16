package opps

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/calendar"
	"github.com/Yanuk-K/miradesk/internal/flow"
	"github.com/Yanuk-K/miradesk/internal/links"
	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/quant"
	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
	"github.com/Yanuk-K/miradesk/internal/venues/kalshi"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// Scanner runs every scanner on a timer and keeps the inbox current: hits
// are upserted, and new hits a scan no longer finds expire.
type Scanner struct {
	Repo    *Repo
	Markets *markets.Hub
	// News searches recent news (research.Hub.GoogleNews); optional.
	News func(ctx context.Context, query string, days int) ([]research.Item, error)
	// Calendar supplies the scheduled events the catalyst scanner needs;
	// optional, and without it that kind is skipped.
	Calendar *calendar.Calendar
	// FeeRate is the per-side fee observed on the account's Polymarket
	// fills; the builder fee is used when nil or out of range.
	FeeRate func(ctx context.Context) float64
	Every   time.Duration
	Events  int // Polymarket events to scan (default 200)
	// Kalshi and Links enable the cross-venue and linked-market scanners
	// (optional); LinkBudget caps new pair labels per scan (default 30).
	Kalshi     *kalshi.Client
	Links      *links.Labeler
	LinkBudget int
	Now        func() time.Time

	mu      sync.Mutex
	running bool
	last    Summary
}

type Summary struct {
	At       string            `json:"at"`
	Duration string            `json:"duration"`
	Events   int               `json:"events_scanned"`
	FeeRate  float64           `json:"fee_rate"`
	FeeBasis string            `json:"fee_basis"` // market | builder_only
	Found    map[string]int    `json:"found"`
	Expired  int64             `json:"expired"`
	Errors   map[string]string `json:"errors,omitempty"`
	Running  bool              `json:"running,omitempty"`
}

func (s *Scanner) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Scanner) Last() Summary {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.last
	l.Running = s.running
	return l
}

func (s *Scanner) Run(ctx context.Context) {
	if s.Every <= 0 {
		return
	}
	t := time.NewTimer(90 * time.Second) // after the server and caches settle
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		c, cancel := context.WithTimeout(ctx, 10*time.Minute)
		sum, err := s.Scan(c, nil)
		cancel()
		slog.Info("opportunity scan", "found", sum.Found, "expired", sum.Expired, "dur", sum.Duration, "err", err)
		t.Reset(s.Every)
	}
}

// Scan runs the given kinds (all when empty) once.
func (s *Scanner) Scan(ctx context.Context, kinds []string) (Summary, error) {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return s.Last(), fmt.Errorf("a scan is already running")
	}
	s.running = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.running = false; s.mu.Unlock() }()

	start, now := time.Now(), s.now().UTC()
	if len(kinds) == 0 {
		kinds = Kinds
	}
	want := func(k string) bool { return slices.Contains(kinds, k) }
	fee, basis := polymarket.BuilderFeeRate, "builder_only"
	if s.FeeRate != nil {
		if f := s.FeeRate(ctx); f > 0 && f < 0.1 {
			fee, basis = f, "market"
		}
	}
	sum := Summary{At: now.Format("2006-01-02 15:04"), FeeRate: round(fee, 4), FeeBasis: basis, Found: map[string]int{}, Errors: map[string]string{}}
	results := map[string][]Opportunity{}
	var mu sync.Mutex
	set := func(kind string, os []Opportunity, err error) {
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			sum.Errors[kind] = err.Error()
			return
		}
		results[kind] = os
	}

	var events []polymarket.Event
	wantCatalyst := want(KindCatalyst) && s.Calendar != nil
	if want(KindSumToOne) || want(KindLadder) || want(KindLongshot) || want(KindCrypto) || want(KindNewsLag) || want(KindCross) || want(KindLogical) || wantCatalyst {
		n := s.Events
		if n <= 0 {
			n = 200
		}
		var err error
		if events, err = s.Markets.PM.Events(ctx, n); err != nil {
			for _, k := range []string{KindSumToOne, KindLadder, KindLongshot, KindCrypto, KindNewsLag, KindCross, KindLogical} {
				if want(k) {
					sum.Errors[k] = "polymarket events: " + err.Error()
				}
			}
			if wantCatalyst {
				sum.Errors[KindCatalyst] = "polymarket events: " + err.Error()
			}
		}
		sum.Events = len(events)
	}
	// The news sweep seeds itself with the catalyst scanner's markets, so a
	// scan that wants both must not fetch the calendar twice: compute the
	// leads once and share them. sync.Once also gives the news goroutine a
	// happens-before edge on the shared slice.
	var catOnce sync.Once
	var catLeads []Opportunity
	var catErr error
	catalystLeads := func() ([]Opportunity, error) {
		catOnce.Do(func() { catLeads, catErr = s.catalyst(ctx, events, now) })
		return catLeads, catErr
	}
	var wg sync.WaitGroup
	if len(events) > 0 {
		if want(KindSumToOne) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				set(KindSumToOne, s.verifyArbs(ctx, SumToOne(events, fee, now), fee, now), nil)
			}()
		}
		if want(KindLadder) {
			wg.Add(1)
			go func() { defer wg.Done(); set(KindLadder, s.verifyArbs(ctx, Ladders(events, fee, now), fee, now), nil) }()
		}
		if want(KindLongshot) {
			set(KindLongshot, Longshots(events, fee, now), nil)
		}
		if want(KindCrypto) {
			wg.Add(1)
			go func() { defer wg.Done(); os, err := s.crypto(ctx, events, fee, now); set(KindCrypto, os, err) }()
		}
		if want(KindCross) && s.Kalshi != nil && s.Links != nil {
			wg.Add(1)
			go func() { defer wg.Done(); os, err := s.crossVenue(ctx, events, fee, now); set(KindCross, os, err) }()
		}
		if want(KindLogical) && s.Links != nil {
			wg.Add(1)
			go func() { defer wg.Done(); os, err := s.logical(ctx, events, fee, now); set(KindLogical, os, err) }()
		}
		if want(KindNewsLag) && s.News != nil {
			wg.Add(1)
			go func() {
				defer wg.Done()
				cat, err := catalystLeads()
				if err != nil {
					// The boost is a ranking hint, not coverage: a calendar
					// outage must not hide the categorical sweep that ran.
					slog.Warn("news_lag catalyst boost", "err", err)
				}
				set(KindNewsLag, s.newsLag(ctx, events, now, catalystMarketIDs(cat)), nil)
			}()
		}
		if wantCatalyst {
			wg.Add(1)
			go func() {
				defer wg.Done()
				os, err := catalystLeads()
				if err != nil {
					mu.Lock()
					if src, ok := err.(sourceErrors); ok {
						for k, msg := range src {
							sum.Errors[KindCatalyst+":"+k] = msg
						}
					} else {
						sum.Errors[KindCatalyst] = err.Error()
					}
					mu.Unlock()
				}
				// Partial calendar failures still leave the events that
				// came back, so the hits are recorded even with the error.
				set(KindCatalyst, os, nil)
			}()
		}
	}
	if want(KindFlow) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ws, err := flow.Whales(ctx, s.Markets.PM, flow.Options{MinUSD: 5000, Hours: 3, Limit: 60}, now)
			set(KindFlow, Flow(ws, now), err)
		}()
	}
	if want(KindFunding) {
		wg.Add(1)
		go func() { defer wg.Done(); os, err := s.funding(ctx, now); set(KindFunding, os, err) }()
	}
	if want(KindBasis) {
		wg.Add(1)
		go func() { defer wg.Done(); os, err := s.basis(ctx, now); set(KindBasis, os, err) }()
	}
	if want(KindCarry) {
		wg.Add(1)
		go func() { defer wg.Done(); os, err := s.carry(ctx, now); set(KindCarry, os, err) }()
	}
	wg.Wait()

	var batchRows []store.OpportunityRow
	var expires []store.OpportunityExpire
	prepFailed := map[string]bool{}
	for kind, os := range results {
		var keep []string
		for i := range os {
			row, err := s.Repo.rowForSave(ctx, &os[i])
			if err != nil {
				sum.Errors[kind] = err.Error()
				prepFailed[kind] = true
				continue
			}
			batchRows = append(batchRows, *row)
			keep = append(keep, os[i].ID)
		}
		sum.Found[kind] = len(keep)
		// A partial scan must not expire leads it could not look for: a
		// calendar source error keeps the kind's previous rows alive.
		partial := prepFailed[kind]
		for k := range sum.Errors {
			if k == kind || strings.HasPrefix(k, kind+":") {
				partial = true
				break
			}
		}
		if !partial {
			expires = append(expires, store.OpportunityExpire{Kind: kind, Keep: keep})
		}
	}
	expired, failed, saveErrs, err := s.Repo.Store.SaveOpportunityBatch(ctx, batchRows, expires)
	if err != nil {
		for kind := range results {
			sum.Errors[kind] = err.Error()
			sum.Found[kind] = 0
		}
	} else {
		for kind, n := range failed {
			sum.Found[kind] -= n
		}
		for kind, e := range saveErrs {
			sum.Errors[kind] = e.Error()
		}
		sum.Expired += expired
	}
	if len(sum.Errors) == 0 {
		sum.Errors = nil
	}
	sum.Duration = time.Since(start).Round(time.Second).String()
	s.mu.Lock()
	s.last = sum
	s.mu.Unlock()
	return sum, nil
}

// verifyArbs re-prices each basket from the live order books (Gamma's best
// prices can lag) and records how many baskets the top of book can fill.
func (s *Scanner) verifyArbs(ctx context.Context, os []Opportunity, fee float64, now time.Time) []Opportunity {
	var out []Opportunity
	for _, o := range os {
		if len(o.Legs) > 40 || ctx.Err() != nil {
			continue
		}
		legs := make([]Leg, len(o.Legs))
		copy(legs, o.Legs)
		ok := true
		maxSets := -1.0
		for i := range legs {
			if legs[i].TokenID == "" {
				ok = false
				break
			}
			b, err := s.Markets.PM.Book(ctx, legs[i].TokenID)
			if err != nil || len(b.Asks) == 0 {
				ok = false
				break
			}
			legs[i].Price, legs[i].Shares = b.Asks[0].Price, b.Asks[0].Size
			if maxSets < 0 || b.Asks[0].Size < maxSets {
				maxSets = b.Asks[0].Size
			}
		}
		if !ok {
			continue
		}
		payout, _ := o.Details["payout_per_set"].(float64)
		e := &polymarket.Event{ID: o.EventID, Title: o.EventTitle, URL: o.URL, Liquidity: o.Liquidity}
		v := ArbFromLegs(o.Kind, e, legs, payout, fee, now, o.Why, o.Action)
		if v == nil {
			continue // the books don't confirm it
		}
		v.ID, v.Title, v.DaysLeft = o.ID, o.Title, o.DaysLeft
		// The synthetic event carries only the title, not the tags the row was
		// classified with, so keep the original subject.
		v.Subject = o.Subject
		if v.Subject == "" {
			v.ensureSubject()
		}
		for k, val := range o.Details {
			if _, set := v.Details[k]; !set {
				v.Details[k] = val
			}
		}
		v.MaxSets = round(maxSets, 2)
		cost, _ := v.Details["cost_per_set_after_fees"].(float64)
		fillable := maxSets * cost
		v.Details["fillable_usd_at_top_of_book"] = round(fillable, 2)
		v.Score = round(clamp(1000*v.Edge/cost*sizeW(fillable), 0, 100), 1)
		if maxSets < v.Details["min_sets"].(float64) {
			v.Note = fmt.Sprintf("Top of book fills only %.0f sets; the per-leg minimums need %.0f, so deeper levels (worse prices) are required.", maxSets, v.Details["min_sets"])
			v.Score = round(v.Score/3, 1)
		}
		out = append(out, *v)
	}
	return out
}

func (s *Scanner) crypto(ctx context.Context, events []polymarket.Event, fee float64, now time.Time) ([]Opportunity, error) {
	cev := CryptoEvents(events)
	if len(cev) == 0 {
		return nil, nil
	}
	var coins []string
	seen := map[string]bool{}
	for _, e := range cev {
		if c := CoinOf(e.Title); c != "" && !seen[c] {
			seen[c] = true
			coins = append(coins, c)
		}
	}
	spot, vol, atr, err := SpotVolsATR(ctx, s.Markets.HL, coins, now)
	if err != nil {
		return nil, err
	}
	return Crypto(cev, spot, vol, fee, now, atr), nil
}

// SpotVols returns the perp mark price and 30-day annualized realized
// volatility for each coin, from the same Hyperliquid path the scanner uses.
// Coins without a mark or enough candles are absent from the maps. It is
// SpotVolsATR without the ATR.
func SpotVols(ctx context.Context, hl *hyperliquid.Client, coins []string, now time.Time) (spot, vol map[string]float64, err error) {
	spot, vol, _, err = SpotVolsATR(ctx, hl, coins, now)
	return spot, vol, err
}

// SpotVolsATR also returns each coin's daily ATR as a fraction of spot
// (0.0416 = 4.16%/day), computed from the same 1h candles aggregated into
// daily bars. Touch markets need this input: a 1-minute wick is an intrabar
// range, not a close-to-close move.
func SpotVolsATR(ctx context.Context, hl *hyperliquid.Client, coins []string, now time.Time) (spot, vol, atr map[string]float64, err error) {
	spot, vol, atr = map[string]float64{}, map[string]float64{}, map[string]float64{}
	if hl == nil || len(coins) == 0 {
		return spot, vol, atr, nil
	}
	perps, err := hl.Perps(ctx)
	if err != nil {
		return spot, vol, atr, err
	}
	want := make(map[string]bool, len(coins))
	for _, c := range coins {
		if c != "" {
			want[c] = true
		}
	}
	for _, p := range perps {
		if want[p.Coin] {
			spot[p.Coin] = p.MarkPx
		}
	}
	for coin := range spot {
		cs, err := hl.Candles(ctx, coin, "1h", now.Add(-30*24*time.Hour), now)
		if err != nil || len(cs) < 48 {
			continue
		}
		closes := make([]float64, len(cs))
		for i, c := range cs {
			closes[i] = c.Close
		}
		vol[coin] = quant.AnnualizedVol(closes, 3600)
		if hi, lo, cl, ok := dailyBars(cs); ok && len(cl) > 15 {
			if a := quant.Last(quant.ATR(hi, lo, cl, 14)); !math.IsNaN(a) && a > 0 {
				atr[coin] = a / quant.Last(cl)
			}
		}
	}
	return spot, vol, atr, nil
}

// dailyBars folds 1h candles into calendar-day OHLC so the ATR is a per-day
// range rather than a per-hour one.
func dailyBars(cs []hyperliquid.Candle) (hi, lo, cl []float64, ok bool) {
	day := ""
	for _, c := range cs {
		d := time.UnixMilli(c.T).UTC().Format("2006-01-02")
		if d != day {
			day = d
			hi, lo, cl = append(hi, c.High), append(lo, c.Low), append(cl, c.Close)
			continue
		}
		i := len(hi) - 1
		hi[i], lo[i], cl[i] = math.Max(hi[i], c.High), math.Min(lo[i], c.Low), c.Close
	}
	return hi, lo, cl, len(cl) > 0
}

func (s *Scanner) funding(ctx context.Context, now time.Time) ([]Opportunity, error) {
	perps, err := s.Markets.HL.Perps(ctx)
	if err != nil {
		return nil, err
	}
	cands := FundingCandidates(perps, 30)
	hist := map[string][]hyperliquid.Funding{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, p := range cands {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			h, err := s.Markets.HL.FundingHistory(ctx, p.Coin, now.Add(-30*24*time.Hour))
			if err == nil {
				mu.Lock()
				hist[p.Coin] = h
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return Funding(cands, hist, now), nil
}

func (s *Scanner) basis(ctx context.Context, now time.Time) ([]Opportunity, error) {
	rows, err := s.Markets.StockBasis(ctx, markets.BasisOptions{}, now)
	if err != nil {
		return nil, err
	}
	return Basis(rows, now), nil
}

// sourceErrors carries per-source calendar failures together with the events
// that did come back, so the scan can report each source and still keep the
// partial hits.
type sourceErrors map[string]string

func (e sourceErrors) Error() string {
	keys := make([]string, 0, len(e))
	for k := range e {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+": "+e[k])
	}
	return strings.Join(parts, "; ")
}

func (s *Scanner) catalyst(ctx context.Context, events []polymarket.Event, now time.Time) ([]Opportunity, error) {
	if s.Calendar == nil {
		return nil, nil
	}
	// Only external, scheduled, public events. The calendar also carries the
	// desk's own bookkeeping -- a tracked thesis's deadline, a market's own
	// resolution time -- and matching a market to its own deadline is the desk
	// talking to itself: the first live scan put "Deadline: ... blockade" at the
	// top of the inbox, which is a thesis about a market, not news.
	evs, errs := s.Calendar.Events(ctx, catalystEventHorizonDays, []string{calendar.KindMacro, calendar.KindFOMC, calendar.KindEarnings})
	var ms []polymarket.Market
	for i := range events {
		ms = append(ms, events[i].Markets...)
	}
	out := Catalyst(evs, ms, now)
	if len(errs) > 0 {
		return out, sourceErrors(errs)
	}
	return out, nil
}

// catalystMarketIDs lists the markets of the catalyst leads, best first, so
// the news sweep can put them at the front of its queue.
func catalystMarketIDs(os []Opportunity) []string {
	var ids []string
	seen := map[string]bool{}
	for _, o := range os {
		if o.MarketID == "" || seen[o.MarketID] {
			continue
		}
		seen[o.MarketID] = true
		ids = append(ids, o.MarketID)
	}
	return ids
}

func (s *Scanner) newsLag(ctx context.Context, events []polymarket.Event, now time.Time, catalystIDs []string) []Opportunity {
	ms, eligible := newsSweep(events, now, catalystIDs, newsCandidatesMax)
	// A quiet news_lag count must be tellable from a sweep that never ran or
	// ran short: report the candidates, the eligible board behind them, and
	// the budget on every scan, and call out a budget cut.
	slog.Info("news_lag sweep", "candidates", len(ms), "eligible", eligible,
		"per_category", newsPerCategory, "budget", newsCandidatesMax)
	if len(ms) >= newsCandidatesMax && eligible > len(ms) {
		slog.Warn("news_lag sweep truncated by budget", "candidates", len(ms), "eligible", eligible, "budget", newsCandidatesMax)
	}
	news := map[string][]research.Item{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, newsConcurrency)
	for _, m := range ms {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			items, err := s.News(ctx, NewsQuery(m.Question), 1)
			if err == nil {
				mu.Lock()
				news[m.ID] = items
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return NewsLag(ms, news, now)
}

// KindsArg parses a comma-separated kind list ("" = all).
func KindsArg(s string) ([]string, error) {
	var out []string
	for _, k := range strings.Split(s, ",") {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if !slices.Contains(Kinds, k) {
			return nil, fmt.Errorf("unknown kind %q (use %s)", k, strings.Join(Kinds, ", "))
		}
		out = append(out, k)
	}
	return out, nil
}
