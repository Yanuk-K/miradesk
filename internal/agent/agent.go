// Package agent runs the research/strategy agent: a streaming tool-calling
// loop over an OpenAI-compatible LLM, emitting protocol events (text chunks,
// reasoning steps, tables, charts, citations) to MiraDesk, MCP or the terminal.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Yanuk-K/miradesk/internal/account"
	"github.com/Yanuk-K/miradesk/internal/links"
	"github.com/Yanuk-K/miradesk/internal/venues/kalshi"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/Yanuk-K/miradesk/internal/calendar"
	"github.com/Yanuk-K/miradesk/internal/fred"
	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/llm"
	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/miramarket"
	"github.com/Yanuk-K/miradesk/internal/opps"
	"github.com/Yanuk-K/miradesk/internal/protocol"
	"github.com/Yanuk-K/miradesk/internal/relations"
	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/runs"
	"github.com/Yanuk-K/miradesk/internal/sec"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/thesis"
	"github.com/Yanuk-K/miradesk/internal/typesafe"
)

// Emitter is the sink for agent output. *protocol.Stream implements it; the
// CLI and MCP have their own implementations.
type Emitter interface {
	Chunk(delta string) error
	Status(eventType, message string, details ...map[string]any) error
	Table(name, desc string, rows []map[string]any) error
	Chart(name, desc string, rows []map[string]any, p protocol.ChartParams) error
	HTML(name, desc, html string) error
	Citations(cs []protocol.Citation) error
	Suggestions(s []string) error
	// FunctionCall hands a client-side function to MiraDesk (get_widget_data,
	// add_generative_widget, …).
	FunctionCall(function string, input map[string]any, extraState map[string]any) error
	Artifact(a protocol.Artifact) error
}

type Deps struct {
	LLM            *llm.Client
	Model          string
	FastModel      string
	ForecastModels []string     // distinct models thesis_forecast samples (>=2)
	Widgets        []WidgetInfo // this backend's widget catalog (for dashboard apps)
	MaxSteps       int
	MaxTokens      int
	Markets        *markets.Hub
	Research       *research.Hub
	Scorer         *research.Scorer
	Store          *store.Store
	Miramarket     *miramarket.CLI
	Runs           *runs.Book    // run history of the Miramarket account
	Account        *account.Book // holdings across the account's wallets
	Theses         *thesis.Repo  // tracked theses (research → forecast → strategy)
	ThesisMonitor  *thesis.Monitor
	Opps           *opps.Repo // opportunity inbox
	OppScanner     *opps.Scanner
	Calendar       *calendar.Calendar
	Kalshi         *kalshi.Client   // public Kalshi quotes (cross-venue checks)
	Links          *links.Labeler   // cached LLM labels of how two questions relate
	Jev            *typesafe.Client // optional TypeSafe System One client
	FRED           *fred.Client
	SEC            *sec.Client
	Relations      *relations.Service // lead/lag measurements + data/relations.json
	PublicURL      string
	// BankrollUSD is the desk's own book for position sizing when the caller
	// gives none and no live Miramarket cash is available (config default 250).
	BankrollUSD float64
}

type Agent struct {
	d       Deps
	tools   []*Tool
	byName  map[string]*Tool
	resumes sync.Map // id -> *suspended
	data    dataStore
}

func New(d Deps) *Agent {
	if d.MaxSteps <= 0 {
		d.MaxSteps = 16
	}
	if d.FRED == nil {
		d.FRED = fred.New(httpx.New(), "")
	}
	if d.SEC == nil {
		d.SEC = sec.New(httpx.New(), "")
	}
	a := &Agent{d: d, byName: map[string]*Tool{}}
	for _, t := range allTools() {
		a.tools = append(a.tools, t)
		a.byName[t.Name] = t
	}
	go a.gcResumes()
	return a
}

func (a *Agent) Tools() []*Tool { return a.tools }

// Input is one /v1/query turn, already converted from the wire shape.
type Input struct {
	Messages []llm.Message // user/assistant history; the last is the new user message
	Widgets  *protocol.WidgetCollection
	Context  string // dashboard widget data / attached context, already rendered
	Model    string
	Deep     bool
	// Live lets miramarket_push start real-money runs (the dock's switch);
	// off, pushes import drafts. MCP and the terminal never set it.
	Live      bool
	Timezone  string
	SessionID string
	// Client is true for MiraDesk requests (enables tools that round-trip
	// through the UI); false for the terminal and MCP.
	Client    bool
	Dashboard *protocol.DashboardInfo
	// ResumeID + ResumeData continue a turn suspended for a client function.
	ResumeID   string
	ResumeData string
}

type suspended struct {
	messages []llm.Message
	callID   string
	model    string
	deep     bool
	widgets  *protocol.WidgetCollection
	at       time.Time
	steps    int
	cites    []protocol.Citation
	toolName string
	sysHash  string
	in       *Input
}

// Run is the per-turn context handed to tools.
type Run struct {
	Ctx       context.Context
	A         *Agent
	Out       Emitter
	In        *Input
	mu        sync.Mutex
	citations []protocol.Citation
	names     map[string]int
	suspend   *suspendRequest
	data      *dataSession
	trace     *runTrace
}

type suspendRequest struct {
	function string
	input    map[string]any
	callID   string
	toolName string
}

var errSuspend = errors.New("suspend for a client function")

// Call is the per-tool-call view of a Run with its own deadline. Its Out
// records the tables and charts the tool emits as datasets.
type Call struct {
	Ctx context.Context
	*Run
	Out  Emitter
	ID   string
	tool string
}

// Suspend ends the turn after this batch and asks the client for widget data;
// the turn resumes when the client calls back with the results.
func (c *Call) Suspend(sources []protocol.DataSourceRequest) error {
	return c.SuspendFunction("get_widget_data", map[string]any{"data_sources": sources})
}

// SuspendFunction ends the turn after this batch with a client function call
// (widget read, dashboard edit, …); the client runs it and re-POSTs with the
// result, which resumes the turn as this tool call's result.
func (c *Call) SuspendFunction(function string, input map[string]any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.suspend != nil {
		return fmt.Errorf("only one client round trip per step (already waiting for %s); call this again next step", c.suspend.function)
	}
	c.suspend = &suspendRequest{function: function, input: input, callID: c.ID, toolName: c.tool}
	return errSuspend
}

// Cite records a web/widget source to show as a citation at the end.
func (r *Run) Cite(c protocol.Citation) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.citations) < 40 {
		r.citations = append(r.citations, c)
	}
}

func (r *Run) CiteWeb(title, url string) {
	if url == "" {
		return
	}
	r.Cite(protocol.Citation{SourceInfo: protocol.SourceInfo{Type: "web", Name: title, Metadata: map[string]any{"url": url, "title": title}, Citable: true},
		Details: []map[string]any{{"title": title, "url": url}}})
}

// Name returns a chat-unique artifact name.
func (r *Run) Name(base string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.names == nil {
		r.names = map[string]int{}
	}
	r.names[base]++
	if n := r.names[base]; n > 1 {
		return fmt.Sprintf("%s (%d)", base, n)
	}
	return base
}

func (r *Run) Status(msg string, details ...map[string]any) {
	_ = r.Out.Status("INFO", msg, details...)
}
func (r *Run) Warn(msg string) { _ = r.Out.Status("WARNING", msg) }

// Configured reports whether an LLM key is set, i.e. whether Handle can answer.
func (a *Agent) Configured() bool { return a.d.LLM.Configured() }

// Handle runs one turn to completion (or suspension for widget data).
func (a *Agent) Handle(ctx context.Context, in *Input, out Emitter) error {
	if !a.d.LLM.Configured() {
		_ = out.Chunk("The LLM is not configured. Set `LLM_API_KEY` (your OpenCode Go key) and restart the server.")
		return nil
	}
	model := in.Model
	if model == "" {
		model = a.d.Model
	}
	run := &Run{Ctx: ctx, A: a, Out: out, In: in}
	session := in.SessionID
	if session == "" {
		session = uuid.NewString()
	}
	run.data = a.data.session(session)

	var msgs []llm.Message
	steps := 0
	var systemHash string
	if in.ResumeID != "" {
		v, ok := a.resumes.LoadAndDelete(in.ResumeID)
		if !ok {
			_ = out.Status("WARNING", "The suspended turn expired; continuing with the returned data as context.")
			in.Context = strings.TrimSpace(in.Context + "\n\nData returned by the client:\n" + in.ResumeData)
		} else {
			s := v.(*suspended)
			msgs, model, steps = s.messages, s.model, s.steps
			systemHash = s.sysHash
			run.citations = s.cites
			// Re-POSTs may omit first-turn fields (timezone, dashboard); keep
			// the original turn's view.
			// Live must still be on: switching it off mid-turn takes effect.
			resumeData, live := in.ResumeData, in.Live
			*in = *s.in
			in.ResumeData, in.Live = resumeData, in.Live && live
			run.In = in
			msgs = append(msgs, llm.Message{Role: "tool", ToolCallID: s.callID, Name: s.toolName, Content: clip(resumeData, 24000)})
		}
	}
	if msgs == nil {
		sys := a.systemPrompt(in)
		systemHash = sha256Hex(sys)
		msgs = append([]llm.Message{{Role: "system", Content: sys}}, in.Messages...)
		if in.Context != "" && len(msgs) > 1 {
			last := &msgs[len(msgs)-1]
			last.Content = last.Content + "\n\n<dashboard_context>\n" + clip(in.Context, 30000) + "\n</dashboard_context>"
		}
		if cat := run.data.catalog(15); cat != "" && len(msgs) > 1 {
			last := &msgs[len(msgs)-1]
			last.Content += "\n\n<datasets>\nResults from earlier in this chat, usable as chart sources:\n" + cat + "</datasets>"
		}
	}

	// Trace the run before the first model call. Tracing is best-effort: a
	// missing or failing store never changes the turn's behaviour.
	var trace *runTrace
	if a.d.Store != nil {
		trace = newRunTrace(a.d.Store, store.NewID("run"))
		run.trace = trace
		trace.start(&store.AgentRun{
			StartedAt:  time.Now(),
			Model:      model,
			SystemHash: systemHash,
			Question:   lastUserQuestion(in),
		})
	}
	var outcome string
	defer func() {
		if trace == nil {
			return
		}
		if outcome == "" {
			outcome = "answered"
		}
		trace.span("outcome", "", "", "", true, 0, outcome)
		trace.finish(int(trace.toolCalls.Load()), outcome)
	}()

	defs := make([]llm.Tool, 0, len(a.tools))
	for _, t := range a.tools {
		if t.ClientOnly && !in.Client {
			continue
		}
		defs = append(defs, llm.Tool{Name: t.Name, Description: t.Description, Parameters: t.Schema})
	}
	var suggestions []string

	if steps >= a.d.MaxSteps {
		steps = a.d.MaxSteps - 1 // a resumed turn always gets a final answer step
	}
	for ; steps < a.d.MaxSteps; steps++ {
		thinking := false
		sf := &suggestionFilter{}
		final := steps == a.d.MaxSteps-1
		if final && steps > 0 {
			msgs = append(msgs, llm.Message{Role: "user", Content: "(system) Tool budget exhausted: answer now with what you have gathered; do not call tools."})
		} else if steps > 0 && steps == a.d.MaxSteps-3 {
			msgs = append(msgs, llm.Message{Role: "user", Content: "(system) Two tool steps left before you must answer. Use them for what the user asked for (e.g. save a requested report with report_save now) and skip optional extras."})
		}
		modelStart := time.Now()
		resp, err := a.d.LLM.Chat(ctx, llm.Request{Model: model, Messages: msgs, Tools: defs, NoTools: final && steps > 0, MaxTokens: a.d.MaxTokens, SessionID: session},
			func(d llm.Delta) {
				if d.Text != "" {
					if t := sf.Feed(d.Text); t != "" {
						_ = out.Chunk(t)
					}
				} else if d.Reasoning != "" && !thinking {
					thinking = true
					_ = out.Status("INFO", "Thinking…")
				}
			})
		if trace != nil {
			if err != nil {
				trace.span("model", model, "", "", false, time.Since(modelStart).Milliseconds(), err.Error())
			} else {
				detail := ""
				if resp != nil && (resp.Usage.InputTokens != 0 || resp.Usage.OutputTokens != 0) {
					detail = fmt.Sprintf("tokens in=%d out=%d", resp.Usage.InputTokens, resp.Usage.OutputTokens)
				}
				trace.span("model", model, "", "", true, time.Since(modelStart).Milliseconds(), detail)
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				outcome = "error: " + ctx.Err().Error()
				return ctx.Err()
			}
			outcome = "error: " + err.Error()
			slog.Error("llm call failed", "model", model, "err", err)
			_ = out.Status("ERROR", "LLM request failed", map[string]any{"error": clip(err.Error(), 400)})
			_ = out.Chunk(fmt.Sprintf("\n\nThe model request failed: `%s`", clip(err.Error(), 300)))
			return nil
		}
		if rest, sug := sf.Finish(); rest != "" || sug != nil {
			if rest != "" {
				_ = out.Chunk(rest)
			}
			if len(sug) > 0 {
				suggestions = sug
			}
		}
		resp.Content = stripSuggestions(resp.Content)
		if len(resp.ToolCalls) == 0 || (final && steps > 0) {
			if strings.TrimSpace(resp.Content) == "" && steps > 0 {
				_ = out.Chunk("(The model returned no final answer within the tool budget. Try a narrower question, raise AGENT_MAX_STEPS, or switch models.)")
			}
			break
		}
		if resp.Content != "" && !strings.HasSuffix(resp.Content, "\n") {
			_ = out.Chunk("\n\n")
		}
		msgs = append(msgs, llm.Message{Role: "assistant", Content: resp.Content, ToolCalls: resp.ToolCalls})
		results := a.execTools(run, resp.ToolCalls)
		if run.suspend != nil {
			id := uuid.NewString()
			// Keep every tool result except the suspended call; it is answered on resume.
			for i, tc := range resp.ToolCalls {
				if tc.ID != run.suspend.callID {
					msgs = append(msgs, llm.Message{Role: "tool", ToolCallID: tc.ID, Name: tc.Name, Content: results[i]})
				}
			}
			saved := *in
			saved.ResumeID, saved.ResumeData = "", ""
			a.resumes.Store(id, &suspended{messages: msgs, callID: run.suspend.callID, toolName: run.suspend.toolName, model: model, deep: in.Deep,
				sysHash: systemHash,
				widgets: in.Widgets, at: time.Now(), steps: steps + 1, cites: run.citations, in: &saved})
			outcome = "suspended"
			return out.FunctionCall(run.suspend.function, run.suspend.input, map[string]any{"mmr_resume": id})
		}
		for i, tc := range resp.ToolCalls {
			msgs = append(msgs, llm.Message{Role: "tool", ToolCallID: tc.ID, Name: tc.Name, Content: results[i]})
		}
	}
	outcome = "answered"
	_ = out.Citations(dedupeCitations(run.citations))
	if len(suggestions) > 0 {
		_ = out.Suggestions(suggestions)
	}
	return nil
}

// execTools runs a batch of tool calls concurrently (bounded) and returns
// their JSON results in call order.
func (a *Agent) execTools(run *Run, calls []llm.ToolCall) []string {
	results := make([]string, len(calls))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, tc := range calls {
		wg.Add(1)
		go func(i int, tc llm.ToolCall) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = a.callTool(run, tc)
		}(i, tc)
	}
	wg.Wait()
	return results
}

func (a *Agent) callTool(run *Run, tc llm.ToolCall) (result string) {
	start := time.Now()
	if run.trace != nil {
		run.trace.toolCalls.Add(1)
	}
	var failErr error
	defer func() {
		if p := recover(); p != nil {
			slog.Error("tool panic", "tool", tc.Name, "panic", p)
			failErr = fmt.Errorf("internal error in %s", tc.Name)
			result = jsonErr(failErr)
		}
		if run.trace != nil {
			detail := ""
			if failErr != nil {
				detail = failErr.Error()
			}
			run.trace.span("tool", tc.Name, traceArgsHash(tc.Arguments), tc.Arguments, failErr == nil, time.Since(start).Milliseconds(), detail)
		}
	}()
	t := a.byName[tc.Name]
	if t == nil || (t.ClientOnly && !run.In.Client) {
		failErr = fmt.Errorf("unknown tool %q", tc.Name)
		return jsonErr(failErr)
	}
	args := json.RawMessage(tc.Arguments)
	if !json.Valid(args) {
		args = json.RawMessage(repairJSON(tc.Arguments))
		if !json.Valid(args) {
			failErr = fmt.Errorf("arguments were not valid JSON: %s", clip(tc.Arguments, 200))
			return jsonErr(failErr)
		}
	}
	label := t.Label
	if label == "" {
		label = t.Name
	}
	run.Status(label, argDetails(args))
	ctx, cancel := context.WithTimeout(run.Ctx, t.timeout())
	defer cancel()
	capture := &captureEmitter{Emitter: run.Out, sess: run.data}
	call := &Call{Ctx: ctx, Run: run, Out: capture, ID: tc.ID, tool: tc.Name}
	v, err := t.Handler(call, args)
	if errors.Is(err, errSuspend) {
		return ""
	}
	if err != nil {
		failErr = err
		slog.Warn("tool error", "tool", tc.Name, "err", err, "dur", time.Since(start))
		_ = run.Out.Status("WARNING", fmt.Sprintf("%s failed: %s", label, clip(err.Error(), 200)))
		return jsonErr(err)
	}
	slog.Debug("tool ok", "tool", tc.Name, "dur", time.Since(start))
	b, err := json.Marshal(v)
	if err != nil {
		failErr = err
		return jsonErr(err)
	}
	if !run.In.Client { // only the MiraDesk chat can chart datasets
		return clip(string(b), t.maxChars())
	}
	return withDatasets(clip(string(b), t.maxChars()), capture.added)
}

func lastUserQuestion(in *Input) string {
	for i := len(in.Messages) - 1; i >= 0; i-- {
		if in.Messages[i].Role == "user" {
			return in.Messages[i].Content
		}
	}
	return ""
}

func jsonErr(err error) string {
	b, _ := json.Marshal(map[string]string{"error": err.Error()})
	return string(b)
}

func argDetails(args json.RawMessage) map[string]any {
	var m map[string]any
	if json.Unmarshal(args, &m) != nil || len(m) == 0 {
		return nil
	}
	for k, v := range m {
		if s, ok := v.(string); ok && len(s) > 160 {
			m[k] = s[:160] + "…"
		}
		if _, ok := v.(map[string]any); ok {
			b, _ := json.Marshal(v)
			m[k] = clip(string(b), 160)
		}
		if _, ok := v.([]any); ok {
			b, _ := json.Marshal(v)
			m[k] = clip(string(b), 160)
		}
	}
	return m
}

// repairJSON fixes the most common LLM argument glitches (trailing text,
// unterminated object).
func repairJSON(s string) string {
	s = strings.TrimSpace(llm.ExtractJSON(s))
	if strings.Count(s, "{") > strings.Count(s, "}") {
		s += strings.Repeat("}", strings.Count(s, "{")-strings.Count(s, "}"))
	}
	if s == "" {
		return "{}"
	}
	return s
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	// A truncated JSON document is unparseable and silently incomplete; return a
	// valid envelope instead so a client knows the answer was cut for size.
	if t := strings.TrimSpace(s); strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") {
		note, _ := json.Marshal(map[string]any{
			"error":  "payload_too_large",
			"bytes":  len(s),
			"cap":    n,
			"detail": "The result exceeded this tool's size cap and was cut off, so it is not returned. Ask for fewer rows (limit/offset) or a narrower query.",
		})
		return string(note)
	}
	return s[:n] + "…[truncated]"
}

func dedupeCitations(cs []protocol.Citation) []protocol.Citation {
	seen := map[string]bool{}
	var out []protocol.Citation
	for _, c := range cs {
		k := c.SourceInfo.Type + "|" + c.SourceInfo.Name + "|" + fmt.Sprint(c.SourceInfo.Metadata["url"]) + c.SourceInfo.WidgetID
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, c)
	}
	return out
}

func (a *Agent) gcResumes() {
	for range time.Tick(5 * time.Minute) {
		a.resumes.Range(func(k, v any) bool {
			if time.Since(v.(*suspended).at) > 30*time.Minute {
				a.resumes.Delete(k)
			}
			return true
		})
	}
}

// MiramarketAvailable reports whether the Miramarket CLI can be run.
func (a *Agent) MiramarketAvailable() error { return a.d.Miramarket.Available() }

// ExternalTools lists the tools usable without the MiraDesk client (MCP).
func (a *Agent) ExternalTools() []*Tool {
	var out []*Tool
	for _, t := range a.tools {
		if !t.ClientOnly {
			out = append(out, t)
		}
	}
	return out
}

// CallTool runs one tool outside a chat turn (MCP). Tables/charts the tool
// emits go to out; the JSON result is returned.
func (a *Agent) CallTool(ctx context.Context, name string, args json.RawMessage, out Emitter) (string, bool) {
	t := a.byName[name]
	if t == nil || t.ClientOnly {
		return jsonErr(fmt.Errorf("unknown tool %q", name)), true
	}
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage("{}")
	}
	run := &Run{Ctx: ctx, A: a, Out: out, In: &Input{}, data: &dataSession{charts: map[string]protocol.Artifact{}}}
	res := a.callTool(run, llm.ToolCall{ID: "mcp", Name: name, Arguments: string(args)})
	return res, strings.HasPrefix(res, `{"error":`)
}
