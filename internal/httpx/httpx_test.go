package httpx

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// paddedJSON returns a complete JSON object of exactly n bytes.
func paddedJSON(t *testing.T, n int) []byte {
	t.Helper()
	const head, tail = `{"pad":"`, `"}`
	pad := n - len(head) - len(tail)
	if pad < 0 {
		t.Fatalf("paddedJSON(%d) is smaller than its skeleton", n)
	}
	b := make([]byte, 0, n)
	b = append(b, head...)
	b = append(b, bytes.Repeat([]byte("a"), pad)...)
	b = append(b, tail...)
	return b
}

func testClient(t *testing.T, body []byte) (*Client, string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	c := New()
	c.maxBody = 1024
	return c, srv.URL
}

// A body past the cap must be reported as a size error, not handed to
// json.Unmarshal as a truncated document.
func TestJSONOverCapReportsSizeNotJSONError(t *testing.T) {
	// One byte over the cap: a complete document whose closing brace is the
	// byte past the cap, so cutting at the cap leaves invalid JSON.
	body := paddedJSON(t, 1025)
	c, url := testClient(t, body)
	var out struct {
		Pad string `json:"pad"`
	}
	err := c.JSON(context.Background(), Req{URL: url}, &out)
	if err == nil {
		t.Fatal("JSON accepted a body over the cap")
	}
	want := fmt.Sprintf("%s: response body exceeded %d bytes (truncated)", url, 1024)
	if got := err.Error(); got != want {
		t.Fatalf("error:\n got %q\nwant %q", got, want)
	}
	if strings.Contains(err.Error(), "unexpected end of JSON") || strings.Contains(err.Error(), "decode") {
		t.Fatalf("oversized body was reported as a JSON error: %v", err)
	}
}

// A complete body exactly at the cap is not truncated and parses normally.
func TestJSONAtCapParses(t *testing.T) {
	body := paddedJSON(t, 1024)
	c, url := testClient(t, body)
	var out struct {
		Pad string `json:"pad"`
	}
	if err := c.JSON(context.Background(), Req{URL: url}, &out); err != nil {
		t.Fatalf("body of exactly %d bytes rejected: %v", len(body), err)
	}
	if len(out.Pad) != 1024-len(`{"pad":"`)-len(`"}`) {
		t.Fatalf("decoded pad %d bytes, want %d", len(out.Pad), 1024-len(`{"pad":"`)-len(`"}`))
	}
}

// Bodies under the cap are byte-identical to what the server sent.
func TestDoSmallBodyUnchanged(t *testing.T) {
	body := []byte(`{"n":42,"s":"unchanged"}`)
	c, url := testClient(t, body)
	got, err := c.Do(context.Background(), Req{URL: url})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("body changed:\n got %q\nwant %q", got, body)
	}
}

// An oversized body is not transient: retrying would download it again.
func TestOverCapIsNotRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write(paddedJSON(t, 1025))
	}))
	defer srv.Close()
	c := New()
	c.maxBody = 1024
	if _, err := c.Do(context.Background(), Req{URL: srv.URL}); err == nil {
		t.Fatal("Do accepted a body over the cap")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("oversized body fetched %d times, want 1 (size error is not retryable)", got)
	}
}

// MaxBody is the production cap and must stay above the measured Gamma
// listing; this guards a future edit that quietly lowers it.
func TestMaxBodyLeavesRoomForGammaEvents(t *testing.T) {
	const measured = 35_755_515 // gamma /events (100 events), 2026-11-05
	if MaxBody <= measured {
		t.Fatalf("MaxBody = %d, want > the measured %d-byte Gamma payload", MaxBody, measured)
	}
}
