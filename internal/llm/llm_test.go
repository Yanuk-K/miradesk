package llm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMessagesProtocolToolUse(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/messages" || r.Header.Get("x-api-key") != "k" || r.Header.Get("anthropic-version") == "" {
			http.Error(w, "bad request "+r.URL.Path, 400)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ev := range []string{
			`{"type":"message_start","message":{"usage":{"input_tokens":12}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Checking "}}`,
			`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"tu_1","name":"hyperliquid_perps"}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"sort_by\":"}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"volume\"}"}}`,
			`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":7}}`,
			`{"type":"message_stop"}`,
		} {
			fmt.Fprintf(w, "event: x\ndata: %s\n\n", ev)
		}
	}))
	defer srv.Close()
	c := New(srv.URL, "k", "test", 5*time.Second)
	var streamed strings.Builder
	resp, err := c.Chat(t.Context(), Request{Model: "qwen3.8-max", MaxTokens: 100, Messages: []Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "hi"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "a", Name: "x", Arguments: `{}`}}},
		{Role: "tool", ToolCallID: "a", Content: "result"},
		{Role: "user", Content: "next"},
	}, Tools: []Tool{{Name: "hyperliquid_perps", Description: "d", Parameters: json.RawMessage(`{"type":"object"}`)}}},
		func(d Delta) { streamed.WriteString(d.Text) })
	if err != nil {
		t.Fatal(err)
	}
	if streamed.String() != "Checking " || len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Arguments != `{"sort_by":"volume"}` || resp.Usage.OutputTokens != 7 {
		t.Fatalf("unexpected response %+v streamed=%q", resp, streamed.String())
	}
	if got["system"] != "sys" {
		t.Fatalf("system not hoisted: %v", got["system"])
	}
	msgs := got["messages"].([]any)
	// user, assistant(tool_use), user(tool_result + text merged)
	if len(msgs) != 3 || msgs[2].(map[string]any)["role"] != "user" || len(msgs[2].(map[string]any)["content"].([]any)) != 2 {
		b, _ := json.Marshal(msgs)
		t.Fatalf("bad message folding: %s", b)
	}
}

func TestProtocolSelection(t *testing.T) {
	c := New("http://x", "", "", time.Second)
	for model, want := range map[string]Protocol{"kimi-k3": ProtoChat, "glm-5.3": ProtoChat, "deepseek-v4-pro": ProtoChat, "qwen3.8-max": ProtoMessages, "minimax-m3": ProtoMessages, "claude-haiku-5-5": ProtoMessages} {
		if got := c.ProtocolFor(model); got != want {
			t.Errorf("%s: got %s want %s", model, got, want)
		}
	}
}

func TestExtractJSON(t *testing.T) {
	for in, want := range map[string]string{
		"```json\n{\"a\":1}\n```":          `{"a":1}`,
		"Sure! {\"a\":{\"b\":\"}\"}} done": `{"a":{"b":"}"}}`,
		"[1,2] trailing":                   `[1,2]`,
	} {
		if got := ExtractJSON(in); got != want {
			t.Errorf("ExtractJSON(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestChatToolCallsWithoutIndex(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, d := range []string{
			`{"choices":[{"delta":{"tool_calls":[{"id":"a","function":{"name":"foo","arguments":"{\"x\":"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"1}"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"id":"b","function":{"name":"bar","arguments":"{}"}}]}}]}`,
		} {
			fmt.Fprintf(w, "data: %s\n\n", d)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	resp, err := New(srv.URL, "k", "t", 5*time.Second).Chat(t.Context(), Request{Model: "kimi-k3"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.ToolCalls) != 2 || resp.ToolCalls[0].Name != "foo" || resp.ToolCalls[0].Arguments != `{"x":1}` || resp.ToolCalls[1].Name != "bar" {
		t.Fatalf("calls = %+v", resp.ToolCalls)
	}
}

// OpenCode Go rejects some models (e.g. deepseek) without x-opencode-session;
// background Complete calls must send the client's default session.
func TestCompleteSendsSession(t *testing.T) {
	var sessions []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sessions = append(sessions, r.Header.Get("x-opencode-session"))
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"{}\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	c := New(srv.URL, "k", "test", 5*time.Second)
	if _, err := c.Complete(t.Context(), "deepseek-v4-flash", "s", "u", true); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Chat(t.Context(), Request{Model: "deepseek-v4-flash", SessionID: "chat-1", Messages: []Message{{Role: "user", Content: "u"}}}, nil); err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 || sessions[0] == "" || sessions[0] != c.Session || sessions[1] != "chat-1" {
		t.Fatalf("sessions: %q (default %q)", sessions, c.Session)
	}
}
