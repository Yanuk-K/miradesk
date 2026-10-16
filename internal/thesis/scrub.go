package thesis

import (
	"net/url"
	"regexp"
	"strings"
)

// Market prices leak into evidence ("Polymarket traders give it 62%",
// "bought YES at 34¢"), which defeats judging with the price withheld.
// ScrubOdds redacts prices and probabilities in sentences about markets or
// betting (every sentence of a market comment); other numbers such as polls
// or inflation prints stay.
var (
	oddsTalk   = regexp.MustCompile(`(?i)polymarket|kalshi|predictit|manifold|metaculus|odds|bettor|betting|traders? (?:give|see|price|put)|prediction market|fedwatch|futures (?:imply|implied|price|pricing)|implied|priced|market (?:price|says|gives)|\bchance\b|probability|\bcents?\b|¢|\byes\b|\bno shares\b`)
	oddsNumber = regexp.MustCompile(`(?i)\b\d{1,3}(?:\.\d+)?\s?(?:%|¢|c\b|cents?\b|percent\b)|\$?\b0?\.\d{1,3}\b|\b\d{1,2}(?:\.\d)?\s?(?:in|out of)\s?\d{1,3}\b`)
)

func ScrubOdds(text string, all bool) string {
	var b strings.Builder
	start := 0
	flush := func(end int) {
		sent := text[start:end]
		if all || oddsTalk.MatchString(sent) {
			sent = oddsNumber.ReplaceAllString(sent, "[price withheld]")
		}
		b.WriteString(sent)
		start = end
	}
	// Sentences end at .!? followed by whitespace (not decimal points) or a newline.
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case c == '\n':
			flush(i + 1)
		case (c == '.' || c == '!' || c == '?') && (i+1 == len(text) || text[i+1] == ' ' || text[i+1] == '\n'):
			flush(i + 1)
		}
	}
	flush(len(text))
	return b.String()
}

// predictionSites are dropped from evidence: their pages are the price.
var predictionSites = []string{"polymarket.com", "kalshi.com", "manifold.markets", "metaculus.com", "predictit.org", "polymarketanalytics.com",
	"polymarket.news", "oddschecker.com", "electionbettingodds.com", "betfair.com", "smarkets.com", "limitless.exchange", "myriad.markets", "hashdive.com"}

// PredictionSite reports whether a URL belongs to a prediction market or
// odds aggregator.
func PredictionSite(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.Contains(strings.ToLower(u.Path), "fedwatch") { // futures-implied Fed odds are a price too
		return true
	}
	h := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	for _, s := range predictionSites {
		if h == s || strings.HasSuffix(h, "."+s) {
			return true
		}
	}
	return false
}
