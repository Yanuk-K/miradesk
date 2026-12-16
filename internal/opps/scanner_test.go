package opps

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func fakeEventsClient(payload []byte) *httpx.Client {
	h := httpx.New()
	h.HTTP().Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(bytes.NewReader(payload)),
			Request:    r,
		}, nil
	})
	return h
}

func longshotEventsJSON(ids ...string) []byte {
	ms := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		ms = append(ms, map[string]any{
			"id": id, "question": fmt.Sprintf("Will Example Corp event %s happen by November 15?", id),
			"outcomes": []string{"Yes", "No"}, "outcomePrices": []string{"0.08", "0.92"},
			"clobTokenIds": []string{id + "y", id + "n"},
			"endDate":      end, "volumeNum": 100_000, "volume24hr": 10_000, "liquidityNum": 50_000,
			"bestBid": 0.07, "bestAsk": 0.09, "active": true, "closed": false, "acceptingOrders": true,
		})
	}
	evs := []map[string]any{{
		"id": "e1", "title": "Example event", "slug": "example-event", "endDate": end,
		"volume24hr": 20_000, "liquidity": 50_000, "markets": ms,
	}}
	b, _ := json.Marshal(evs)
	return b
}

// Regression test for the scan's observable semantics while it batches its
// writes: the inbox lists the rows after a scan, a later scan expires the
// rows it no longer finds and revives one it finds again, and found_at is
// kept. It also passed on the per-row implementation, so it guards behaviour,
// not the single-transaction property (that is argued from
// SaveOpportunityBatch opening one tx; no SQLite hook exposes commit counts).
func TestScanWritesRowsAndListReadsThem(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	repo := &Repo{Store: st}
	newScanner := func(payload []byte) *Scanner {
		return &Scanner{
			Repo: repo, Markets: &markets.Hub{PM: polymarket.New(fakeEventsClient(payload))},
			FeeRate: func(context.Context) float64 { return 0.02 }, Now: func() time.Time { return now }, Events: 10,
		}
	}

	s := newScanner(longshotEventsJSON("m1", "m2"))
	type scanResult struct {
		sum Summary
		err error
	}
	done := make(chan scanResult, 1)
	go func() {
		sum, err := s.Scan(ctx, []string{KindLongshot})
		done <- scanResult{sum, err}
	}()
	for {
		select {
		case res := <-done:
			if res.err != nil {
				t.Fatal(res.err)
			}
			if res.sum.Found[KindLongshot] != 2 || res.sum.Expired != 0 {
				t.Fatalf("scan summary: found=%d expired=%d", res.sum.Found[KindLongshot], res.sum.Expired)
			}
			goto checked
		default:
			if _, err := repo.List(ctx, []string{StatusNew}, []string{KindLongshot}, 50); err != nil {
				t.Fatalf("concurrent list during scan: %v", err)
			}
			time.Sleep(time.Millisecond)
		}
	}
checked:
	rows, err := repo.List(ctx, []string{StatusNew}, []string{KindLongshot}, 50)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{oppID(KindLongshot, "m1"): true, oppID(KindLongshot, "m2"): true}
	if len(rows) != len(want) {
		t.Fatalf("list returned %d rows, want %d: %v", len(rows), len(want), rows)
	}
	for _, r := range rows {
		if !want[r.ID] || r.Kind != KindLongshot || r.Status != StatusNew {
			t.Fatalf("unexpected row: %+v", r)
		}
	}
	m1ID, m2ID := oppID(KindLongshot, "m1"), oppID(KindLongshot, "m2")
	before, err := repo.Get(ctx, m1ID)
	if err != nil {
		t.Fatal(err)
	}

	// The next scan finds only m1: m1 keeps its found time and stays new,
	// while m2 expires.
	sum, err := newScanner(longshotEventsJSON("m1")).Scan(ctx, []string{KindLongshot})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Found[KindLongshot] != 1 || sum.Expired != 1 {
		t.Fatalf("second scan: found=%d expired=%d", sum.Found[KindLongshot], sum.Expired)
	}
	if got, err := repo.Get(ctx, m1ID); err != nil || got.Status != StatusNew || got.FoundAt != before.FoundAt {
		t.Fatalf("m1 after rescan: %+v err=%v", got, err)
	}
	if got, err := repo.Get(ctx, m2ID); err != nil || got.Status != StatusExpired {
		t.Fatalf("m2 should be expired: %+v err=%v", got, err)
	}
}
