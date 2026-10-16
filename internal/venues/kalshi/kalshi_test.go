package kalshi

import (
	"encoding/json"
	"testing"
)

func TestMarketFromEvent(t *testing.T) {
	var e rawEvent
	raw := `{"event_ticker":"KXFED-26DEC","series_ticker":"KXFED","title":"Fed decision in December","category":"Economics","mutually_exclusive":true,
	 "markets":[{"ticker":"KXFED-26DEC-C25","event_ticker":"KXFED-26DEC","title":"Cut 25bps?","yes_sub_title":"Cut 25bps","yes_bid_dollars":"0.6100",
	 "yes_ask_dollars":"0.6300","last_price_dollars":"0.6200","volume_24h_fp":"1500.00","open_interest_fp":"40000","close_time":"2026-12-09T19:00:00Z",
	 "expected_expiration_time":"2026-12-09T20:00:00Z","status":"active","market_type":"binary"}]}`
	if err := json.Unmarshal([]byte(raw), &e); err != nil {
		t.Fatal(err)
	}
	m := e.Markets[0].market(&e)
	if m.YesBid != 0.61 || m.YesAsk != 0.63 || m.Mid() != 0.62 || m.SeriesTicker != "KXFED" || !m.Exclusive {
		t.Fatalf("market = %+v", m)
	}
	if m.Resolves().Format("2006-01-02T15") != "2026-12-09T20" {
		t.Fatalf("resolves = %v", m.Resolves())
	}
	if m.URL() != "https://kalshi.com/markets/kxfed" {
		t.Fatalf("url = %s", m.URL())
	}
}
