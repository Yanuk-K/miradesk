package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/carry"
	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/strategy"
	"github.com/Yanuk-K/miradesk/internal/venues/basestocks"
	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

func carryFP(v float64) *float64 { return &v }

// fakeCarryHub serves the Hyperliquid /info calls and Miramarket base-stocks
// quote the carry resolver and preflight need, without touching the network.
func fakeCarryHub(t *testing.T) *markets.Hub {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/api/base-stocks") {
			_, _ = w.Write([]byte(`{"stocks":[{"symbol":"NVDAc","name":"NVIDIA Corporation","address":"0xb20000000000000000000078ee7ce2fE4908108C","poolAddress":"0xF668e21993f0ACd7ab00BB1cFbAeD0df28A3C8EC","tickSpacing":10,"liquidity":"12345","priceUsd":140,"oraclePriceUsd":140.1,"oracleAgeSeconds":60,"poolPremiumBps":5,"conditionPriceSource":"chainlink"}]}`))
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/info") {
			http.NotFound(w, r)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req["type"] {
		case "perpDexs":
			_, _ = w.Write([]byte(`[null,{"name":"xyz","fullName":"XYZ"}]`))
		case "allPerpMetas":
			_, _ = w.Write([]byte(`[{"universe":[]},{"universe":[{"name":"xyz:NVDA","szDecimals":3,"maxLeverage":10,"growthMode":"enabled","deployerFeeScale":"1.0","onlyIsolated":true}],"collateralToken":0}]`))
		case "perpCategories":
			_, _ = w.Write([]byte(`[["xyz:NVDA","stock"]]`))
		case "metaAndAssetCtxs":
			if req["dex"] == "xyz" {
				_, _ = w.Write([]byte(`[{"universe":[{"szDecimals":3,"name":"xyz:NVDA","maxLeverage":10,"marginMode":"strictIsolated","growthMode":"enabled","deployerFeeScale":"1.0"}]},[{"funding":"0.00000625","openInterest":"1000000","prevDayPx":"139","dayNtlVlm":"50000000","premium":"0.0004","oraclePx":"139.8","markPx":"139.8","midPx":"139.8"}]]`))
			} else {
				_, _ = w.Write([]byte(`[{"universe":[]},[]]`))
			}
		case "perpsAtOpenInterestCap":
			_, _ = w.Write([]byte(`[]`))
		case "l2Book":
			_, _ = w.Write([]byte(`{"levels":[[{"px":"139.79","sz":"500","n":3}],[{"px":"139.81","sz":"500","n":3}]]}`))
		default:
			http.Error(w, "unexpected info type", 400)
		}
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	h := httpx.New()
	h.HTTP().Transport = testRedirect{u}
	return &markets.Hub{PM: polymarket.New(h), HL: hyperliquid.New(h), BS: basestocks.New(h, srv.URL)}
}

func carryCandidateFixture() carry.SnapshotRow {
	return carry.SnapshotRow{
		TS: 1798585200, TakenAt: 1798585205, Symbol: "NVDA", Token: "NVDAc", Session: "closed",
		TokenPrice: carryFP(140), PerpCoin: "xyz:NVDA", PerpMark: carryFP(139.8),
		TokenVsPerpBps: carryFP(20), PerpTakerBps: carryFP(0.9), PerpSpreadBps: carryFP(1.4),
		PerpBidDepthUSD: carryFP(500000), PerpAskDepthUSD: carryFP(500000),
		FundMeanAPR: carryFP(8.0), FundMean7dAPR: carryFP(7.0), FundPctPos: carryFP(0.9),
		TokenPool: "0xF668e21993f0ACd7ab00BB1cFbAeD0df28A3C8EC", TokenPoolType: "aerodrome_slipstream_cl",
		TokenRoundTripBps: carryFP(4.6), TokenDepthUSD: carryFP(200000), TokenDepthCapBps: carryFP(100),
	}
}

func TestCarryStrategyIsHedgedPairAndPostsOnlyThroughDemoGates(t *testing.T) {
	hub := fakeCarryHub(t)
	scan := carry.ScanSnapshot([]carry.SnapshotRow{carryCandidateFixture()}, carry.DefaultRules(), 500)
	if len(scan.Eligible) != 1 {
		t.Fatalf("fixture not eligible: %+v", scan)
	}
	comp, err := carry.CompileCandidate(t.Context(), scan.Eligible[0], carry.CompileOptions{Now: time.Now(), LegNotionalUSD: 500}, hub)
	if err != nil {
		t.Fatal(err)
	}
	if comp.Shape.Class != strategy.ShapeHedgedPair || !comp.Shape.Hedged || !comp.Strategy.IsDemo {
		t.Fatalf("shape/demo = %+v demo=%v", comp.Shape, comp.Strategy.IsDemo)
	}
	raw, _ := json.Marshal(comp.Strategy)
	if !strings.Contains(string(raw), `"is_demo":true`) {
		t.Fatalf("carry strategy JSON is not marked demo: %s", raw)
	}
	a, f := newBasketAgent(t, hub)
	gate := a.CheckPostGates(t.Context(), comp.Strategy, comp.Labels, comp.Strategy.StrategyID, true)
	if !gate.Allowed {
		t.Fatalf("carry 2-leg strategy must pass demo gates: gate=%s reason=%s checks=%+v", gate.Gate, gate.Reason, gate.Preflight)
	}
	// The shape is genuinely hedged_pair (not a single-leg bracket).
	if sh := strategy.ClassifyStrategy(comp.Strategy); sh.Class != strategy.ShapeHedgedPair || !sh.Hedged || sh.Legs != 2 {
		t.Fatalf("reclassified shape = %+v", sh)
	}
	// A single-leg mutation must be refused before reaching the venue.
	bad := *comp.Strategy
	bad.IsDemo = true
	var kept []strategy.Node
	for _, n := range bad.Nodes {
		if n.Action != nil && n.Action.Target.Venue == strategy.VenueHyperliquid {
			continue
		}
		kept = append(kept, n)
	}
	bad.Nodes = kept
	badRaw, _ := json.Marshal(bad)
	envBad, err := a.PostGated(t.Context(), badRaw, "bad-carry", nil, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if envBad["posted"] == true || f.posts.Load() != 0 {
		t.Fatalf("single-leg carry mutation reached the venue: env=%v posts=%d", envBad, f.posts.Load())
	}
	// The real 2-leg carry posts as a demo/paper run through the self-host path.
	env, err := a.PostGated(t.Context(), raw, comp.Strategy.StrategyID, comp.Labels, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if env["posted"] != true || env["demo"] != true || env["started"] != true {
		t.Fatalf("carry demo post envelope = %v", env)
	}
	if f.posts.Load() != 1 || f.starts.Load() != 1 {
		t.Fatalf("self-host posts=%d starts=%d, want 1/1", f.posts.Load(), f.starts.Load())
	}
	if comp.Validation.Valid == false {
		t.Fatalf("compiled validation errors = %v", comp.Validation.Errors)
	}
}

func TestCarryGateRefusesDirectionalBracketShape(t *testing.T) {
	hub := fakeCarryHub(t)
	a, f := newBasketAgent(t, hub)
	// A raw 2-leg cross-venue spec is enough; removing the stock hedge by
	// making it a single-leg hyperliquid bracket must be refused by shape.
	raw := []byte(`{"version":"1","strategy_id":"s","initial_principal_usd":100,"is_demo":true,"root_node_id":"buy","nodes":[
{"node_id":"buy","type":"ACTION","level":0,"action":{"action_type":"BUY_MARKET_OUTCOME","allocation_pct":100,"target":{"venue":"HYPERLIQUID","leverage":1,"market":{"market_id":"hl:xyz:NVDA","outcome_token":"SHORT","token_id":"hl:xyz:NVDA","current_price":139.8}}}},
{"node_id":"tp","type":"CONDITION","level":1,"condition":{"watch":{"venue":"HYPERLIQUID","market_id":"hl:xyz:NVDA","outcome_token":"SHORT","token_id":"hl:xyz:NVDA"},"signal":"ROI_PCT","trigger":"CROSS_ABOVE","threshold":20}},
{"node_id":"exit","type":"ACTION","level":1,"action":{"action_type":"MOVE_TO_WALLET","allocation_pct":100,"target":{}}}],
"edges":[{"edge_id":"e1","from_node_id":"buy","to_node_id":"tp"}],
"decision_groups":[{"group_id":"g1","condition_node_id":"tp","action_node_ids":["exit"],"level":1,"mode":"SINGLE"}]}`)
	env, err := a.PostGated(t.Context(), raw, "single-perp", nil, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if env["posted"] == true || f.posts.Load() != 0 || !strings.Contains(strings.ToLower(env["reason"].(string)), "shape") {
		t.Fatalf("single-leg bracket not refused by shape gate: env=%v posts=%d", env, f.posts.Load())
	}
}
