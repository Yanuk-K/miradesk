package opps

import (
	"regexp"
	"slices"
	"strings"

	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// Subjects are the axes the inbox is capped on. A subject is what a market is
// about, not how the scanner found it: a NO on a BTC dip ladder (longshot), a
// BTC whale (flow) and a BTC event (catalyst) are all crypto, which is the
// point of capping here as well as by kind.
const (
	SubjectCrypto      = "crypto"
	SubjectStocks      = "stocks"
	SubjectPolitics    = "politics"
	SubjectGeopolitics = "geopolitics"
	SubjectEconomy     = "economy"
	SubjectSports      = "sports"
	SubjectCulture     = "culture"
	SubjectWeather     = "weather"
	SubjectOther       = "other"
)

// Subjects lists the values Subject takes, in the order the desk thinks of
// them; filters and widget options are built from it.
var Subjects = []string{SubjectCrypto, SubjectStocks, SubjectPolitics, SubjectGeopolitics, SubjectEconomy,
	SubjectSports, SubjectCulture, SubjectWeather, SubjectOther}

// majorCryptoTickers are the liquid coins a title names by ticker. The names
// ("Bitcoin", "Ethereum") are CoinOf's job; these catch the tickers and the
// coins CoinOf does not list. Matching is uppercase-only, so "link" in a
// headline is not LINK and "dot" is not DOT.
var majorCryptoTickers = map[string]bool{
	"BTC": true, "ETH": true, "SOL": true, "XRP": true, "DOGE": true, "BNB": true, "HYPE": true,
	"ADA": true, "AVAX": true, "LINK": true, "LTC": true, "BCH": true, "DOT": true, "MATIC": true,
	"POL": true, "SHIB": true, "PEPE": true, "TON": true, "TRX": true, "XLM": true, "UNI": true,
	"ATOM": true, "NEAR": true, "SUI": true, "APT": true, "ARB": true, "OP": true,
	// Main-dex perps the scanner trades but this list missed: XMR came out of a
	// live scan as "other", which put it outside the crypto cap altogether.
	"XMR": true, "TIA": true, "INJ": true, "SEI": true, "WIF": true, "BONK": true,
	"JUP": true, "ENA": true, "ONDO": true, "TAO": true, "FET": true, "RENDER": true,
	"WLD": true, "STX": true, "KAS": true, "ICP": true, "FIL": true, "HBAR": true,
}

// cryptoTitleRe matches a ticker as a whole uppercase word, so "BTC" matches
// in "ETH vs BTC" but not inside "BTCUSDT".
var cryptoTitleRe = func() *regexp.Regexp {
	ts := make([]string, 0, len(majorCryptoTickers))
	for t := range majorCryptoTickers {
		ts = append(ts, regexp.QuoteMeta(t))
	}
	slices.Sort(ts)
	return regexp.MustCompile(`(^|[^\pL])(` + strings.Join(ts, "|") + `)($|[^\pL])`)
}()

// subjectRule is one subject's tags and title fallback. Tags are checked
// before titles, so a question that mentions an election inside an economy
// event stays economy.
type subjectRule struct {
	subject  string
	tags     []string
	prefixes []string
	suffixes []string
	sports   bool
	words    []string
}

// subjectRules are ordered most specific first. Stocks lead so a tokenized
// equity is not read as a coin; geopolitics leads politics so a war market
// tagged both is the narrower subject; crypto leads economy so a coin market
// tagged "finance" is still crypto.
var subjectRules = []subjectRule{
	{
		subject: SubjectStocks,
		tags:    []string{"stocks", "stock", "equities", "equity", "ipo", "ipos", "earnings", "preipo", "pre-ipo"},
		words:   []string{"tokenized stock", "stock token", "hip-3", "hip3"},
	},
	{
		subject: SubjectGeopolitics,
		tags: []string{"geopolitics", "iran", "israel", "israel-x-iran", "trump-iran", "middle-east", "diplomacy-ceasefire", "peace-deal",
			"venezuela", "russia", "ukraine", "china", "taiwan", "north-korea", "gaza", "lebanon", "syria", "nato", "war", "sanctions", "military"},
		words: []string{"war", "ceasefire", "invasion", "invade", "airstrike", "sanctions", "nato", "nuclear", "diplomatic", "diplomacy",
			"treaty", "peace deal", "hostage", "blockade", "annex", "regime", "coup", "missile", "iran", "israel", "ukraine", "russia",
			"china", "taiwan", "venezuela", "north korea", "gaza", "lebanon", "syria"},
	},
	{
		subject: SubjectCrypto,
		tags: []string{"crypto", "cryptocurrency", "bitcoin", "ethereum", "solana", "xrp", "dogecoin", "altcoins",
			"defi", "stablecoins", "memecoins", "nft", "nfts", "blockchain"},
		prefixes: []string{"crypto"},
		words: []string{"bitcoin", "btc", "ethereum", "eth", "solana", "sol", "crypto", "cryptocurrency", "stablecoin",
			"memecoin", "dogecoin", "doge", "xrp", "defi", "nft", "blockchain", "altcoin"},
	},
	{
		subject: SubjectPolitics,
		tags: []string{"politics", "election", "elections", "global-elections", "world-elections", "main-election",
			"us-presidential-election", "senate-elections", "house-elections", "midterms", "trump", "cabinet-shakeup", "resign"},
		prefixes: []string{"election", "midterm", "primary", "caucus"},
		suffixes: []string{"-election", "-elections", "-midterm", "-midterms", "-primary", "-primaries", "-caucus"},
		words: []string{"election", "elections", "electoral", "president", "presidential", "senate", "congress",
			"parliament", "prime minister", "minister", "chancellor", "governor", "mayor", "referendum", "vote",
			"votes", "impeach", "impeached", "impeachment", "cabinet", "trump", "biden", "vance", "democrat", "democrats", "republican",
			"republicans", "midterm", "midterms", "caucus", "primary"},
	},
	{
		subject: SubjectEconomy,
		tags: []string{"economy", "finance", "business", "commodities", "commodity", "oil", "gas", "gold", "silver", "copper",
			"macro", "inflation", "fed", "rates", "tariff", "tariffs", "trade", "recession", "gdp", "jobs", "unemployment",
			"treasury", "bonds", "nasdaq", "dow"},
		words: []string{"inflation", "cpi", "pce", "gdp", "recession", "fed", "fomc", "interest rate", "rate cut", "rate hike",
			"unemployment", "jobs report", "earnings", "ipo", "stock", "stocks", "s&p", "nasdaq", "dow", "oil", "wti", "crude",
			"brent", "gold", "silver", "copper", "natural gas", "tariff", "tariffs", "trade deal", "debt", "deficit", "treasury",
			"yield", "retail sales"},
	},
	{
		subject: SubjectSports, sports: true,
		words: []string{"vs", "match", "league", "cup", "tournament", "championship", "playoff", "playoffs", "premier league",
			"champions league", "world cup", "super bowl", "grand prix", "olympics", "nba", "nfl", "mlb", "nhl", "ufc", "f1"},
	},
	{
		subject: SubjectCulture,
		tags: []string{"pop-culture", "culture", "movies", "movie", "celebrities", "celebrity", "box-office", "music", "tv",
			"television", "awards", "oscars", "grammys", "entertainment", "film", "films"},
		words: []string{"movie", "movies", "film", "box office", "actor", "actress", "album", "song", "grammy", "grammys",
			"oscar", "oscars", "emmy", "emmys", "celebrity", "celebrities", "music", "tv", "television", "netflix",
			"taylor swift", "series", "awards"},
	},
	{
		subject: SubjectWeather,
		tags:    []string{"weather", "climate", "hurricane", "temperature", "storm", "flood", "drought"},
		words:   []string{"weather", "temperature", "hurricane", "storm", "tornado", "rain", "snow", "heat wave", "heatwave", "climate", "flood", "drought"},
	},
}

// SubjectOrOther is the row's subject, "other" when it was never derived, so
// an unset field can neither escape the subject cap nor render as blank.
func (o Opportunity) SubjectOrOther() string {
	if o.Subject == "" {
		return SubjectOther
	}
	return o.Subject
}

// ensureSubject derives the subject from the row's own fields when the
// scanner did not set one (old stored rows, and any constructor added later).
// Constructors with the event's tags and coin set it themselves, because the
// title alone is the weaker signal.
func (o *Opportunity) ensureSubject() {
	if o.Subject == "" {
		o.Subject = subjectOf(o.Title+" "+o.EventTitle, nil, o.Coin)
	}
}

// eventTags is an event's tag slugs, falling back to its first market's tags:
// the synthetic events the scanners build from two markets carry the market's
// tags rather than an event's.
func eventTags(e *polymarket.Event) []string {
	if len(e.Tags) > 0 {
		return e.Tags
	}
	for i := range e.Markets {
		if len(e.Markets[i].Tags) > 0 {
			return e.Markets[i].Tags
		}
	}
	return nil
}

// subjectOf derives a subject from a listing: the venue's category fields
// first (coin), then the event's tags, then a small title keyword map. It
// returns "other" rather than guessing, and never "".
func subjectOf(text string, tags []string, coin string) string {
	title := strings.ToLower(text)
	// A tokenized stock or HIP-3 equity is named in the title or the coin
	// field; no tag or keyword list can see that, so check it first.
	if strings.Contains(title, "xyz:") || strings.Contains(strings.ToLower(coin), "xyz:") ||
		hasWord(text, "tokenized stock", "stock token", "hip-3", "hip3") {
		return SubjectStocks
	}
	if coin != "" {
		if cryptoTicker(coin) {
			return SubjectCrypto
		}
		// A builder-dex listing ("xyz:MU") is an equity or a pre-IPO name
		// unless the venue says otherwise; perp callers pass their category.
		if strings.Contains(coin, ":") {
			return SubjectStocks
		}
	}

	tagSet := make(map[string]bool, len(tags))
	for _, t := range tags {
		tagSet[strings.ToLower(strings.TrimSpace(t))] = true
	}
	for _, r := range subjectRules {
		if r.tagsMatch(tagSet) {
			return r.subject
		}
	}
	for _, r := range subjectRules {
		if hasWord(text, r.words...) {
			return r.subject
		}
	}
	// Last: a coin named without the price-question words CoinOf requires,
	// or a bare uppercase ticker.
	if CoinOf(text) != "" || cryptoTickerIn(text) {
		return SubjectCrypto
	}
	return SubjectOther
}

// subjectOfPerp derives a perp row's subject from Hyperliquid's own category
// (crypto, stocks, indices, commodities, fx, rates, preipo) and falls back to
// the coin spelling.
func subjectOfPerp(coin, category string) string {
	if strings.TrimSpace(category) == "" {
		// A main-dex perp carries no category. Falling through to "other"
		// dropped XMR out of the crypto cap entirely; its own coin is the
		// better signal.
		switch {
		case strings.Contains(coin, ":"):
			return SubjectStocks
		case cryptoTicker(coin):
			return SubjectCrypto
		}
	}
	switch strings.ToLower(strings.TrimSpace(category)) {
	case "crypto":
		return SubjectCrypto
	case "stocks", "preipo", "pre-ipo":
		return SubjectStocks
	case "commodities", "indices", "fx", "rates":
		return SubjectEconomy
	}
	return subjectOf("", nil, coin)
}

func (r subjectRule) tagsMatch(tags map[string]bool) bool {
	if r.sports && anySportsTag(tags) {
		return true
	}
	return tagsAny(tags, r.tags...) || tagsAnyPrefix(tags, r.prefixes...) || tagsAnySuffix(tags, r.suffixes...)
}

// anySportsTag reports whether any tag is one the desk counts as a sport.
func anySportsTag(tags map[string]bool) bool {
	for t := range tags {
		if sportsTags[t] {
			return true
		}
	}
	return false
}

// cryptoTicker reads a venue coin spelling ("BTC", "kPEPE", "xyz:NVDA") as a
// crypto ticker, or "" when it is not one.
func cryptoTicker(coin string) bool {
	c := strings.TrimSpace(coin)
	if i := strings.LastIndexByte(c, ':'); i >= 0 {
		c = c[i+1:]
	}
	c = strings.TrimPrefix(c, "k")
	c = strings.TrimPrefix(c, "1000")
	if majorCryptoTickers[strings.ToUpper(c)] {
		return true
	}
	return CoinOf(c) != ""
}

// cryptoTickerIn reports whether a title names a major coin by uppercase
// ticker. Case matters: it is the difference between LINK the coin and a
// link in a headline.
func cryptoTickerIn(title string) bool { return cryptoTitleRe.MatchString(title) }
