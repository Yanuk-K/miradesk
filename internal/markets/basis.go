package markets

import (
	"context"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/venues/basestocks"
	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
)

// BasisRow lines one stock up across the places Miramarket can trade it:
// the Base token (pool and Chainlink oracle), the HIP-3 perp, and the
// listed equity. The perp trades 24/7, so while the exchange is closed its
// gap to the last close is where the stock is being priced for the open.
type BasisRow struct {
	Symbol         string   `json:"symbol"` // the listed ticker (NVDA)
	Name           string   `json:"name,omitempty"`
	Token          string   `json:"token,omitempty"` // NVDAc
	TokenPrice     float64  `json:"token_price,omitempty"`
	OraclePrice    float64  `json:"oracle_price,omitempty"`
	OracleAgeH     float64  `json:"oracle_age_h,omitempty"`
	PoolPremiumBps float64  `json:"pool_premium_bps,omitempty"`
	Perp           string   `json:"perp,omitempty"` // xyz:NVDA
	PerpMark       float64  `json:"perp_mark,omitempty"`
	FundingAPR     float64  `json:"perp_funding_apr_pct,omitempty"`
	PerpVolumeUSD  float64  `json:"perp_volume_24h_usd,omitempty"`
	PerpOIUSD      float64  `json:"perp_open_interest_usd,omitempty"`
	Equity         float64  `json:"equity_last,omitempty"` // last regular-session price
	EquityTime     string   `json:"equity_time,omitempty"`
	Session        string   `json:"session"`                      // open | closed
	PerpVsEquity   *float64 `json:"perp_vs_equity_pct,omitempty"` // the implied opening gap while closed
	TokenVsPerp    *float64 `json:"token_vs_perp_bps,omitempty"`
	TokenVsEquity  *float64 `json:"token_vs_equity_pct,omitempty"`
	Note           string   `json:"note,omitempty"`
}

type BasisOptions struct {
	// Universe: "miramarket" (default) is the Base token catalog; "hip3"
	// is the busiest HIP-3 stock perps whether or not a token exists.
	Universe string
	Top      int      // hip3: how many perps (default 25)
	Symbols  []string // optional subset (tickers or token symbols)
}

// StockBasis builds the board. Missing pieces (no perp, a Yahoo error) leave
// blanks rather than failing the row.
func (h *Hub) StockBasis(ctx context.Context, o BasisOptions, now time.Time) ([]BasisRow, error) {
	perps, err := h.HL.Perps(ctx)
	if err != nil {
		perps = nil // the token side still works
	}
	best := map[string]hyperliquid.Perp{} // upper ticker → busiest HIP-3 listing
	for _, p := range perps {             // perps come sorted by volume
		if p.Dex == "" {
			continue
		}
		k := strings.ToUpper(p.Ticker)
		if _, ok := best[k]; !ok {
			best[k] = p
		}
	}
	quotes := map[string]basestocks.Quote{}
	if h.BS != nil {
		if qs, err := h.BS.Quotes(ctx); err == nil {
			for _, q := range qs {
				quotes[strings.ToUpper(q.Underlying)] = q
			}
		}
	}

	want := map[string]bool{}
	for _, s := range o.Symbols {
		s = strings.TrimSpace(s)
		if t, ok := basestocks.Lookup(s); ok {
			s = t.Underlying
		}
		if _, tk := hyperliquid.SplitCoin(s); tk != "" {
			want[strings.ToUpper(tk)] = true
		}
	}
	var rows []BasisRow
	if strings.EqualFold(o.Universe, "hip3") {
		n := o.Top
		if n <= 0 {
			n = 25
		}
		for _, p := range perps {
			if p.Dex == "" || p.Category != "stocks" || best[strings.ToUpper(p.Ticker)].Coin != p.Coin {
				continue
			}
			if len(want) > 0 && !want[strings.ToUpper(p.Ticker)] {
				continue
			}
			rows = append(rows, BasisRow{Symbol: strings.ToUpper(p.Ticker)})
			if len(rows) >= n {
				break
			}
		}
	} else {
		for _, t := range basestocks.Catalog {
			if len(want) > 0 && !want[strings.ToUpper(t.Underlying)] {
				continue
			}
			rows = append(rows, BasisRow{Symbol: t.Underlying, Name: t.Name})
		}
	}

	var wg sync.WaitGroup
	sem := make(chan struct{}, 5)
	for i := range rows {
		r := &rows[i]
		if q, ok := quotes[r.Symbol]; ok {
			r.Token, r.Name = q.Symbol, q.Name
			r.TokenPrice, r.OraclePrice = q.TokenPrice, q.OraclePrice
			r.OracleAgeH = round2(float64(q.OracleAgeSeconds) / 3600)
			r.PoolPremiumBps = q.PoolPremiumBps
		}
		if p, ok := best[r.Symbol]; ok {
			r.Perp, r.PerpMark, r.FundingAPR = p.Coin, p.MarkPx, p.FundingAPR
			r.PerpVolumeUSD, r.PerpOIUSD = math.Round(p.Volume24hUSD), math.Round(p.OIUSD)
		}
		if h.BS == nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if meta, _, err := h.BS.Equity(ctx, r.Symbol, "5d", "1d"); err == nil && meta.Price > 0 {
				r.Equity, r.EquityTime = meta.Price, meta.MarketTimeUTC
			}
		}()
	}
	wg.Wait()

	for i := range rows {
		finishBasis(&rows[i], now)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].PerpVolumeUSD > rows[j].PerpVolumeUSD })
	return rows, nil
}

// finishBasis sets the session and the gaps. A price more than 2x away from
// another is a unit mismatch (an index point, a split), not a basis.
func finishBasis(r *BasisRow, now time.Time) {
	r.Session = "closed"
	if basestocks.USMarketOpen(now) {
		if t, err := time.Parse(time.RFC3339, r.EquityTime); err != nil || now.Sub(t) < 30*time.Minute {
			r.Session = "open"
		}
	}
	gap := func(a, b, scale float64) *float64 {
		if a <= 0 || b <= 0 || a/b > 2 || b/a > 2 {
			return nil
		}
		v := math.Round((a/b-1)*scale*100) / 100
		return &v
	}
	r.PerpVsEquity = gap(r.PerpMark, r.Equity, 100)
	r.TokenVsPerp = gap(r.TokenPrice, r.PerpMark, 1e4)
	r.TokenVsEquity = gap(r.TokenPrice, r.Equity, 100)
	switch {
	case r.Perp == "":
		r.Note = "no HIP-3 perp lists this ticker"
	case r.PerpMark > 0 && r.Equity > 0 && r.PerpVsEquity == nil:
		r.Note = "perp and equity prices are in different units"
	case r.Session == "closed" && r.PerpVsEquity != nil:
		r.Note = "market closed: the perp gap is the implied move at the open"
	}
}

// StockPerp is the busiest HIP-3 perp on a listed ticker ("NVDA" →
// xyz:NVDA), if any dex lists it.
func (h *Hub) StockPerp(ctx context.Context, ticker string) (*hyperliquid.Perp, bool) {
	ps, err := h.HL.Perps(ctx)
	if err != nil {
		return nil, false
	}
	for i := range ps {
		if ps[i].Dex != "" && strings.EqualFold(ps[i].Ticker, ticker) {
			return &ps[i], true
		}
	}
	return nil, false
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
