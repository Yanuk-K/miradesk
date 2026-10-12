package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
)

// ---- OpenAI chat-completions wire types ----

type oaMessage struct {
	Role       string       `json:"role"`
	Content    any          `json:"content"`
	ToolCalls  []oaToolCall `json:"tool_calls,omitempty"`
	ToolCallID string       `json:"tool_call_id,omitempty"`
	Name       string       `json:"name,omitempty"`
}

type oaToolCall struct {
	Index    *int   `json:"index,omitempty"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type oaTool struct {
	Type     string `json:"type"`
	Function Tool   `json:"function"`
}

type oaRequest struct {
	Model         string      `json:"model"`
	Messages      []oaMessage `json:"messages"`
	Tools         []oaTool    `json:"tools,omitempty"`
	ToolChoice    string      `json:"tool_choice,omitempty"`
	MaxTokens     int         `json:"max_tokens,omitempty"`
	Temperature   *float64    `json:"temperature,omitempty"`
	Stream        bool        `json:"stream"`
	StreamOptions any         `json:"stream_options,omitempty"`
	RespFormat    any         `json:"response_format,omitempty"`
}

type oaChunk struct {
	Choices []struct {
		Delta struct {
			Content          string       `json:"content"`
			ReasoningContent string       `json:"reasoning_content"`
			Reasoning        string       `json:"reasoning"`
			ToolCalls        []oaToolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (c *Client) chatCompletions(ctx context.Context, req Request, onDelta func(Delta)) (*Response, error) {
	body := oaRequest{
		Model:         req.Model,
		MaxTokens:     req.MaxTokens,
		Temperature:   req.Temperature,
		Stream:        true,
		StreamOptions: map[string]bool{"include_usage": true},
	}
	if req.JSON {
		body.RespFormat = map[string]string{"type": "json_object"}
	}
	for _, m := range req.Messages {
		om := oaMessage{Role: m.Role, Content: m.Content, ToolCallID: m.ToolCallID, Name: m.Name}
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			if m.Content == "" {
				om.Content = nil
			}
			for _, tc := range m.ToolCalls {
				var otc oaToolCall
				otc.ID, otc.Type = tc.ID, "function"
				otc.Function.Name, otc.Function.Arguments = tc.Name, tc.Arguments
				om.ToolCalls = append(om.ToolCalls, otc)
			}
		}
		if m.Role == "tool" {
			om.Name = ""
		}
		body.Messages = append(body.Messages, om)
	}
	for _, t := range req.Tools {
		body.Tools = append(body.Tools, oaTool{Type: "function", Function: t})
	}
	if len(body.Tools) > 0 {
		body.ToolChoice = "auto"
		if req.NoTools {
			body.ToolChoice = "none"
		}
	}

	payload, _ := json.Marshal(body)
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	c.setHeaders(hreq.Header, req.SessionID)
	resp, err := c.HTTP.Do(hreq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("llm %s: HTTP %d: %s", req.Model, resp.StatusCode, strings.TrimSpace(string(b)))
	}

	out := &Response{}
	var text, reasoning strings.Builder
	calls := map[int]*ToolCall{}
	lastIdx := 0
	ct := resp.Header.Get("Content-Type")
	if !strings.Contains(ct, "event-stream") {
		// Some gateways ignore stream=true; accept a plain JSON response.
		return decodeNonStreamChat(resp.Body, onDelta)
	}
	err = readSSE(resp.Body, func(_, data string) error {
		if data == "[DONE]" {
			return errStop
		}
		var ch oaChunk
		if err := json.Unmarshal([]byte(data), &ch); err != nil {
			return nil // tolerate keepalive / non-JSON comments
		}
		if ch.Error != nil {
			return fmt.Errorf("llm stream error: %s", ch.Error.Message)
		}
		if ch.Usage != nil {
			out.Usage = Usage{InputTokens: ch.Usage.PromptTokens, OutputTokens: ch.Usage.CompletionTokens}
		}
		for _, choice := range ch.Choices {
			d := choice.Delta
			if r := d.ReasoningContent + d.Reasoning; r != "" {
				reasoning.WriteString(r)
				onDelta(Delta{Reasoning: r})
			}
			if d.Content != "" {
				text.WriteString(d.Content)
				onDelta(Delta{Text: d.Content})
			}
			for _, tc := range d.ToolCalls {
				// Providers that omit `index` continue the current call until a
				// new call id appears.
				idx := lastIdx
				if tc.Index != nil {
					idx = *tc.Index
				} else if cur, ok := calls[lastIdx]; ok && tc.ID != "" && cur.ID != "" && cur.ID != tc.ID {
					idx = len(calls)
				}
				lastIdx = idx
				cur, ok := calls[idx]
				if !ok {
					cur = &ToolCall{}
					calls[idx] = cur
				}
				if tc.ID != "" {
					cur.ID = tc.ID
				}
				if tc.Function.Name != "" {
					cur.Name += tc.Function.Name
				}
				cur.Arguments += tc.Function.Arguments
			}
			if choice.FinishReason != "" {
				out.FinishReason = choice.FinishReason
			}
		}
		return nil
	})
	if err != nil && err != errStop {
		return nil, err
	}
	out.Content, out.Reasoning = text.String(), reasoning.String()
	out.ToolCalls = sortedCalls(calls)
	return out, nil
}

func decodeNonStreamChat(r io.Reader, onDelta func(Delta)) (*Response, error) {
	var full struct {
		Choices []struct {
			Message struct {
				Content          string       `json:"content"`
				ReasoningContent string       `json:"reasoning_content"`
				ToolCalls        []oaToolCall `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.NewDecoder(r).Decode(&full); err != nil {
		return nil, err
	}
	out := &Response{Usage: Usage{InputTokens: full.Usage.PromptTokens, OutputTokens: full.Usage.CompletionTokens}}
	if len(full.Choices) > 0 {
		m := full.Choices[0].Message
		out.Content, out.Reasoning, out.FinishReason = m.Content, m.ReasoningContent, full.Choices[0].FinishReason
		for _, tc := range m.ToolCalls {
			out.ToolCalls = append(out.ToolCalls, ToolCall{ID: tc.ID, Name: tc.Function.Name, Arguments: tc.Function.Arguments})
		}
		if out.Content != "" {
			onDelta(Delta{Text: out.Content})
		}
	}
	return out, nil
}

func sortedCalls(m map[int]*ToolCall) []ToolCall {
	idx := make([]int, 0, len(m))
	for i := range m {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	out := make([]ToolCall, 0, len(idx))
	for n, i := range idx {
		tc := *m[i]
		if tc.Name == "" {
			continue
		}
		if tc.ID == "" {
			tc.ID = fmt.Sprintf("call_%d", n)
		}
		if strings.TrimSpace(tc.Arguments) == "" {
			tc.Arguments = "{}"
		}
		out = append(out, tc)
	}
	return out
}

var errStop = fmt.Errorf("stop")

// readSSE parses a text/event-stream body, invoking fn(event, data) per
// dispatched event. Returning errStop ends parsing cleanly.
func readSSE(r io.Reader, fn func(event, data string) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 8<<20)
	var event string
	var data strings.Builder
	dispatch := func() error {
		if data.Len() == 0 {
			event = ""
			return nil
		}
		d := strings.TrimSuffix(data.String(), "\n")
		data.Reset()
		ev := event
		event = ""
		return fn(ev, d)
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if err := dispatch(); err != nil {
				return err
			}
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(line[6:])
		case strings.HasPrefix(line, "data:"):
			data.WriteString(strings.TrimPrefix(line[5:], " "))
			data.WriteByte('\n')
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return dispatch()
}
