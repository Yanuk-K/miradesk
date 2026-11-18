package markets

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/strategy"
)

// The loader must reject a window that reaches past AsOf before it touches a
// venue, so a future window can never be silently clamped.
func TestLoadBacktestDataRejectsWindowAfterAsOf(t *testing.T) {
	h := &Hub{}
	s := &strategy.Strategy{RootNodeID: "root"}
	asOf := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	_, _, err := h.LoadBacktestData(context.Background(), s, LoadOptions{
		Start: asOf.Add(-24 * time.Hour), End: asOf.Add(time.Hour), AsOf: asOf,
	})
	if err == nil || !strings.Contains(err.Error(), "look_ahead: window end") ||
		!strings.Contains(err.Error(), "> as_of "+asOf.Format(time.RFC3339)) {
		t.Fatalf("error = %v, want look_ahead: window end ... > as_of %s", err, asOf.Format(time.RFC3339))
	}
}
