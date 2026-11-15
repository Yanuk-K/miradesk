package opps

import (
	"strings"
	"testing"

	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

func TestUnderlyingOfAssets(t *testing.T) {
	cases := []struct {
		text, venue, coin, symbol string
		want                      string
	}{
		{"Will Bitcoin dip to $60,000 in November?", "polymarket", "", "", "BTC"},
		{"Will Ethereum reach $2,300 November 2-8?", "polymarket", "", "", "ETH"},
		{"Will Solana hit $250 by December 31?", "polymarket", "", "", "SOL"},
		{"Will WTI Crude Oil hit (HIGH) $105 in November?", "polymarket", "", "", "WTI"},
		{"Will the S&P 500 close above 7,000 in 2026?", "polymarket", "", "", "SPX"},
		{"Will Apple be the largest company by market cap?", "polymarket", "", "", "AAPL"},
		{"Will Amazon be the largest company by market cap?", "polymarket", "", "", "AMZN"},
		{"Will NVIDIA be the largest company by market cap?", "polymarket", "", "", "NVDA"},
		{"", "hyperliquid", "BTC", "", "BTC"},
		{"", "hyperliquid", "", "xyz:MU", "MU"},
		{"", "hyperliquid", "", "kPEPE", "PEPE"},
		{"", "hyperliquid", "KAS", "", "KAS"},
		{"", "base_stocks", "", "TSLAc", "TSLA"},
		{"", "polymarket", "BTC", "", "BTC"},
	}
	for _, tc := range cases {
		got, note := UnderlyingOf(tc.text, nil, tc.venue, tc.coin, tc.symbol)
		if got != tc.want || (tc.want != "" && note != "") {
			t.Errorf("%q %s %s %s → %q (%s), want %q", tc.text, tc.venue, tc.coin, tc.symbol, got, note, tc.want)
		}
	}
}

func TestUnderlyingOfUnknownSaysSo(t *testing.T) {
	got, note := UnderlyingOf("Will the thing happen by Friday?", nil, "polymarket", "", "")
	if got != "" || !strings.Contains(note, "underlying could not be derived") {
		t.Fatalf("unknown = %q, %q", got, note)
	}
}

func TestOpportunityGetsUnderlyingFromCoinOrTitle(t *testing.T) {
	o := Opportunity{Title: "BTC dip ladder", Coin: "BTC"}
	o.ensureUnderlying()
	if o.Underlying != "BTC" || o.UnderlyingNote != "" {
		t.Fatalf("coin-derived underlying: %+v", o)
	}
	o = Opportunity{Title: "Will the S&P 500 close above 7,000?"}
	o.ensureUnderlying()
	if o.Underlying != "SPX" {
		t.Fatalf("title-derived underlying: %+v", o)
	}
	o = Opportunity{Title: "Which team wins?"}
	o.ensureUnderlying()
	if o.Underlying != "" || o.UnderlyingNote == "" {
		t.Fatalf("unknown must carry a note: %+v", o)
	}
}

// The crypto scanner sets the underlying directly, not only at save time.
func TestCryptoOpportunityCarriesUnderlying(t *testing.T) {
	tnow := now
	end := "2026-11-20T00:00:00Z"
	ev := polymarket.Event{ID: "btc", Title: "What price will Bitcoin hit in November?", Liquidity: 1e6, Markets: []polymarket.Market{
		mkt("b1", "Will Bitcoin dip to $70,000 on November 20?", "↓ 70,000", 0.20, 0.22, end)}}
	os := Crypto([]polymarket.Event{ev}, map[string]float64{"BTC": 80000}, map[string]float64{"BTC": 0.388}, 0.02, tnow, map[string]float64{"BTC": 0.01})
	if len(os) == 0 {
		t.Fatal("expected a crypto opportunity")
	}
	if os[0].Underlying != "BTC" || os[0].Details["vol_source"] != "atr" {
		t.Fatalf("crypto row: underlying %q details %v", os[0].Underlying, os[0].Details)
	}
}
