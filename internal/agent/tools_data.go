package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/fred"
	"github.com/Yanuk-K/miradesk/internal/protocol"
	"github.com/Yanuk-K/miradesk/internal/quant"
)

// Macro (FRED) and company filings (SEC EDGAR): data beyond the three
// Miramarket venues, from free official sources.

func dataTools() []*Tool {
	return []*Tool{
		{
			Name: "fred_series", Label: "Reading FRED macro data",
			Description: "US macro time series from FRED: rates (DFF, DGS2, DGS10, T10Y2Y), inflation (CPIAUCSL, CPILFESL, PCEPILFE, T5YIE), jobs (UNRATE, PAYEMS, ICSA), growth (A191RL1Q225SBEA), dollar, oil, VIX, Fed balance sheet and more. Returns latest value, previous, year-ago and YoY % per series, and draws a chart. Use transform=yoy for price indexes (CPI/PCE) to get inflation rates. Key for Fed, CPI, jobs and recession prediction markets.",
			Schema: schema([]string{"series"}, map[string]string{
				"series":         "string[]|FRED series ids, up to 6 (find ids with fred_search)",
				"lookback_years": "number|History to chart (default 3)",
				"transform":      "string(level,change,pct,yoy)|level (default), change vs previous, % change vs previous, or year-over-year %",
			}),
			Handler: fredSeries,
		},
		{
			Name: "fred_search", Label: "Searching FRED",
			Description: "Find FRED series ids by keyword (e.g. 'core inflation', 'jobless claims', 'mortgage rate'). Without FRED_API_KEY only a curated list of ~40 market-moving series is searched.",
			Schema:      schema([]string{"query"}, map[string]string{"query": "string|Keywords", "limit": "integer|Max results (default 15)"}),
			Handler:     fredSearch,
		},
		{
			Name: "sec_filings", Label: "Reading SEC filings",
			Description: "Recent SEC EDGAR filings for a company (ticker, tokenized-stock symbol like TSLAc, CIK or name): 10-K/10-Q reports, 8-K material events (item 2.02 earnings, 5.02 executive changes, 1.01 agreements), Form 4 insider trades, S-1/424B offerings. Returns links; use read_url on one to read it.",
			Schema: schema([]string{"company"}, map[string]string{
				"company": "string|Ticker, tokenized symbol, CIK or company name",
				"forms":   "string[]|Only these forms, e.g. [\"8-K\"] or [\"10-K\",\"10-Q\"] (amendments included)",
				"limit":   "integer|Max filings (default 15)",
			}),
			Handler: secFilings,
		},
		{
			Name: "sec_financials", Label: "Reading SEC financials",
			Description: "Key reported financials from a company's XBRL filings: revenue, gross/operating/net income and margins, diluted EPS, operating cash flow, capex, free cash flow, cash, long-term debt, equity, per fiscal year or quarter (calendar-aligned SEC frames). Shows a table and a revenue/net income chart.",
			Schema: schema([]string{"company"}, map[string]string{
				"company": "string|Ticker, tokenized symbol, CIK or company name",
				"period":  "string(annual,quarterly)|Default annual",
				"periods": "integer|How many periods (default 6)",
			}),
			Handler: secFinancials,
		},
		{
			Name: "sec_search", Label: "Searching SEC filings",
			Description: "EDGAR full-text search across all filings since 2001. Quote phrases (\"\\\"tokenized securities\\\"\"); combine with forms and a start date. Good for finding which companies disclose a topic (e.g. bitcoin treasury, tariffs, a lawsuit).",
			Schema: schema([]string{"query"}, map[string]string{
				"query": "string|Search text; quote exact phrases",
				"forms": "string[]|Only these forms, e.g. [\"8-K\",\"10-Q\"]",
				"since": "string|Filed on or after (YYYY-MM-DD)",
				"limit": "integer|Max results (default 15)",
			}),
			Handler: secSearch,
		},
	}
}

func fredSeries(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Series        []string `json:"series"`
		LookbackYears float64  `json:"lookback_years"`
		Transform     string   `json:"transform"`
	}](args)
	if err != nil {
		return nil, err
	}
	if len(a.Series) == 0 {
		return nil, errors.New("series is required, e.g. [\"DGS2\",\"DGS10\"]")
	}
	if len(a.Series) > 6 {
		a.Series = a.Series[:6]
	}
	if a.LookbackYears <= 0 {
		a.LookbackYears = 3
	}
	if _, err := fred.Apply(nil, a.Transform); err != nil {
		return nil, err
	}
	// Fetch one extra year so YoY has a base at the start of the window.
	from := time.Now().AddDate(0, 0, -int(a.LookbackYears*365))
	type res struct {
		s   *fred.Series
		err error
	}
	results := make([]res, len(a.Series))
	done := make(chan struct{}, len(a.Series))
	for i, id := range a.Series {
		go func(i int, id string) {
			s, err := c.A.d.FRED.Get(c.Ctx, id, from.AddDate(-1, 0, 0))
			results[i] = res{s, err}
			done <- struct{}{}
		}(i, id)
	}
	for range a.Series {
		<-done
	}
	var summary []map[string]any
	var errs []string
	byDate := map[string]map[string]any{}
	var keys []string
	for i, rr := range results {
		if rr.err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", a.Series[i], rr.err))
			continue
		}
		s := rr.s
		l := fred.Summarize(s)
		row := map[string]any{"id": s.ID, "title": s.Title, "units": s.Units, "frequency": s.Frequency, "latest": l.Value, "date": l.Date}
		if l.Prev != nil {
			row["previous"] = *l.Prev
		}
		if l.YearAgo != nil {
			row["year_ago"] = *l.YearAgo
		}
		switch {
		case fred.RateLike(s.Units) && l.YearAgo != nil:
			row["change_1y_pts"] = r(l.Value-*l.YearAgo, 3)
		case l.YoYPct != nil:
			row["yoy_pct"] = r(*l.YoYPct, 2)
		}
		summary = append(summary, row)
		obs, _ := fred.Apply(s.Obs, a.Transform)
		var window []fred.Obs
		for _, o := range obs {
			if !o.Date.Before(from) {
				window = append(window, o)
			}
		}
		key := s.ID
		keys = append(keys, key)
		for _, k := range quant.Downsample(len(window), 500) {
			d := window[k].Date.Format("2006-01-02")
			if byDate[d] == nil {
				byDate[d] = map[string]any{"date": d}
			}
			byDate[d][key] = r(window[k].Value, 4)
		}
	}
	if len(summary) == 0 {
		return nil, errors.New(strings.Join(errs, "; "))
	}
	rows := make([]map[string]any, 0, len(byDate))
	for _, v := range byDate {
		rows = append(rows, v)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i]["date"].(string) < rows[j]["date"].(string) })
	label := map[string]string{"": "", fred.Level: "", fred.Change: " (change)", fred.Pct: " (% change)", fred.YoY: " (YoY %)"}[a.Transform]
	if len(rows) > 1 {
		_ = c.Out.Chart(c.Name("FRED: "+strings.Join(keys, ", ")+label), "Source: FRED, Federal Reserve Bank of St. Louis", rows,
			protocol.ChartParams{ChartType: "line", XKey: "date", YKey: keys})
	}
	c.CiteWeb("FRED, Federal Reserve Bank of St. Louis", "https://fred.stlouisfed.org/series/"+keys[0])
	out := map[string]any{"series": summary, "shown_to_user": "line chart"}
	if len(errs) > 0 {
		out["errors"] = errs
	}
	return out, nil
}

func fredSearch(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}](args)
	if err != nil {
		return nil, err
	}
	hits, err := c.A.d.FRED.Search(c.Ctx, a.Query, a.Limit)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"series": hits}
	if !c.A.d.FRED.HasKey() {
		out["note"] = "Searched the curated list only; set FRED_API_KEY (free) to search all ~800k FRED series. Any known id works with fred_series without a key."
	}
	return out, nil
}

func secFilings(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Company string   `json:"company"`
		Forms   []string `json:"forms"`
		Limit   int      `json:"limit"`
	}](args)
	if err != nil {
		return nil, err
	}
	if a.Limit <= 0 {
		a.Limit = 15
	}
	sc := c.A.d.SEC
	co, err := sc.Lookup(c.Ctx, a.Company)
	if err != nil {
		return nil, err
	}
	co, fs, err := sc.Filings(c.Ctx, co, a.Forms, a.Limit)
	if err != nil {
		return nil, err
	}
	rows := make([]map[string]any, 0, len(fs))
	for _, f := range fs {
		rows = append(rows, map[string]any{"filed": f.FiledAt, "form": f.Form, "period": f.ReportDate, "items": f.Items, "description": f.Description, "url": f.URL})
	}
	if len(rows) > 0 {
		_ = c.Out.Table(c.Name(fmt.Sprintf("SEC filings: %s", co.Name)), "Source: SEC EDGAR", rows)
	}
	c.CiteWeb("SEC EDGAR: "+co.Name, fmt.Sprintf("https://www.sec.gov/cgi-bin/browse-edgar?action=getcompany&CIK=%d", co.CIK))
	return map[string]any{"company": co, "filings": fs, "shown_to_user": "table",
		"hint": "8-K items: 1.01 material agreement, 2.02 results, 5.02 officer change, 7.01/8.01 other news. read_url a filing's url to read it."}, nil
}

func secFinancials(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Company string `json:"company"`
		Period  string `json:"period"`
		Periods int    `json:"periods"`
	}](args)
	if err != nil {
		return nil, err
	}
	if a.Periods <= 0 {
		a.Periods = 6
	}
	sc := c.A.d.SEC
	co, err := sc.Lookup(c.Ctx, a.Company)
	if err != nil {
		return nil, err
	}
	co, ps, err := sc.Financials(c.Ctx, co, a.Period == "quarterly", a.Periods)
	if err != nil {
		return nil, err
	}
	var rows, chart []map[string]any
	for _, p := range ps {
		row := map[string]any{"period": p.Period, "end": p.End}
		for k, v := range p.Values {
			switch {
			case strings.HasSuffix(k, "_pct") || k == "eps_diluted":
				row[k] = r(v, 2)
			default:
				row[k+"_m"] = r(v/1e6, 1)
			}
		}
		rows = append(rows, row)
	}
	for i := len(ps) - 1; i >= 0; i-- {
		pt := map[string]any{"period": ps[i].Period}
		for _, k := range []string{"revenue", "net_income"} {
			if v, ok := ps[i].Values[k]; ok {
				pt[k+"_m"] = r(v/1e6, 1)
			}
		}
		chart = append(chart, pt)
	}
	title := fmt.Sprintf("%s financials (%s, USD m)", co.Name, map[bool]string{true: "quarterly", false: "annual"}[a.Period == "quarterly"])
	_ = c.Out.Table(c.Name(title), "Source: SEC EDGAR XBRL company facts", rows)
	if len(chart) > 1 {
		_ = c.Out.Chart(c.Name(co.Name+": revenue vs net income"), "USD millions", chart,
			protocol.ChartParams{ChartType: "bar", XKey: "period", YKey: []string{"revenue_m", "net_income_m"}})
	}
	c.CiteWeb("SEC EDGAR XBRL: "+co.Name, fmt.Sprintf("https://www.sec.gov/cgi-bin/browse-edgar?action=getcompany&CIK=%d", co.CIK))
	return map[string]any{"company": co, "periods": rows, "units": "USD millions except eps_diluted (USD) and *_pct",
		"note": "Periods are SEC calendar frames (CY2025Q2 ≈ the fiscal quarter mostly in that calendar quarter).", "shown_to_user": "table and bar chart"}, nil
}

func secSearch(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Query string   `json:"query"`
		Forms []string `json:"forms"`
		Since string   `json:"since"`
		Limit int      `json:"limit"`
	}](args)
	if err != nil {
		return nil, err
	}
	if a.Limit <= 0 {
		a.Limit = 15
	}
	total, hits, err := c.A.d.SEC.Search(c.Ctx, a.Query, a.Forms, a.Since, a.Limit)
	if err != nil {
		return nil, err
	}
	rows := make([]map[string]any, 0, len(hits))
	for _, h := range hits {
		rows = append(rows, map[string]any{"filed": h.FiledAt, "company": h.Company, "form": h.Form, "period": h.Period, "items": h.Items, "url": h.URL})
	}
	if len(rows) > 0 {
		_ = c.Out.Table(c.Name("EDGAR search: "+short(a.Query, 40)), "Source: SEC EDGAR full-text search", rows)
	}
	return map[string]any{"total_matches": total, "results": hits, "shown_to_user": "table"}, nil
}
