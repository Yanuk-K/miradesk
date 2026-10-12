// Package sec reads SEC EDGAR: company lookup, recent filings, XBRL
// financial facts and full-text search. EDGAR's fair-access policy requires
// a User-Agent naming the requester with a contact email (SEC_USER_AGENT)
// and at most 10 requests per second.
package sec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
)

var ErrNotConfigured = errors.New(`SEC EDGAR needs SEC_USER_AGENT set to your name and contact email (e.g. "Jane Doe jane@example.com"), as the SEC requires; add it to .env and restart`)

type Client struct {
	h  *httpx.Client
	ua string
}

func New(h *httpx.Client, userAgent string) *Client {
	for _, host := range []string{"www.sec.gov", "data.sec.gov", "efts.sec.gov"} {
		h.SetHostInterval(host, 150*time.Millisecond)
	}
	return &Client{h: h, ua: strings.TrimSpace(userAgent)}
}

// Configured reports whether SEC_USER_AGENT is set.
func (c *Client) Configured() bool { return c.ua != "" }

func (c *Client) get(ctx context.Context, u string, q url.Values, ttl time.Duration, out any) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	return c.h.JSON(ctx, httpx.Req{URL: u, Query: q, TTL: ttl, Header: map[string]string{"User-Agent": c.ua, "Accept": "application/json"}}, out)
}

type Company struct {
	CIK    int    `json:"cik"`
	Ticker string `json:"ticker,omitempty"`
	Name   string `json:"name"`
}

// Lookup resolves a ticker, CIK or company name. Tokenized-stock symbols
// such as "TSLAc" resolve to their underlying ticker.
func (c *Client) Lookup(ctx context.Context, q string) (Company, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return Company{}, errors.New("a ticker, CIK or company name is required")
	}
	if n, err := strconv.Atoi(strings.TrimPrefix(strings.ToUpper(q), "CIK")); err == nil && n > 0 {
		return Company{CIK: n}, nil
	}
	var raw map[string]struct {
		CIK    int    `json:"cik_str"`
		Ticker string `json:"ticker"`
		Title  string `json:"title"`
	}
	if err := c.get(ctx, "https://www.sec.gov/files/company_tickers.json", nil, 24*time.Hour, &raw); err != nil {
		return Company{}, err
	}
	all := make([]Company, 0, len(raw))
	for _, v := range raw {
		all = append(all, Company{CIK: v.CIK, Ticker: v.Ticker, Name: v.Title})
	}
	return match(all, q)
}

func match(all []Company, q string) (Company, error) {
	sort.Slice(all, func(i, j int) bool { return all[i].Ticker < all[j].Ticker })
	up := strings.ToUpper(strings.ReplaceAll(q, ".", "-"))
	cands := []string{up}
	// Tokenized stocks end in a lowercase c ("TSLAc", "MUc"); try the
	// underlying first so "MUc" is Micron, not the unrelated ticker MUC.
	if base := strings.TrimSuffix(q, "c"); base != q && base != "" && base == strings.ToUpper(base) {
		cands = []string{strings.ToUpper(strings.ReplaceAll(base, ".", "-")), up}
	}
	for _, cand := range cands {
		for _, co := range all {
			if co.Ticker == cand {
				return co, nil
			}
		}
	}
	var best *Company
	lq := strings.ToLower(q)
	for i, co := range all {
		if strings.Contains(strings.ToLower(co.Name), lq) && (best == nil || len(co.Name) < len(best.Name)) {
			best = &all[i]
		}
	}
	if best != nil {
		return *best, nil
	}
	return Company{}, fmt.Errorf("no SEC registrant matches %q; try the ticker or CIK", q)
}

func cik10(cik int) string { return fmt.Sprintf("%010d", cik) }

type Filing struct {
	Form        string `json:"form"`
	FiledAt     string `json:"filed"`
	ReportDate  string `json:"period,omitempty"`
	Description string `json:"description,omitempty"`
	Items       string `json:"items,omitempty"` // 8-K item numbers, e.g. "2.02,9.01"
	Accession   string `json:"accession"`
	URL         string `json:"url"`
}

func docURL(cik int, accession, doc string) string {
	return fmt.Sprintf("https://www.sec.gov/Archives/edgar/data/%d/%s/%s", cik, strings.ReplaceAll(accession, "-", ""), doc)
}

// Filings returns the most recent filings, newest first, optionally only the
// given forms (a form also matches its amendments, e.g. 10-K matches 10-K/A).
func (c *Client) Filings(ctx context.Context, co Company, forms []string, limit int) (Company, []Filing, error) {
	var raw struct {
		Name    string   `json:"name"`
		Tickers []string `json:"tickers"`
		Filings struct {
			Recent struct {
				Accession   []string `json:"accessionNumber"`
				FilingDate  []string `json:"filingDate"`
				ReportDate  []string `json:"reportDate"`
				Form        []string `json:"form"`
				PrimaryDoc  []string `json:"primaryDocument"`
				Description []string `json:"primaryDocDescription"`
				Items       []string `json:"items"`
			} `json:"recent"`
		} `json:"filings"`
	}
	if err := c.get(ctx, "https://data.sec.gov/submissions/CIK"+cik10(co.CIK)+".json", nil, 30*time.Minute, &raw); err != nil {
		return co, nil, err
	}
	co.Name = raw.Name
	if co.Ticker == "" && len(raw.Tickers) > 0 {
		co.Ticker = raw.Tickers[0]
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rec := raw.Filings.Recent
	at := func(xs []string, i int) string {
		if i < len(xs) {
			return xs[i]
		}
		return ""
	}
	var out []Filing
	for i := range rec.Accession {
		form := at(rec.Form, i)
		if len(forms) > 0 && !formMatches(form, forms) {
			continue
		}
		out = append(out, Filing{Form: form, FiledAt: at(rec.FilingDate, i), ReportDate: at(rec.ReportDate, i), Description: at(rec.Description, i),
			Items: at(rec.Items, i), Accession: rec.Accession[i], URL: docURL(co.CIK, rec.Accession[i], at(rec.PrimaryDoc, i))})
		if len(out) == limit {
			break
		}
	}
	return co, out, nil
}

func formMatches(form string, want []string) bool {
	for _, w := range want {
		w = strings.ToUpper(strings.TrimSpace(w))
		if form == w || form == w+"/A" {
			return true
		}
	}
	return false
}

// ---- XBRL financials ----

type fact struct {
	End   string  `json:"end"`
	Val   float64 `json:"val"`
	Form  string  `json:"form"`
	Frame string  `json:"frame"`
}

type concept struct {
	Units map[string][]fact `json:"units"`
}

// Metrics in display order; each tries its US-GAAP concepts in turn.
var metrics = []struct {
	Key      string
	Concepts []string
	Unit     string
}{
	{"revenue", []string{"Revenues", "RevenueFromContractWithCustomerExcludingAssessedTax", "RevenueFromContractWithCustomerIncludingAssessedTax", "SalesRevenueNet"}, "USD"},
	{"gross_profit", []string{"GrossProfit"}, "USD"},
	{"operating_income", []string{"OperatingIncomeLoss"}, "USD"},
	{"net_income", []string{"NetIncomeLoss", "ProfitLoss"}, "USD"},
	{"eps_diluted", []string{"EarningsPerShareDiluted", "EarningsPerShareBasicAndDiluted"}, "USD/shares"},
	{"operating_cash_flow", []string{"NetCashProvidedByUsedInOperatingActivities"}, "USD"},
	{"capex", []string{"PaymentsToAcquirePropertyPlantAndEquipment", "PaymentsToAcquireProductiveAssets"}, "USD"},
	{"cash", []string{"CashAndCashEquivalentsAtCarryingValue", "CashCashEquivalentsRestrictedCashAndRestrictedCashEquivalents"}, "USD"},
	{"total_assets", []string{"Assets"}, "USD"},
	{"long_term_debt", []string{"LongTermDebtNoncurrent", "LongTermDebt"}, "USD"},
	{"equity", []string{"StockholdersEquity", "StockholdersEquityIncludingPortionAttributableToNoncontrollingInterest"}, "USD"},
}

var (
	annualFrame  = regexp.MustCompile(`^CY(\d{4})(Q4I)?$`)
	quarterFrame = regexp.MustCompile(`^CY(\d{4})(Q[1-4])I?$`)
)

// Period is one fiscal period's key figures (USD unless noted).
type Period struct {
	Period string             `json:"period"` // e.g. CY2025 or CY2025Q2 (calendar-aligned SEC frames)
	End    string             `json:"end"`
	Values map[string]float64 `json:"values"`
}

// Financials returns key figures for the last n annual or quarterly periods,
// newest first, from the company's XBRL facts. Quarterly cash-flow items are
// often missing because 10-Qs report them year-to-date.
func (c *Client) Financials(ctx context.Context, co Company, quarterly bool, n int) (Company, []Period, error) {
	var raw struct {
		EntityName string                        `json:"entityName"`
		Facts      map[string]map[string]concept `json:"facts"`
	}
	if err := c.get(ctx, "https://data.sec.gov/api/xbrl/companyfacts/CIK"+cik10(co.CIK)+".json", nil, 6*time.Hour, &raw); err != nil {
		var se *httpx.StatusError
		if errors.As(err, &se) && se.Code == 404 {
			return co, nil, fmt.Errorf("%s has no XBRL financial data on EDGAR (funds and foreign filers often don't)", co.Name)
		}
		return co, nil, err
	}
	if co.Name == "" {
		co.Name = raw.EntityName
	}
	out := periods(raw.Facts["us-gaap"], quarterly, n)
	if len(out) == 0 {
		return co, nil, fmt.Errorf("no standard US-GAAP figures found for %s", co.Name)
	}
	return co, out, nil
}

func periods(gaap map[string]concept, quarterly bool, n int) []Period {
	byPeriod := map[string]*Period{}
	for _, m := range metrics {
		for _, name := range m.Concepts {
			cn, ok := gaap[name]
			if !ok {
				continue
			}
			for _, f := range cn.Units[m.Unit] {
				key := ""
				if quarterly {
					if g := quarterFrame.FindStringSubmatch(f.Frame); g != nil {
						key = "CY" + g[1] + g[2]
					}
				} else if g := annualFrame.FindStringSubmatch(f.Frame); g != nil {
					key = "CY" + g[1]
				}
				if key == "" {
					continue
				}
				p := byPeriod[key]
				if p == nil {
					p = &Period{Period: key, Values: map[string]float64{}}
					byPeriod[key] = p
				}
				if _, set := p.Values[m.Key]; !set {
					p.Values[m.Key] = f.Val
					if f.End > p.End {
						p.End = f.End
					}
				}
			}
		}
	}
	out := make([]Period, 0, len(byPeriod))
	for _, p := range byPeriod {
		v := p.Values
		if ocf, ok := v["operating_cash_flow"]; ok {
			if capex, ok := v["capex"]; ok {
				v["free_cash_flow"] = ocf - capex
			}
		}
		if rev, ok := v["revenue"]; ok && rev != 0 {
			for _, k := range []string{"gross_profit", "operating_income", "net_income"} {
				if x, ok := v[k]; ok {
					v[strings.TrimSuffix(strings.TrimSuffix(k, "_profit"), "_income")+"_margin_pct"] = x / rev * 100
				}
			}
		}
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Period > out[j].Period })
	if n <= 0 {
		n = 8
	}
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// ---- full-text search ----

type Hit struct {
	Company string `json:"company"`
	CIK     int    `json:"cik"`
	Form    string `json:"form"`
	FiledAt string `json:"filed"`
	Period  string `json:"period,omitempty"`
	Items   string `json:"items,omitempty"`
	URL     string `json:"url"`
}

// Search runs EDGAR full-text search (filings since 2001). Quote phrases:
// `"tokenized stock"`. since is optional (YYYY-MM-DD).
func (c *Client) Search(ctx context.Context, query string, forms []string, since string, limit int) (int, []Hit, error) {
	if strings.TrimSpace(query) == "" {
		return 0, nil, errors.New("query is required")
	}
	q := url.Values{"q": {query}}
	if len(forms) > 0 {
		q.Set("forms", strings.Join(forms, ","))
	}
	if since != "" {
		if _, err := time.Parse("2006-01-02", since); err != nil {
			return 0, nil, fmt.Errorf("since must be YYYY-MM-DD")
		}
		q.Set("dateRange", "custom")
		q.Set("startdt", since)
		q.Set("enddt", time.Now().Format("2006-01-02"))
	}
	var raw struct {
		Hits struct {
			Total struct {
				Value int `json:"value"`
			} `json:"total"`
			Hits []struct {
				ID     string `json:"_id"`
				Source struct {
					CIKs   []string `json:"ciks"`
					Names  []string `json:"display_names"`
					Form   string   `json:"form"`
					Date   string   `json:"file_date"`
					Period string   `json:"period_ending"`
					ADSH   string   `json:"adsh"`
					Items  []string `json:"items"`
				} `json:"_source"`
			} `json:"hits"`
		} `json:"hits"`
	}
	if err := c.get(ctx, "https://efts.sec.gov/LATEST/search-index", q, 30*time.Minute, &raw); err != nil {
		return 0, nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	var out []Hit
	for _, h := range raw.Hits.Hits {
		s := h.Source
		if len(s.CIKs) == 0 {
			continue
		}
		cik, _ := strconv.Atoi(s.CIKs[0])
		name := ""
		if len(s.Names) > 0 {
			name = s.Names[0]
		}
		_, file, _ := strings.Cut(h.ID, ":")
		out = append(out, Hit{Company: name, CIK: cik, Form: s.Form, FiledAt: s.Date, Period: s.Period, Items: strings.Join(s.Items, ","), URL: docURL(cik, s.ADSH, file)})
		if len(out) == limit {
			break
		}
	}
	return raw.Hits.Total.Value, out, nil
}

// MarshalJSON keeps Period compact for tool results.
func (p Period) MarshalJSON() ([]byte, error) {
	m := map[string]any{"period": p.Period, "end": p.End}
	for k, v := range p.Values {
		m[k] = v
	}
	return json.Marshal(m)
}
