package polymarket

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Yanuk-K/miradesk/internal/httpx"
)

// gammaPage renders n minimal events as Gamma would.
func gammaPage(t *testing.T, n int) []byte {
	t.Helper()
	evs := make([]gammaEvent, n)
	for i := range evs {
		evs[i] = gammaEvent{ID: fmt.Sprint(i), Title: "event", Slug: "slug", EndDate: "2026-12-31T00:00:00Z"}
	}
	b, err := json.Marshal(evs)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func eventsServer(t *testing.T, failOffset string) (*Client, func() []string) {
	t.Helper()
	first := gammaPage(t, 100)
	var mu sync.Mutex
	var offsets []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		off := r.URL.Query().Get("offset")
		mu.Lock()
		offsets = append(offsets, off)
		mu.Unlock()
		if failOffset != "" && off == failOffset {
			http.Error(w, `{"error":"upstream is down"}`, http.StatusBadRequest)
			return
		}
		if off == "0" {
			w.Write(first)
			return
		}
		w.Write(gammaPage(t, 100))
	}))
	t.Cleanup(srv.Close)
	c := New(httpx.New())
	c.gammaURL = srv.URL
	return c, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), offsets...)
	}
}

// A failure on the second page must be visible to the caller: returning the
// 100 events from page one as success made scanners read a partial universe.
func TestEventsSecondPageFailureIsError(t *testing.T) {
	c, requested := eventsServer(t, "100")
	evs, err := c.Events(context.Background(), 200)
	if err == nil {
		t.Fatalf("got %d events and no error; want a second-page failure", len(evs))
	}
	if evs != nil {
		t.Fatalf("returned %d partial events alongside the error, want nil", len(evs))
	}
	if !strings.Contains(err.Error(), "offset 100") || !strings.Contains(err.Error(), "100 events") {
		t.Fatalf("error lacks page context: %v", err)
	}
	if !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("error lacks the upstream status: %v", err)
	}
	// Page one, page two, stop: the failed page is not retried and no later
	// page is requested as if page two had succeeded.
	if got := strings.Join(requested(), ","); got != "0,100" {
		t.Fatalf("requested offsets %q, want \"0,100\"", got)
	}
}

// Paging still returns every event when all pages succeed.
func TestEventsReadsAllPages(t *testing.T) {
	c, requested := eventsServer(t, "")
	evs, err := c.Events(context.Background(), 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 200 {
		t.Fatalf("got %d events, want 200", len(evs))
	}
	if evs[0].URL != "https://polymarket.com/event/slug" {
		t.Fatalf("first event URL = %q", evs[0].URL)
	}
	if got := strings.Join(requested(), ","); got != "0,100" {
		t.Fatalf("requested offsets %q, want \"0,100\"", got)
	}
}
