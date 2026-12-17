package research

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
)

type WebResult struct {
	Title     string `json:"title"`
	URL       string `json:"url"`
	Snippet   string `json:"snippet"`
	Published string `json:"published,omitempty"`
	Provider  string `json:"provider"`
}

// SearchProvider reports which web-search backend is active.
func (h *Hub) SearchProvider() string {
	switch {
	case h.TavilyKey != "":
		return "tavily"
	case h.ExaKey != "":
		return "exa"
	case h.BraveKey != "":
		return "brave"
	case h.DeepSeekWebKey != "":
		return "deepseek"
	}
	return "duckduckgo"
}

// WebSearch queries the best configured provider and falls back to
// DuckDuckGo's HTML endpoint when none is configured or the provider fails.
// topic "news" biases toward recent articles.
func (h *Hub) WebSearch(ctx context.Context, query string, limit int, topic string, days int) ([]WebResult, string, error) {
	if limit <= 0 {
		limit = 8
	}
	var res []WebResult
	var err error
	provider := h.SearchProvider()
	switch provider {
	case "tavily":
		res, err = h.tavily(ctx, query, limit, topic, days)
	case "exa":
		res, err = h.exa(ctx, query, limit, topic, days)
	case "brave":
		res, err = h.brave(ctx, query, limit, topic, days)
	case "deepseek":
		res, err = h.deepseek(ctx, query, limit, topic, days)
	}
	if provider == "duckduckgo" || err != nil || len(res) == 0 {
		var derr error
		res, derr = h.duck(ctx, query, limit)
		if derr != nil {
			return nil, provider, errors.Join(err, derr)
		}
		if err != nil {
			provider += " (failed, fell back to duckduckgo)"
		} else {
			provider = "duckduckgo"
		}
	}
	return res, provider, nil
}

// deepseekSearchURL is a var so a test can point it at a stand-in server.
var deepseekSearchURL = "https://api.deepseek.com/v1/tools/search"

// deepseek queries DeepSeek's Search API (POST /v1/tools/search, the same
// endpoint the self-hosted engine's generate crate uses). Recency is an
// `after:YYYY-MM-DD` operator on the query, which is what the API reads.
func (h *Hub) deepseek(ctx context.Context, query string, limit int, topic string, days int) ([]WebResult, error) {
	q := query
	if days > 0 {
		q += " after:" + time.Now().AddDate(0, 0, -days).UTC().Format("2006-01-02")
	}
	body := map[string]any{"query": q, "count": min(max(limit, 1), 50)}
	var raw struct {
		Results []struct {
			Title    string `json:"title"`
			URL      string `json:"url"`
			Date     string `json:"date"`
			SiteName string `json:"site_name"`
			Summary  string `json:"summary"`
			Snippet  string `json:"snippet"`
		} `json:"results"`
	}
	err := h.H.JSON(ctx, httpx.Req{Method: "POST", URL: deepseekSearchURL, Body: body, TTL: 10 * time.Minute,
		Header: map[string]string{"Authorization": "Bearer " + h.DeepSeekWebKey}}, &raw)
	if err != nil {
		return nil, err
	}
	out := make([]WebResult, 0, len(raw.Results))
	for _, r := range raw.Results {
		if strings.TrimSpace(r.Title) == "" || strings.TrimSpace(r.URL) == "" {
			continue // the engine's deepseek_search drops these too
		}
		sn := r.Summary
		if sn == "" {
			sn = r.Snippet
		}
		pub := r.Date
		if len(pub) >= 10 {
			pub = pub[:10]
		}
		out = append(out, WebResult{Title: r.Title, URL: r.URL, Snippet: truncate(sn, 600), Published: pub, Provider: "deepseek"})
	}
	return out, nil
}

func (h *Hub) tavily(ctx context.Context, query string, limit int, topic string, days int) ([]WebResult, error) {
	body := map[string]any{"query": query, "max_results": limit, "search_depth": "advanced", "include_answer": false}
	if topic == "news" {
		body["topic"] = "news"
		if days > 0 {
			body["days"] = days
		}
	}
	var raw struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
			Pub     string `json:"published_date"`
		} `json:"results"`
	}
	err := h.H.JSON(ctx, httpx.Req{Method: "POST", URL: "https://api.tavily.com/search", Body: body, TTL: 10 * time.Minute,
		Header: map[string]string{"Authorization": "Bearer " + h.TavilyKey}}, &raw)
	if err != nil {
		return nil, err
	}
	out := make([]WebResult, 0, len(raw.Results))
	for _, r := range raw.Results {
		out = append(out, WebResult{Title: r.Title, URL: r.URL, Snippet: truncate(r.Content, 600), Published: r.Pub, Provider: "tavily"})
	}
	return out, nil
}

func (h *Hub) exa(ctx context.Context, query string, limit int, topic string, days int) ([]WebResult, error) {
	body := map[string]any{"query": query, "numResults": limit, "type": "auto",
		"contents": map[string]any{"highlights": map[string]any{"numSentences": 3}, "text": map[string]any{"maxCharacters": 800}}}
	if topic == "news" {
		body["category"] = "news"
	}
	if days > 0 {
		body["startPublishedDate"] = time.Now().AddDate(0, 0, -days).UTC().Format(time.RFC3339)
	}
	var raw struct {
		Results []struct {
			Title         string   `json:"title"`
			URL           string   `json:"url"`
			Text          string   `json:"text"`
			Highlights    []string `json:"highlights"`
			PublishedDate string   `json:"publishedDate"`
		} `json:"results"`
	}
	if err := h.H.JSON(ctx, httpx.Req{Method: "POST", URL: "https://api.exa.ai/search", Body: body, TTL: 10 * time.Minute,
		Header: map[string]string{"x-api-key": h.ExaKey}}, &raw); err != nil {
		return nil, err
	}
	out := make([]WebResult, 0, len(raw.Results))
	for _, r := range raw.Results {
		sn := strings.Join(r.Highlights, " … ")
		if sn == "" {
			sn = r.Text
		}
		out = append(out, WebResult{Title: r.Title, URL: r.URL, Snippet: truncate(sn, 600), Published: r.PublishedDate, Provider: "exa"})
	}
	return out, nil
}

func (h *Hub) brave(ctx context.Context, query string, limit int, topic string, days int) ([]WebResult, error) {
	endpoint := "https://api.search.brave.com/res/v1/web/search"
	if topic == "news" {
		endpoint = "https://api.search.brave.com/res/v1/news/search"
	}
	q := url.Values{"q": {query}, "count": {fmt.Sprint(min(limit, 20))}}
	if days > 0 {
		switch {
		case days <= 1:
			q.Set("freshness", "pd")
		case days <= 7:
			q.Set("freshness", "pw")
		case days <= 31:
			q.Set("freshness", "pm")
		default:
			q.Set("freshness", "py")
		}
	}
	type braveItem struct {
		Title       string `json:"title"`
		URL         string `json:"url"`
		Description string `json:"description"`
		Age         string `json:"age"`
	}
	var raw struct {
		Web struct {
			Results []braveItem `json:"results"`
		} `json:"web"`
		Results []braveItem `json:"results"`
	}
	if err := h.H.JSON(ctx, httpx.Req{URL: endpoint, Query: q, TTL: 10 * time.Minute,
		Header: map[string]string{"X-Subscription-Token": h.BraveKey}}, &raw); err != nil {
		return nil, err
	}
	items := append(raw.Web.Results, raw.Results...)
	out := make([]WebResult, 0, len(items))
	for _, r := range items {
		out = append(out, WebResult{Title: CleanText(r.Title), URL: r.URL, Snippet: CleanText(r.Description), Published: r.Age, Provider: "brave"})
	}
	return out, nil
}

var (
	ddgResult  = regexp.MustCompile(`(?s)<a[^>]+class="result__a"[^>]+href="([^"]+)"[^>]*>(.*?)</a>`)
	ddgSnippet = regexp.MustCompile(`(?s)<a[^>]+class="result__snippet"[^>]*>(.*?)</a>`)
)

func (h *Hub) duck(ctx context.Context, query string, limit int) ([]WebResult, error) {
	data, err := h.H.Do(ctx, httpx.Req{Method: "POST", URL: "https://html.duckduckgo.com/html/", TTL: 10 * time.Minute, Retries: 1,
		Header: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
		Body:   []byte(url.Values{"q": {query}}.Encode())})
	if err != nil {
		return nil, err
	}
	page := string(data)
	links := ddgResult.FindAllStringSubmatch(page, -1)
	snips := ddgSnippet.FindAllStringSubmatch(page, -1)
	var out []WebResult
	for i, m := range links {
		u := m[1]
		if strings.Contains(u, "uddg=") {
			if pu, err := url.Parse(u); err == nil {
				if real := pu.Query().Get("uddg"); real != "" {
					u = real
				}
			}
		}
		if strings.Contains(u, "duckduckgo.com/y.js") {
			continue // ads
		}
		r := WebResult{Title: CleanText(m[2]), URL: u, Provider: "duckduckgo"}
		if i < len(snips) {
			r.Snippet = CleanText(snips[i][1])
		}
		out = append(out, r)
		if len(out) >= limit {
			break
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("duckduckgo returned no parseable results (configure TAVILY_API_KEY, EXA_API_KEY or BRAVE_API_KEY)")
	}
	return out, nil
}
