// Package calendar lists what is scheduled to move Miramarket's venues:
// FOMC decisions and US macro releases (FRED's release calendar), earnings
// of the stocks behind the tokenized B20s (Nasdaq), Polymarket resolutions,
// the catalysts and deadlines of tracked theses, and perp funding times.
package calendar

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // FRED times are US Central; containers may lack zoneinfo

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/thesis"
	"github.com/Yanuk-K/miradesk/internal/venues/basestocks"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

const (
	KindFOMC       = "fomc"
	KindMacro      = "macro"
	KindEarnings   = "earnings"
	KindResolution = "resolution"
	KindThesis     = "thesis"
	KindFunding    = "funding"
)

// Kinds shown by default (funding is opt-in: it repeats every few hours).
var Kinds = []string{KindFOMC, KindMacro, KindEarnings, KindResolution, KindThesis}

type Event struct {
	Time       time.Time `json:"time"`
	AllDay     bool      `json:"all_day,omitempty"`
	Kind       string    `json:"kind"`
	Title      string    `json:"title"`
	Detail     string    `json:"detail,omitempty"`
	Ref        string    `json:"ref,omitempty"` // market id, symbol, thesis id
	URL        string    `json:"url,omitempty"`
	Importance int       `json:"importance"` // 1–3
}

// Release is a FRED release id worth watching.
type Release struct {
	ID         int
	Name       string
	Kind       string
	Importance int
	Moves      string // what it tends to move
}

var Releases = []Release{
	{10, "CPI", KindMacro, 3, "Fed and inflation markets, crypto, stocks"},
	{50, "Jobs report (nonfarm payrolls, unemployment)", KindMacro, 3, "Fed, recession and unemployment markets"},
	{54, "PCE inflation / personal income", KindMacro, 2, "Fed and inflation markets"},
	{53, "GDP", KindMacro, 2, "recession and growth markets"},
	{46, "PPI", KindMacro, 2, "inflation markets"},
	{9, "Retail sales", KindMacro, 1, "growth and consumer markets"},
	{192, "JOLTS job openings", KindMacro, 1, "labor-market and Fed markets"},
}

type Calendar struct {
	H      *httpx.Client
	PM     *polymarket.Client
	Theses *thesis.Repo // optional
	Now    func() time.Time
}

func (c *Calendar) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Events gathers the window's events from every source, sorted by time.
// Errors are per source; the rest still return.
func (c *Calendar) Events(ctx context.Context, days int, kinds []string) ([]Event, map[string]string) {
	if days <= 0 {
		days = 14
	}
	if len(kinds) == 0 {
		kinds = Kinds
	}
	now := c.now().UTC()
	from, to := now.Add(-6*time.Hour), now.Add(time.Duration(days)*24*time.Hour)
	want := func(k string) bool { return slices.Contains(kinds, k) }
	var mu sync.Mutex
	var out []Event
	errs := map[string]string{}
	add := func(src string, evs []Event, err error) {
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			errs[src] = err.Error()
		}
		for _, e := range evs {
			if !e.Time.Before(from) && e.Time.Before(to) && want(e.Kind) {
				out = append(out, e)
			}
		}
	}
	var wg sync.WaitGroup
	run := func(f func()) { wg.Add(1); go func() { defer wg.Done(); f() }() }
	if want(KindMacro) {
		run(func() { evs, err := c.macro(ctx, from, to); add("fred", evs, err) })
	}
	if want(KindFOMC) {
		run(func() { evs, err := c.fomc(ctx); add("fomc", evs, err) })
	}
	if want(KindEarnings) {
		run(func() { evs, err := c.earnings(ctx); add("earnings", evs, err) })
	}
	if want(KindResolution) && c.PM != nil {
		run(func() { evs, err := c.resolutions(ctx); add("polymarket", evs, err) })
	}
	if want(KindThesis) && c.Theses != nil {
		run(func() { evs, err := c.theses(ctx); add("theses", evs, err) })
	}
	if want(KindFunding) {
		add("funding", Funding(now, to), nil)
	}
	wg.Wait()
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Time.Equal(out[j].Time) {
			return out[i].Time.Before(out[j].Time)
		}
		return out[i].Importance > out[j].Importance
	})
	return out, errs
}

// ---- FRED release calendar ----

var (
	rowRe   = regexp.MustCompile(`(?s)<tr[^>]*>(.*?)</tr>`)
	tagRe   = regexp.MustCompile(`<[^>]+>`)
	dayRe   = regexp.MustCompile(`(Monday|Tuesday|Wednesday|Thursday|Friday|Saturday|Sunday) (January|February|March|April|May|June|July|August|September|October|November|December) (\d{1,2}), (\d{4})`)
	clockRe = regexp.MustCompile(`\b(\d{1,2}:\d{2} [ap]m)\b`)
	central = mustLoc("America/Chicago")
)

func mustLoc(name string) *time.Location {
	l, err := time.LoadLocation(name)
	if err != nil {
		return time.UTC
	}
	return l
}

// ParseFRED reads a FRED release-calendar page: a bold date row followed by
// rows with a time (US Central) and the release name.
func ParseFRED(page string, r Release) []Event {
	var out []Event
	var day string
	for _, m := range rowRe.FindAllStringSubmatch(page, -1) {
		text := strings.Join(strings.Fields(html.UnescapeString(tagRe.ReplaceAllString(m[1], " "))), " ")
		if d := dayRe.FindString(text); d != "" {
			day = d
			continue
		}
		clock := clockRe.FindString(text)
		if day == "" || clock == "" {
			continue
		}
		t, err := time.ParseInLocation("Monday January 2, 2006 3:04 pm", day+" "+clock, central)
		if err != nil {
			continue
		}
		out = append(out, Event{Time: t.UTC(), Kind: r.Kind, Title: r.Name, Detail: "Moves: " + r.Moves, Importance: r.Importance,
			URL: fmt.Sprintf("https://fred.stlouisfed.org/releases/calendar?rid=%d", r.ID)})
		day = "" // one entry per date
	}
	return out
}

func (c *Calendar) macro(ctx context.Context, from, to time.Time) ([]Event, error) {
	var out []Event
	var firstErr error
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, r := range Releases {
		for y := from.Year(); y <= to.Year(); y++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				b, err := c.H.Do(ctx, httpx.Req{URL: fmt.Sprintf("https://fred.stlouisfed.org/releases/calendar?rid=%d&y=%d", r.ID, y), TTL: 12 * time.Hour})
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					if firstErr == nil {
						firstErr = fmt.Errorf("FRED %s: %w", r.Name, err)
					}
					return
				}
				out = append(out, ParseFRED(string(b), r)...)
			}()
		}
	}
	wg.Wait()
	if len(out) > 0 {
		firstErr = nil // partial data is fine
	}
	return out, firstErr
}

// ---- FOMC meetings (federalreserve.gov) ----

var (
	fomcYearRe = regexp.MustCompile(`(\d{4}) FOMC Meetings`)
	fomcRowRe  = regexp.MustCompile(`(?s)fomc-meeting__month[^>]*>\s*<strong>([A-Za-z/]+)</strong>.*?fomc-meeting__date[^>]*>\s*([0-9]{1,2})(?:-([0-9]{1,2}))?(\*?)`)
)

// ParseFOMC reads the Fed's meeting calendar. The statement comes out at
// 2:00 pm ET on a meeting's last day; "*" marks meetings with projections.
func ParseFOMC(page string) []Event {
	var out []Event
	heads := fomcYearRe.FindAllStringSubmatchIndex(page, -1)
	for i, h := range heads {
		year := page[h[2]:h[3]]
		end := len(page)
		if i+1 < len(heads) {
			end = heads[i+1][0]
		}
		for _, m := range fomcRowRe.FindAllStringSubmatch(page[h[1]:end], -1) {
			month := m[1]
			if j := strings.LastIndex(month, "/"); j >= 0 { // "Apr/May": ends in the second month
				month = month[j+1:]
			}
			lastDay := m[2]
			if m[3] != "" {
				lastDay = m[3]
			}
			var t time.Time
			var err error
			for _, layout := range []string{"January 2 2006", "Jan 2 2006"} {
				if t, err = time.ParseInLocation(layout, month+" "+lastDay+" "+year, newYork); err == nil {
					break
				}
			}
			if err != nil {
				continue
			}
			detail := "Rate decision and statement 2:00 pm ET, press conference 2:30 pm ET"
			if m[4] == "*" {
				detail += "; new economic projections (dot plot)"
			}
			out = append(out, Event{Time: t.Add(14 * time.Hour).UTC(), Kind: KindFOMC, Title: "FOMC rate decision", Detail: detail, Importance: 3,
				URL: "https://www.federalreserve.gov/monetarypolicy/fomccalendars.htm"})
		}
	}
	return out
}

func (c *Calendar) fomc(ctx context.Context) ([]Event, error) {
	b, err := c.H.Do(ctx, httpx.Req{URL: "https://www.federalreserve.gov/monetarypolicy/fomccalendars.htm", TTL: 24 * time.Hour})
	if err != nil {
		return nil, fmt.Errorf("FOMC calendar: %w", err)
	}
	return ParseFOMC(string(b)), nil
}

// ---- earnings (Nasdaq) ----

var (
	annRe    = regexp.MustCompile(`(?i)for [A-Z.]+:\s*([A-Z][a-z]{2} \d{1,2}, \d{4})`)
	newYork  = mustLoc("America/New_York")
	browserA = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36"
)

// ParseEarnings reads Nasdaq's earnings-date answer: the date, and whether
// it comes before the open (≈ 7:00 ET) or after the close (≈ 16:05 ET).
func ParseEarnings(sym string, raw []byte) (Event, bool) {
	var v struct {
		Data struct {
			ReportText   string `json:"reportText"`
			Announcement string `json:"announcement"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return Event{}, false
	}
	m := annRe.FindStringSubmatch(v.Data.Announcement)
	if m == nil {
		return Event{}, false
	}
	day, err := time.ParseInLocation("Jan 2, 2006", m[1], newYork)
	if err != nil {
		return Event{}, false
	}
	e := Event{Kind: KindEarnings, Ref: sym, Importance: 2, URL: "https://www.nasdaq.com/market-activity/stocks/" + strings.ToLower(sym) + "/earnings"}
	txt := strings.ToLower(v.Data.ReportText)
	switch {
	case strings.Contains(txt, "after market close"):
		e.Time, e.Detail = day.Add(16*time.Hour+5*time.Minute).UTC(), "after the close"
	case strings.Contains(txt, "before market open"):
		e.Time, e.Detail = day.Add(7*time.Hour).UTC(), "before the open"
	default:
		e.Time, e.AllDay, e.Detail = day.Add(12*time.Hour).UTC(), true, "time not announced"
	}
	if strings.Contains(v.Data.Announcement, "*") {
		e.Detail += " (expected date)"
	}
	if i := strings.Index(v.Data.ReportText, "consensus EPS forecast"); i >= 0 {
		rest := v.Data.ReportText[i:]
		if j := strings.Index(rest, "."); j > 0 {
			if k := strings.Index(rest[j+1:], "."); k > 0 {
				e.Detail += "; " + strings.TrimSpace(rest[:j+1+k])
			}
		}
	}
	return e, true
}

func (c *Calendar) earnings(ctx context.Context) ([]Event, error) {
	var out []Event
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 3)
	var lastErr error
	for _, t := range basestocks.Catalog {
		if t.Pool == "" {
			continue // not tradable on Miramarket
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			b, err := c.H.Do(ctx, httpx.Req{URL: "https://api.nasdaq.com/api/analyst/" + t.Underlying + "/earnings-date", TTL: 12 * time.Hour, Retries: 1,
				Header: map[string]string{"User-Agent": browserA, "Accept": "application/json, text/plain, */*", "Origin": "https://www.nasdaq.com", "Referer": "https://www.nasdaq.com/"}})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				lastErr = err
				return
			}
			if e, ok := ParseEarnings(t.Underlying, b); ok {
				e.Title = fmt.Sprintf("%s earnings (%s)", t.Underlying, t.Symbol)
				out = append(out, e)
			}
		}()
	}
	wg.Wait()
	if len(out) > 0 {
		lastErr = nil
	}
	return out, lastErr
}

// ---- Polymarket resolutions ----

func (c *Calendar) resolutions(ctx context.Context) ([]Event, error) {
	evs, err := c.PM.Events(ctx, 200)
	if err != nil {
		return nil, err
	}
	var out []Event
	for _, e := range evs {
		if e.Volume24h < 25000 || isSports(e.Tags) || recurring(e) || len(e.Markets) == 0 {
			continue
		}
		end, err := time.Parse(time.RFC3339, e.EndDate)
		if err != nil {
			continue
		}
		top := e.Markets[0]
		for _, m := range e.Markets {
			if m.Volume24h > top.Volume24h {
				top = m
			}
		}
		imp := 1
		switch {
		case e.Volume24h >= 1e6:
			imp = 3
		case e.Volume24h >= 1e5:
			imp = 2
		}
		detail := fmt.Sprintf("$%.0fk traded in 24h", e.Volume24h/1000)
		if len(e.Markets) > 1 {
			detail += fmt.Sprintf(", %d markets", len(e.Markets))
		}
		out = append(out, Event{Time: end, Kind: KindResolution, Title: e.Title, Detail: detail, Ref: top.ID, URL: e.URL, Importance: imp})
	}
	return out, nil
}

// recurring drops the daily and weekly series (weather, "Up or Down",
// daily price strikes) that would bury one-off resolutions.
func recurring(e polymarket.Event) bool {
	for _, t := range e.Tags {
		switch strings.ToLower(t) {
		case "recurring", "daily", "weekly", "hide-from-new", "weather", "up-or-down", "multi-strikes":
			return true
		}
	}
	t := strings.ToLower(e.Title)
	return strings.Contains(t, "up or down") || strings.Contains(t, "highest temperature") || strings.Contains(t, "lowest temperature")
}

var sportsTags = map[string]bool{"sports": true, "esports": true, "games": true, "soccer": true, "nba": true, "nfl": true, "mlb": true, "nhl": true, "tennis": true}

func isSports(tags []string) bool {
	for _, t := range tags {
		if sportsTags[strings.ToLower(t)] {
			return true
		}
	}
	return false
}

// ---- theses ----

func (c *Calendar) theses(ctx context.Context) ([]Event, error) {
	ts, err := c.Theses.List(ctx, thesis.Open, 300)
	if err != nil {
		return nil, err
	}
	var out []Event
	day := func(s string) (time.Time, bool) {
		if len(s) >= 10 {
			s = s[:10]
		}
		t, err := time.Parse("2006-01-02", s)
		return t.Add(12 * time.Hour), err == nil
	}
	for _, t := range ts {
		for _, cat := range t.Catalysts {
			if d, ok := day(cat.Date); ok {
				out = append(out, Event{Time: d, AllDay: true, Kind: KindThesis, Title: cat.Event, Detail: "Catalyst for: " + t.Claim, Ref: t.ID, Importance: 2})
			}
		}
		for _, inv := range t.Invalidations {
			if inv.Kind == "date" && inv.Triggered == "" {
				if d, ok := day(inv.Date); ok {
					out = append(out, Event{Time: d, AllDay: true, Kind: KindThesis, Title: "Deadline: " + inv.Description, Detail: "Invalidates: " + t.Claim, Ref: t.ID, Importance: 3})
				}
			}
		}
		if end, err := time.Parse(time.RFC3339, t.EndDate); err == nil {
			out = append(out, Event{Time: end, Kind: KindThesis, Title: "Resolves: " + t.Question, Detail: fmt.Sprintf("Thesis %s (%s, %s)", t.ID, t.Status, t.Side), Ref: t.ID, Importance: 2})
		}
	}
	return out, nil
}

// ---- funding ----

// Funding lists perp funding times: Hyperliquid pays every hour; Binance and
// Bybit (whose rates Hyperliquid's predicted funding compares) every 8 hours.
func Funding(now, to time.Time) []Event {
	var out []Event
	end := now.Add(36 * time.Hour)
	if to.Before(end) {
		end = to
	}
	t := now.Truncate(8 * time.Hour).Add(8 * time.Hour)
	for ; t.Before(end); t = t.Add(8 * time.Hour) {
		out = append(out, Event{Time: t, Kind: KindFunding, Title: "Binance / Bybit funding", Detail: "8-hour funding settles; Hyperliquid funds every hour on the hour", Importance: 1})
	}
	return out
}
