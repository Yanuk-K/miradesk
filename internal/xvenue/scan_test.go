package xvenue

import (
	"testing"

	"github.com/Yanuk-K/miradesk/internal/links"
)

func TestChargeBudgetCountsAttempts(t *testing.T) {
	if got := chargeBudget(30, links.Stats{Cached: 5, Fresh: 0, Attempted: 0, Pending: 5}); got != 30 {
		t.Fatalf("cached-only budget = %d, want 30", got)
	}
	if got := chargeBudget(30, links.Stats{Fresh: 3, Attempted: 3}); got != 27 {
		t.Fatalf("fresh budget = %d, want 27", got)
	}
	if got := chargeBudget(4, links.Stats{Attempted: 7, Failed: 7}); got != 0 {
		t.Fatalf("failed budget = %d, want 0", got)
	}
}
