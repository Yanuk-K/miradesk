package research

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
)

type SocialOptions struct {
	Limit int
	// Symbol enables StockTwits (e.g. "TSLA", "BTC.X"); empty skips it.
	Symbol string
	// Sources restricts to a subset: reddit, bluesky, hn, stocktwits, x.
	Sources []string
	Days    int
}

func want(sources []string, s string) bool {
	if len(sources) == 0 {
		return true
	}
	for _, x := range sources {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// Social fans out to social sources concurrently. Failing sources are
// reported as warnings so one blocked API never sinks a research run.
func (h *Hub) Social(ctx context.Context, query string, o SocialOptions) ([]Item, []string) {
	if o.Limit <= 0 {
		o.Limit = 60
	}
	if o.Days <= 0 {
		o.Days = 7
	}
	type job struct {
		name string
		fn   func() ([]Item, error)
	}
	var jobs []job
	if want(o.Sources, "reddit") {
		jobs = append(jobs, job{"reddit", func() ([]Item, error) { return h.Reddit(ctx, query, o.Days) }})
	}
	if want(o.Sources, "bluesky") {
		jobs = append(jobs, job{"bluesky", func() ([]Item, error) { return h.Bluesky(ctx, query, 50) }})
	}
	if want(o.Sources, "hn") {
		jobs = append(jobs, job{"hn", func() ([]Item, error) { return h.HackerNews(ctx, query, o.Days) }})
	}
	if o.Symbol != "" && want(o.Sources, "stocktwits") {
		jobs = append(jobs, job{"stocktwits", func() ([]Item, error) { return h.StockTwits(ctx, o.Symbol) }})
	}
	if h.XBearer != "" && want(o.Sources, "x") {
		jobs = append(jobs, job{"x", func() ([]Item, error) { return h.XSearch(ctx, query, 50) }})
	}
	var mu sync.Mutex
	var all []Item
	var warns []string
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func(j job) {
			defer wg.Done()
			items, err := j.fn()
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				warns = append(warns, fmt.Sprintf("%s: %v", j.name, err))
				return
			}
			all = append(all, items...)
		}(j)
	}
	wg.Wait()
	cut := time.Now().AddDate(0, 0, -o.Days)
	out := all[:0]
	for _, it := range all {
		if !it.Time.IsZero() && it.Time.Before(cut) {
			continue
		}
		out = append(out, it)
	}
	out = Dedupe(out)
	SortNewest(out)
	if len(out) > o.Limit {
		out = out[:o.Limit]
	}
	if h.XBearer == "" {
		warns = append(warns, "x: not configured (set X_BEARER_TOKEN for X/Twitter search)")
	}
	return out, warns
}

func (h *Hub) Reddit(ctx context.Context, query string, days int) ([]Item, error) {
	t := "week"
	switch {
	case days <= 1:
		t = "day"
	case days > 7 && days <= 31:
		t = "month"
	case days > 31:
		t = "year"
	}
	if h.RedditID != "" && h.RedditSecret != "" {
		if items, err := h.redditOAuth(ctx, query, t); err == nil {
			return items, nil
		}
	}
	q := url.Values{"q": {query}, "sort": {"new"}, "t": {t}, "limit": {"50"}, "type": {"link"}}
	data, err := h.H.Do(ctx, httpx.Req{URL: "https://www.reddit.com/search.rss", Query: q, TTL: 5 * time.Minute, Retries: 1})
	if err != nil {
		return nil, err
	}
	var out []Item
	for _, it := range parseRSS(data, "reddit", "social") {
		// search.rss mixes in subreddit (t5_) entries; keep posts only.
		if strings.Contains(it.URL, "/comments/") {
			if i := strings.Index(it.URL, "/r/"); i >= 0 {
				sub := strings.SplitN(it.URL[i+3:], "/", 2)[0]
				it.Source = "reddit:r/" + sub
			}
			it.Text = truncate(strings.TrimSuffix(strings.TrimSpace(strings.Replace(it.Text, "submitted by", "", 1)), "[link] [comments]"), 500)
			out = append(out, it)
		}
	}
	return out, nil
}

type tokenCache struct {
	mu  sync.Mutex
	tok string
	exp time.Time
}

func (h *Hub) redditOAuth(ctx context.Context, query, t string) ([]Item, error) {
	h.redditTok.mu.Lock()
	if h.redditTok.tok == "" || time.Now().After(h.redditTok.exp) {
		var tr struct {
			AccessToken string `json:"access_token"`
			ExpiresIn   int    `json:"expires_in"`
		}
		basic := base64.StdEncoding.EncodeToString([]byte(h.RedditID + ":" + h.RedditSecret))
		err := h.H.JSON(ctx, httpx.Req{Method: "POST", URL: "https://www.reddit.com/api/v1/access_token",
			Header: map[string]string{"Authorization": "Basic " + basic, "Content-Type": "application/x-www-form-urlencoded"},
			Body:   []byte("grant_type=client_credentials")}, &tr)
		if err != nil || tr.AccessToken == "" {
			h.redditTok.mu.Unlock()
			return nil, fmt.Errorf("reddit oauth: %v", err)
		}
		h.redditTok.tok, h.redditTok.exp = tr.AccessToken, time.Now().Add(time.Duration(tr.ExpiresIn-60)*time.Second)
	}
	tok := h.redditTok.tok
	h.redditTok.mu.Unlock()
	var raw struct {
		Data struct {
			Children []struct {
				Data struct {
					Title       string  `json:"title"`
					Selftext    string  `json:"selftext"`
					Permalink   string  `json:"permalink"`
					Author      string  `json:"author"`
					Subreddit   string  `json:"subreddit"`
					Score       float64 `json:"score"`
					NumComments float64 `json:"num_comments"`
					Created     float64 `json:"created_utc"`
				} `json:"data"`
			} `json:"children"`
		} `json:"data"`
	}
	q := url.Values{"q": {query}, "sort": {"new"}, "t": {t}, "limit": {"75"}, "type": {"link"}}
	if err := h.H.JSON(ctx, httpx.Req{URL: "https://oauth.reddit.com/search", Query: q, TTL: 5 * time.Minute,
		Header: map[string]string{"Authorization": "Bearer " + tok}}, &raw); err != nil {
		return nil, err
	}
	var out []Item
	for _, c := range raw.Data.Children {
		d := c.Data
		out = append(out, Item{Source: "reddit:r/" + d.Subreddit, Kind: "social", Title: d.Title, Text: truncate(d.Selftext, 500),
			URL: "https://www.reddit.com" + d.Permalink, Author: d.Author, Time: time.Unix(int64(d.Created), 0).UTC(), Engagement: d.Score + d.NumComments})
	}
	return out, nil
}

func (h *Hub) Bluesky(ctx context.Context, query string, limit int) ([]Item, error) {
	var raw struct {
		Posts []struct {
			URI    string `json:"uri"`
			Author struct {
				Handle string `json:"handle"`
			} `json:"author"`
			Record struct {
				Text      string `json:"text"`
				CreatedAt string `json:"createdAt"`
			} `json:"record"`
			LikeCount   float64 `json:"likeCount"`
			RepostCount float64 `json:"repostCount"`
			ReplyCount  float64 `json:"replyCount"`
		} `json:"posts"`
	}
	q := url.Values{"q": {query}, "limit": {fmt.Sprint(min(max(limit, 1), 100))}, "sort": {"latest"}, "lang": {"en"}}
	if err := h.H.JSON(ctx, httpx.Req{URL: "https://api.bsky.app/xrpc/app.bsky.feed.searchPosts", Query: q, TTL: 3 * time.Minute, Retries: 1}, &raw); err != nil {
		return nil, err
	}
	out := make([]Item, 0, len(raw.Posts))
	for _, p := range raw.Posts {
		link := ""
		if parts := strings.Split(p.URI, "/"); len(parts) > 0 {
			link = fmt.Sprintf("https://bsky.app/profile/%s/post/%s", p.Author.Handle, parts[len(parts)-1])
		}
		out = append(out, Item{Source: "bluesky", Kind: "social", Text: truncate(p.Record.Text, 500), URL: link, Author: p.Author.Handle,
			Time: parseTime(p.Record.CreatedAt), Engagement: p.LikeCount + 2*p.RepostCount + p.ReplyCount})
	}
	return out, nil
}

func (h *Hub) HackerNews(ctx context.Context, query string, days int) ([]Item, error) {
	q := url.Values{"query": {query}, "tags": {"(story,comment)"}, "hitsPerPage": {"40"},
		"numericFilters": {fmt.Sprintf("created_at_i>%d", time.Now().AddDate(0, 0, -max(days, 1)).Unix())}}
	var raw struct {
		Hits []struct {
			Title       string  `json:"title"`
			StoryTitle  string  `json:"story_title"`
			CommentText string  `json:"comment_text"`
			URL         string  `json:"url"`
			Author      string  `json:"author"`
			Points      float64 `json:"points"`
			NumComments float64 `json:"num_comments"`
			CreatedAtI  int64   `json:"created_at_i"`
			ObjectID    string  `json:"objectID"`
		} `json:"hits"`
	}
	if err := h.H.JSON(ctx, httpx.Req{URL: "https://hn.algolia.com/api/v1/search_by_date", Query: q, TTL: 5 * time.Minute}, &raw); err != nil {
		return nil, err
	}
	out := make([]Item, 0, len(raw.Hits))
	for _, x := range raw.Hits {
		title := x.Title
		if title == "" {
			title = x.StoryTitle
		}
		out = append(out, Item{Source: "hackernews", Kind: "social", Title: title, Text: truncate(CleanText(x.CommentText), 500),
			URL: "https://news.ycombinator.com/item?id=" + x.ObjectID, Author: x.Author, Time: time.Unix(x.CreatedAtI, 0).UTC(), Engagement: x.Points + x.NumComments})
	}
	return out, nil
}

// StockTwits returns the latest messages for a symbol ("TSLA", "BTC.X"),
// including the poster's own Bullish/Bearish tag when set.
func (h *Hub) StockTwits(ctx context.Context, symbol string) ([]Item, error) {
	var raw struct {
		Messages []struct {
			ID        int64  `json:"id"`
			Body      string `json:"body"`
			CreatedAt string `json:"created_at"`
			User      struct {
				Username string `json:"username"`
			} `json:"user"`
			Likes struct {
				Total float64 `json:"total"`
			} `json:"likes"`
			Entities struct {
				Sentiment *struct {
					Basic string `json:"basic"`
				} `json:"sentiment"`
			} `json:"entities"`
		} `json:"messages"`
	}
	sym := strings.ToUpper(strings.TrimSpace(symbol))
	if err := h.H.JSON(ctx, httpx.Req{URL: "https://api.stocktwits.com/api/2/streams/symbol/" + url.PathEscape(sym) + ".json", TTL: 3 * time.Minute, Retries: 1}, &raw); err != nil {
		return nil, err
	}
	out := make([]Item, 0, len(raw.Messages))
	for _, m := range raw.Messages {
		it := Item{Source: "stocktwits", Kind: "social", Text: truncate(m.Body, 500), Author: m.User.Username, Time: parseTime(m.CreatedAt),
			URL: fmt.Sprintf("https://stocktwits.com/%s/message/%d", m.User.Username, m.ID), Engagement: m.Likes.Total}
		if m.Entities.Sentiment != nil {
			it.NativeLabel = strings.ToLower(m.Entities.Sentiment.Basic)
		}
		out = append(out, it)
	}
	return out, nil
}

// XSearch uses the X API v2 recent search (requires a paid-tier bearer token).
func (h *Hub) XSearch(ctx context.Context, query string, limit int) ([]Item, error) {
	if h.XBearer == "" {
		return nil, httpx.ErrNotConfigured
	}
	var raw struct {
		Data []struct {
			ID            string `json:"id"`
			Text          string `json:"text"`
			CreatedAt     string `json:"created_at"`
			AuthorID      string `json:"author_id"`
			PublicMetrics struct {
				Like    float64 `json:"like_count"`
				Retweet float64 `json:"retweet_count"`
				Reply   float64 `json:"reply_count"`
			} `json:"public_metrics"`
		} `json:"data"`
		Includes struct {
			Users []struct {
				ID       string `json:"id"`
				Username string `json:"username"`
			} `json:"users"`
		} `json:"includes"`
	}
	q := url.Values{"query": {query + " -is:retweet lang:en"}, "max_results": {fmt.Sprint(min(max(limit, 10), 100))},
		"tweet.fields": {"created_at,public_metrics,author_id"}, "expansions": {"author_id"}, "user.fields": {"username"}}
	if err := h.H.JSON(ctx, httpx.Req{URL: "https://api.x.com/2/tweets/search/recent", Query: q, TTL: 3 * time.Minute,
		Header: map[string]string{"Authorization": "Bearer " + h.XBearer}}, &raw); err != nil {
		return nil, err
	}
	users := map[string]string{}
	for _, u := range raw.Includes.Users {
		users[u.ID] = u.Username
	}
	out := make([]Item, 0, len(raw.Data))
	for _, t := range raw.Data {
		u := users[t.AuthorID]
		out = append(out, Item{Source: "x", Kind: "social", Text: t.Text, Author: u, URL: fmt.Sprintf("https://x.com/%s/status/%s", u, t.ID),
			Time: parseTime(t.CreatedAt), Engagement: t.PublicMetrics.Like + 2*t.PublicMetrics.Retweet + t.PublicMetrics.Reply})
	}
	return out, nil
}
