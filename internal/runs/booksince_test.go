package runs

import (
	"context"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/store"
)

// A reset book counts only what began after it: the runs that came before are
// history, not record, and must not keep a dead strategy in the win rate.
func TestSummarizeSinceStartsTheBookFresh(t *testing.T) {
	rows := []Row{
		{StrategyID: "old", Mode: "demo", StartedAt: "2026-11-20 10:00:00", PnLUSD: -40, PrincipalUSD: 100, Loaded: true},
		{StrategyID: "new", Mode: "demo", StartedAt: "2026-12-03 09:00:00", PnLUSD: 5, PrincipalUSD: 100, Loaded: true},
	}
	since := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)

	all := Summarize(rows)
	if all.Runs != 2 || all.ResetAt != "" {
		t.Fatalf("unreset book: %+v", all)
	}
	fresh := SummarizeSince(rows, since)
	if fresh.Runs != 1 || fresh.PnLUSD != 5 {
		t.Fatalf("fresh book should hold only the run after the reset: %+v", fresh)
	}
	if fresh.ResetAt == "" {
		t.Fatal("the record must say when it was reset")
	}
}

func TestBookResetRoundTrips(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	b, ctx := &Book{Store: st}, context.Background()
	at := time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC)
	if err := b.ResetBook(ctx, at); err != nil {
		t.Fatal(err)
	}
	if got := b.ResetAt(ctx); !got.Equal(at) {
		t.Fatalf("reset at %v, want %v", got, at)
	}
	_ = context.Background()
}
