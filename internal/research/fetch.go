package research

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
)

type Page struct {
	URL     string `json:"url"`
	Title   string `json:"title"`
	Text    string `json:"text"`
	Chars   int    `json:"chars"`
	Trimmed bool   `json:"trimmed"`
}

var (
	dropBlocks = regexp.MustCompile(`(?is)<(script|style|noscript|svg|nav|footer|header|form|aside|iframe)[^>]*>.*?</(script|style|noscript|svg|nav|footer|header|form|aside|iframe)>`)
	titleRe    = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	blockTags  = regexp.MustCompile(`(?i)</?(p|div|br|li|h[1-6]|tr|section|article|blockquote)[^>]*>`)
	multiNL    = regexp.MustCompile(`\n\s*\n+`)
)

// Fetch downloads a public web page and extracts readable text. Private /
// loopback addresses are refused so the agent cannot be used to probe the
// local network.
func (h *Hub) Fetch(ctx context.Context, raw string, maxChars int) (*Page, error) {
	if maxChars <= 0 {
		maxChars = 12000
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid URL %q", raw)
	}
	if err := checkPublicHost(ctx, u.Hostname()); err != nil {
		return nil, err
	}
	data, err := h.H.Do(ctx, httpx.Req{URL: u.String(), TTL: 30 * time.Minute, Retries: 1,
		Header: map[string]string{"Accept": "text/html,application/xhtml+xml,text/plain;q=0.9,*/*;q=0.5"}})
	if err != nil {
		return nil, err
	}
	page := string(data)
	p := &Page{URL: u.String()}
	if m := titleRe.FindStringSubmatch(page); m != nil {
		p.Title = CleanText(m[1])
	}
	if strings.Contains(page[:min(len(page), 512)], "<") {
		page = dropBlocks.ReplaceAllString(page, " ")
		page = blockTags.ReplaceAllString(page, "\n")
		page = tagRe.ReplaceAllString(page, " ")
	}
	lines := strings.Split(page, "\n")
	var kept []string
	for _, ln := range lines {
		ln = strings.TrimSpace(wsRe.ReplaceAllString(htmlUnescape(ln), " "))
		// Skip menu-like fragments; keep sentences and data rows.
		if len(ln) < 25 && !strings.ContainsAny(ln, "0123456789$%") {
			continue
		}
		kept = append(kept, ln)
	}
	text := multiNL.ReplaceAllString(strings.Join(kept, "\n"), "\n")
	p.Chars = len(text)
	if len(text) > maxChars {
		text, p.Trimmed = text[:maxChars], true
	}
	p.Text = text
	return p, nil
}

func htmlUnescape(s string) string { return CleanText(s) }

func checkPublicHost(ctx context.Context, host string) error {
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", host, err)
	}
	for _, ip := range ips {
		if ip.IP.IsLoopback() || ip.IP.IsPrivate() || ip.IP.IsLinkLocalUnicast() || ip.IP.IsUnspecified() || ip.IP.IsLinkLocalMulticast() {
			return fmt.Errorf("refusing to fetch non-public address %s", host)
		}
	}
	return nil
}
