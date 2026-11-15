package opps

import (
	"regexp"
	"slices"
	"strings"

	"github.com/Yanuk-K/miradesk/internal/venues/basestocks"
)

// Underlying is the asset a position is a bet on, not the market's wording:
// five BTC NO legs across five strikes are one underlying. The key is a
// canonical ticker (BTC, ETH, SOL, WTI, SPX, AAPL, …).
//
// The derivation reuses the same coin detector the crypto scanner and subject
// code use (CoinOf/cryptoTicker), then the tokenized-stock catalog, then a
// small map of commodity and index names. It returns a note when nothing can
// be derived, so an unclassifiable market is visible instead of silently
// bucketed as "unknown" or counted as a unique underlying.
func UnderlyingOf(text string, tags []string, venue, coin, symbol string) (key, note string) {
	if k := underlyingFromSymbol(venue, firstNonBlank(symbol, coin)); k != "" {
		return k, ""
	}
	if k := canonicalAsset(coin); k != "" {
		return k, ""
	}
	low := strings.ToLower(text + " " + strings.Join(tags, " "))
	if c := CoinOf(low); c != "" {
		return c, ""
	}
	if k := namedCommodityOrIndex(low); k != "" {
		return k, ""
	}
	if k := equityIn(text); k != "" {
		return k, ""
	}
	return "", "underlying could not be derived: no coin, stock ticker, commodity or index named in the market"
}

// ensureUnderlying derives the asset for rows built before underlying existed
// (or by a constructor that did not set it) and records why it failed.
func (o *Opportunity) ensureUnderlying() {
	if o.Underlying != "" {
		o.UnderlyingNote = ""
		return
	}
	o.Underlying, o.UnderlyingNote = UnderlyingOf(o.Title+" "+o.EventTitle+" "+o.MarketID, nil, o.Venue, o.Coin, "")
}

func firstNonBlank(xs ...string) string {
	for _, x := range xs {
		if strings.TrimSpace(x) != "" {
			return x
		}
	}
	return ""
}

// underlyingFromSymbol handles venue-native symbols: a Hyperliquid coin
// (BTC, kPEPE, xyz:NVDA), a Base stock token (TSLAc), or a bare ticker.
func underlyingFromSymbol(venue, s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if i := strings.IndexByte(s, ':'); i >= 0 {
		prefix, rest := strings.ToUpper(s[:i]), s[i+1:]
		switch prefix {
		case "HL", "POLYMARKET", "PM", "POLY":
			s = rest
		default:
			// A builder-dex listing (xyz:MU, para:WTI): the asset is the
			// right-hand side, and the catalog knows the equities.
			if k := canonicalAsset(rest); k != "" {
				return k
			}
			s = rest
		}
	}
	s = strings.TrimSuffix(strings.TrimSuffix(strings.ToUpper(s), "-PERP"), "-USD")
	if t, ok := basestocks.Lookup(s); ok {
		return t.Underlying
	}
	if k := canonicalAsset(s); k != "" {
		return k
	}
	if v := strings.ToUpper(venue); v == "BASE_STOCKS" || v == "BASESTOCKS" || v == "STOCK" || v == "STOCKS" {
		return strings.TrimSuffix(s, "C")
	}
	if strings.HasPrefix(s, "XYZ:") {
		return strings.TrimPrefix(s, "XYZ:")
	}
	return ""
}

// canonicalAsset normalizes a coin/ticker field that already names the asset.
func canonicalAsset(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if i := strings.LastIndexByte(s, ':'); i >= 0 {
		s = s[i+1:]
	}
	up := strings.ToUpper(s)
	if t, ok := basestocks.Lookup(up); ok {
		return t.Underlying
	}
	if c := CoinOf(" " + strings.ToLower(up) + " "); c != "" {
		return c
	}
	if majorCryptoTickers[up] {
		return up
	}
	// kPEPE / 1000PEPE are venue spellings of PEPE.
	trimmed := strings.TrimPrefix(strings.TrimPrefix(up, "K"), "1000")
	if majorCryptoTickers[trimmed] {
		return trimmed
	}
	if k := assetAlias(up); k != "" {
		return k
	}
	return ""
}

// assetAlias maps the names the venues use for commodities and indices.
func assetAlias(s string) string {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "WTI", "CRUDE", "OIL", "USOIL", "CL":
		return "WTI"
	case "BRENT", "UKOIL":
		return "BRENT"
	case "GOLD", "XAU":
		return "XAU"
	case "SILVER", "XAG":
		return "XAG"
	case "COPPER", "HG":
		return "COPPER"
	case "NATGAS", "NG":
		return "NG"
	case "SPX", "SP500", "S&P500", "US500":
		return "SPX"
	case "NDX", "NASDAQ", "NAS100", "US100":
		return "NDX"
	case "DJI", "DOW", "US30":
		return "DJI"
	}
	return ""
}

func namedCommodityOrIndex(low string) string {
	switch {
	case hasWord(low, "wti", "crude", "west texas", "oil"):
		return "WTI"
	case hasWord(low, "brent"):
		return "BRENT"
	case hasWord(low, "gold", "xau"):
		return "XAU"
	case hasWord(low, "silver", "xag"):
		return "XAG"
	case hasWord(low, "copper"):
		return "COPPER"
	case hasWord(low, "natural gas"):
		return "NG"
	case hasWord(low, "s&p 500", "s&p500", "spx", "sp500"):
		return "SPX"
	case hasWord(low, "nasdaq", "ndx"):
		return "NDX"
	case hasWord(low, "dow jones", "dow", "dji"):
		return "DJI"
	}
	return ""
}

// equityIn finds a tokenized-stock ticker (AAPL, NVDA, …) or company name.
// Tickers are matched case-sensitively: uppercase is the signal that a short
// word is a symbol, as with the crypto ticker matcher.
func equityIn(text string) string {
	for _, t := range basestocks.Catalog {
		if name := companyWord(t.Name); name != "" && hasWord(text, name) {
			return t.Underlying
		}
	}
	if m := upperTickerRe.FindString(text); m != "" {
		return strings.ToUpper(m)
	}
	return ""
}

// companyWord is the distinctive first word of a catalog name: "Apple Inc."
// → "Apple", "NVIDIA Corporation" → "NVIDIA". Generic one-word names are
// left alone; the uppercase ticker path still catches them.
func companyWord(name string) string {
	f := strings.Fields(name)
	if len(f) == 0 {
		return ""
	}
	w := strings.Trim(f[0], ",.")
	if i := strings.Index(strings.ToLower(w), ".com"); i > 0 {
		w = w[:i]
	}
	if strings.EqualFold(w, "strategy") || strings.EqualFold(w, "circle") {
		return ""
	}
	return w
}

var upperTickerRe = func() *regexp.Regexp {
	var ts []string
	for _, t := range basestocks.Catalog {
		ts = append(ts, regexp.QuoteMeta(t.Underlying))
	}
	slices.Sort(ts)
	return regexp.MustCompile(`(^|[^\pL])(` + strings.Join(ts, "|") + `)($|[^\pL])`)
}()
