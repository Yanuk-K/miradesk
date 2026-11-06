package opps

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/markets"
)

func fptr(v float64) *float64 { return &v }

func TestBasis(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	good := basisRow("MSTR", 35.8, 12e6, 5e6)
	wide := basisRow("TSLA", 60, 20e6, 8e6)
	wide.TokenVsPerp = fptr(250)

	tests := []struct {
		name    string
		rows    []markets.BasisRow
		want    int
		net30   float64
		days    float64
		whyHas  string
		details map[string]float64
	}{
		{
			name: "positive funding above every threshold", rows: []markets.BasisRow{good}, want: 1,
			net30: 2.6524657534246576, days: 2.9567039106145253,
			details: map[string]float64{
				"funding_apr_pct": 35.8, "round_trip_pct": 0.29, "break_even_days": 2.96,
				"net_30d_pct": 2.65, "token_vs_perp_bps": 0, "oi_usd": 12e6, "volume_24h_usd": 5e6, "horizon_days": 30,
			},
		},
		{
			name: "funding below the 15 percent floor", rows: []markets.BasisRow{basisRow("MSTR", 12, 12e6, 5e6)}, want: 0,
		},
		{
			name: "open interest too thin to exit", rows: []markets.BasisRow{basisRow("MSTR", 60, 4.9e6, 5e6)}, want: 0,
		},
		{
			name: "volume too thin to trade", rows: []markets.BasisRow{basisRow("MSTR", 60, 12e6, 0.9e6)}, want: 0,
		},
		{
			name: "no perp to hedge with", rows: []markets.BasisRow{{Symbol: "MSTR", FundingAPR: 80, PerpOIUSD: 20e6, PerpVolumeUSD: 9e6}}, want: 0,
		},
		{
			name: "negative funding needs a short stock leg", rows: []markets.BasisRow{basisRow("MSTR", -40, 20e6, 9e6)}, want: 0,
		},
		{
			// INTC and CRCL came back with no pool quote on the live board:
			// the perp trades, but there is no token to buy, so no hedge.
			name: "token leg has no price", rows: []markets.BasisRow{{Symbol: "INTC", Token: "INTCc", Perp: "xyz:INTC", FundingAPR: 40, PerpOIUSD: 20e6, PerpVolumeUSD: 9e6}}, want: 0,
		},
		{
			name: "wide token-vs-perp basis still emits but flags the entry",
			rows: []markets.BasisRow{wide}, want: 1,
			net30: 2.141506849315069, days: 16.9725,
			whyHas: "dislocated",
			details: map[string]float64{
				"funding_apr_pct": 60, "round_trip_pct": 2.79, "break_even_days": 16.97,
				"net_30d_pct": 2.14, "token_vs_perp_bps": 250, "oi_usd": 20e6, "volume_24h_usd": 8e6, "horizon_days": 30,
			},
		},
		{
			name: "net over 30 days does not clear the round trip",
			rows: func() []markets.BasisRow {
				r := basisRow("MSTR", 15, 20e6, 9e6)
				r.TokenVsPerp = fptr(150) // 29 + 150 bps costs more than a month of 15% APR
				return []markets.BasisRow{r}
			}(), want: 0,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Basis(tc.rows, now)
			if len(got) != tc.want {
				t.Fatalf("got %d opportunities, want %d: %+v", len(got), tc.want, got)
			}
			if tc.want == 0 {
				return
			}
			o := got[0]
			if o.Kind != KindBasis || o.Status != StatusNew || o.Venue != "BASE+HYPERLIQUID" {
				t.Errorf("kind/status/venue = %q/%q/%q", o.Kind, o.Status, o.Venue)
			}
			if o.ID != "basis:"+tc.rows[0].Symbol || o.Coin != tc.rows[0].Perp {
				t.Errorf("id/coin = %q/%q", o.ID, o.Coin)
			}
			if math.Abs(o.ReturnPct-tc.net30) > 1e-9 {
				t.Errorf("ReturnPct = %.12f, want %.12f", o.ReturnPct, tc.net30)
			}
			if math.Abs(o.DaysLeft-tc.days) > 1e-9 {
				t.Errorf("DaysLeft = %.12f, want %.12f", o.DaysLeft, tc.days)
			}
			if math.Abs(o.Edge-tc.net30/100) > 1e-12 {
				t.Errorf("Edge = %.12f, want %.12f", o.Edge, tc.net30/100)
			}
			if o.Liquidity != tc.rows[0].PerpOIUSD {
				t.Errorf("Liquidity = %.0f, want %.0f", o.Liquidity, tc.rows[0].PerpOIUSD)
			}
			if !strings.Contains(o.Title, tc.rows[0].Symbol) || !strings.Contains(o.Title, tc.rows[0].Perp) {
				t.Errorf("Title does not name both legs: %q", o.Title)
			}
			if tc.whyHas != "" && !strings.Contains(o.Why, tc.whyHas) {
				t.Errorf("Why does not mention %q: %q", tc.whyHas, o.Why)
			}
			if o.Action == "" {
				t.Error("Action is empty")
			}
			if len(o.Details) != 10 {
				t.Errorf("Details has %d keys, want 10: %v", len(o.Details), o.Details)
			}
			for k, want := range tc.details {
				got, ok := o.Details[k].(float64)
				if !ok || math.Abs(got-want) > 1e-9 {
					t.Errorf("Details[%q] = %v, want %v", k, o.Details[k], want)
				}
			}
			if o.Score < 0 || o.Score > 100 {
				t.Errorf("Score = %.1f, outside 0-100", o.Score)
			}
		})
	}
}

// basisRow builds a row with the fields a carry needs, without a network.
func basisRow(symbol string, apr, oi, vol float64) markets.BasisRow {
	// A real row carries a priced token: the carry buys it, so a row without
	// a quote is not tradeable and Basis drops it.
	return markets.BasisRow{
		Symbol: symbol, Token: symbol + "c", TokenPrice: 245.50,
		Perp: "xyz:" + symbol, FundingAPR: apr, PerpOIUSD: oi, PerpVolumeUSD: vol,
	}
}

// TestBasisScoreScale pins the documented 0-100 curve: 10% net ~60 and
// 25% net ~90, strictly increasing in between.
func TestBasisScoreScale(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	// net30 = APR*30/365 - 0.29, so these APRs land on a 10% and 25% net.
	rows := []markets.BasisRow{
		basisRow("A", 20, 10e6, 5e6),
		basisRow("B", 125.1666667, 10e6, 5e6),
		basisRow("C", 307.4666667, 10e6, 5e6),
	}
	got := Basis(rows, now)
	if len(got) != 3 {
		t.Fatalf("got %d opportunities, want 3", len(got))
	}
	for i := 1; i < len(got); i++ {
		if got[i].Score <= got[i-1].Score {
			t.Errorf("score not increasing with net30: %.1f then %.1f", got[i-1].Score, got[i].Score)
		}
	}
	if got[1].Score < 55 || got[1].Score > 65 {
		t.Errorf("a 10%% net scores %.1f, want ~60", got[1].Score)
	}
	if got[2].Score < 85 || got[2].Score > 95 {
		t.Errorf("a 25%% net scores %.1f, want ~90", got[2].Score)
	}
}
