package markets

import (
	"testing"
	"time"
)

func TestFinishBasis(t *testing.T) {
	sat := time.Date(2026, 10, 17, 15, 0, 0, 0, time.UTC)
	r := BasisRow{Symbol: "NVDA", Perp: "xyz:NVDA", PerpMark: 220, Equity: 200, TokenPrice: 221, EquityTime: "2026-10-16T20:00:00Z"}
	finishBasis(&r, sat)
	if r.Session != "closed" || r.PerpVsEquity == nil || *r.PerpVsEquity != 10 || r.TokenVsPerp == nil || *r.TokenVsPerp != 45.45 {
		t.Fatalf("closed row %+v", r)
	}
	if r.Note == "" {
		t.Fatal("closed market should explain the gap")
	}

	// Tuesday 15:00 UTC = 11:00 New York, with a fresh quote.
	tue := time.Date(2026, 10, 20, 15, 0, 0, 0, time.UTC)
	o := BasisRow{Symbol: "AAPL", Perp: "xyz:AAPL", PerpMark: 30000, Equity: 300, EquityTime: "2026-10-20T14:55:00Z"}
	finishBasis(&o, tue)
	if o.Session != "open" || o.PerpVsEquity != nil || o.Note == "" {
		t.Fatalf("unit mismatch row %+v", o)
	}
	// A stale quote inside session hours means a holiday: closed.
	h := BasisRow{Symbol: "AAPL", Equity: 300, EquityTime: "2026-10-16T20:00:00Z"}
	finishBasis(&h, tue)
	if h.Session != "closed" {
		t.Fatalf("stale quote row %+v", h)
	}
}
