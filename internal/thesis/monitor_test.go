package thesis

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

type redirect struct{ target *url.URL }

func (r redirect) RoundTrip(req *http.Request) (*http.Response, error) {
	req.URL.Scheme, req.URL.Host = r.target.Scheme, r.target.Host
	return http.DefaultTransport.RoundTrip(req)
}

func TestRepoAndMonitor(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := &Repo{Store: st}

	// Gamma stub: market 100 trades at 0.25 until `resolved` flips, then
	// closes as YES; Gamma hides closed markets unless closed=true.
	var resolved atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		closedQ := r.URL.Query().Get("closed") == "true"
		var out []string
		for _, id := range r.URL.Query()["id"] {
			if id != "100" {
				continue
			}
			isClosed := resolved.Load()
			if isClosed != closedQ {
				continue
			}
			prices := `["0.25","0.75"]`
			if isClosed {
				prices = `["1","0"]`
			}
			out = append(out, fmt.Sprintf(`{"id":"100","question":"Will X happen?","outcomes":"[\"Yes\",\"No\"]","outcomePrices":%q,"clobTokenIds":"[\"t1\",\"t2\"]","closed":%v}`, prices, isClosed))
		}
		fmt.Fprint(w, "["+strings.Join(out, ",")+"]")
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	h := httpx.New()
	h.HTTP().Transport = redirect{u}
	hub := &markets.Hub{PM: polymarket.New(h)}
	now := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	mon := &Monitor{Repo: repo, Markets: hub, Now: func() time.Time { return now }}

	th := &Thesis{Status: StatusForecast, MarketID: "100", Question: "Will X happen?", EventID: "e1", Outcomes: []string{"Yes", "No"}, Side: "YES",
		PBlind: 0.7, PExt: 0.8, PMarket: 0.4, PBlend: 0.49,
		Invalidations: []Invalidation{
			{Kind: "price", Venue: "polymarket", MarketID: "100", Outcome: "Yes", Op: "below", Threshold: 0.3, Description: "priced out"},
			{Kind: "date", Date: "2026-12-01", Description: "no news by December"},
		},
		Catalysts: []Catalyst{{Date: "2026-10-30", Event: "hearing"}, {Date: "2026-12-15", Event: "vote"}}}
	if err := repo.Save(ctx, th); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(th.ID, "th_") {
		t.Fatalf("id %q", th.ID)
	}

	n, err := mon.CheckAll(ctx)
	if err != nil || n != 1 {
		t.Fatalf("check: %d %v", n, err)
	}
	got, _ := repo.Get(ctx, th.ID)
	if got.Status != StatusInvalidated || got.Invalidations[0].Triggered == "" || got.Invalidations[1].Triggered != "" {
		t.Fatalf("price invalidation should trigger, date not yet: %+v", got.Invalidations)
	}
	if !got.Catalysts[0].Passed || got.Catalysts[1].Passed {
		t.Fatalf("catalysts: %+v", got.Catalysts)
	}

	resolved.Store(true)
	h2 := httpx.New() // a fresh client: httpx caches Gamma answers for 30 s
	h2.HTTP().Transport = redirect{u}
	mon.Markets = &markets.Hub{PM: polymarket.New(h2)}
	if _, err := mon.Check(ctx, got); err != nil {
		t.Fatal(err)
	}
	got, _ = repo.Get(ctx, th.ID)
	if got.Status != StatusResolved || got.Scores == nil || got.Scores.Outcome != 1 || got.Scores.BrierBlind != 0.09 || got.Scores.BrierMarket != 0.36 {
		t.Fatalf("resolution scoring: %+v %+v", got.Status, got.Scores)
	}
	if repo.ResolvedCount(ctx) != 1 {
		t.Fatal("resolved count")
	}
	got.Lesson = "Status quo held; the blind forecast underrated it."
	_ = repo.Save(ctx, got)
	if ls := repo.Lessons(ctx, "e1", 5); len(ls) != 1 || repo.Lessons(ctx, "other", 5) != nil {
		t.Fatalf("lessons: %v", ls)
	}
	open, _ := repo.List(ctx, Open, 10)
	if len(open) != 0 {
		t.Fatalf("resolved theses aren't open: %d", len(open))
	}
}
