// Package protocol is the agent wire protocol between the server and the MiraDesk UI:
// POST /v1/query with the chat history and dashboard context, answered by a
// stream of server-sent events (text chunks, reasoning steps, artifacts,
// citations, follow-up suggestions). When the agent needs the client (to read
// a widget or edit the dashboard) it emits a function_call and ends the
// stream; the client runs it and re-POSTs with a tool message.
package protocol

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/google/uuid"
)

// ---- Request side (QueryRequest) ----

type QueryRequest struct {
	Messages  []RawMessage      `json:"messages"`
	Widgets   *WidgetCollection `json:"widgets,omitempty"` // primary = attached, secondary = on the open tab
	Dashboard *DashboardInfo    `json:"dashboard,omitempty"`
	Model     string            `json:"model,omitempty"` // one of the models listed at /v1/agent
	Deep      bool              `json:"deep,omitempty"`  // deep research mode
	Live      bool              `json:"live,omitempty"`  // dock switch: miramarket_push starts real-money runs instead of drafts
	Timezone  string            `json:"timezone,omitempty"`
	// Focus is the part of a chat chart the user zoomed into or selected.
	Focus *ChartFocus `json:"focus,omitempty"`
}

type ChartFocus struct {
	Chart  string           `json:"chart"`
	X      []any            `json:"x_range,omitempty"`
	Y      []any            `json:"y_range,omitempty"`
	Points []map[string]any `json:"points,omitempty"`
}

// Context renders the focus for the model.
func (f *ChartFocus) Context() string {
	if f == nil || f.Chart == "" {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<chart_focus>\nThe user is looking at part of the chart %q:", f.Chart)
	if len(f.X) == 2 {
		fmt.Fprintf(&b, " x from %v to %v;", f.X[0], f.X[1])
	}
	if len(f.Y) == 2 {
		fmt.Fprintf(&b, " y from %v to %v;", f.Y[0], f.Y[1])
	}
	if len(f.Points) > 0 {
		pts := f.Points
		if len(pts) > 30 {
			pts = pts[:30]
		}
		js, _ := json.Marshal(pts)
		fmt.Fprintf(&b, " %d selected point(s): %s", len(f.Points), js)
	}
	b.WriteString("\nAnswer about that range when the question refers to it (\"here\", \"this drop\").\n</chart_focus>")
	return b.String()
}

// RawMessage is either a human/ai chat message or a tool (function-call
// result) message. We keep both shapes in one struct.
type RawMessage struct {
	Role    string          `json:"role"` // human | ai | tool
	Content json.RawMessage `json:"content,omitempty"`
	AgentID string          `json:"agent_id,omitempty"`

	// tool-result fields
	Function       string            `json:"function,omitempty"`
	InputArguments map[string]any    `json:"input_arguments,omitempty"`
	Data           []json.RawMessage `json:"data,omitempty"`
	ExtraState     map[string]any    `json:"extra_state,omitempty"`
}

// Text returns the message content as plain text. AI messages that encode a
// function call ({"function":..,"input_arguments":..}) return "", true.
func (m RawMessage) Text() (text string, isFunctionCall bool) {
	if len(m.Content) == 0 {
		return "", false
	}
	var s string
	if err := json.Unmarshal(m.Content, &s); err != nil {
		// Non-string content: object function call.
		var fc struct {
			Function string `json:"function"`
		}
		if json.Unmarshal(m.Content, &fc) == nil && fc.Function != "" {
			return "", true
		}
		return string(m.Content), false
	}
	trimmed := strings.TrimSpace(s)
	if strings.HasPrefix(trimmed, "{") && strings.Contains(trimmed, `"function"`) {
		var fc struct {
			Function       string         `json:"function"`
			InputArguments map[string]any `json:"input_arguments"`
		}
		if json.Unmarshal([]byte(trimmed), &fc) == nil && fc.Function != "" && fc.InputArguments != nil {
			return "", true
		}
	}
	return s, false
}

type WidgetCollection struct {
	Primary   []Widget `json:"primary"`
	Secondary []Widget `json:"secondary"`
	Extra     []Widget `json:"extra"`
}

type Widget struct {
	UUID        string         `json:"uuid"`
	Origin      string         `json:"origin"`
	WidgetID    string         `json:"widget_id"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Params      []WidgetParam  `json:"params"`
	Source      string         `json:"source,omitempty"`
	Category    string         `json:"category,omitempty"`
	SubCategory string         `json:"sub_category,omitempty"`
	Columns     []string       `json:"columns,omitempty"`
	Metadata    map[string]any `json:"metadata,omitempty"`
}

type WidgetParam struct {
	Name          string `json:"name"`
	Type          string `json:"type"`
	Description   string `json:"description"`
	DefaultValue  any    `json:"default_value,omitempty"`
	CurrentValue  any    `json:"current_value,omitempty"`
	ExecutedValue any    `json:"executed_value,omitempty"`
	MultiSelect   bool   `json:"multi_select,omitempty"`
	Options       []any  `json:"options,omitempty"`
}

type DashboardInfo struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	CurrentTabID   string `json:"current_tab_id,omitempty"`
	CurrentTabName string `json:"current_tab_name,omitempty"`
	Tabs           []struct {
		TabID   string `json:"tab_id"`
		TabName string `json:"tab_name,omitempty"`
		Widgets []struct {
			WidgetUUID string `json:"widget_uuid"`
			Name       string `json:"name"`
		} `json:"widgets,omitempty"`
	} `json:"tabs,omitempty"`
}

// ---- Response side (SSE events) ----

type ChartParams struct {
	ChartType       string   `json:"chartType"` // line | bar | scatter | pie | donut
	XKey            string   `json:"xKey,omitempty"`
	YKey            []string `json:"yKey,omitempty"`
	AngleKey        string   `json:"angleKey,omitempty"`
	CalloutLabelKey string   `json:"calloutLabelKey,omitempty"`
}

type Artifact struct {
	Type        string       `json:"type"` // text | table | chart | html | app
	Name        string       `json:"name"`
	Description string       `json:"description"`
	UUID        string       `json:"uuid"`
	Content     any          `json:"content,omitempty"` // string or []map[string]any
	ChartParams *ChartParams `json:"chart_params,omitempty"`
	// Figure is a ready Plotly figure ({data, layout}) for type "chart";
	// when set it wins over ChartParams, and Content keeps the source rows.
	Figure any `json:"figure,omitempty"`
	// type "app": a dashboard template (apps.json shape) the user can open.
	App any `json:"app,omitempty"`
}

type Citation struct {
	ID         string           `json:"id"`
	SourceInfo SourceInfo       `json:"source_info"`
	Details    []map[string]any `json:"details,omitempty"`
}

type SourceInfo struct {
	Type        string         `json:"type"` // widget | direct retrieval | web | artifact
	UUID        string         `json:"uuid,omitempty"`
	Origin      string         `json:"origin,omitempty"`
	WidgetID    string         `json:"widget_id,omitempty"`
	Name        string         `json:"name,omitempty"`
	Description string         `json:"description,omitempty"`
	Metadata    map[string]any `json:"metadata"`
	Citable     bool           `json:"citable"`
}

type DataSourceRequest struct {
	WidgetUUID string         `json:"widget_uuid"`
	Origin     string         `json:"origin"`
	ID         string         `json:"id"`
	InputArgs  map[string]any `json:"input_args"`
}

// Stream writes protocol SSE events. Safe for concurrent use.
type Stream struct {
	mu sync.Mutex
	w  http.ResponseWriter
	f  http.Flusher
}

func NewStream(w http.ResponseWriter) *Stream {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	f, _ := w.(http.Flusher)
	w.WriteHeader(http.StatusOK)
	return &Stream{w: w, f: f}
}

func (s *Stream) send(event string, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", event, b); err != nil {
		return err
	}
	if s.f != nil {
		s.f.Flush()
	}
	return nil
}

// Ping writes an SSE comment to keep proxies from timing out idle streams.
func (s *Stream) Ping() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := fmt.Fprint(s.w, ": ping\n\n"); err != nil {
		return err
	}
	if s.f != nil {
		s.f.Flush()
	}
	return nil
}

func (s *Stream) Chunk(delta string) error {
	if delta == "" {
		return nil
	}
	return s.send("chunk", map[string]string{"delta": delta})
}

// Status emits a reasoning step ("INFO" | "WARNING" | "ERROR").
func (s *Stream) Status(eventType, message string, details ...map[string]any) error {
	d := map[string]any{"eventType": eventType, "message": message, "group": "reasoning", "hidden": false}
	if len(details) > 0 && details[0] != nil {
		d["details"] = []map[string]any{details[0]}
	}
	return s.send("status", d)
}

func (s *Stream) Artifact(a Artifact) error {
	if a.UUID == "" {
		a.UUID = uuid.NewString()
	}
	if a.Description == "" {
		a.Description = a.Name
	}
	return s.send("artifact", a)
}

func (s *Stream) Table(name, desc string, rows []map[string]any) error {
	return s.Artifact(Artifact{Type: "table", Name: name, Description: desc, Content: rows})
}

func (s *Stream) Chart(name, desc string, rows []map[string]any, p ChartParams) error {
	return s.Artifact(Artifact{Type: "chart", Name: name, Description: desc, Content: rows, ChartParams: &p})
}

func (s *Stream) HTML(name, desc, html string) error {
	return s.Artifact(Artifact{Type: "html", Name: name, Description: desc, Content: html})
}

func (s *Stream) Citations(cs []Citation) error {
	if len(cs) == 0 {
		return nil
	}
	for i := range cs {
		if cs[i].ID == "" {
			cs[i].ID = uuid.NewString()
		}
		if cs[i].SourceInfo.Metadata == nil {
			cs[i].SourceInfo.Metadata = map[string]any{}
		}
	}
	return s.send("citations", map[string]any{"citations": cs})
}

func (s *Stream) Suggestions(sug []string) error {
	if len(sug) == 0 {
		return nil
	}
	return s.send("suggestions", map[string]any{"suggestions": sug})
}

// FunctionCall asks the client to run a client-side function
// (add_generative_widget, …). Like get_widget_data, the stream must end
// afterwards; the client re-POSTs with a tool message carrying the result and
// our extra_state.
func (s *Stream) FunctionCall(function string, input map[string]any, extraState map[string]any) error {
	d := map[string]any{"function": function, "input_arguments": input}
	if extraState != nil {
		d["extra_state"] = extraState
	}
	return s.send("function_call", d)
}

// GetWidgetData asks the client to fetch widget data and call /v1/query again
// with a tool message. The connection must be closed right after.
func (s *Stream) GetWidgetData(sources []DataSourceRequest, extraState map[string]any) error {
	d := map[string]any{
		"function":        "get_widget_data",
		"input_arguments": map[string]any{"data_sources": sources},
	}
	if extraState != nil {
		d["extra_state"] = extraState
	}
	return s.send("function_call", d)
}
