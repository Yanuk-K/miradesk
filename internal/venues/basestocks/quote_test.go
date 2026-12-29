package basestocks

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Yanuk-K/miradesk/internal/httpx"
)

// fakeBaseRPC answers the pool metadata calls and the Metaquoter calls for a
// $100 stock token into a USDC pool whose fee is 2.25 bps and whose one-side
// price impact is notional * 0.001 bps. It exercises the real ABI encoding and
// parsing in quote.go without touching the network.
type fakeBaseRPC struct {
	token0, token1    string
	tokenDec, usdcDec int
	revertSlot0       bool
	quotes            int
}

func (f *fakeBaseRPC) word(v uint64) string {
	h := hexUint64(v)
	return "0x" + strings.Repeat("0", 64-len(h)) + h
}

func hexUint64(v uint64) string {
	const digits = "0123456789abcdef"
	if v == 0 {
		return "0"
	}
	var b [16]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = digits[v%16]
		v /= 16
	}
	return string(b[i:])
}

func (f *fakeBaseRPC) addrWord(a string) string {
	return "0x" + encodeAddress(a)
}

func bigWord(v string) string {
	return "0x" + strings.Repeat("0", 64-len(v)) + v
}

func (f *fakeBaseRPC) answer(method string, params []json.RawMessage) (any, *rpcError) {
	if method == "eth_blockNumber" {
		return "0x1234", nil
	}
	if method != "eth_call" {
		return nil, &rpcError{Code: -32601, Message: "unsupported " + method}
	}
	var call struct {
		To   string `json:"to"`
		Data string `json:"data"`
	}
	_ = json.Unmarshal(params[0], &call)
	sel := strings.ToLower(call.Data[:10])
	to := strings.ToLower(call.To)
	pool := strings.ToLower("0xpool")
	_ = pool
	switch sel {
	case selToken0:
		return f.addrWord(f.token0), nil
	case selToken1:
		return f.addrWord(f.token1), nil
	case selFee:
		return f.word(225), nil // 225 pips = 2.25 bps
	case selTickSpacing:
		return f.word(10), nil
	case selLiquidity:
		return bigWord("45b74b9c"), nil
	case selSlot0:
		if f.revertSlot0 {
			return nil, &rpcError{Code: 3, Message: "execution reverted"}
		}
		// sqrtPriceX96 = 2^96 -> raw price token1/token0 = 1. With USDC 6
		// decimals and stock 8 decimals this is $100 per token in either order.
		return "0x" + strings.Repeat("0", 39) + "1" + strings.Repeat("0", 24+64*5), nil
	case selFactory:
		return f.addrWord(AeroCLFactory), nil
	case selDecimals:
		if strings.EqualFold(call.To, USDC) {
			return f.word(uint64(f.usdcDec)), nil
		}
		return f.word(uint64(f.tokenDec)), nil
	case quoteExactInputSingleV3Selector:
		if !strings.EqualFold(to, MetaquoterAddress) {
			return nil, &rpcError{Code: 3, Message: "wrong quoter"}
		}
		f.quotes++
		raw := strings.TrimPrefix(call.Data, "0x")
		amountHex := raw[8+128 : 8+192]
		var amount uint64
		for _, ch := range amountHex {
			amount = amount*16 + uint64(strings.IndexRune("0123456789abcdef", ch))
		}
		notional := float64(amount) / 1e6
		costBps := 2.25 + notional*0.001
		keep := 1 - costBps/1e4
		if keep <= 0 {
			return nil, &rpcError{Code: 3, Message: "price limit"}
		}
		out := uint64(math.Floor(float64(amount) * keep))
		return bigWord(hexUint64(out)), nil
	}
	return nil, &rpcError{Code: 3, Message: "unexpected call " + sel}
}

func (f *fakeBaseRPC) server(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		trimmed := strings.TrimSpace(string(body))
		if strings.HasPrefix(trimmed, "[") {
			var batch []struct {
				ID     int               `json:"id"`
				Method string            `json:"method"`
				Params []json.RawMessage `json:"params"`
			}
			_ = json.Unmarshal(body, &batch)
			out := make([]map[string]any, 0, len(batch))
			for _, req := range batch {
				res, rerr := f.answer(req.Method, req.Params)
				m := map[string]any{"jsonrpc": "2.0", "id": req.ID}
				if rerr != nil {
					m["error"] = rerr
				} else {
					m["result"] = res
				}
				out = append(out, m)
			}
			_ = json.NewEncoder(w).Encode(out)
			return
		}
		var req struct {
			ID     int               `json:"id"`
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		_ = json.Unmarshal(body, &req)
		res, rerr := f.answer(req.Method, req.Params)
		m := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		if rerr != nil {
			m["error"] = rerr
		} else {
			m["result"] = res
		}
		_ = json.NewEncoder(w).Encode(m)
	}))
}

func testQuoter(t *testing.T, f *fakeBaseRPC) *Quoter {
	t.Helper()
	srv := f.server(t)
	t.Cleanup(srv.Close)
	h := httpx.New()
	return NewQuoter(h, srv.URL)
}

func TestQuoteRoundTripUSDCFirstAndDepth(t *testing.T) {
	f := &fakeBaseRPC{token0: USDC, token1: "0xb20000000000000000000078ee7ce2fE4908108C", tokenDec: 8, usdcDec: 6}
	q := testQuoter(t, f)
	tok := Token{Symbol: "NVDAc", Address: "0xb20000000000000000000078ee7ce2fE4908108C", Pool: "0xF668e21993f0ACd7ab00BB1cFbAeD0df28A3C8EC"}
	// Use a $1000 notional so the mock depth (cap 100 bps at $47,750) is far above.
	got, err := q.Quote(context.Background(), tok, QuoteOptions{NotionalUSD: 1000, DepthCapBps: 100, DepthMaxUSD: 100000, DepthSteps: 14})
	if err != nil {
		t.Fatal(err)
	}
	if got.PoolType != PoolTypeSlipstream || got.PoolFeeBps != 2.25 || got.MidPriceUSD != 100 {
		t.Fatalf("meta = %+v", got)
	}
	// One side cost = 2.25 + 1000*0.001 = 3.25 bps; round trip ~6.5 bps.
	if math.Abs(got.RoundTripBps-6.5) > 0.05 {
		t.Fatalf("round trip bps = %v, want ~6.5", got.RoundTripBps)
	}
	if math.Abs(got.EntryImpactBps-1.0) > 0.05 || math.Abs(got.ExitImpactBps-1.0) > 0.05 {
		t.Fatalf("impacts = %v / %v, want ~1.0 each", got.EntryImpactBps, got.ExitImpactBps)
	}
	// Roundtrip cost = 2*2.25 fee + 2*1 impact = 6.5 bps.
	if got.DepthUSD == nil {
		t.Fatal("depth was not measured")
	}
	// cap 100 = 4.5 + 0.002 * N -> N ~ 47,750.
	if *got.DepthUSD < 46000 || *got.DepthUSD > 49000 {
		t.Fatalf("depth = %v, want ~47,750", *got.DepthUSD)
	}
	if got.DepthCapped {
		t.Fatal("depth should not be capped at max 100000")
	}
	if got.Block != 0x1234 || !strings.Contains(got.Source, "Metaquoter") {
		t.Fatalf("audit fields = block %d source %q", got.Block, got.Source)
	}
}

func TestQuoteTokenOrderReversedAndDepthCap(t *testing.T) {
	f := &fakeBaseRPC{token0: "0xb20000000000000000000078ee7ce2fE4908108C", token1: USDC, tokenDec: 8, usdcDec: 6}
	q := testQuoter(t, f)
	tok := Token{Symbol: "NVDAc", Address: "0xb20000000000000000000078ee7ce2fE4908108C", Pool: "0xF668e21993f0ACd7ab00BB1cFbAeD0df28A3C8EC"}
	// Max depth 1,000 passes the 100 bps cap (cost 4.5 + 2*1 = 6.5 bps): capped.
	got, err := q.Quote(context.Background(), tok, QuoteOptions{NotionalUSD: 500, DepthCapBps: 100, DepthMaxUSD: 1000, DepthSteps: 6})
	if err != nil {
		t.Fatal(err)
	}
	if got.MidPriceUSD != 100 || got.DepthUSD == nil || *got.DepthUSD != 1000 || !got.DepthCapped {
		t.Fatalf("reversed pool quote = %+v", got)
	}
}

func TestQuoteRefusesClassicPool(t *testing.T) {
	f := &fakeBaseRPC{token0: USDC, token1: "0xb20000000000000000000078ee7ce2fE4908108C", tokenDec: 8, usdcDec: 6, revertSlot0: true}
	q := testQuoter(t, f)
	tok := Token{Symbol: "NVDAc", Address: "0xb20000000000000000000078ee7ce2fE4908108C", Pool: "0x853F5f1B92b16714Fe6CDA67CAad0856B83C7ab9"}
	_, err := q.Quote(context.Background(), tok, QuoteOptions{NotionalUSD: 500, SkipDepth: true})
	if err == nil || !strings.Contains(err.Error(), "Slipstream") {
		t.Fatalf("classic pool should be refused, got %v", err)
	}
}

func TestQuotesOverridesCatalogPoolWithLiveAPI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"stocks":[{"symbol":"NVDAc","priceUsd":140,"oraclePriceUsd":139,"oracleAgeSeconds":60,"poolPremiumBps":3,"conditionPriceSource":"chainlink","poolAddress":"0xNewPool","tickSpacing":10,"liquidity":"12345"}]}`))
	}))
	t.Cleanup(srv.Close)
	h := httpx.New()
	c := New(h, srv.URL)
	qs, err := c.Quotes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range qs {
		if q.Symbol == "NVDAc" {
			if q.Pool != "0xNewPool" || q.TickSpacing != 10 || q.Liquidity != "12345" {
				t.Fatalf("live pool fields not applied: %+v", q)
			}
			return
		}
	}
	t.Fatal("NVDAc not in catalog quotes")
}
