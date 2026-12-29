package carry

import (
	"context"
	"database/sql"
	"math"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func fp(v float64) *float64 { return &v }

func baseRow(symbol string) SnapshotRow {
	return SnapshotRow{
		TS: 1798585200, TakenAt: 1798585205, Symbol: symbol, Token: symbol + "c", Session: "closed",
		TokenPrice: fp(140), OraclePrice: fp(140.1), OracleAgeH: fp(5), PremiumBps: fp(4),
		PerpCoin: "xyz:" + symbol, PerpMark: fp(139.8), FundingAPR: fp(5.5), FundingHourly: fp(0.00000625),
		TokenVsPerpBps: fp(10), PerpVsClosePct: fp(-0.2),
		PerpBid: fp(139.79), PerpAsk: fp(139.81), PerpSpreadBps: fp(0.7),
		PerpBidDepthUSD: fp(1000000), PerpAskDepthUSD: fp(900000), PerpTakerBps: fp(0.9),
		FundMeanAPR: fp(8.0), FundMean7dAPR: fp(7.0), FundStdevAPR: fp(20), FundPctPos: fp(0.9), FundHours: func() *int64 { v := int64(721); return &v }(),
		TokenPool: "0xF668e21993f0ACd7ab00BB1cFbAeD0df28A3C8EC", TokenPoolType: "aerodrome_slipstream_cl",
		TokenPoolFeeBps: fp(2.25), TokenQuoteNotionalUSD: fp(500), TokenQuoteEntryUSD: fp(500),
		TokenQuoteTokensOut: fp(3.57), TokenQuoteExitUSD: fp(499.77), TokenQuoteMidPrice: fp(140),
		TokenQuoteEntryPrice: fp(140.03), TokenQuoteExitPrice: fp(139.97),
		TokenQuoteEntryImpact: fp(0.03), TokenQuoteExitImpact: fp(0.03), TokenQuoteImpactBps: fp(0.06),
		TokenRoundTripBps: fp(4.6), TokenRoundTripCostUSD: fp(0.23), TokenDepthUSD: fp(200000),
		TokenDepthCapBps: fp(100), TokenQuoteBlock: func() *int64 { v := int64(123); return &v }(),
		TokenQuoteSource: "base_rpc", TokenQuoteAt: func() *int64 { v := int64(1798585205); return &v }(),
	}
}

func TestLedgerV1MigrationAndBackwardCompatibility(t *testing.T) {
	path := filepath.Join(t.TempDir(), "carry_ledger.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE carry_snapshots (
		ts INTEGER NOT NULL, taken_at INTEGER NOT NULL, symbol TEXT NOT NULL, token TEXT, session TEXT,
		token_price REAL, oracle_price REAL, oracle_age_h REAL, premium_bps REAL, perp_coin TEXT,
		perp_mark REAL, funding_apr_pct REAL, funding_hourly_rate REAL, token_vs_perp_bps REAL,
		perp_vs_close_pct REAL, perp_bid REAL, perp_ask REAL, perp_spread_bps REAL,
		perp_bid_depth_usd REAL, perp_ask_depth_usd REAL, fund_mean_apr_pct REAL,
		fund_stdev_apr_pct REAL, fund_pct_pos REAL, fund_hours INTEGER, PRIMARY KEY (ts, symbol))`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO carry_snapshots (ts,taken_at,symbol,token,session,token_price,perp_coin,perp_mark,token_vs_perp_bps,fund_mean_apr_pct,fund_pct_pos)
		VALUES (100,101,'NVDA','NVDAc','closed',140,'xyz:NVDA',139.8,10,8.0,0.9)`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	l, err := OpenLedgerPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if n, err := l.Count(context.Background()); err != nil || n != 1 {
		t.Fatalf("count after migrate = %d, %v; want 1", n, err)
	}
	old, err := l.RowsAt(context.Background(), 100)
	if err != nil || len(old) != 1 {
		t.Fatalf("old rows = %d, %v", len(old), err)
	}
	if old[0].Symbol != "NVDA" || old[0].TokenRoundTripBps != nil || old[0].FundMeanAPR == nil || *old[0].FundMeanAPR != 8.0 {
		t.Fatalf("old row changed: %+v", old[0])
	}
	// A v1 row without a measured token quote must not get a 10 bps assumption.
	rep := BuildReport(old, ReportOptions{HoldDays: 30})
	if len(rep.RowsDetail) != 1 {
		t.Fatalf("report rows = %d", len(rep.RowsDetail))
	}
	if rep.RowsDetail[0].NetFundingOnlyAPR != nil || rep.RowsDetail[0].NetBasisConvergesAPR != nil {
		t.Fatalf("v1 row without token quote got a net number: %+v", rep.RowsDetail[0])
	}
	if !containsString(rep.RowsDetail[0].Missing, "token_round_trip_bps") {
		t.Fatalf("missing reasons = %v", rep.RowsDetail[0].Missing)
	}
	// Store a v2 row with a measured quote into the same migrated file.
	nr := baseRow("NVDA")
	nr.TS = 200
	if n, err := l.StoreSnapshot(context.Background(), []SnapshotRow{nr}); err != nil || n != 1 {
		t.Fatalf("store = %d, %v", n, err)
	}
	rows, err := l.LatestRows(context.Background())
	if err != nil || len(rows) != 1 || rows[0].TS != 200 || rows[0].TokenRoundTripBps == nil || *rows[0].TokenRoundTripBps != 4.6 {
		t.Fatalf("latest = %+v, %v", rows, err)
	}
}

func TestReportUsesMeasuredTokenCostAndNulls(t *testing.T) {
	rows := []SnapshotRow{baseRow("NVDA")}
	missing := baseRow("GOOGL")
	missing.TokenRoundTripBps = nil
	missing.TokenDepthUSD = nil
	missing.TokenQuoteError = "rpc timeout"
	rows = append(rows, missing)
	rep := BuildReport(rows, ReportOptions{HoldDays: 30, NotionalUSD: 500})
	if len(rep.RowsDetail) != 2 {
		t.Fatalf("rows = %d", len(rep.RowsDetail))
	}
	r := rep.RowsDetail[0]
	if r.RTCostBps == nil || math.Abs(*r.RTCostBps-7.1) > 1e-6 {
		t.Fatalf("round-trip cost = %v, want 7.1 (4.6 measured + 2*0.9 + 0.7 spread)", r.RTCostBps)
	}
	wantNetFund := 8.0 - (7.1/100)*(365.0/30.0)
	wantNetConv := wantNetFund - (10.0/100)*(365.0/30.0)
	if r.NetFundingOnlyAPR == nil || math.Abs(*r.NetFundingOnlyAPR-wantNetFund) > 1e-3 {
		t.Fatalf("netFund = %v, want %.4f", r.NetFundingOnlyAPR, wantNetFund)
	}
	if r.NetBasisConvergesAPR == nil || math.Abs(*r.NetBasisConvergesAPR-wantNetConv) > 1e-3 {
		t.Fatalf("netConv = %v, want %.4f", r.NetBasisConvergesAPR, wantNetConv)
	}
	// The old 10bps/side assumption would give a materially different number;
	// make sure it was not used.
	legacyNet := 8.0 - ((20+1.8+0.7)/100)*(365.0/30.0)
	if math.Abs(*r.NetFundingOnlyAPR-legacyNet) < 0.1 {
		t.Fatalf("report appears to still use the legacy 10bps/side token assumption")
	}
	if r.CapacityUSD == nil || *r.CapacityUSD != 200000 || r.CapacityLimitedBy != "token" {
		t.Fatalf("capacity = %v limited=%q", r.CapacityUSD, r.CapacityLimitedBy)
	}
	if r.DepthNotionalMultiple == nil || *r.DepthNotionalMultiple != 400 {
		t.Fatalf("depth multiple = %v", r.DepthNotionalMultiple)
	}
	m := rep.RowsDetail[1]
	if m.NetFundingOnlyAPR != nil || m.RTCostBps != nil {
		t.Fatalf("missing token quote must leave net/cost NULL: %+v", m)
	}
	if m.CapacityLimitedBy != "perp" || m.CapacityUSD == nil || *m.CapacityUSD != 900000 {
		t.Fatalf("missing-token capacity = %v %q", m.CapacityUSD, m.CapacityLimitedBy)
	}
	if !containsString(m.Missing, "token_round_trip_bps") || !containsString(m.Missing, "token_depth") {
		t.Fatalf("missing = %v", m.Missing)
	}
	if m.TokenQuoteError != "rpc timeout" {
		t.Fatalf("quote error not preserved: %q", m.TokenQuoteError)
	}
}

func TestStoreNullsStayNull(t *testing.T) {
	l, err := OpenLedgerPath(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	row := SnapshotRow{TS: 1, TakenAt: 2, Symbol: "MU", Token: "MUc", PerpCoin: "xyz:MU"}
	if _, err := l.StoreSnapshot(context.Background(), []SnapshotRow{row}); err != nil {
		t.Fatal(err)
	}
	rows, err := l.RowsAt(context.Background(), 1)
	if err != nil || len(rows) != 1 {
		t.Fatal(err)
	}
	got := rows[0]
	if got.TokenPrice != nil || got.FundMeanAPR != nil || got.TokenRoundTripBps != nil || got.TokenQuoteError != "" {
		t.Fatalf("unfilled fields should be NULL/empty: %+v", got)
	}
}

func containsString(xs []string, want string) bool {
	for _, x := range xs {
		if strings.Contains(x, want) {
			return true
		}
	}
	return false
}
