package opps

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
)

// A touch market is an intrabar barrier, so its sigma comes from ATR over the
// remaining days. Sixteen days of a calm 1%/day ATR is materially less sigma
// than sixteen days of 38.8% annualized close vol, and the touch probability
// falls with it.
func TestTouchATRLowerThanCloseVol(t *testing.T) {
	now := time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)
	end := now.Add(16 * 24 * time.Hour)
	q := "Will Bitcoin dip to $75,000 on November 20?"
	close, ok := BarrierProb(q, 80000, 0.388, 0, end, now)
	if !ok || close.VolSource != VolSourceClose || close.Kind != "touch_down" {
		t.Fatalf("close-vol touch: %+v ok=%v", close, ok)
	}
	atr, ok := BarrierProb(q, 80000, 0.388, 0.01, end, now)
	if !ok || atr.VolSource != VolSourceATR {
		t.Fatalf("ATR touch: %+v ok=%v", atr, ok)
	}
	if atr.P >= close.P*0.5 {
		t.Fatalf("16 days at 1%%/day ATR should be materially lower than 38.8%% close vol: atr %.4f close %.4f", atr.P, close.P)
	}
	if near(atr.Vol, 0.01*math.Sqrt(365)) == false {
		t.Fatalf("ATR sigma = %v, want %.6f", atr.Vol, 0.01*math.Sqrt(365))
	}
}

// The desk's own post-mortem numbers are 4.16%/day ATR against 38.8%
// annualized close vol. ATR is the LARGER daily move there, so it raises the
// touch probability and lowers P(NO): the NO the desk bought was expensive,
// not cheap. This pins the direction rather than hiding it in prose.
func TestDeskATRRaisesTouchProbability(t *testing.T) {
	now := time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)
	end := now.Add(16 * 24 * time.Hour)
	q := "Will Bitcoin dip to $75,000 on November 20?"
	close, _ := BarrierProb(q, 80000, 0.388, 0, end, now)
	atr, _ := BarrierProb(q, 80000, 0.388, 0.0416, end, now)
	if atr.P <= close.P {
		t.Fatalf("4.16%%/day ATR should touch more often than 38.8%% close vol: atr %.4f close %.4f", atr.P, close.P)
	}
	if 1-atr.P >= 1-close.P {
		t.Fatalf("the NO side must be cheaper (lower fair value) under ATR: atr NO %.4f close NO %.4f", 1-atr.P, 1-close.P)
	}
}

// A market that settles on the closing print keeps close-to-close vol even
// when ATR is available. The distinction is the point.
func TestSettlementMarketKeepsCloseVol(t *testing.T) {
	now := time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)
	end := now.Add(16 * 24 * time.Hour)
	q := "Will the price of Bitcoin be above $80,000 on November 20?"
	plain, ok := BarrierProb(q, 80000, 0.388, 0, end, now)
	if !ok || plain.Kind != "above" || plain.VolSource != VolSourceClose {
		t.Fatalf("settlement: %+v ok=%v", plain, ok)
	}
	withATR, ok := BarrierProb(q, 80000, 0.388, 0.0416, end, now)
	if !ok || withATR.VolSource != VolSourceClose || !near(withATR.P, plain.P) {
		t.Fatalf("settlement must ignore ATR: %+v vs %+v", withATR, plain)
	}
}

// Missing ATR falls back to close vol, and says so rather than quietly
// pretending ATR was used.
func TestMissingATRFallsBackToCloseAndSaysSo(t *testing.T) {
	now := time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)
	end := now.Add(16 * 24 * time.Hour)
	q := "Will Bitcoin dip to $75,000 on November 20?"
	close, _ := BarrierProb(q, 80000, 0.388, 0, end, now)
	atr, ok := BarrierProb(q, 80000, 0.388, 0.0416, end, now)
	fallback, ok := BarrierProb(q, 80000, 0.388, 0, end, now)
	if !ok || fallback.VolSource != VolSourceClose || !strings.Contains(fallback.VolNote, "ATR unavailable") {
		t.Fatalf("missing ATR must fall back and say so: %+v ok=%v", fallback, ok)
	}
	if !near(fallback.P, close.P) || atr.VolSource != VolSourceATR {
		t.Fatalf("fallback changed the close-vol price: %+v", fallback)
	}
}

func TestDetProbStaysTheCloseVolPath(t *testing.T) {
	now := time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)
	end := now.Add(16 * 24 * time.Hour)
	q := "Will Bitcoin dip to $75,000 on November 20?"
	p, kind, strike, ok := DetProb(q, 80000, 0.388, end, now)
	br, _ := BarrierProb(q, 80000, 0.388, 0, end, now)
	if !ok || kind != br.Kind || strike != br.Strike || !near(p, br.P) {
		t.Fatalf("DetProb = %v %s %v; BarrierProb = %+v", p, kind, strike, br)
	}
}

func TestDailyBarsFoldsHoursIntoDays(t *testing.T) {
	day := time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC).UnixMilli()
	cs := []hyperliquid.Candle{
		{T: day, High: 101, Low: 99, Close: 100},
		{T: day + int64(time.Hour/time.Millisecond), High: 104, Low: 98, Close: 103},
		{T: day + int64(24*time.Hour/time.Millisecond), High: 105, Low: 102, Close: 104},
	}
	hi, lo, cl, ok := dailyBars(cs)
	if !ok || len(cl) != 2 || hi[0] != 104 || lo[0] != 98 || cl[0] != 103 || hi[1] != 105 {
		t.Fatalf("daily bars = hi %v lo %v cl %v ok %v", hi, lo, cl, ok)
	}
}
