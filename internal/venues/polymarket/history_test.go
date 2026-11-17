package polymarket

import "testing"

func TestHistoryWindowDropsOutOfRangeCurrentPoint(t *testing.T) {
	// The CLOB appends the current price even when it is beyond endTs. If it
	// survived, HistoryRange's watermark logic would drop every real point in
	// the following chunks.
	got := historyWindow([]PricePoint{
		{T: 100, P: 0.1}, {T: 200, P: 0.2}, {T: 300, P: 0.3}, {T: 999, P: 0.4},
	}, 100, 300)
	if len(got) != 3 || got[2].T != 300 {
		t.Fatalf("historyWindow = %+v", got)
	}
}
