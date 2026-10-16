package hyperliquid

import (
	"encoding/json"
	"testing"
)

func TestSupportedDexes(t *testing.T) {
	// Shapes from perpDexs / allPerpMetas on 2026-10-15: index 0 is the main
	// dex (null entry); flx is margined in another token; abcd lists nothing.
	var entries []*dexEntry
	_ = json.Unmarshal([]byte(`[null,{"name":"xyz","fullName":"XYZ"},{"name":"flx","fullName":"Felix"},{"name":"abcd","fullName":""},{"name":"io","fullName":""}]`), &entries)
	var metas []dexMeta
	_ = json.Unmarshal([]byte(`[{"universe":[{},{}],"collateralToken":0},{"universe":[{},{"isDelisted":true}],"collateralToken":0},
		{"universe":[{}],"collateralToken":360},{"universe":[{"isDelisted":true}],"collateralToken":0},{"universe":[{}]}]`), &metas)
	got := supportedDexes(entries, metas)
	want := []Dex{{"", "Hyperliquid", 0, 2}, {"xyz", "XYZ", 1, 1}, {"io", "io", 4, 1}}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("dex %d: got %+v want %+v", i, got[i], want[i])
		}
	}
}

func TestTakerFeeBps(t *testing.T) {
	for _, c := range []struct {
		dex    string
		scale  float64
		growth bool
		want   float64
	}{
		{"", 0, false, 4.5},
		{"xyz", 1, false, 9},       // scale × 2
		{"xyz", 1, true, 0.9},      // growth mode cuts 90%
		{"para", 0.5, false, 6.75}, // scale + 1 below 1
		{"io", 3, false, 27},
	} {
		if got := TakerFeeBps(c.dex, c.scale, c.growth); got != c.want {
			t.Errorf("TakerFeeBps(%q, %v, %v) = %v, want %v", c.dex, c.scale, c.growth, got, c.want)
		}
	}
}

func TestBuildPerps(t *testing.T) {
	var uni []universeEntry
	_ = json.Unmarshal([]byte(`[{"szDecimals":3,"name":"xyz:NVDA","maxLeverage":20,"growthMode":"enabled","deployerFeeScale":"1.0"},
		{"szDecimals":4,"name":"xyz:GOLD","maxLeverage":25,"deployerFeeScale":"1.0","marginMode":"strictIsolated"},
		{"name":"xyz:OLD","isDelisted":true}]`), &uni)
	var ctxs []assetCtx
	_ = json.Unmarshal([]byte(`[{"funding":"0.00001","openInterest":"100","prevDayPx":"200","dayNtlVlm":"5000000","markPx":"210","midPx":"210.1","oraclePx":"209"},
		{"funding":"-0.00002","openInterest":"10","prevDayPx":"4000","dayNtlVlm":"100","markPx":"4000","midPx":"4000","oraclePx":"4000"},{}]`), &ctxs)
	ps := buildPerps(Dex{Name: "xyz", FullName: "XYZ", Index: 1}, uni, ctxs, map[string]string{"xyz:nvda": "stocks"})
	if len(ps) != 2 {
		t.Fatalf("got %d perps", len(ps))
	}
	n := ps[0]
	if n.Coin != "xyz:NVDA" || n.Ticker != "NVDA" || n.Dex != "xyz" || n.Category != "stocks" || n.AssetID != 110000 || n.TakerFeeBps != 0.9 {
		t.Fatalf("NVDA %+v", n)
	}
	if !n.Isolated() || n.Market() != "hl:xyz:NVDA" || n.Change24hPct != 5 || n.OIUSD != 21000 {
		t.Fatalf("NVDA derived %+v", n)
	}
	if g := ps[1]; !g.OnlyIsolated || g.AssetID != 110001 || g.TakerFeeBps != 9 || g.FeeScale() != 2 {
		t.Fatalf("GOLD %+v", g)
	}
	main := buildPerps(Dex{FullName: "Hyperliquid"}, []universeEntry{{Name: "BTC", MaxLeverage: 40}}, []assetCtx{{}}, nil)
	if main[0].Category != "crypto" || main[0].Isolated() || main[0].AssetID != 0 || main[0].FeeScale() != 1 {
		t.Fatalf("BTC %+v", main[0])
	}
}

func TestSplitCoin(t *testing.T) {
	for in, want := range map[string][2]string{"BTC": {"", "BTC"}, "hl:BTC": {"", "BTC"}, "xyz:NVDA": {"xyz", "NVDA"},
		"HL:XYZ:nvda": {"xyz", "nvda"}, "kPEPE": {"", "kPEPE"}} {
		if d, tk := SplitCoin(in); d != want[0] || tk != want[1] {
			t.Errorf("SplitCoin(%q) = %q, %q", in, d, tk)
		}
	}
}

func TestFilters(t *testing.T) {
	ps := []Perp{{Coin: "BTC", Category: "crypto"}, {Coin: "xyz:NVDA", Dex: "xyz", Category: "stocks"}, {Coin: "io:OAI", Dex: "io", Category: "preipo"}}
	if n := len(FilterDex(ps, "main")); n != 1 {
		t.Errorf("main: %d", n)
	}
	if n := len(FilterDex(ps, "hip3")); n != 2 {
		t.Errorf("hip3: %d", n)
	}
	if n := len(FilterDex(ps, "XYZ")); n != 1 {
		t.Errorf("xyz: %d", n)
	}
	if n := len(FilterDex(ps, "all")); n != 3 {
		t.Errorf("all: %d", n)
	}
	if n := len(FilterCategory(ps, "Stock")); n != 1 {
		t.Errorf("stocks: %d", n)
	}
}
