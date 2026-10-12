// Package fred reads US macro series from FRED (Federal Reserve Bank of
// St. Louis). Series data needs no key (the fredgraph CSV download); an
// optional FRED_API_KEY adds full-text search and series metadata.
package fred

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
)

type Client struct {
	h   *httpx.Client
	key string
}

func New(h *httpx.Client, apiKey string) *Client { return &Client{h: h, key: apiKey} }

// HasKey reports whether FRED_API_KEY is set (search + metadata).
func (c *Client) HasKey() bool { return c.key != "" }

// Info describes a series. Popular entries also carry a Group and whether
// the headline number is year-over-year % (price indexes, levels).
type Info struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Units      string `json:"units"`
	Frequency  string `json:"frequency"`
	Group      string `json:"group,omitempty"`
	YoY        bool   `json:"headline_yoy,omitempty"`
	LastUpdate string `json:"last_updated,omitempty"`
	Popularity int    `json:"popularity,omitempty"`
	Notes      string `json:"notes,omitempty"`
}

type Obs struct {
	Date  time.Time
	Value float64
}

type Series struct {
	Info
	Obs []Obs
}

// Popular is a curated set of series that move prediction markets (Fed,
// CPI, jobs, recession) and risk appetite. It backs keyless search and the
// macro widgets.
var Popular = []Info{
	{ID: "DFF", Title: "Effective Federal Funds Rate", Units: "%", Frequency: "Daily", Group: "Rates"},
	{ID: "DFEDTARU", Title: "Fed Funds Target Range, Upper Limit", Units: "%", Frequency: "Daily", Group: "Rates"},
	{ID: "SOFR", Title: "Secured Overnight Financing Rate", Units: "%", Frequency: "Daily", Group: "Rates"},
	{ID: "DGS3MO", Title: "3-Month Treasury Yield", Units: "%", Frequency: "Daily", Group: "Rates"},
	{ID: "DGS2", Title: "2-Year Treasury Yield", Units: "%", Frequency: "Daily", Group: "Rates"},
	{ID: "DGS10", Title: "10-Year Treasury Yield", Units: "%", Frequency: "Daily", Group: "Rates"},
	{ID: "DGS30", Title: "30-Year Treasury Yield", Units: "%", Frequency: "Daily", Group: "Rates"},
	{ID: "T10Y2Y", Title: "10-Year minus 2-Year Treasury Spread", Units: "pts", Frequency: "Daily", Group: "Rates"},
	{ID: "T10Y3M", Title: "10-Year minus 3-Month Treasury Spread", Units: "pts", Frequency: "Daily", Group: "Rates"},
	{ID: "DFII10", Title: "10-Year TIPS Real Yield", Units: "%", Frequency: "Daily", Group: "Rates"},
	{ID: "T5YIE", Title: "5-Year Breakeven Inflation", Units: "%", Frequency: "Daily", Group: "Inflation"},
	{ID: "MORTGAGE30US", Title: "30-Year Fixed Mortgage Rate", Units: "%", Frequency: "Weekly", Group: "Rates"},
	{ID: "BAMLH0A0HYM2", Title: "US High Yield Credit Spread (OAS)", Units: "%", Frequency: "Daily", Group: "Credit"},
	{ID: "CPIAUCSL", Title: "CPI, All Items", Units: "index", Frequency: "Monthly", Group: "Inflation", YoY: true},
	{ID: "CPILFESL", Title: "Core CPI (ex Food & Energy)", Units: "index", Frequency: "Monthly", Group: "Inflation", YoY: true},
	{ID: "PCEPI", Title: "PCE Price Index", Units: "index", Frequency: "Monthly", Group: "Inflation", YoY: true},
	{ID: "PCEPILFE", Title: "Core PCE Price Index", Units: "index", Frequency: "Monthly", Group: "Inflation", YoY: true},
	{ID: "PPIFIS", Title: "PPI, Final Demand", Units: "index", Frequency: "Monthly", Group: "Inflation", YoY: true},
	{ID: "UNRATE", Title: "Unemployment Rate", Units: "%", Frequency: "Monthly", Group: "Labor"},
	{ID: "PAYEMS", Title: "Nonfarm Payrolls", Units: "thousands", Frequency: "Monthly", Group: "Labor"},
	{ID: "ICSA", Title: "Initial Jobless Claims", Units: "claims", Frequency: "Weekly", Group: "Labor"},
	{ID: "JTSJOL", Title: "Job Openings (JOLTS)", Units: "thousands", Frequency: "Monthly", Group: "Labor"},
	{ID: "CES0500000003", Title: "Average Hourly Earnings", Units: "$/hour", Frequency: "Monthly", Group: "Labor", YoY: true},
	{ID: "A191RL1Q225SBEA", Title: "Real GDP Growth (annualized)", Units: "%", Frequency: "Quarterly", Group: "Growth"},
	{ID: "GDPC1", Title: "Real GDP", Units: "bn 2017 $", Frequency: "Quarterly", Group: "Growth", YoY: true},
	{ID: "INDPRO", Title: "Industrial Production", Units: "index", Frequency: "Monthly", Group: "Growth", YoY: true},
	{ID: "RSAFS", Title: "Retail Sales", Units: "mn $", Frequency: "Monthly", Group: "Growth", YoY: true},
	{ID: "UMCSENT", Title: "U. Michigan Consumer Sentiment", Units: "index", Frequency: "Monthly", Group: "Sentiment"},
	{ID: "VIXCLS", Title: "VIX Volatility Index", Units: "index", Frequency: "Daily", Group: "Markets"},
	{ID: "SP500", Title: "S&P 500", Units: "index", Frequency: "Daily", Group: "Markets"},
	{ID: "NASDAQCOM", Title: "Nasdaq Composite", Units: "index", Frequency: "Daily", Group: "Markets"},
	{ID: "DTWEXBGS", Title: "Trade-Weighted US Dollar (Broad)", Units: "index", Frequency: "Daily", Group: "Markets"},
	{ID: "DCOILWTICO", Title: "WTI Crude Oil", Units: "$/bbl", Frequency: "Daily", Group: "Markets"},
	{ID: "M2SL", Title: "M2 Money Supply", Units: "bn $", Frequency: "Monthly", Group: "Liquidity", YoY: true},
	{ID: "WALCL", Title: "Fed Balance Sheet (Total Assets)", Units: "mn $", Frequency: "Weekly", Group: "Liquidity"},
	{ID: "RRPONTSYD", Title: "Overnight Reverse Repo", Units: "bn $", Frequency: "Daily", Group: "Liquidity"},
	{ID: "WTREGEN", Title: "Treasury General Account", Units: "mn $", Frequency: "Weekly", Group: "Liquidity"},
	{ID: "HOUST", Title: "Housing Starts", Units: "thousands", Frequency: "Monthly", Group: "Housing"},
	{ID: "CSUSHPINSA", Title: "Case-Shiller US Home Price Index", Units: "index", Frequency: "Monthly", Group: "Housing", YoY: true},
}

func popular(id string) (Info, bool) {
	for _, p := range Popular {
		if p.ID == id {
			return p, true
		}
	}
	return Info{}, false
}

var idRe = regexp.MustCompile(`^[A-Z0-9_.]{1,40}$`)

// NormalizeID upper-cases and validates a series id.
func NormalizeID(id string) (string, error) {
	id = strings.ToUpper(strings.TrimSpace(id))
	if !idRe.MatchString(id) {
		return "", fmt.Errorf("invalid FRED series id %q (e.g. DGS10, CPIAUCSL)", id)
	}
	return id, nil
}

// Get returns a series' observations since start (zero = full history).
func (c *Client) Get(ctx context.Context, id string, start time.Time) (*Series, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	s := &Series{Info: Info{ID: id, Title: id}}
	if p, ok := popular(id); ok {
		s.Info = p
	}
	if c.key != "" {
		if info, err := c.meta(ctx, id); err == nil {
			info.Group, info.YoY = s.Group, s.YoY
			s.Info = info
		}
		s.Obs, err = c.apiObs(ctx, id, start)
	} else {
		s.Obs, err = c.csvObs(ctx, id, start)
	}
	if err != nil {
		return nil, err
	}
	if len(s.Obs) == 0 {
		return nil, fmt.Errorf("FRED series %s has no observations since %s", id, start.Format("2006-01-02"))
	}
	return s, nil
}

func (c *Client) csvObs(ctx context.Context, id string, start time.Time) ([]Obs, error) {
	q := url.Values{"id": {id}}
	if !start.IsZero() {
		q.Set("cosd", start.Format("2006-01-02"))
	}
	b, err := c.h.Do(ctx, httpx.Req{URL: "https://fred.stlouisfed.org/graph/fredgraph.csv", Query: q, TTL: time.Hour})
	if err != nil {
		var se *httpx.StatusError
		if errors.As(err, &se) && se.Code == 404 {
			return nil, fmt.Errorf("unknown FRED series %q; use fred_search to find ids", id)
		}
		return nil, err
	}
	return parseCSV(b)
}

func parseCSV(b []byte) ([]Obs, error) {
	r := csv.NewReader(bytes.NewReader(b))
	r.FieldsPerRecord = -1
	var out []Obs
	for i := 0; ; i++ {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("FRED CSV: %w", err)
		}
		if i == 0 || len(rec) < 2 {
			continue // header: observation_date,<ID>
		}
		d, err1 := time.Parse("2006-01-02", rec[0])
		v, err2 := strconv.ParseFloat(rec[1], 64)
		if err1 != nil || err2 != nil {
			continue // "." marks a missing value
		}
		out = append(out, Obs{Date: d, Value: v})
	}
	return out, nil
}

func (c *Client) api(ctx context.Context, path string, q url.Values, ttl time.Duration, out any) error {
	q.Set("api_key", c.key)
	q.Set("file_type", "json")
	if err := c.h.JSON(ctx, httpx.Req{URL: "https://api.stlouisfed.org/fred/" + path, Query: q, TTL: ttl}, out); err != nil {
		// Errors quote the request URL; keep the key out of tool results and logs.
		return errors.New(strings.ReplaceAll(err.Error(), c.key, "REDACTED"))
	}
	return nil
}

func (c *Client) apiObs(ctx context.Context, id string, start time.Time) ([]Obs, error) {
	q := url.Values{"series_id": {id}}
	if !start.IsZero() {
		q.Set("observation_start", start.Format("2006-01-02"))
	}
	var resp struct {
		Observations []struct{ Date, Value string } `json:"observations"`
	}
	if err := c.api(ctx, "series/observations", q, time.Hour, &resp); err != nil {
		return nil, err
	}
	var out []Obs
	for _, o := range resp.Observations {
		d, err1 := time.Parse("2006-01-02", o.Date)
		v, err2 := strconv.ParseFloat(o.Value, 64)
		if err1 == nil && err2 == nil {
			out = append(out, Obs{Date: d, Value: v})
		}
	}
	return out, nil
}

type apiSeries struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	UnitsShort  string `json:"units_short"`
	Frequency   string `json:"frequency"`
	LastUpdated string `json:"last_updated"`
	Popularity  int    `json:"popularity"`
	Notes       string `json:"notes"`
}

func (s apiSeries) info() Info {
	notes := s.Notes
	if len(notes) > 400 {
		notes = notes[:400] + "…"
	}
	return Info{ID: s.ID, Title: s.Title, Units: s.UnitsShort, Frequency: s.Frequency, LastUpdate: s.LastUpdated, Popularity: s.Popularity, Notes: notes}
}

func (c *Client) meta(ctx context.Context, id string) (Info, error) {
	var resp struct {
		Seriess []apiSeries `json:"seriess"`
	}
	if err := c.api(ctx, "series", url.Values{"series_id": {id}}, 6*time.Hour, &resp); err != nil {
		return Info{}, err
	}
	if len(resp.Seriess) == 0 {
		return Info{}, fmt.Errorf("unknown FRED series %q", id)
	}
	return resp.Seriess[0].info(), nil
}

// Search finds series by text. Without an API key it searches Popular only.
func (c *Client) Search(ctx context.Context, query string, limit int) ([]Info, error) {
	if limit <= 0 || limit > 50 {
		limit = 15
	}
	if c.key != "" {
		var resp struct {
			Seriess []apiSeries `json:"seriess"`
		}
		q := url.Values{"search_text": {query}, "order_by": {"popularity"}, "sort_order": {"desc"}, "limit": {strconv.Itoa(limit)}}
		if err := c.api(ctx, "series/search", q, 6*time.Hour, &resp); err != nil {
			return nil, err
		}
		out := make([]Info, 0, len(resp.Seriess))
		for _, s := range resp.Seriess {
			out = append(out, s.info())
		}
		return out, nil
	}
	terms := strings.Fields(strings.ToLower(query))
	type hit struct {
		Info
		score int
	}
	var hits []hit
	for _, p := range Popular {
		hay := strings.ToLower(p.ID + " " + p.Title + " " + p.Group)
		score := 0
		for _, t := range terms {
			if strings.Contains(hay, t) {
				score++
			}
		}
		if score > 0 || len(terms) == 0 {
			hits = append(hits, hit{p, score})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	out := []Info{}
	for _, h := range hits[:min(len(hits), limit)] {
		out = append(out, h.Info)
	}
	return out, nil
}

// Transform modes for Apply.
const (
	Level  = "level"
	Change = "change" // difference vs the previous observation
	Pct    = "pct"    // % change vs the previous observation
	YoY    = "yoy"    // % change vs the value one year earlier
)

var Modes = []string{Level, Change, Pct, YoY}

// Apply transforms observations. YoY looks back to the latest observation at
// least one year earlier (within 45 days), so it works for any frequency.
func Apply(obs []Obs, mode string) ([]Obs, error) {
	switch mode {
	case "", Level:
		return obs, nil
	case Change, Pct:
		out := make([]Obs, 0, len(obs))
		for i := 1; i < len(obs); i++ {
			prev := obs[i-1].Value
			v := obs[i].Value - prev
			if mode == Pct {
				if prev == 0 {
					continue
				}
				v = (obs[i].Value/prev - 1) * 100
			}
			out = append(out, Obs{Date: obs[i].Date, Value: v})
		}
		return out, nil
	case YoY:
		out := make([]Obs, 0, len(obs))
		for _, o := range obs {
			target := o.Date.AddDate(-1, 0, 0)
			j := sort.Search(len(obs), func(k int) bool { return obs[k].Date.After(target) }) - 1
			if j < 0 || target.Sub(obs[j].Date) > 45*24*time.Hour || obs[j].Value == 0 {
				continue
			}
			out = append(out, Obs{Date: o.Date, Value: (o.Value/obs[j].Value - 1) * 100})
		}
		return out, nil
	}
	return nil, fmt.Errorf("transform must be one of %s", strings.Join(Modes, ", "))
}

// Latest summarizes the last value with the change vs the previous
// observation and vs one year earlier.
type Latest struct {
	Date      string   `json:"date"`
	Value     float64  `json:"value"`
	Prev      *float64 `json:"previous,omitempty"`
	YearAgo   *float64 `json:"year_ago,omitempty"`
	YoYPct    *float64 `json:"yoy_pct,omitempty"`
	Frequency string   `json:"frequency,omitempty"`
}

func Summarize(s *Series) Latest {
	last := s.Obs[len(s.Obs)-1]
	l := Latest{Date: last.Date.Format("2006-01-02"), Value: last.Value, Frequency: s.Frequency}
	if n := len(s.Obs); n > 1 {
		p := s.Obs[n-2].Value
		l.Prev = &p
	}
	if y, _ := Apply(s.Obs[max(0, len(s.Obs)-400):], YoY); len(y) > 0 && y[len(y)-1].Date.Equal(last.Date) {
		v := y[len(y)-1].Value
		l.YoYPct = &v
		target := last.Date.AddDate(-1, 0, 0)
		j := sort.Search(len(s.Obs), func(k int) bool { return s.Obs[k].Date.After(target) }) - 1
		if j >= 0 {
			ya := s.Obs[j].Value
			l.YearAgo = &ya
		}
	}
	return l
}

// RateLike reports whether a series is already a rate or spread (units %
// or pts), where a year-over-year % change is misleading and the change in
// points is the meaningful comparison.
func RateLike(units string) bool {
	u := strings.ToLower(strings.TrimSpace(units))
	return u == "%" || u == "pts" || strings.Contains(u, "percent") || strings.Contains(u, "% ")
}

// Groups lists Popular's groups in display order.
func Groups() []string {
	var out []string
	for _, p := range Popular {
		if !slices.Contains(out, p.Group) {
			out = append(out, p.Group)
		}
	}
	return out
}
