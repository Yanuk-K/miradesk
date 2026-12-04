package signals

import (
	"encoding/xml"
	"io"
	"regexp"
	"strings"
	"time"
)

// MaterialItemCodes are the 8-K items the desk treats as news: a material
// agreement (1.01), results (2.02), a restatement (4.02), a director or officer
// change (5.02), and other events the company itself calls material (8.01).
// 7.01 (regulation FD) and 9.01 (exhibits) are routine paperwork that
// accompanies a filing rather than news.
var MaterialItemCodes = map[string]bool{
	"1.01": true,
	"2.02": true,
	"4.02": true,
	"5.02": true,
	"8.01": true,
}

// Event is one filing the desk may act on. It is an identity, not a score:
// accession number, company, item codes, and when it landed.
type Event struct {
	Source     string // "sec_edgar_8k"
	Accession  string // 0000950103-26-018828
	CIK        string // 0000723254, zero-padded
	Ticker     string // resolved separately from the CIK map
	Company    string
	FormType   string
	ItemCodes  []string
	FiledAt    time.Time
	Title      string
	URL        string
	IngestedAt time.Time
}

// Material reports whether the filing carried at least one item the desk
// treats as news.
func (e Event) Material() bool {
	for _, code := range e.ItemCodes {
		if MaterialItemCodes[code] {
			return true
		}
	}
	return false
}

/* ------------------------------------------------------------------------- *
 * EDGAR's current-filings Atom feed
 *
 * One global page, forty entries, every company at once: that is why one poll
 * a minute serves every market and every user. The feed carries no <content>
 * element — the form type is a <category term>, the company and CIK are inside
 * an angle-bracketed title, the accession number is inside the <id> URN, and
 * the item codes are prose inside an escaped-HTML summary. The parser is pure
 * so those shapes are pinned by a fixture of real entries rather than by hope.
 * ------------------------------------------------------------------------- */

type atomFeed struct {
	Entries []atomEntry `xml:"entry"`
}

type atomEntry struct {
	Title    string `xml:"title"`
	Summary  string `xml:"summary"`
	Updated  string `xml:"updated"`
	ID       string `xml:"id"`
	Category struct {
		Term string `xml:"term,attr"`
	} `xml:"category"`
	Link struct {
		Href string `xml:"href,attr"`
	} `xml:"link"`
}

var (
	// "8-K - CINTAS CORP (0000723254) (Filer)"
	titleRE = regexp.MustCompile(`^\s*([0-9A-Za-z/\-]+)\s+-\s+(.*?)\s*\((\d{10})\)\s*(?:\(.*\))?\s*$`)
	// "Filed: 2026-12-03 AccNo: 0000950103-26-018828 Size: 273 KB"
	accNoRE   = regexp.MustCompile(`AccNo:\s*([0-9]{10}-[0-9]{2}-[0-9]{6})`)
	filedRE   = regexp.MustCompile(`Filed:\s*(\d{4}-\d{2}-\d{2})`)
	accessorRE = regexp.MustCompile(`accession-number=([0-9]{10}-[0-9]{2}-[0-9]{6})`)
	itemRE    = regexp.MustCompile(`(?i)\bitems?\s+([0-9]\.[0-9]{2})`)
)

// ParseEdgarAtom reads EDGAR's current-filings feed. An entry whose form is not
// an 8-K, or that carries no material item code, is dropped here: the desk
// should never store paperwork it will never act on. An 8-K/A amendment is
// dropped too — it restates a filing, it is not a new event.
func ParseEdgarAtom(raw []byte, now time.Time) ([]Event, error) {
	var feed atomFeed
	// EDGAR declares ISO-8859-1 even though the text is ASCII in practice; the
	// decoder needs an explicit reader or it refuses the whole document.
	dec := xml.NewDecoder(strings.NewReader(string(raw)))
	dec.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	if err := dec.Decode(&feed); err != nil {
		return nil, err
	}
	out := make([]Event, 0, len(feed.Entries))
	for _, e := range feed.Entries {
		form, company, cik := parseTitle(e.Title)
		if form == "" {
			form = strings.TrimSpace(e.Category.Term)
		}
		if !strings.EqualFold(form, "8-K") {
			continue
		}
		accession := ""
		if m := accessorRE.FindStringSubmatch(e.ID); m != nil {
			accession = m[1]
		} else if m := accNoRE.FindStringSubmatch(e.Summary); m != nil {
			accession = m[1]
		}
		summary := stripTags(e.Summary)
		filed := parseFiledAt(summary, e.Updated)
		ev := Event{
			Source:     "sec_edgar_8k",
			Accession:  accession,
			CIK:        cik,
			Company:    company,
			FormType:   "8-K",
			ItemCodes:  itemCodes(summary),
			FiledAt:    filed,
			Title:      strings.TrimSpace(e.Title),
			URL:        strings.TrimSpace(e.Link.Href),
			IngestedAt: now,
		}
		if ev.Accession == "" || ev.FiledAt.IsZero() || !ev.Material() {
			continue
		}
		out = append(out, ev)
	}
	return out, nil
}

// tagRE strips the escaped HTML EDGAR puts inside a summary ("<b>Filed:</b>
// 2026-12-03") so the fields can be read as text.
var tagRE = regexp.MustCompile(`<[^>]*>`)

func stripTags(s string) string { return tagRE.ReplaceAllString(s, " ") }

// parseTitle splits "8-K - CINTAS CORP (0000723254) (Filer)" into its form, the
// company's name and its zero-padded CIK. Name matching is never used: the CIK
// is the identity.
func parseTitle(title string) (form, company, cik string) {
	m := titleRE.FindStringSubmatch(title)
	if m == nil {
		return "", "", ""
	}
	return m[1], strings.TrimSpace(m[2]), m[3]
}

// itemCodes pulls every "Item 2.02" out of the summary. EDGAR writes both
// "Item 2.02: Results of Operations" and "Items 8.01 and 9.01", so every match
// in the text counts, not just the first.
func itemCodes(summary string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range itemRE.FindAllStringSubmatch(summary, -1) {
		code := m[1]
		if !seen[code] {
			seen[code] = true
			out = append(out, code)
		}
	}
	return out
}

// parseFiledAt prefers the filing date the summary states and falls back to the
// entry's updated stamp.
func parseFiledAt(summary, updated string) time.Time {
	if m := filedRE.FindStringSubmatch(summary); m != nil {
		if t, err := time.Parse("2006-01-02", m[1]); err == nil {
			return t
		}
	}
	if t, err := time.Parse(time.RFC3339, strings.TrimSpace(updated)); err == nil {
		return t
	}
	return time.Time{}
}
