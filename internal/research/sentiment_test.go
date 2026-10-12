package research

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Yanuk-K/miradesk/internal/typesafe"
)

// Mock System One endpoint: bullish words -> level 4, bearish -> 0.
func mockJev(t *testing.T) *typesafe.Client {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/systemone" || r.Header.Get("Authorization") != "Bearer k" {
			http.Error(w, "bad", 401)
			return
		}
		var req struct {
			Model     string                                  `json:"model"`
			State     struct{ Items []struct{ Text string } } `json:"state"`
			Questions map[string]typesafe.Question            `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "jev-latest" {
			http.Error(w, "bad body", 422)
			return
		}
		answers := map[string]any{}
		for k, q := range req.Questions {
			var i int
			switch {
			case strings.HasPrefix(k, "s_"):
				_ = json.Unmarshal([]byte(k[2:]), &i)
				if q.Type != "score" || len(q.Criteria.([]any)) != 5 {
					http.Error(w, "bad score question", 422)
					return
				}
				if i == 2 { // drop one answer to exercise the fallback
					continue
				}
				lvl := 2.0
				if strings.Contains(req.State.Items[i].Text, "surge") {
					lvl = 4
				} else if strings.Contains(req.State.Items[i].Text, "crash") {
					lvl = 0
				}
				answers[k] = map[string]any{"type": "score", "score": lvl, "confidence": 0.9}
			case strings.HasPrefix(k, "r_"):
				answers[k] = map[string]any{"type": "noul", "noul": 0.8}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": "jev-1.13.0", "answers": answers, "usage": map[string]int{"input_tokens": 10, "output_tokens": 2}})
	}))
	t.Cleanup(srv.Close)
	c := typesafe.New("k", "")
	c.BaseURL = srv.URL
	return c
}

func TestJevSentimentScoring(t *testing.T) {
	items := []Item{
		{Source: "x", Kind: "social", Text: "ETH set to surge after upgrade"},
		{Source: "y", Kind: "news", Title: "ETH could crash as whales sell"},
		{Source: "z", Kind: "social", Text: "bullish bullish bullish"}, // Jev drops this one
	}
	s := &Scorer{Jev: mockJev(t)}
	method, warn := s.Score(t.Context(), "ETH price rising", items)
	if method != "jev+fallback" || warn == "" {
		t.Fatalf("method=%s warn=%q", method, warn)
	}
	if *items[0].Sentiment != 1 || *items[1].Sentiment != -1 || items[0].Relevance != 0.8 {
		t.Fatalf("bad mapping: %v %v rel=%v", *items[0].Sentiment, *items[1].Sentiment, items[0].Relevance)
	}
	if items[2].Sentiment == nil || *items[2].Sentiment <= 0 {
		t.Fatal("dropped item should get a lexicon score")
	}
	sum := Summarize("ETH price rising", method, items, 0)
	if sum.Bullish != 2 || sum.Bearish != 1 {
		t.Fatalf("summary %+v", sum)
	}
}
