//go:build live

// Live scan against the public APIs: go test -tags live ./internal/opps -run Live -v
package opps

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

func TestLiveScan(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := httpx.New()
	rh := research.NewHub(h)
	s := &Scanner{Repo: &Repo{Store: st}, Markets: &markets.Hub{PM: polymarket.New(h), HL: hyperliquid.New(h)}, News: rh.GoogleNews,
		FeeRate: func(context.Context) float64 { return 0.0336 }}
	sum, err := s.Scan(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.MarshalIndent(sum, "", "  ")
	t.Log(string(b))
	os, _ := s.Repo.List(ctx, []string{StatusNew}, []string{}, 60)
	for _, o := range os {
		t.Logf("[%s %5.1f] %s\n    why: %s\n    note: %s legs=%d min=$%.2f details=%v", o.Kind, o.Score, o.Title, o.Why, o.Note, len(o.Legs), o.MinUSD, o.Details)
	}
}
