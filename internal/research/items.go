// Package research gathers news, social posts and web results, scores their
// sentiment, and aggregates them into signals a trader can act on.
package research

import (
	"encoding/xml"
	"html"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
)

type Item struct {
	Source     string    `json:"source"`
	Kind       string    `json:"kind"` // news | social | web
	Title      string    `json:"title,omitempty"`
	Text       string    `json:"text,omitempty"`
	URL        string    `json:"url,omitempty"`
	Author     string    `json:"author,omitempty"`
	Time       time.Time `json:"time"`
	Engagement float64   `json:"engagement,omitempty"`
	// NativeLabel is a sentiment tag supplied by the source (StockTwits).
	NativeLabel string   `json:"native_label,omitempty"`
	Sentiment   *float64 `json:"sentiment,omitempty"` // -1..1
	Label       string   `json:"label,omitempty"`     // bullish | bearish | neutral
	Relevance   float64  `json:"relevance,omitempty"` // 0..1
	Rationale   string   `json:"rationale,omitempty"`
}

func (it Item) Body() string {
	switch {
	case it.Title != "" && it.Text != "" && !strings.HasPrefix(it.Text, it.Title):
		return it.Title + " — " + it.Text
	case it.Title != "":
		return it.Title
	}
	return it.Text
}

type Hub struct {
	H              *httpx.Client
	FinnhubKey     string
	CryptoPanicKey string
	XBearer        string
	RedditID       string
	RedditSecret   string
	TavilyKey      string
	DeepSeekWebKey string
	ExaKey         string
	BraveKey       string
	redditTok      tokenCache
}

func NewHub(h *httpx.Client) *Hub {
	h.SetHostInterval("api.gdeltproject.org", 5500*time.Millisecond)
	h.SetHostInterval("www.reddit.com", 1500*time.Millisecond)
	return &Hub{H: h}
}

var tagRe = regexp.MustCompile(`(?s)<[^>]*>`)
var wsRe = regexp.MustCompile(`\s+`)

// CleanText strips HTML tags/entities and collapses whitespace.
func CleanText(s string) string {
	s = tagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	return strings.TrimSpace(wsRe.ReplaceAllString(s, " "))
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := s[:n]
	if i := strings.LastIndexByte(cut, ' '); i > n/2 {
		cut = cut[:i]
	}
	return cut + "…"
}

// Dedupe removes near-identical items (same URL or same normalized title).
func Dedupe(items []Item) []Item {
	seen := map[string]bool{}
	out := items[:0]
	for _, it := range items {
		k := strings.ToLower(strings.TrimSpace(it.URL))
		t := strings.ToLower(wsRe.ReplaceAllString(it.Title, " "))
		if len(t) > 50 {
			t = t[:50]
		}
		if (k != "" && seen[k]) || (t != "" && seen["t:"+t]) {
			continue
		}
		if k != "" {
			seen[k] = true
		}
		if t != "" {
			seen["t:"+t] = true
		}
		out = append(out, it)
	}
	return out
}

func SortNewest(items []Item) {
	sort.SliceStable(items, func(i, j int) bool { return items[i].Time.After(items[j].Time) })
}

// ---- RSS / Atom ----

type rssFeed struct {
	Channel struct {
		Items []struct {
			Title       string `xml:"title"`
			Link        string `xml:"link"`
			PubDate     string `xml:"pubDate"`
			Description string `xml:"description"`
			Source      string `xml:"source"`
			Creator     string `xml:"http://purl.org/dc/elements/1.1/ creator"`
		} `xml:"item"`
	} `xml:"channel"`
}

type atomFeed struct {
	Entries []struct {
		ID      string `xml:"id"`
		Title   string `xml:"title"`
		Updated string `xml:"updated"`
		Publish string `xml:"published"`
		Content string `xml:"content"`
		Author  struct {
			Name string `xml:"name"`
		} `xml:"author"`
		Link struct {
			Href string `xml:"href,attr"`
		} `xml:"link"`
		Category []struct {
			Term string `xml:"term,attr"`
		} `xml:"category"`
	} `xml:"entry"`
}

var timeLayouts = []string{time.RFC1123Z, time.RFC1123, time.RFC3339, "Mon, 2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04:05 MST", "2006-01-02T15:04:05Z", "20060102T150405Z", "2006-01-02 15:04:05"}

func parseTime(s string) time.Time {
	s = strings.TrimSpace(s)
	for _, l := range timeLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func parseRSS(data []byte, source, kind string) []Item {
	var f rssFeed
	if xml.Unmarshal(data, &f) == nil && len(f.Channel.Items) > 0 {
		out := make([]Item, 0, len(f.Channel.Items))
		for _, it := range f.Channel.Items {
			src := source
			if it.Source != "" {
				src = source + ":" + it.Source
			}
			out = append(out, Item{Source: src, Kind: kind, Title: CleanText(it.Title), Text: truncate(CleanText(it.Description), 400),
				URL: strings.TrimSpace(it.Link), Author: it.Creator, Time: parseTime(it.PubDate)})
		}
		return out
	}
	var a atomFeed
	if xml.Unmarshal(data, &a) == nil {
		out := make([]Item, 0, len(a.Entries))
		for _, e := range a.Entries {
			ts := e.Publish
			if ts == "" {
				ts = e.Updated
			}
			out = append(out, Item{Source: source, Kind: kind, Title: CleanText(e.Title), Text: truncate(CleanText(e.Content), 600),
				URL: e.Link.Href, Author: e.Author.Name, Time: parseTime(ts)})
		}
		return out
	}
	return nil
}

// matchesAny reports whether text mentions any of the query's key terms.
func matchesAny(text string, terms []string) bool {
	lt := strings.ToLower(text)
	for _, t := range terms {
		if strings.Contains(lt, t) {
			return true
		}
	}
	return false
}

var stop = map[string]bool{"the": true, "a": true, "an": true, "of": true, "and": true, "or": true, "to": true, "in": true, "on": true, "will": true, "be": true, "by": true, "for": true, "is": true, "what": true, "news": true, "price": true}

func keyTerms(q string) []string {
	var out []string
	for _, w := range strings.Fields(strings.ToLower(q)) {
		w = strings.Trim(w, `"'?!.,()$`)
		if len(w) > 1 && !stop[w] {
			out = append(out, w)
		}
	}
	return out
}
