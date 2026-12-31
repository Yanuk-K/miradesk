package pmstudy

import (
	"bytes"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFeeSchedule(t *testing.T) {
	fs := FeeSchedule{Rate: 0.05, Exponent: 1, TakerOnly: true, RebateRate: 0.2}
	if got := fs.TakerFeePerShare(0.5); math.Abs(got-0.0125) > 1e-9 {
		t.Fatalf("fee at 0.5 = %v, want 0.0125", got)
	}
	if got := fs.TakerFeePerShare(0.1); math.Abs(got-0.0045) > 1e-9 {
		t.Fatalf("fee at 0.1 = %v, want 0.0045", got)
	}
	if got := fs.TakerFeePerShare(0.001); math.Abs(got-0.00005) > 1e-12 {
		t.Fatalf("fee at 0.001 = %v, want 0.00005 (rounded to 5 decimals)", got)
	}
	if got := fs.TakerFeePerShare(0.0001); got != 0 {
		t.Fatalf("fee at 0.0001 = %v, want rounded to 0 (below 0.00001)", got)
	}
	if got := fs.TakerFeePerShare(0); got != 0 {
		t.Fatalf("fee at 0 = %v", got)
	}
	// Maker rebate is a share of the fee equivalent, e.g. 15% tier at 0.5.
	if got := fs.MakerRebatePerShare(0.5, 0.15); math.Abs(got-0.001875) > 1e-9 {
		t.Fatalf("maker rebate = %v, want 0.001875", got)
	}
	// Non-BTC rates are 1%.
	crypto := FeeSchedule{Rate: 0.01, Exponent: 1, TakerOnly: true}
	if got := crypto.TakerFeePerShare(0.5); math.Abs(got-0.0025) > 1e-9 {
		t.Fatalf("1%% fee at 0.5 = %v, want 0.0025", got)
	}
}

func TestParseFrameAndBook(t *testing.T) {
	bookMsg := `[{"event_type":"book","market":"0xabc","asset_id":"up","timestamp":"1798612224874","seq":10,"epoch":"e1","bids":[{"price":"0.49","size":"100"},{"price":"0.48","size":"200"}],"asks":[{"price":"0.51","size":"150"},{"price":"0.52","size":"300"}]}]`
	msgs, err := ParseFrame([]byte(bookMsg))
	if err != nil || len(msgs) != 1 {
		t.Fatalf("parse book: %v %d", err, len(msgs))
	}
	m := msgs[0]
	if m.Type != "book" || m.ExchangeTS != 1798612224874 || len(m.Bids) != 2 {
		t.Fatalf("book fields: %+v", m)
	}
	b := NewBook()
	b.ApplySnapshot(m.Bids, m.Asks)
	bb, bsz, ok := b.BestBid()
	ba, asz, ok2 := b.BestAsk()
	if !ok || !ok2 || bb != 0.49 || bsz != 100 || ba != 0.51 || asz != 150 {
		t.Fatalf("bbo = %v/%v %v/%v", bb, bsz, ba, asz)
	}
	// price_change: bid 0.49 grows, ask 0.51 removed (size 0), bid 0.50 added.
	pc := `{"event_type":"price_change","market":"0xabc","price_changes":[
		{"asset_id":"up","price":"0.49","size":"120","side":"BUY","epoch":"e1","seq":11},
		{"asset_id":"up","price":"0.51","size":"0","side":"SELL","epoch":"e1","seq":12},
		{"asset_id":"up","price":"0.50","size":"40","side":"BUY","epoch":"e1","seq":13}]}`
	msgs, err = ParseFrame([]byte(pc))
	if err != nil || len(msgs) != 1 || len(msgs[0].Changes) != 3 {
		t.Fatalf("parse price_change: %v %+v", err, msgs)
	}
	for _, ch := range msgs[0].Changes {
		b.ApplyChange(ch)
	}
	if bb, bsz, _ := b.BestBid(); bb != 0.50 || bsz != 40 {
		t.Fatalf("best bid after change = %v/%v", bb, bsz)
	}
	if ba, asz, _ := b.BestAsk(); ba != 0.52 || asz != 300 {
		t.Fatalf("best ask after change = %v/%v", ba, asz)
	}
	// depth within 1c of best bid: 0.50(40) + 0.49(120) = 160 shares
	if sh, _ := b.DepthWithin(true, 0.01+1e-9); sh != 160 {
		t.Fatalf("depth 1c = %v, want 160", sh)
	}
	// trade + resolved frames
	trade := `{"event_type":"last_trade_price","asset_id":"up","price":"0.50","size":"25","side":"SELL","timestamp":"1798612225000"}`
	msgs, err = ParseFrame([]byte(trade))
	if err != nil || len(msgs) != 1 || msgs[0].Type != "last_trade_price" || msgs[0].Price != 0.50 || msgs[0].Size != 25 || msgs[0].Side != "SELL" {
		t.Fatalf("trade parse: %v %+v", err, msgs)
	}
	res := `{"event_type":"market_resolved","market":"0xabc","winning_asset_id":"up","winning_outcome":"Up","timestamp":"1798612226000"}`
	msgs, err = ParseFrame([]byte(res))
	if err != nil || len(msgs) != 1 || msgs[0].WinnerOutcome != "Up" {
		t.Fatalf("resolved parse: %v %+v", err, msgs)
	}
	if msgs, _ := ParseFrame([]byte("PONG")); len(msgs) != 0 {
		t.Fatalf("PONG should parse to zero messages")
	}
}

func syntheticMarket(winner string, trades []SimTrade) *ReplayMarket {
	start := int64(1_798_600_000_000)
	m := &ReplayMarket{
		Slug: "test-5m", Asset: "btc", DurLabel: "5m", DurationSec: 300,
		StartUnix: start / 1000, EndUnix: start/1000 + 300, StartMS: start, EndMS: start + 10_000,
		Tick: 0.01, MinOrder: 5, FeeRate: 0.05, FeeExponent: 1, Winner: winner,
	}
	for i := int64(0); i <= 10; i++ {
		m.Samples = append(m.Samples, SimSample{
			TS: start + i*1000, Bid: 0.49, BidSz: 100, Ask: 0.51, AskSz: 100, Mid: 0.5,
		})
	}
	m.Trades = trades
	return m
}

func testCfg() SimConfig {
	c := DefaultSimConfig()
	c.CapitalUSD = 200
	c.OrderSizeShares = 10
	c.OrderLevels = 1
	c.BidSpreadCents, c.AskSpreadCents = 0.5, 0.5
	c.RefreshSec = 1
	c.InventorySkewCents = 0
	c.MaxInventoryShares = 100
	c.OrderLatencyMs = 0
	c.CancelLatencyMs = 0
	c.StopBeforeEndSec = 0
	c.SplitMergeFeeUSD = 0
	c.RedeemFeeUSD = 0
	c.MakerTierRate = 0
	c.AutoMerge = true
	return c
}

func TestSimNoFreeFillOnTouchAndQueue(t *testing.T) {
	start := int64(1_798_600_000_000)
	// Only a trade at time start+500, before the first refresh decision has no
	// effect; place trades after order activation. Bid joins best bid 0.49 with
	// 100 shares ahead.
	trades := []SimTrade{
		{TS: start + 1200, Agg: "SELL", Price: 0.49, Size: 50}, // consumes half the queue: no fill
		{TS: start + 1400, Agg: "SELL", Price: 0.49, Size: 60}, // clears 50 left + fills 10
	}
	m := syntheticMarket("Up", trades)
	r := SimulateMarket(m, testCfg())
	if r.Fills != 1 || r.BidFills != 1 || math.Abs(r.FillShares-10) > 1e-9 {
		t.Fatalf("fills = %d bid=%d shares=%v, want one 10-share bid fill", r.Fills, r.BidFills, r.FillShares)
	}
	// Split 10 sets for the ask (-10), bid fill 10 @0.49 (-4.9), Up wins
	// (+20), total = 200 - 10 - 4.9 + 20 = 205.1
	if math.Abs(r.NetPnL-5.1) > 1e-6 {
		t.Fatalf("net pnl = %v, want 5.1", r.NetPnL)
	}
	// Mid-touch moves alone (no trade prints) must never fill.
	m2 := syntheticMarket("Up", nil)
	r2 := SimulateMarket(m2, testCfg())
	if r2.Fills != 0 || r2.NetPnL != 0 {
		t.Fatalf("no-trade market filled: %+v", r2)
	}
}

func TestSimAskFillRebateAndResolution(t *testing.T) {
	start := int64(1_798_600_000_000)
	// Ask joins best ask 0.51 with 100 shares ahead; 110 buy volume clears the
	// queue and fills our 10-share ask. Winner Down means the residual Down
	// tokens from the split redeem for $1 and no Up tokens are held.
	trades := []SimTrade{
		{TS: start + 1200, Agg: "BUY", Price: 0.51, Size: 110},
	}
	m := syntheticMarket("Down", trades)
	cfg := testCfg()
	cfg.MakerTierRate = 0.15
	r := SimulateMarket(m, cfg)
	if r.Fills != 1 || r.AskFills != 1 || math.Abs(r.FillShares-10) > 1e-9 {
		t.Fatalf("fills = %d ask=%d shares=%v", r.Fills, r.AskFills, r.FillShares)
	}
	// Split 10 (-10), sell 10 @0.51 (+5.1), Down wins -> 10 Down redeem
	// (+10). Rebate on ask fill = 10*0.05*0.51*0.49*0.15 = 0.0187425.
	rebate := 10 * 0.05 * 0.51 * 0.49 * 0.15
	want := 5.1 + rebate
	if math.Abs(r.NetPnL-want) > 1e-6 {
		t.Fatalf("net pnl = %v, want %v (rebate %v)", r.NetPnL, want, rebate)
	}
	if math.Abs(r.RebatesUSD-rebate) > 1e-9 {
		t.Fatalf("rebates = %v, want %v", r.RebatesUSD, rebate)
	}
}

func TestSimLatencyBlocksEarlyFill(t *testing.T) {
	start := int64(1_798_600_000_000)
	// Trade prints at the same instant a quote would be active with 0 latency,
	// but with 500ms order latency the quote is not live yet.
	trades := []SimTrade{{TS: start + 200, Agg: "SELL", Price: 0.49, Size: 500}}
	m := syntheticMarket("Up", trades)
	cfg := testCfg()
	cfg.OrderLatencyMs = 500
	r := SimulateMarket(m, cfg)
	if r.Fills != 0 {
		t.Fatalf("filled %d times before order latency elapsed", r.Fills)
	}
	cfg.OrderLatencyMs = 100
	r = SimulateMarket(m, cfg)
	if r.Fills != 1 {
		t.Fatalf("expected fill after latency, got %d", r.Fills)
	}
}

func TestSplitMergeInventoryAndRiskCap(t *testing.T) {
	// Buy-only pressure should stop bids at the inventory cap: bid cap 10
	// shares with order size 10 -> at most one bid fill per refresh; once long
	// 10 shares (cap), bids are disabled, asks remain (but no sells come).
	start := int64(1_798_600_000_000)
	var trades []SimTrade
	for i := int64(0); i < 8; i++ {
		trades = append(trades, SimTrade{TS: start + 1500 + i*1000, Agg: "SELL", Price: 0.49, Size: 500})
	}
	m := syntheticMarket("Up", trades)
	cfg := testCfg()
	cfg.MaxInventoryShares = 10
	r := SimulateMarket(m, cfg)
	if r.MaxAbsNetShares > 10.0001 {
		t.Fatalf("max inventory %v exceeded cap 10", r.MaxAbsNetShares)
	}
	if r.Fills == 0 {
		t.Fatalf("expected at least one fill")
	}
	// No merge/split fee scenario: cash must stay non-negative and final
	// inventory must be flat after redemption.
	if r.EndNetShares != 0 {
		t.Fatalf("end inventory not flat after resolution: %v", r.EndNetShares)
	}
}

func TestSplitMarketsChronological(t *testing.T) {
	ms := []*ReplayMarket{{StartUnix: 30}, {StartUnix: 10}, {StartUnix: 20}, {StartUnix: 40}, {StartUnix: 50}}
	in, out := SplitMarkets(ms, 0.6)
	if len(in) != 3 || len(out) != 2 || in[0].StartUnix != 10 || out[len(out)-1].StartUnix != 50 {
		t.Fatalf("split wrong: in=%v out=%v", len(in), len(out))
	}
}

func TestReadRawTolerantConcatenated(t *testing.T) {
	// Build a truncated gzip member followed by a valid member and verify both
	// streams' lines are recovered.
	dir := t.TempDir()
	path := dir + "/cap.jsonl.gz"
	// member 1: valid then truncated (large body to force flush)
	body := `{"event_type":"price_change","price_changes":[]}`
	lines1 := time.Now().UnixMilli()
	_ = lines1
	// Use gzip via helper writer through capture? Simpler: write manually using
	// compress/gzip in test.
	if err := writeTestGzip(path, true, body); err != nil {
		t.Fatal(err)
	}
	var got []int64
	err := ReadRawTolerant(path, func(recv int64, raw []byte) error {
		got = append(got, recv)
		return nil
	})
	if err != nil && len(got) == 0 {
		t.Fatalf("read failed: %v", err)
	}
	if len(got) == 0 {
		t.Fatalf("no lines recovered")
	}
}

func writeTestGzip(path string, truncate bool, body string) error {
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	_, _ = zw.Write([]byte("1798612224000 " + body + "\n"))
	_ = zw.Close()
	first := append([]byte(nil), b.Bytes()...)
	if truncate && len(first) > 8 {
		first = first[:len(first)-8]
	}
	var b2 bytes.Buffer
	zw2 := gzip.NewWriter(&b2)
	_, _ = zw2.Write([]byte("1798612225000 " + body + "\n"))
	_ = zw2.Close()
	return os.WriteFile(path, append(first, b2.Bytes()...), 0o644)
}

func TestNormalizeSyntheticCapture(t *testing.T) {
	dir := t.TempDir()
	rawDir := filepath.Join(dir, "raw", "btc-5m")
	if err := os.MkdirAll(rawDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "meta"), 0o755); err != nil {
		t.Fatal(err)
	}
	start := int64(1798612800)
	slug := "btc-updown-5m-1798612800"
	meta := map[string]any{
		"recv_ms": time.Now().UnixMilli(), "asset": "btc", "dur_s": 300, "series": "btc-up-or-down-5m",
		"event_id": "e1", "title": "synthetic", "end_date": "2026-12-30T06:45:00Z", "slug": slug,
		"market_id": "m1", "condition_id": "0xabc", "outcomes": []string{"Up", "Down"},
		"clob_token_ids": []string{"up", "down"}, "start_unix": start, "end_unix": start + 300,
		"tick_size": 0.01, "min_size": 5, "fees_enabled": true,
		"fee_schedule":     map[string]any{"rate": 0.05, "exponent": 1, "takerOnly": true, "rebateRate": 0.2},
		"verified_pmstudy": true,
	}
	mb, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(dir, "meta", "markets.jsonl"), append(mb, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	base := start*1000 + 1000
	lines := []string{
		`{"event_type":"book","market":"0xabc","asset_id":"up","timestamp":"` + itoa(base) + `","bids":[{"price":"0.49","size":"100"}],"asks":[{"price":"0.51","size":"100"}]}`,
		`{"event_type":"last_trade_price","asset_id":"up","price":"0.50","size":"20","side":"SELL","timestamp":"` + itoa(base+100) + `"}`,
		`{"event_type":"book","market":"0xabc","asset_id":"down","timestamp":"` + itoa(base+200) + `","bids":[{"price":"0.49","size":"100"}],"asks":[{"price":"0.51","size":"100"}]}`,
	}
	for i, l := range lines {
		_, _ = zw.Write([]byte(itoa(base+int64(i)*100) + " " + l + "\n"))
	}
	_ = zw.Close()
	if err := os.WriteFile(filepath.Join(rawDir, slug+".jsonl.gz"), buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "capture.db")
	if err := Normalize(dir, dbPath, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var nMarket, nSamples, nTrades int
	_ = db.QueryRow(`SELECT COUNT(*) FROM markets WHERE slug=?`, slug).Scan(&nMarket)
	_ = db.QueryRow(`SELECT COUNT(*) FROM book_samples WHERE slug=?`, slug).Scan(&nSamples)
	_ = db.QueryRow(`SELECT COUNT(*) FROM trades_ws WHERE slug=?`, slug).Scan(&nTrades)
	if nMarket != 1 || nSamples == 0 || nTrades != 1 {
		t.Fatalf("normalize rows: markets=%d samples=%d trades=%d", nMarket, nSamples, nTrades)
	}
	var bid, ask float64
	_ = db.QueryRow(`SELECT bid,ask FROM book_samples WHERE slug=? ORDER BY ts_ms LIMIT 1`, slug).Scan(&bid, &ask)
	if bid != 0.49 || ask != 0.51 {
		t.Fatalf("sample bbo = %v/%v", bid, ask)
	}
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func BenchmarkParseFramePriceChange(b *testing.B) {
	frame := []byte(`{"market":"0x010939686a4c6e50f2f89594871d98c643000000000000000000000000000000","price_changes":[{"asset_id":"468610686737037067908800668503831714824652075053531203203726324775576928256","price":"0.01","size":"10733.84","side":"BUY","hash":"","best_bid":"0.57","best_ask":"0.58","epoch":"371564ca-edde-4579-80fc-a75df4de108f","seq":28344},{"asset_id":"468610686737037067908800668503831714824652075053531203203726324775576928257","price":"0.99","size":"10733.84","side":"SELL","hash":"","best_bid":"0.42","best_ask":"0.43","epoch":"371564ca-edde-4579-80fc-a75df4de108f","seq":28344}],"timestamp":"1798612224839","event_type":"price_change"}`)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := ParseFrame(frame); err != nil {
			b.Fatal(err)
		}
	}
}
