// Package httpx is the shared outbound HTTP layer: one tuned client, a small
// TTL cache with request coalescing, per-host pacing and retry on 429/5xx.
// Every upstream integration goes through it so latency stays predictable.
package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

// An honest, non-browser UA: a browser-like UA paired with Go's TLS/HTTP2
// fingerprint trips Cloudflare bot checks (Polymarket CLOB 403, Reddit 429).
const DefaultUA = "miramarket-research/0.1 (+https://github.com/Yanuk-K/miradesk)"

// MaxBody is the most a single response body may be. A response larger than
// this is an error, never a truncated success: handing half a JSON document
// to json.Unmarshal reports "unexpected end of JSON input" and hides the real
// cause. Gamma's /events listing (100 events by 24h volume) has measured
// 35.8 MB in the field and grows with the market universe, so the old 32 MiB
// ceiling cut real payloads mid-token. 64 MiB clears that with headroom while
// still failing loudly if the payload doubles.
const MaxBody int64 = 64 << 20

type Client struct {
	hc    *http.Client
	cache *Cache
	pace  sync.Map // host -> *pacer
	// maxBody is this client's body cap; zero means MaxBody. Tests lower it
	// so the cap can be exercised without moving 64 MiB.
	maxBody int64
}

func (c *Client) bodyLimit() int64 {
	if c.maxBody > 0 {
		return c.maxBody
	}
	return MaxBody
}

func New() *Client {
	tr := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        256,
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 5 * time.Second,
	}
	return &Client{hc: &http.Client{Transport: tr, Timeout: 30 * time.Second}, cache: NewCache(4096)}
}

// HTTP exposes the underlying client for streaming use (LLM SSE).
func (c *Client) HTTP() *http.Client { return c.hc }

// SetHostInterval enforces a minimum spacing between requests to host
// (e.g. GDELT allows ~1 request / 5s).
func (c *Client) SetHostInterval(host string, d time.Duration) {
	c.pace.Store(host, &pacer{interval: d})
}

type Req struct {
	Method  string
	URL     string
	Query   url.Values
	Header  map[string]string
	Body    any // marshalled as JSON when not []byte / io.Reader
	TTL     time.Duration
	Retries int
}

type StatusError struct {
	Method string
	Code   int
	Body   string
	URL    string
}

func (e *StatusError) Error() string {
	b := e.Body
	if len(b) > 300 {
		b = b[:300] + "…"
	}
	return fmt.Sprintf("%s %s: HTTP %d: %s", e.Method, e.URL, e.Code, b)
}

// Do performs the request and returns the body bytes. Responses are cached
// for r.TTL when > 0; concurrent identical requests share one flight.
func (c *Client) Do(ctx context.Context, r Req) ([]byte, error) {
	if r.Method == "" {
		r.Method = http.MethodGet
	}
	u := r.URL
	if len(r.Query) > 0 {
		u += "?" + r.Query.Encode()
	}
	var body []byte
	switch b := r.Body.(type) {
	case nil:
	case []byte:
		body = b
	case string:
		body = []byte(b)
	default:
		var err error
		if body, err = json.Marshal(b); err != nil {
			return nil, err
		}
	}
	key := r.Method + " " + u + " " + string(body)
	if r.TTL > 0 {
		v, at, err := c.cache.GetOrLoadAt(key, r.TTL, func() ([]byte, error) { return c.do(ctx, r, u, body) })
		if err == nil {
			Note(ctx, at)
		}
		return v, err
	}
	v, err := c.do(ctx, r, u, body)
	if err == nil {
		Note(ctx, time.Now())
	}
	return v, err
}

func (c *Client) do(ctx context.Context, r Req, u string, body []byte) ([]byte, error) {
	retries := r.Retries
	if retries == 0 {
		retries = 2
	}
	parsed, err := url.Parse(u)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for attempt := 0; attempt <= retries; attempt++ {
		if p, ok := c.pace.Load(parsed.Host); ok {
			if err := p.(*pacer).wait(ctx); err != nil {
				return nil, err
			}
		}
		req, err := http.NewRequestWithContext(ctx, r.Method, u, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", DefaultUA)
		req.Header.Set("Accept", "application/json, text/xml, application/xml, */*")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range r.Header {
			req.Header.Set(k, v)
		}
		resp, err := c.hc.Do(req)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			backoff(ctx, attempt, 0)
			continue
		}
		limit := c.bodyLimit()
		// Read one byte past the cap: a body of exactly limit bytes is
		// complete, and anything longer is detectable without guessing from
		// the payload's shape.
		data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		if int64(len(data)) > limit {
			// Not transient: retrying re-downloads the same oversized body.
			return nil, fmt.Errorf("%s: response body exceeded %d bytes (truncated)", u, limit)
		}
		if resp.StatusCode == 429 || resp.StatusCode >= 500 {
			lastErr = &StatusError{Method: r.Method, Code: resp.StatusCode, Body: string(data), URL: u}
			ra, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
			backoff(ctx, attempt, time.Duration(ra)*time.Second)
			continue
		}
		if resp.StatusCode >= 400 {
			return nil, &StatusError{Method: r.Method, Code: resp.StatusCode, Body: string(data), URL: u}
		}
		return data, nil
	}
	return nil, lastErr
}

// JSON performs the request and decodes the JSON response into out.
func (c *Client) JSON(ctx context.Context, r Req, out any) error {
	data, err := c.Do(ctx, r)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		snippet := string(data)
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		return fmt.Errorf("decode %s: %w (body: %s)", r.URL, err, snippet)
	}
	return nil
}

func backoff(ctx context.Context, attempt int, min time.Duration) {
	d := time.Duration(250*(1<<attempt)) * time.Millisecond
	if min > d {
		d = min
	}
	if d > 8*time.Second {
		d = 8 * time.Second
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

type pacer struct {
	mu       sync.Mutex
	interval time.Duration
	next     time.Time
}

func (p *pacer) wait(ctx context.Context) error {
	p.mu.Lock()
	now := time.Now()
	at := p.next
	if at.Before(now) {
		at = now
	}
	p.next = at.Add(p.interval)
	p.mu.Unlock()
	if d := time.Until(at); d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
	return nil
}

var ErrNotConfigured = errors.New("provider not configured (missing API key)")
