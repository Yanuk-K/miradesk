package watchsync

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Yanuk-K/miradesk/internal/thesis"
)

type fakeTheses struct {
	list []thesis.Thesis
	err  error
	got  []string
}

func (f *fakeTheses) List(_ context.Context, statuses []string, _ int) ([]thesis.Thesis, error) {
	f.got = statuses
	want := map[string]bool{}
	for _, st := range statuses {
		want[st] = true
	}
	var out []thesis.Thesis
	for _, t := range f.list {
		if want[t.Status] {
			out = append(out, t)
		}
	}
	return out, f.err
}

type fakeEngine struct {
	gotVenue string
	gotIDs   []string
	calls    int
	ret      int
}

func (f *fakeEngine) Watch(_ context.Context, venue string, ids []string) (int, error) {
	f.calls++
	f.gotVenue, f.gotIDs = venue, ids
	return f.ret, nil
}

func TestSyncWatchesTheOpenThesesTokens(t *testing.T) {
	th := &fakeTheses{list: []thesis.Thesis{
		{Status: "forecast", TokenIDs: []string{"a", "b"}},
		{Status: "drafted", TokenIDs: []string{"b", "c", ""}},
		{Status: "resolved", TokenIDs: []string{"z"}},
	}}
	eng := &fakeEngine{ret: 3}
	r := &Runner{Theses: th, Engine: eng}
	n, err := r.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("watching = %d, want 3", n)
	}
	if eng.gotVenue != "polymarket" {
		t.Errorf("venue = %q", eng.gotVenue)
	}
	if got := eng.gotIDs; len(got) != 3 || got[0] != "a" || got[1] != "b" || got[2] != "c" {
		t.Fatalf("assets = %v, want [a b c] in first-seen order, deduped", got)
	}
	if len(th.got) != 2 || th.got[0] != "drafted" || th.got[1] != "forecast" {
		t.Errorf("statuses = %v", th.got)
	}
}

func TestNoThesesMeansNoCall(t *testing.T) {
	eng := &fakeEngine{}
	r := &Runner{Theses: &fakeTheses{}, Engine: eng}
	if _, err := r.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if eng.calls != 0 {
		t.Fatalf("engine was called %d times with no assets", eng.calls)
	}
}

func TestAListingErrorIsReturnedNotSwallowed(t *testing.T) {
	r := &Runner{Theses: &fakeTheses{err: errors.New("db closed")}, Engine: &fakeEngine{}}
	if _, err := r.Sync(context.Background()); err == nil {
		t.Fatal("the error was swallowed")
	}
}

func TestAssetsCap(t *testing.T) {
	ts := []thesis.Thesis{{TokenIDs: []string{"a", "b", "c", "d"}}}
	if got := Assets(ts, 2); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("capped = %v", got)
	}
	if got := Assets(ts, 0); len(got) != 4 {
		t.Fatalf("uncapped = %v", got)
	}
}

func TestCandidatesComeFirstAndCapAtForty(t *testing.T) {
	eng := &fakeEngine{ret: 1}
	// Many old thesis tokens; candidates must take the first slots and the
	// list must stop at DefaultMaxAssets = 40.
	var old []string
	for i := 0; i < 60; i++ {
		old = append(old, fmt.Sprintf("old-%02d", i))
	}
	th := &fakeTheses{list: []thesis.Thesis{{Status: "forecast", TokenIDs: old}}}
	r := &Runner{Theses: th, Engine: eng}
	r.SetCandidates([]string{"cand-a", "cand-b", "cand-a", ""})
	if _, err := r.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(eng.gotIDs) != DefaultMaxAssets || DefaultMaxAssets != 40 {
		t.Fatalf("watch list len=%d, want %d", len(eng.gotIDs), DefaultMaxAssets)
	}
	if eng.gotIDs[0] != "cand-a" || eng.gotIDs[1] != "cand-b" || eng.gotIDs[2] != "old-00" {
		t.Fatalf("candidates must lead the list, deduped: %v", eng.gotIDs[:4])
	}
	// Explicit lower MaxAssets is honoured; 0 falls back to the cap.
	r2 := &Runner{Theses: th, Engine: &fakeEngine{}, MaxAssets: 3}
	r2.SetCandidates([]string{"x", "y"})
	if _, err := r2.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := r2.Engine.(*fakeEngine).gotIDs; len(got) != 3 || got[0] != "x" || got[1] != "y" {
		t.Fatalf("MaxAssets=3 = %v", got)
	}
}

func TestNoCandidatesKeepsThesisOrder(t *testing.T) {
	ts := []thesis.Thesis{{TokenIDs: []string{"a", "b"}}}
	got := AssetsWithCandidates(ts, nil, 40)
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("thesis fallback = %v", got)
	}
}
