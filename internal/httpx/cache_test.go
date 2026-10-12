package httpx

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestCacheWaiterSurvivesLeaderCancel(t *testing.T) {
	c := NewCache(8)
	started := make(chan struct{})
	release := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // leader: its caller goes away mid-load
		defer wg.Done()
		_, _ = c.GetOrLoad("k", time.Minute, func() ([]byte, error) {
			close(started)
			<-release
			return nil, context.Canceled
		})
	}()
	<-started
	done := make(chan struct{})
	var got []byte
	var err error
	go func() { // waiter: still wants the value
		got, err = c.GetOrLoad("k", time.Minute, func() ([]byte, error) { return []byte("ok"), nil })
		close(done)
	}()
	time.Sleep(20 * time.Millisecond) // let the waiter join the in-flight call
	close(release)
	<-done
	wg.Wait()
	if err != nil || string(got) != "ok" {
		t.Fatalf("waiter got %q, %v; want ok", got, err)
	}
}

func TestCacheSharesSuccessfulLoad(t *testing.T) {
	c := NewCache(8)
	calls := 0
	for range 3 {
		v, err := c.GetOrLoad("k", time.Minute, func() ([]byte, error) { calls++; return []byte("v"), nil })
		if err != nil || string(v) != "v" {
			t.Fatal(v, err)
		}
	}
	if calls != 1 {
		t.Fatalf("loaded %d times, want 1", calls)
	}
}
