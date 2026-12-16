package thesis

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

type recordingLLM struct {
	mu      sync.Mutex
	systems []string
	prompts []string
}

func (r *recordingLLM) Complete(_ context.Context, _, system, user string, _ bool) (string, error) {
	r.mu.Lock()
	r.systems = append(r.systems, system)
	r.prompts = append(r.prompts, user)
	r.mu.Unlock()
	switch {
	case strings.Contains(system, "You frame forecasting"):
		return `{"resolution":{"criteria":"X announces by Dec 31","source":"official site","deadline":"2026-12-31","edge_cases":[],"status_quo":"NO"},
			"reference_class":"similar announcements","base_rate":0.3,"base_rate_query":"how often do X announce","sub_questions":["Will X decide?"],
			"search_queries":["X announcement"]}`, nil
	case strings.Contains(system, "calibrated superforecaster"):
		return `{"probability":0.35,"rationale":"base rate","key_factors":["a"]}`, nil
	case strings.Contains(system, "skeptical risk manager"):
		return `{"risks":["delay"],"kill_criteria":"no news by November","invalidations":[],"catalysts":[]}`, nil
	}
	return "", fmt.Errorf("unexpected system prompt: %s", system)
}

func (r *recordingLLM) countSystem(fragment string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, s := range r.systems {
		if strings.Contains(s, fragment) {
			n++
		}
	}
	return n
}

// A PASS (or $0-sized) thesis has no trade to protect, so Forecast must not
// spend a red-team model call on it.
func TestForecastSkipsRedTeamOnPASS(t *testing.T) {
	llm := &recordingLLM{}
	p := &Pipeline{
		LLM:        llm,
		Models:     []string{"m1", "m2"},
		FrameModel: "fast",
		Search:     fakeSearch{},
		RetryDelay: time.Nanosecond,
		Now:        func() time.Time { return time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC) },
	}
	m := &polymarket.Market{
		ID: "100", Question: "Will X happen?", Outcomes: []string{"Yes", "No"}, Prices: []float64{0.47, 0.53},
		TokenIDs: []string{"t1", "t2"}, BestBid: 0.46, BestAsk: 0.48, Liquidity: 200_000,
		EndDate: "2026-12-31T00:00:00Z", Description: "Resolves YES if X announces.",
	}
	th, err := p.Forecast(context.Background(), m, Options{FeeRate: 0.02, Bankroll: 1000, Resolved: 40})
	if err != nil {
		t.Fatal(err)
	}
	if th.Side != "PASS" || th.SizeUSD > 0 {
		t.Fatalf("expected a rejected PASS thesis, got side=%s size=%v", th.Side, th.SizeUSD)
	}
	if n := llm.countSystem("skeptical risk manager"); n != 0 {
		t.Fatalf("redTeam prompt sent %d times for a PASS thesis", n)
	}
	if n := llm.countSystem("calibrated superforecaster"); n == 0 {
		t.Fatal("blind forecasting never ran")
	}
}

type hangingSearch struct{}

func (hangingSearch) News(ctx context.Context, _ string, _ research.NewsOptions) ([]research.Item, []string) {
	<-ctx.Done()
	return nil, nil
}

func (hangingSearch) WebSearch(ctx context.Context, _ string, _ int, _ string, _ int) ([]research.WebResult, string, error) {
	<-ctx.Done()
	return nil, "", ctx.Err()
}

func TestGatherSearchJobsTimeOut(t *testing.T) {
	old := gatherJobTimeout
	gatherJobTimeout = 50 * time.Millisecond
	defer func() { gatherJobTimeout = old }()

	p := &Pipeline{Search: hangingSearch{}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	m := &polymarket.Market{Question: "Will X happen?"}
	fr := &framing{Queries: []string{"q1"}, BaseRateQuery: "base rate"}
	start := time.Now()
	ev := p.gather(ctx, m, fr, 7)
	elapsed := time.Since(start)
	if len(ev) != 0 {
		t.Fatalf("hanging search returned evidence: %+v", ev)
	}
	if elapsed >= 500*time.Millisecond {
		t.Fatalf("gather took %v with a %v per-job timeout; a hanging search must be cut short", elapsed, gatherJobTimeout)
	}
}
