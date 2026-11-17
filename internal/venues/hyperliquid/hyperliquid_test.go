package hyperliquid

import (
	"encoding/json"
	"testing"
)

func TestRawCandleUsesLowercaseOpenTime(t *testing.T) {
	// Hyperliquid's candleSnapshot carries both t (open) and T (close). Go's
	// JSON matching prefers the exact field name T over a lower-case tag, so
	// a naive `T int64 \`json:"t"\`` silently reads the close time. This test
	// locks the open-time semantics Candle.T promises.
	var raw []rawCandle
	if err := json.Unmarshal([]byte(`[{"t":1792299600000,"T":1792303199999,"o":"81757.0","h":"81839.0","l":"81632.0","c":"81697.0","v":"333.9","n":5050}]`), &raw); err != nil {
		t.Fatal(err)
	}
	c := raw[0].candle()
	if c.T != 1792299600000 {
		t.Fatalf("Candle.T = %d, want the lower-case t open time", c.T)
	}
	if c.CloseT != 1792303199999 {
		t.Fatalf("Candle.CloseT = %d, want upper-case T close time", c.CloseT)
	}
	if c.Close != 81697 {
		t.Fatalf("Candle.Close = %v", c.Close)
	}
}
