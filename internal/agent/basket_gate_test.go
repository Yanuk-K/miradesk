package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/llm"
	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/miramarket"
	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/strategy"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

type macroResolver struct{}

func (macroResolver) ResolveMarket(_ context.Context, venue, market, outcome string) (*strategy.ResolvedMarket, error) {
	id := market
	ok := id == "555"
	for i := 1; i <= 6; i++ {
		if id == fmt.Sprintf("100%d", i) {
			ok = true
		}
	}
	if !ok {
		return nil, fmt.Errorf("unknown market %s", market)
	}
	tok := "yes" + id
	if id == "555" {
		tok = "yes555"
	} else if strings.EqualFold(outcome, "NO") {
		tok = "n" + id
	} else {
		tok = "y" + id
	}
	price := 0.15
	label := "Will US CPI YoY be in rung " + id + "?"
	if id == "555" {
		price = 0.50
		label = "Will ETH close above $4,000 by January 15?"
	}
	return &strategy.ResolvedMarket{Venue: strategy.VenuePolymarket, MarketID: id, TokenID: tok,
		Outcome: strings.ToUpper(outcome), Label: label, Price: price}, nil
}

func basketRaw(t *testing.T, principal float64, legs []strategy.LegSpec) []byte {
	t.Helper()
	spec := strategy.Spec{Name: "edge-sum-to-one-yes-900001", PrincipalUSD: principal, Legs: legs}
	s, _, err := strategy.Compile(context.Background(), spec, macroResolver{})
	if err != nil {
		t.Fatal(err)
	}
	if rep := strategy.Validate(s); !rep.Valid {
		t.Fatalf("compiled invalid: %v", rep.Errors)
	}
	raw, _ := json.Marshal(s)
	return raw
}

// fakeMacroHub serves the six CPI rungs (and one non-touch ETH bracket) on
// Gamma + CLOB so postLegs/preflight/PostGated can run against fake self-host.
func fakeMacroHub(t *testing.T) *markets.Hub {
	t.Helper()
	end := time.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339)
	labels := []string{"≤2.7%", "2.8%", "2.9%", "3.0%", "3.1%", "≥3.2%"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/markets"):
			ids := r.URL.Query()["id"]
			toks := r.URL.Query()["clob_token_ids"]
			var responsive []string
			if len(ids) > 0 {
				responsive = ids
			} else if len(toks) > 0 {
				for _, tok := range toks {
					if strings.HasPrefix(tok, "y100") {
						responsive = append(responsive, "100"+tok[len("y100"):])
					} else if tok == "yes555" {
						responsive = append(responsive, "555")
					}
				}
			} else {
				responsive = []string{"1001", "1002", "1003", "1004", "1005", "1006", "555"}
			}
			writeMarket := func(id string) map[string]any {
				q, price := "Will US CPI YoY be in rung "+id+"?", "0.15"
				ytok, ntok := "y"+id, "n"+id
				group := ""
				if strings.HasPrefix(id, "100") {
					if i := int(id[3] - '1'); i >= 0 && i < len(labels) {
						group = labels[i]
					}
				}
				if id == "555" {
					q, price, ytok, ntok = "Will ETH close above $4,000 by January 15?", "0.50", "yes555", "no555"
				}
				return map[string]any{
					"id": id, "question": q, "conditionId": "0xcond" + id,
					"outcomes": `["Yes","No"]`, "outcomePrices": fmt.Sprintf(`[%q,"%.2f"]`, price, 1-parseFloat(price)),
					"clobTokenIds": fmt.Sprintf(`["%s","%s"]`, ytok, ntok),
					"endDate":      end, "active": true, "closed": false, "negRisk": true,
					"feesEnabled": true, "feeSchedule": map[string]any{"rate": 0.01, "exponent": 1, "takerOnly": true},
					"groupItemTitle": group,
					"events":         []map[string]any{{"id": "900001", "title": "US CPI YoY", "slug": "us-cpi", "negRisk": true, "closed": false}},
				}
			}
			arr := make([]map[string]any, 0, len(responsive))
			for _, id := range responsive {
				if id == "555" || (strings.HasPrefix(id, "100") && len(id) == 4) {
					arr = append(arr, writeMarket(id))
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(arr)
		case strings.HasSuffix(r.URL.Path, "/book"):
			tok := r.URL.Query().Get("token_id")
			ask, bid := "0.15", "0.14"
			if strings.HasPrefix(tok, "n") {
				ask, bid = "0.85", "0.84"
			} else if tok == "yes555" || tok == "no555" {
				ask, bid = "0.50", "0.49"
			}
			fmt.Fprintf(w, `{"bids":[{"price":%q,"size":"1000"}],"asks":[{"price":%q,"size":"1000"}]}`, bid, ask)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	h := httpx.New()
	h.HTTP().Transport = testRedirect{u}
	return &markets.Hub{PM: polymarket.New(h)}
}

func parseFloat(s string) float64 {
	var f float64
	_, _ = fmt.Sscanf(strings.TrimSpace(s), "%f", &f)
	return f
}

func newBasketAgent(t *testing.T, hub *markets.Hub) (*Agent, *fakeSelfHostService) {
	t.Helper()
	f := newFakeSelfHostService(t)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	a := New(Deps{LLM: llm.New("http://127.0.0.1:1", "k", "test", 0), Model: "m", Markets: hub,
		Research: research.NewHub(httpx.New()), Scorer: &research.Scorer{}, Store: st,
		Miramarket: miramarket.New(miramarket.Config{SelfHostURL: f.base, SelfHostToken: "tok", WorkDir: t.TempDir()})})
	return a, f
}

func TestPostGatedAllowsSixLegArbBasket(t *testing.T) {
	hub := fakeMacroHub(t)
	a, f := newBasketAgent(t, hub)
	legs := make([]strategy.LegSpec, 0, 6)
	for i := 1; i <= 6; i++ {
		legs = append(legs, strategy.LegSpec{Venue: "polymarket", Market: fmt.Sprintf("100%d", i), Outcome: "YES", HoldToResolution: true})
	}
	raw := basketRaw(t, 60, legs)
	env, err := a.PostGated(t.Context(), raw, "edge-sum-to-one-yes-900001", nil, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if env["ok"] != true || env["posted"] != true {
		t.Fatalf("6-leg arb basket must pass PostGated: %v", env)
	}
	if f.posts.Load() != 1 {
		t.Fatalf("POST /v1/strategies calls = %d, want 1", f.posts.Load())
	}
}

func TestPostGatedDemoRefusesSingleLegDirectionalBracket(t *testing.T) {
	hub := fakeMacroHub(t)
	a, f := newBasketAgent(t, hub)
	raw := basketRaw(t, 20, []strategy.LegSpec{{
		Venue: "polymarket", Market: "555", Outcome: "YES",
		TakeProfits: []strategy.ExitSpec{{Threshold: 0.75}},
	}})
	env, err := a.PostGated(t.Context(), raw, "eth-bracket", nil, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if env["ok"] != false || env["posted"] != false || env["gate"] != "preflight_failed" {
		t.Fatalf("demo single-leg bracket must be refused by preflight shape gate: %v", env)
	}
	if !strings.Contains(fmt.Sprint(env["reason"]), "shape") {
		t.Fatalf("refusal reason should mention the shape check: %v", env["reason"])
	}
	if f.posts.Load() != 0 {
		t.Fatalf("refused bracket reached POST /v1/strategies %d time(s)", f.posts.Load())
	}
}
