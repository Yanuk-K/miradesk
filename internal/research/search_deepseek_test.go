package research

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Yanuk-K/miradesk/internal/httpx"
)

func TestDeepSeekSearchMapsResultsAndSendsTheWindow(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"results":[
			{"title":"Maduro in court","url":"https://example.com/a","date":"2026-12-16T16:00:00+00:00","site_name":"Example","summary":"Ousted leader appeared.","authority":4},
			{"title":"","url":"https://example.com/skip"},
			{"title":"No summary","url":"https://example.com/b","snippet":"snippet shown when summary is empty"}
		]}`))
	}))
	defer srv.Close()
	old := deepseekSearchURL
	deepseekSearchURL = srv.URL
	defer func() { deepseekSearchURL = old }()

	h := &Hub{H: httpx.New(), DeepSeekWebKey: "test-key"}
	if got := h.SearchProvider(); got != "deepseek" {
		t.Fatalf("provider = %q, want deepseek", got)
	}
	res, prov, err := h.WebSearch(context.Background(), "Maduro Venezuela", 5, "news", 7)
	if err != nil {
		t.Fatal(err)
	}
	if prov != "deepseek" {
		t.Fatalf("provider = %q", prov)
	}
	if q, _ := got["query"].(string); !strings.Contains(q, "Maduro Venezuela") || !strings.Contains(q, " after:") {
		t.Errorf("query sent = %q, want the term and an after: operator", q)
	}
	if len(res) != 2 {
		t.Fatalf("results = %d, want 2 (empty title skipped)", len(res))
	}
	if res[0].Title != "Maduro in court" || res[0].Published != "2026-12-16" || res[0].Provider != "deepseek" || !strings.Contains(res[0].Snippet, "Ousted") {
		t.Errorf("result[0] = %+v", res[0])
	}
	if res[1].Snippet != "snippet shown when summary is empty" {
		t.Errorf("snippet fallback = %q", res[1].Snippet)
	}
}

func TestDeepSeekProviderFallsBackToDuckDuckGoWithoutKey(t *testing.T) {
	if got := (&Hub{}).SearchProvider(); got != "duckduckgo" {
		t.Fatalf("provider = %q", got)
	}
}
