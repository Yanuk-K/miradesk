// Package server wires the HTTP surface: the MiraDesk UI, the agent
// (/v1/agent + streaming /v1/query), the widget backend (widgets.json,
// apps.json, widget endpoints), MCP and a few helper routes.
package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/agent"
	"github.com/Yanuk-K/miradesk/internal/config"
	"github.com/Yanuk-K/miradesk/internal/llm"
	"github.com/Yanuk-K/miradesk/internal/protocol"
	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/stream"
	"github.com/Yanuk-K/miradesk/internal/ui"
	"github.com/Yanuk-K/miradesk/internal/widgets"
)

type Server struct {
	MCP     http.Handler // optional MCP Streamable HTTP endpoint
	Cfg     config.Config
	Agent   *agent.Agent
	Widgets *widgets.Server
	Store   *store.Store
	Res     *research.Hub
	Stream  *stream.Hub // live venue data over SSE (nil disables /v1/stream)
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"status": "ok", "time": time.Now().UTC()})
	})
	mux.HandleFunc("GET /status", s.auth(s.index))
	(&ui.Server{Store: s.Store, AuthNeeded: len(s.Cfg.APIKeys) > 0}).Register(mux, s.auth)
	mux.HandleFunc("GET /v1/agent", s.auth(s.agentInfo))
	mux.HandleFunc("POST /v1/query", s.auth(s.query))
	mux.HandleFunc("GET /v1/stream", s.auth(s.streamSSE))
	if s.MCP != nil {
		mux.HandleFunc("/mcp", s.auth(s.originGuard(s.MCP.ServeHTTP)))
	}
	mux.HandleFunc("GET /reports/{id}", s.auth(s.reportRaw))
	s.Widgets.Register(mux, s.auth)
	return s.cors(logRequests(mux))
}

// ---- middleware ----

func (s *Server) cors(next http.Handler) http.Handler {
	allowAll := slices.Contains(s.Cfg.AllowedOrigin, "*")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && (allowAll || slices.Contains(s.Cfg.AllowedOrigin, origin) || isLoopbackOrigin(origin)) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-API-KEY, Accept, X-Trace-Id, Mcp-Protocol-Version, Mcp-Session-Id")
			w.Header().Set("Access-Control-Expose-Headers", "X-Trace-Id")
			w.Header().Set("Access-Control-Max-Age", "600")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// originGuard rejects browser requests from origins we don't trust (MCP's
// required DNS-rebinding protection). Non-browser clients send no Origin.
func (s *Server) originGuard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if o := r.Header.Get("Origin"); o != "" && !slices.Contains(s.Cfg.AllowedOrigin, "*") && !slices.Contains(s.Cfg.AllowedOrigin, o) && !isLoopbackOrigin(o) {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		h(w, r)
	}
}

// isLoopbackOrigin matches http(s)://localhost or 127.0.0.1 on any port,
// by exact hostname (a prefix match would accept localhost.attacker.com).
func isLoopbackOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	h := u.Hostname()
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

// auth enforces MMR_API_KEYS when configured. Accepts "Authorization:
// Bearer <key>", "X-API-KEY: <key>" or ?api_key=<key>.
func (s *Server) auth(h http.HandlerFunc) http.HandlerFunc {
	if len(s.Cfg.APIKeys) == 0 {
		return h
	}
	return func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if got == "" {
			got = r.Header.Get("X-API-KEY")
		}
		if got == "" {
			got = r.URL.Query().Get("api_key")
		}
		for _, k := range s.Cfg.APIKeys {
			if got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(k)) == 1 {
				h(w, r)
				return
			}
		}
		writeJSON(w, http.StatusUnauthorized, map[string]string{"detail": "missing or invalid API key"})
	}
}

type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (r *statusRecorder) WriteHeader(c int) { r.code = c; r.ResponseWriter.WriteHeader(c) }
func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, code: 200}
		next.ServeHTTP(rec, r)
		if r.URL.Path != "/health" {
			slog.Info("http", "method", r.Method, "path", r.URL.Path, "status", rec.code, "dur", time.Since(start).Round(time.Millisecond))
		}
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// ---- routes ----

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{
		"name":           "MiraDesk",
		"ui":             s.Cfg.PublicURL + "/",
		"mcp":            s.Cfg.PublicURL + "/mcp",
		"llm":            map[string]any{"base_url": s.Cfg.LLMBaseURL, "model": s.Cfg.LLMModel, "configured": s.Cfg.LLMAPIKey != ""},
		"web_search":     s.Res.SearchProvider(),
		"jev":            s.Cfg.TypesafeKey != "",
		"fred_api_key":   s.Cfg.FREDAPIKey != "",
		"sec_configured": s.Cfg.SECUserAgent != "",
		"miramarket_cli": map[string]any{"command": s.Cfg.MiramarketCLI, "available": s.Agent.MiramarketAvailable() == nil},
		"auth_required":  len(s.Cfg.APIKeys) > 0,
		"tools":          len(s.Agent.Tools()),
	})
}

// agentInfo describes the agent for the chat dock (name and model picker).
func (s *Server) agentInfo(w http.ResponseWriter, r *http.Request) {
	models := []map[string]string{}
	for _, m := range s.Cfg.LLMModels {
		models = append(models, map[string]string{"id": m, "name": m})
	}
	writeJSON(w, 200, map[string]any{
		"name":        "Miramarket Research",
		"description": "Research Polymarket, Hyperliquid perps and tokenized stocks: market data, macro and filings, news & social sentiment, charts and reports. Builds, backtests and drafts Miramarket strategies.",
		"models":      models,
		"default":     s.Cfg.LLMModel,
		"configured":  s.Cfg.LLMAPIKey != "",
	})
}

func (s *Server) reportRaw(w http.ResponseWriter, r *http.Request) {
	rep, err := s.Store.GetReport(r.Context(), r.PathValue("id"))
	if err != nil {
		writeJSON(w, 404, map[string]string{"detail": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	fmt.Fprintf(w, "# %s\n\n%s\n", rep.Title, rep.Markdown)
}

func (s *Server) query(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 32<<20)
	var req protocol.QueryRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) == 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"detail": fmt.Sprintf("invalid query: %v", err)})
		return
	}
	in := &agent.Input{Widgets: req.Widgets, Timezone: req.Timezone, Client: true, Dashboard: req.Dashboard, Deep: req.Deep, Live: req.Live}
	if trace := r.Header.Get("X-Trace-Id"); trace != "" {
		in.SessionID = trace
		w.Header().Set("X-Trace-Id", trace)
	}
	if slices.Contains(s.Cfg.LLMModels, req.Model) {
		in.Model = req.Model
	}
	stream := protocol.NewStream(w)
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
	pingDone := make(chan struct{})
	// The keepalive goroutine must be gone before the handler returns: the
	// ResponseWriter is recycled afterwards.
	defer func() { cancel(); <-pingDone }()
	go func() {
		defer close(pingDone)
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if stream.Ping() != nil {
					return
				}
			}
		}
	}()

	msgs := req.Messages
	last := msgs[len(msgs)-1]
	var extraContext []string
	if last.Role == "tool" {
		data := RenderToolData(last)
		if id, ok := last.ExtraState["mmr_resume"].(string); ok && id != "" {
			in.ResumeID, in.ResumeData = id, data
		} else {
			extraContext = append(extraContext, "Data from the widgets the user attached:\n"+data)
		}
		msgs = msgs[:len(msgs)-1]
	} else if last.Role == "human" && req.Widgets != nil && len(req.Widgets.Primary) > 0 {
		// Fetch explicitly attached widgets first; the client calls back with a tool message.
		var sources []protocol.DataSourceRequest
		for _, wd := range req.Widgets.Primary {
			args := map[string]any{}
			for _, p := range wd.Params {
				if p.CurrentValue != nil {
					args[p.Name] = p.CurrentValue
				} else if p.DefaultValue != nil {
					args[p.Name] = p.DefaultValue
				}
			}
			sources = append(sources, protocol.DataSourceRequest{WidgetUUID: wd.UUID, Origin: wd.Origin, ID: wd.WidgetID, InputArgs: args})
		}
		_ = stream.Status("INFO", fmt.Sprintf("Reading %d attached widget(s)", len(sources)))
		_ = stream.GetWidgetData(sources, map[string]any{"mmr_primary": true})
		return
	}
	in.Messages = convertHistory(msgs)
	if len(in.Messages) == 0 && in.ResumeID == "" {
		_ = stream.Chunk("I didn't receive a question.")
		return
	}
	if fc := req.Focus.Context(); fc != "" && in.ResumeID == "" {
		extraContext = append(extraContext, fc)
	}
	in.Context = strings.Join(extraContext, "\n\n")
	if err := s.Agent.Handle(ctx, in, stream); err != nil && ctx.Err() == nil {
		slog.Error("agent", "err", err)
		_ = stream.Status("ERROR", err.Error())
	}
}

// convertHistory maps protocol roles to LLM roles, keeps text turns only
// and bounds the history size.
func convertHistory(msgs []protocol.RawMessage) []llm.Message {
	var out []llm.Message
	for _, m := range msgs {
		text, isCall := m.Text()
		if isCall || strings.TrimSpace(text) == "" {
			continue
		}
		switch m.Role {
		case "human":
			out = append(out, llm.Message{Role: "user", Content: clip(text, 20000)})
		case "ai":
			out = append(out, llm.Message{Role: "assistant", Content: clip(text, 6000)})
		}
	}
	// Merge consecutive same-role messages; keep the last 24.
	var merged []llm.Message
	for _, m := range out {
		if n := len(merged); n > 0 && merged[n-1].Role == m.Role {
			merged[n-1].Content += "\n\n" + m.Content
			continue
		}
		merged = append(merged, m)
	}
	if len(merged) > 24 {
		merged = merged[len(merged)-24:]
	}
	for len(merged) > 0 && merged[0].Role != "user" {
		merged = merged[1:]
	}
	return merged
}

// RenderToolData turns a client function-call result into text for the LLM:
// widget data items, command results ({status, message, data}: dashboard
// edits) and errors.
func RenderToolData(m protocol.RawMessage) string {
	var b strings.Builder
	var sources []map[string]any
	if ds, ok := m.InputArguments["data_sources"].([]any); ok {
		for _, d := range ds {
			if mm, ok := d.(map[string]any); ok {
				sources = append(sources, mm)
			}
		}
	}
	for i, raw := range m.Data {
		var item struct {
			Items []struct {
				Content string `json:"content"`
			} `json:"items"`
			ErrorType string          `json:"error_type"`
			Content   string          `json:"content"`
			Status    string          `json:"status"`
			Message   string          `json:"message"`
			Data      json.RawMessage `json:"data"`
		}
		_ = json.Unmarshal(raw, &item)
		label := fmt.Sprintf("result %d", i+1)
		if i < len(sources) {
			label = fmt.Sprintf("widget %v %v", sources[i]["id"], sources[i]["input_args"])
		} else if m.Function != "" && m.Function != "get_widget_data" {
			label = m.Function
		}
		switch {
		case item.ErrorType != "":
			fmt.Fprintf(&b, "[%s] ERROR %s: %s\n", label, item.ErrorType, clip(item.Content, 2000))
			continue
		case item.Status != "":
			fmt.Fprintf(&b, "[%s] status=%s", label, item.Status)
			if item.Message != "" {
				fmt.Fprintf(&b, " message=%s", item.Message)
			}
			if len(item.Data) > 0 && string(item.Data) != "null" {
				fmt.Fprintf(&b, "\n%s", clip(string(item.Data), 16000))
			}
			b.WriteString("\n")
			continue
		}
		for _, it := range item.Items {
			fmt.Fprintf(&b, "[%s]\n%s\n", label, clip(it.Content, 12000))
		}
	}
	if b.Len() == 0 {
		return "(no data returned)"
	}
	return b.String()
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	// Never hand out a half-written JSON document: a truncated object cannot be
	// parsed, and the truncation is silent, so a client cannot tell a cut list
	// from a complete one. Return a valid envelope that says what happened.
	if t := strings.TrimSpace(s); strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") {
		note, _ := json.Marshal(map[string]any{
			"error":        "payload_too_large",
			"bytes":        len(s),
			"cap":          n,
			"detail":       "The result exceeded this tool's size cap and was not returned rather than cut mid-document. Ask for fewer rows (limit/offset) or a narrower query.",
		})
		return string(note)
	}
	return s[:n] + "…[truncated]"
}

// streamSSE relays venue WebSocket topics (see internal/stream) as SSE:
// GET /v1/stream?topics=hl:mids,pm:book:<token>; each event is named after
// its topic.
func (s *Server) streamSSE(w http.ResponseWriter, r *http.Request) {
	if s.Stream == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"detail": "streaming is off"})
		return
	}
	var topics []string
	seen := map[string]bool{}
	for _, t := range strings.Split(r.URL.Query().Get("topics"), ",") {
		if t = strings.TrimSpace(t); t != "" && !seen[t] {
			seen[t] = true
			topics = append(topics, t)
		}
	}
	if len(topics) == 0 || len(topics) > 40 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"detail": "give 1–40 topics"})
		return
	}
	ch, stop, err := s.Stream.Subscribe(topics)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"detail": err.Error()})
		return
	}
	defer stop()
	fl, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"detail": "streaming unsupported"})
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "retry: 3000\n\n")
	fl.Flush()
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			fl.Flush()
		case ev := <-ch:
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Topic, ev.Data); err != nil {
				return
			}
			fl.Flush()
		}
	}
}
