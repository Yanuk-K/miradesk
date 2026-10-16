// Package mcp serves the Miramarket Research tools over the Model Context
// Protocol (2025-06-18): Streamable HTTP at /mcp (stateless, JSON responses)
// and stdio (`miradesk mcp`). Any MCP client — FinceptTerminal, LibreChat, Open
// WebUI, Claude Desktop/Code, Cursor — can then call the market-data,
// research, sentiment, Jev, strategy and backtest tools, or delegate a whole
// question to the agent with ask_miramarket_agent.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/agent"
	"github.com/Yanuk-K/miradesk/internal/llm"
	"github.com/Yanuk-K/miradesk/internal/protocol"
)

const serverName = "miramarket-research"

var supportedVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

type Server struct {
	Agent   *agent.Agent
	Version string
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

const instructions = `Miramarket Research tools: live market data for Polymarket prediction markets, Hyperliquid perps and Miramarket's tokenized stocks on Base; news, social and LLM/Jev sentiment; web search; US macro data (FRED) and SEC EDGAR filings and financials; and Miramarket strategy authoring (strategy_create with a compact spec), backtesting with Miramarket's execution semantics, and posting drafts to the user's Miramarket account (never live runs). Use ask_miramarket_agent to delegate a whole research question to the Miramarket agent. Research only — not financial advice.`

// handle processes one JSON-RPC message; it returns nil for notifications.
func (s *Server) handle(ctx context.Context, req request) *response {
	if len(req.ID) == 0 { // notification (notifications/initialized, cancelled, …)
		return nil
	}
	resp := &response{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		version := supportedVersions[0]
		for _, v := range supportedVersions {
			if v == p.ProtocolVersion {
				version = v
			}
		}
		resp.Result = map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}, "resources": map[string]any{}},
			"serverInfo":      map[string]any{"name": serverName, "title": "Miramarket Research", "version": s.Version},
			"instructions":    instructions,
		}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{"tools": s.tools()}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || p.Name == "" {
			resp.Error = &rpcError{Code: -32602, Message: "invalid tools/call params"}
			return resp
		}
		resp.Result = s.call(ctx, p.Name, p.Arguments)
	case "prompts/list":
		resp.Result = map[string]any{"prompts": []any{}}
	case "resources/list":
		resp.Result = resourcesList()
	case "resources/read":
		resp.Result, resp.Error = resourcesRead(req.Params)
		if resp.Error != nil {
			resp.Result = nil
		}
	case "resources/templates/list":
		resp.Result = map[string]any{"resourceTemplates": []any{}}
	default:
		resp.Error = &rpcError{Code: -32601, Message: "method not found: " + req.Method}
	}
	return resp
}

func (s *Server) tools() []map[string]any {
	var out []map[string]any
	for _, t := range s.Agent.ExternalTools() {
		out = append(out, map[string]any{"name": t.Name, "description": t.Description, "inputSchema": json.RawMessage(t.Schema)})
	}
	out = append(out, map[string]any{
		"name":        "ask_miramarket_agent",
		"description": "Delegate a research question to the Miramarket Research agent (its own LLM, all tools, multi-step). Returns its written answer with sources. Use for open-ended research, strategy design + backtest, or sentiment reports.",
		"inputSchema": map[string]any{"type": "object", "properties": map[string]any{
			"question": map[string]any{"type": "string", "description": "The full question or task"},
			"deep":     map[string]any{"type": "boolean", "description": "Deep research mode: more tools, saved report"},
		}, "required": []string{"question"}},
	})
	out = append(out, chartToolDef())
	return out
}

func textResult(text string, isErr bool) map[string]any {
	return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": isErr}
}

func (s *Server) call(ctx context.Context, name string, args json.RawMessage) map[string]any {
	if name == "ask_miramarket_agent" {
		var a struct {
			Question string `json:"question"`
			Deep     bool   `json:"deep"`
		}
		if json.Unmarshal(args, &a) != nil || strings.TrimSpace(a.Question) == "" {
			return textResult("question is required", true)
		}
		if !s.Agent.Configured() {
			return textResult("The Miramarket agent has no LLM: set LLM_API_KEY on the MiraDesk server and restart it. The other tools work without it.", true)
		}
		col := &collector{}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		if err := s.Agent.Handle(ctx, &agent.Input{Messages: []llm.Message{{Role: "user", Content: a.Question}}, Deep: a.Deep}, col); err != nil {
			return textResult("agent error: "+err.Error(), true)
		}
		return textResult(col.answer(), false)
	}
	if name == "render_chart" {
		return callChart(args)
	}
	col := &collector{}
	res, isErr := s.Agent.CallTool(ctx, name, args, col)
	if extra := col.artifactsSummary(); extra != "" && !isErr {
		res += "\n\n" + extra
	}
	return textResult(res, isErr)
}

// ServeHTTP implements the Streamable HTTP transport (POST only; stateless).
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "this MCP endpoint accepts POST (Streamable HTTP, JSON responses)", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var req request
	if err := json.Unmarshal(body, &req); err != nil || req.Method == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "parse error (batches are not supported)"}})
		return
	}
	resp := s.handle(r.Context(), req)
	if resp == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// ServeStdio runs the stdio transport (newline-delimited JSON-RPC).
func (s *Server) ServeStdio(ctx context.Context, in io.Reader, out io.Writer) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	var mu sync.Mutex
	var wg sync.WaitGroup
	enc := json.NewEncoder(out)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req request
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			mu.Lock()
			_ = enc.Encode(response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "parse error"}})
			mu.Unlock()
			continue
		}
		wg.Add(1)
		go func(req request) { // tool calls can be slow; answer out of order by id
			defer wg.Done()
			resp := s.handle(ctx, req)
			if resp == nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if err := enc.Encode(resp); err != nil {
				slog.Error("mcp stdio write", "err", err)
			}
		}(req)
	}
	wg.Wait()
	return sc.Err()
}

// collector is an agent.Emitter that keeps text, sources and artifacts.
type collector struct {
	mu        sync.Mutex
	text      strings.Builder
	artifacts []string
	sources   []string
}

func (c *collector) Chunk(d string) error {
	c.mu.Lock()
	c.text.WriteString(d)
	c.mu.Unlock()
	return nil
}
func (c *collector) Status(string, string, ...map[string]any) error { return nil }
func (c *collector) Suggestions([]string) error                     { return nil }
func (c *collector) FunctionCall(string, map[string]any, map[string]any) error {
	return nil
}

func (c *collector) Table(name, _ string, rows []map[string]any) error {
	c.add(fmt.Sprintf("table %q (%d rows)", name, len(rows)))
	return nil
}

func (c *collector) Chart(name, _ string, rows []map[string]any, p protocol.ChartParams) error {
	c.add(fmt.Sprintf("%s chart %q (%d points)", p.ChartType, name, len(rows)))
	return nil
}

func (c *collector) HTML(name, _, _ string) error { c.add("html " + name); return nil }

func (c *collector) Artifact(a protocol.Artifact) error { c.add(a.Type + " " + a.Name); return nil }

func (c *collector) Citations(cs []protocol.Citation) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, ct := range cs {
		if u, _ := ct.SourceInfo.Metadata["url"].(string); u != "" {
			c.sources = append(c.sources, fmt.Sprintf("- %s: %s", ct.SourceInfo.Name, u))
		}
	}
	return nil
}

func (c *collector) add(s string) {
	c.mu.Lock()
	c.artifacts = append(c.artifacts, s)
	c.mu.Unlock()
}

func (c *collector) artifactsSummary() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.artifacts) == 0 {
		return ""
	}
	return "(Also rendered for the Miramarket UI: " + strings.Join(c.artifacts, "; ") + ")"
}

func (c *collector) answer() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := strings.TrimSpace(c.text.String())
	if len(c.sources) > 0 {
		out += "\n\nSources:\n" + strings.Join(c.sources, "\n")
	}
	return out
}
