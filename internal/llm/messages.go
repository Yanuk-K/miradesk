package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
)

// Anthropic-style /messages protocol (used by OpenCode Go for Claude, MiniMax
// and Qwen models).

type anBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
}

type anMessage struct {
	Role    string    `json:"role"`
	Content []anBlock `json:"content"`
}

type anTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type anRequest struct {
	Model       string      `json:"model"`
	System      string      `json:"system,omitempty"`
	Messages    []anMessage `json:"messages"`
	Tools       []anTool    `json:"tools,omitempty"`
	MaxTokens   int         `json:"max_tokens"`
	Temperature *float64    `json:"temperature,omitempty"`
	Stream      bool        `json:"stream"`
	ToolChoice  any         `json:"tool_choice,omitempty"`
}

func (c *Client) chatMessages(ctx context.Context, req Request, onDelta func(Delta)) (*Response, error) {
	body := anRequest{Model: req.Model, MaxTokens: req.MaxTokens, Temperature: req.Temperature, Stream: true}
	if body.MaxTokens == 0 {
		body.MaxTokens = 8192
	}
	var sys []string
	push := func(role string, b anBlock) {
		if n := len(body.Messages); n > 0 && body.Messages[n-1].Role == role {
			body.Messages[n-1].Content = append(body.Messages[n-1].Content, b)
			return
		}
		body.Messages = append(body.Messages, anMessage{Role: role, Content: []anBlock{b}})
	}
	for _, m := range req.Messages {
		switch m.Role {
		case "system":
			sys = append(sys, m.Content)
		case "user":
			push("user", anBlock{Type: "text", Text: nonEmpty(m.Content)})
		case "assistant":
			if m.Content != "" {
				push("assistant", anBlock{Type: "text", Text: m.Content})
			}
			for _, tc := range m.ToolCalls {
				args := json.RawMessage(tc.Arguments)
				if !json.Valid(args) {
					args = json.RawMessage("{}")
				}
				push("assistant", anBlock{Type: "tool_use", ID: tc.ID, Name: tc.Name, Input: args})
			}
		case "tool":
			push("user", anBlock{Type: "tool_result", ToolUseID: m.ToolCallID, Content: nonEmpty(m.Content)})
		}
	}
	body.System = strings.Join(sys, "\n\n")
	for _, t := range req.Tools {
		body.Tools = append(body.Tools, anTool{Name: t.Name, Description: t.Description, InputSchema: t.Parameters})
	}
	if req.NoTools && len(body.Tools) > 0 {
		body.ToolChoice = map[string]string{"type": "none"}
	}

	payload, _ := json.Marshal(body)
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/messages", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	c.setHeaders(hreq.Header, req.SessionID)
	hreq.Header.Set("x-api-key", c.APIKey)
	hreq.Header.Set("anthropic-version", "2023-06-01")
	resp, err := c.HTTP.Do(hreq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("llm %s: HTTP %d: %s", req.Model, resp.StatusCode, strings.TrimSpace(string(b)))
	}

	type block struct {
		kind string
		call ToolCall
	}
	blocks := map[int]*block{}
	out := &Response{}
	var text, reasoning strings.Builder
	err = readSSE(resp.Body, func(_, data string) error {
		var ev struct {
			Type         string `json:"type"`
			Index        int    `json:"index"`
			ContentBlock struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"content_block"`
			Delta struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				Thinking    string `json:"thinking"`
				PartialJSON string `json:"partial_json"`
				StopReason  string `json:"stop_reason"`
			} `json:"delta"`
			Message struct {
				Usage struct {
					InputTokens int `json:"input_tokens"`
				} `json:"usage"`
			} `json:"message"`
			Usage struct {
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			return nil
		}
		switch ev.Type {
		case "error":
			return fmt.Errorf("llm stream error: %s", ev.Error.Message)
		case "message_start":
			out.Usage.InputTokens = ev.Message.Usage.InputTokens
		case "content_block_start":
			b := &block{kind: ev.ContentBlock.Type}
			if b.kind == "tool_use" {
				b.call = ToolCall{ID: ev.ContentBlock.ID, Name: ev.ContentBlock.Name}
			}
			blocks[ev.Index] = b
		case "content_block_delta":
			switch ev.Delta.Type {
			case "text_delta":
				text.WriteString(ev.Delta.Text)
				onDelta(Delta{Text: ev.Delta.Text})
			case "thinking_delta":
				reasoning.WriteString(ev.Delta.Thinking)
				onDelta(Delta{Reasoning: ev.Delta.Thinking})
			case "input_json_delta":
				if b := blocks[ev.Index]; b != nil {
					b.call.Arguments += ev.Delta.PartialJSON
				}
			}
		case "message_delta":
			if ev.Delta.StopReason != "" {
				out.FinishReason = ev.Delta.StopReason
			}
			out.Usage.OutputTokens = ev.Usage.OutputTokens
		case "message_stop":
			return errStop
		}
		return nil
	})
	if err != nil && err != errStop {
		return nil, err
	}
	idx := make([]int, 0, len(blocks))
	for i := range blocks {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		if b := blocks[i]; b.kind == "tool_use" {
			if strings.TrimSpace(b.call.Arguments) == "" {
				b.call.Arguments = "{}"
			}
			out.ToolCalls = append(out.ToolCalls, b.call)
		}
	}
	out.Content, out.Reasoning = text.String(), reasoning.String()
	return out, nil
}

func nonEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(empty)"
	}
	return s
}
