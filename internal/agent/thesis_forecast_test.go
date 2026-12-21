package agent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/llm"
	"github.com/Yanuk-K/miradesk/internal/protocol"
	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/thesis"
)

type offlineTransport struct{}

func (offlineTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("offline test transport")
}

func TestThesisPipelineSelectsTwoDistinctModels(t *testing.T) {
	a := New(Deps{Model: "deepseek-v4.1-flash", FastModel: "deepseek-v4.1-flash",
		ForecastModels: []string{"deepseek-v4.1-flash", "kimi-k3", "glm-5.3"}})
	run := &Run{Ctx: t.Context(), A: a, Out: &recorder{}, In: &Input{}, data: &dataSession{charts: map[string]protocol.Artifact{}}}
	c := &Call{Ctx: t.Context(), Run: run, Out: run.Out}
	p := a.thesisPipeline(c)
	if len(p.Models) != 2 || p.Models[0] != "deepseek-v4.1-flash" || p.Models[1] != "kimi-k3" {
		t.Fatalf("default selection = %v, want two distinct models (main + next distinct)", p.Models)
	}
	c.In.Model = "glm-5.3"
	p = a.thesisPipeline(c)
	if len(p.Models) != 2 || p.Models[0] != "glm-5.3" || p.Models[1] == p.Models[0] {
		t.Fatalf("model-override selection = %v, want the override and a distinct second model", p.Models)
	}
}

// fakeThesisLLM answers each prompt in the non-streaming JSON chat form that
// llm.Client accepts.
func fakeThesisLLM(t *testing.T, sample float64) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		sys := ""
		for _, m := range req.Messages {
			if m.Role == "system" {
				sys += m.Content
			}
		}
		var content string
		switch {
		case strings.Contains(sys, "You frame forecasting"):
			content = `{"resolution":{"criteria":"X happens","source":"official","deadline":"2026-12-31","edge_cases":[],"status_quo":"NO"},"reference_class":"class","base_rate":0.3,"base_rate_query":"","sub_questions":["Will it?"],"search_queries":[]}`
		case strings.Contains(sys, "calibrated superforecaster"):
			content = fmt.Sprintf(`{"probability":%g,"rationale":"r","key_factors":[]}`, sample)
		case strings.Contains(sys, "skeptical risk manager"):
			content = `{"risks":[],"kill_criteria":"","invalidations":[],"catalysts":[]}`
		default:
			content = `{}`
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": content}, "finish_reason": "stop"}},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestThesisForecastReforecastTracksSwingAndBlocksSizing(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	hub := touchMarketHub(t)
	srv := fakeThesisLLM(t, 0.60)
	lc := llm.New(srv.URL, "test-key", "test", 5*time.Second)
	rh := httpx.New()
	rh.HTTP().Transport = offlineTransport{}
	a := New(Deps{LLM: lc, Model: "model-a", FastModel: "model-a", ForecastModels: []string{"model-a", "model-b"},
		Markets: hub, Research: research.NewHub(rh), Store: st, Theses: &thesis.Repo{Store: st}})
	repo := &thesis.Repo{Store: st}
	prev := &thesis.Thesis{Status: thesis.StatusForecast, MarketID: "777", Question: "Will ETH dip to $3,000 by Friday?",
		Outcomes: []string{"Yes", "No"}, PBlind: 0.30, PBlend: 0.31, PMarket: 0.25, Side: "YES",
		ForecastAt: "2026-12-20 10:00", CreatedAt: "2026-12-20 10:00"}
	if err := repo.Save(t.Context(), prev); err != nil {
		t.Fatal(err)
	}

	run := &Run{Ctx: t.Context(), A: a, Out: &recorder{}, In: &Input{}, data: &dataSession{charts: map[string]protocol.Artifact{}}}
	args, _ := json.Marshal(map[string]any{"market": "777", "bankroll_usd": 1000})
	var out map[string]any
	raw := a.callTool(run, llm.ToolCall{ID: "t", Name: "thesis_forecast", Arguments: string(args)})
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("thesis_forecast result: %v\n%s", err, raw)
	}
	if out["thesis_id"] != prev.ID {
		t.Fatalf("re-forecast must overwrite the open thesis %s, got %v", prev.ID, out["thesis_id"])
	}
	if out["side"] != "PASS" || out["sizing_blocked"] == nil {
		t.Fatalf("a >0.15 re-forecast swing must block sizing: %v", out)
	}
	if !nearAny(out["p_blind_swing"], 0.30) || !nearAny(out["prior_p_blind"], 0.30) {
		t.Fatalf("swing/prior not tracked in the result: prior=%v swing=%v", out["prior_p_blind"], out["p_blind_swing"])
	}
	sizing, _ := out["sizing"].(map[string]any)
	if sizing["skipped"] != true || sizing["usd"] != float64(0) {
		t.Fatalf("sizing must be skipped with usd=0: %v", sizing)
	}
	saved, err := repo.Get(t.Context(), prev.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.PriorPBlind != 0.30 || saved.PBlindSwing != 0.30 || saved.Side != "PASS" || saved.SizeUSD != 0 || saved.SizingBlocked == "" {
		t.Fatalf("saved re-forecast did not record the swing lockout: %+v", saved)
	}
	models, views := map[string]bool{}, map[string]bool{}
	for _, s := range saved.Samples {
		models[s.Model] = true
		views[s.View] = true
	}
	if len(saved.Samples) != 4 || len(models) != 2 || len(views) != 2 {
		t.Fatalf("forecast must sample 2 distinct models x 2 views: %+v", saved.Samples)
	}
}

func nearAny(v any, want float64) bool {
	f, ok := v.(float64)
	if !ok {
		return false
	}
	if f-want > 1e-9 {
		return false
	}
	return want-f <= 1e-9
}
