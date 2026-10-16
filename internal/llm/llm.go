// Package llm is a small streaming LLM client with tool calling. It speaks
// the OpenAI chat-completions wire format and the Anthropic messages format,
// which together cover the models served by OpenCode Go (and OpenRouter,
// OpenAI, DeepSeek, Moonshot, Anthropic, local vLLM/Ollama, ...).
package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"net/http"
	"strings"
	"time"
)

type Message struct {
	Role       string     `json:"role"` // system | user | assistant | tool
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type Request struct {
	Model       string
	Messages    []Message
	Tools       []Tool
	MaxTokens   int
	Temperature *float64
	JSON        bool   // ask for a JSON object response (chat protocol only)
	NoTools     bool   // keep tool definitions but forbid calling them (forces a text answer)
	SessionID   string // forwarded as x-opencode-session
}

type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

type Response struct {
	Content      string
	Reasoning    string
	ToolCalls    []ToolCall
	FinishReason string
	Usage        Usage
}

// Delta is a streamed fragment. Exactly one field is set.
type Delta struct {
	Text      string
	Reasoning string
}

type Protocol string

const (
	ProtoChat     Protocol = "chat"     // POST {base}/chat/completions
	ProtoMessages Protocol = "messages" // POST {base}/messages
)

type Client struct {
	BaseURL   string
	APIKey    string
	UserAgent string
	HTTP      *http.Client
	// Overrides maps model id -> protocol. When absent, ProtocolFor guesses.
	Overrides map[string]Protocol
	// Session is sent as x-opencode-session when a request has none
	// (background calls: scoring, theses). OpenCode Go rejects some models
	// without it.
	Session string
}

func New(baseURL, apiKey, userAgent string, timeout time.Duration) *Client {
	return &Client{
		BaseURL:   strings.TrimRight(baseURL, "/"),
		APIKey:    apiKey,
		UserAgent: userAgent,
		HTTP:      &http.Client{Timeout: timeout},
		Overrides: map[string]Protocol{},
		Session:   uuid.NewString(),
	}
}

func (c *Client) Configured() bool { return c.APIKey != "" || strings.Contains(c.BaseURL, "localhost") }

// ProtocolFor reports which wire format a model uses. OpenCode Go serves
// Claude / MiniMax / Qwen through the Anthropic-style /messages endpoint and
// everything else we use through /chat/completions.
func (c *Client) ProtocolFor(model string) Protocol {
	if p, ok := c.Overrides[model]; ok {
		return p
	}
	m := strings.ToLower(model)
	for _, prefix := range []string{"claude", "minimax", "qwen"} {
		if strings.HasPrefix(m, prefix) {
			return ProtoMessages
		}
	}
	return ProtoChat
}

// Chat runs one completion, streaming text/reasoning deltas to onDelta (may
// be nil) and returning the assembled response including tool calls.
func (c *Client) Chat(ctx context.Context, req Request, onDelta func(Delta)) (*Response, error) {
	if onDelta == nil {
		onDelta = func(Delta) {}
	}
	if c.ProtocolFor(req.Model) == ProtoMessages {
		return c.chatMessages(ctx, req, onDelta)
	}
	return c.chatCompletions(ctx, req, onDelta)
}

// Complete is a convenience non-tool call returning the text content.
func (c *Client) Complete(ctx context.Context, model, system, user string, jsonMode bool) (string, error) {
	t := 0.2
	resp, err := c.Chat(ctx, Request{
		Model:       model,
		Messages:    []Message{{Role: "system", Content: system}, {Role: "user", Content: user}},
		MaxTokens:   8192, // reasoning models spend thousands of tokens before answering
		Temperature: &t,
		JSON:        jsonMode,
	}, nil)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(resp.Content) == "" {
		return "", fmt.Errorf("%s returned no answer (finish: %s, %d output tokens)", model, resp.FinishReason, resp.Usage.OutputTokens)
	}
	return resp.Content, nil
}

func (c *Client) setHeaders(h http.Header, sessionID string) {
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "text/event-stream")
	if c.UserAgent != "" {
		h.Set("User-Agent", c.UserAgent)
	}
	if c.APIKey != "" {
		h.Set("Authorization", "Bearer "+c.APIKey)
	}
	if sessionID == "" {
		sessionID = c.Session
	}
	if sessionID != "" {
		h.Set("x-opencode-session", sessionID)
	}
}

// ExtractJSON pulls the first JSON object/array out of a model reply that may
// be wrapped in prose or ``` fences.
func ExtractJSON(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, "```"); i >= 0 {
		rest := s[i+3:]
		rest = strings.TrimPrefix(rest, "json")
		if j := strings.Index(rest, "```"); j >= 0 {
			s = strings.TrimSpace(rest[:j])
		}
	}
	start := strings.IndexAny(s, "{[")
	if start < 0 {
		return s
	}
	open, close := s[start], byte('}')
	if open == '[' {
		close = ']'
	}
	depth, inStr, esc := 0, false, false
	for i := start; i < len(s); i++ {
		ch := s[i]
		switch {
		case esc:
			esc = false
		case ch == '\\' && inStr:
			esc = true
		case ch == '"':
			inStr = !inStr
		case inStr:
		case ch == open:
			depth++
		case ch == close:
			depth--
			if depth == 0 {
				return s[start : i+1]
			}
		}
	}
	return s[start:]
}
