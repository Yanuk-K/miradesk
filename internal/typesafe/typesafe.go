// Package typesafe is a minimal Go client for TypeSafe's System One API
// (Jev): typed judgments (noul / choice / score) over a JSON state.
//
// Usage mirrors Miramarket's apps/api/src/lib/jev.ts: every call is optional
// — Ask returns an error the caller treats as "no judgment" and falls back.
package typesafe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const DefaultBaseURL = "https://api.typesafe.ai"

type Client struct {
	BaseURL string
	APIKey  string
	Model   string
	HTTP    *http.Client
	Retries int
}

func New(apiKey, model string) *Client {
	if model == "" {
		model = "jev-latest"
	}
	return &Client{BaseURL: DefaultBaseURL, APIKey: apiKey, Model: model, HTTP: &http.Client{Timeout: 12 * time.Second}, Retries: 1}
}

// Enabled reports whether a key is configured. A nil client is disabled.
func (c *Client) Enabled() bool { return c != nil && c.APIKey != "" }

// Question is one typed judgment. Use Noul, Choice or Score to build it.
type Question struct {
	Type         string `json:"type"`
	Instructions any    `json:"instructions"`
	Criteria     any    `json:"criteria,omitempty"`
}

// Noul asks for the probability that a condition holds.
func Noul(instructions any, whenTrue, whenFalse string) Question {
	q := Question{Type: "noul", Instructions: instructions}
	if whenTrue != "" || whenFalse != "" {
		q.Criteria = map[string]string{"true": whenTrue, "false": whenFalse}
	}
	return q
}

// Choice picks one option; options map label -> description (may be "").
func Choice(instructions any, options map[string]string) Question {
	crit := map[string]any{}
	for k, v := range options {
		if v == "" {
			crit[k] = nil
		} else {
			crit[k] = v
		}
	}
	return Question{Type: "choice", Instructions: instructions, Criteria: crit}
}

// Score places the answer on ordered levels (2-10, lowest first).
func Score(instructions any, levels ...string) Question {
	return Question{Type: "score", Instructions: instructions, Criteria: levels}
}

type Answer struct {
	Type          string             `json:"type"`
	Noul          float64            `json:"noul"`
	Choice        string             `json:"choice"`
	Score         float64            `json:"score"`
	Confidence    float64            `json:"confidence"`
	Probabilities map[string]float64 `json:"probabilities"`
	Legend        map[string]string  `json:"legend"`
}

type Response struct {
	Model   string            `json:"model"`
	Answers map[string]Answer `json:"answers"`
	Usage   struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

var ErrDisabled = errors.New("typesafe: no TYPESAFE_API_KEY configured")

// Ask sends one System One request. label is only used for logging.
func (c *Client) Ask(ctx context.Context, label string, state any, questions map[string]Question) (*Response, error) {
	if !c.Enabled() {
		return nil, ErrDisabled
	}
	if len(questions) == 0 {
		return &Response{Answers: map[string]Answer{}}, nil
	}
	body, err := json.Marshal(map[string]any{"state": state, "questions": questions, "model": c.Model})
	if err != nil {
		return nil, err
	}
	start := time.Now()
	var lastErr error
	for attempt := 0; attempt <= c.Retries; attempt++ {
		if attempt > 0 {
			d := time.Duration(500*(1<<(attempt-1)))*time.Millisecond + time.Duration(rand.IntN(200))*time.Millisecond
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(d):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.BaseURL, "/")+"/v1/systemone", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "miramarket-research-go/0.1")
		if attempt > 0 {
			req.Header.Set("X-TypeSafe-Retry-Count", strconv.Itoa(attempt))
		}
		resp, err := c.HTTP.Do(req)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			continue
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if resp.StatusCode == 429 || resp.StatusCode == 529 || resp.StatusCode == 408 || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("typesafe %s: HTTP %d: %s", label, resp.StatusCode, clip(string(data)))
			continue
		}
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("typesafe %s: HTTP %d: %s", label, resp.StatusCode, clip(string(data)))
		}
		var out Response
		if err := json.Unmarshal(data, &out); err != nil {
			return nil, fmt.Errorf("typesafe %s: decode: %w", label, err)
		}
		slog.Debug("jev", "label", label, "questions", len(questions), "input_tokens", out.Usage.InputTokens, "ms", time.Since(start).Milliseconds(), "model", out.Model)
		return &out, nil
	}
	return nil, lastErr
}

func clip(s string) string {
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}

// Noul returns the yes-probability for key, or def when missing.
func (r *Response) NoulOr(key string, def float64) float64 {
	if r == nil {
		return def
	}
	if a, ok := r.Answers[key]; ok && a.Type == "noul" {
		return a.Noul
	}
	return def
}

func (r *Response) Get(key string) (Answer, bool) {
	if r == nil {
		return Answer{}, false
	}
	a, ok := r.Answers[key]
	return a, ok
}

// FloorThreshold is Miramarket's "meaningful probability floor" for levels
// the agent picks itself: halfway to 1 above, halfway to 0 below, clamped.
func FloorThreshold(price float64, above bool) float64 {
	raw := price / 2
	if above {
		raw = (price + 1) / 2
	}
	return min(max(raw, 0.03), 0.97)
}
