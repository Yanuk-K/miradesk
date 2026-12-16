package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
)

type Tool struct {
	Name        string
	Label       string // shown in the reasoning steps
	Description string
	Schema      json.RawMessage
	Handler     func(c *Call, args json.RawMessage) (any, error)
	Timeout     time.Duration
	MaxChars    int // cap on the JSON returned to the LLM
	// ClientOnly tools round-trip through the MiraDesk client (dashboard
	// reads and edits) and are hidden from the terminal and MCP.
	ClientOnly bool
}

func (t *Tool) timeout() time.Duration {
	if t.Timeout > 0 {
		return t.Timeout
	}
	return 60 * time.Second
}

func (t *Tool) maxChars() int {
	if t.MaxChars > 0 {
		return t.MaxChars
	}
	return 14000
}

func allTools() []*Tool {
	var ts []*Tool
	ts = append(ts, marketTools()...)
	ts = append(ts, researchTools()...)
	ts = append(ts, jevTools()...)
	ts = append(ts, dataTools()...)
	ts = append(ts, strategyTools()...)
	ts = append(ts, miscTools()...)
	ts = append(ts, amendTools()...)
	ts = append(ts, dashboardTools()...)
	ts = append(ts, chartTools()...)
	ts = append(ts, queryTools()...)
	ts = append(ts, runTools()...)
	ts = append(ts, thesisTools()...)
	ts = append(ts, oppTools()...)
	ts = append(ts, flowTools()...)
	ts = append(ts, calendarTools()...)
	ts = append(ts, preflightTools()...)
	ts = append(ts, kalshiTools()...)
	ts = append(ts, xvenueTools()...)
	ts = append(ts, relationTools()...)
	ts = append(ts, traceTools()...)
	return ts
}

// schema builds a JSON-schema object from a compact property map.
// Property spec strings: "type|description" where type is string, number,
// integer, boolean, string[] or a raw JSON schema starting with '{'.
func schema(required []string, props map[string]string) json.RawMessage {
	p := map[string]any{}
	for name, spec := range props {
		if strings.HasPrefix(spec, "{") {
			var raw any
			if err := json.Unmarshal([]byte(spec), &raw); err != nil {
				panic(fmt.Sprintf("bad schema for %s: %v", name, err))
			}
			p[name] = raw
			continue
		}
		typ, desc, _ := strings.Cut(spec, "|")
		var enum []string
		if i := strings.Index(typ, "("); i > 0 && strings.HasSuffix(typ, ")") {
			enum = strings.Split(typ[i+1:len(typ)-1], ",")
			typ = typ[:i]
		}
		var prop map[string]any
		if strings.HasSuffix(typ, "[]") {
			prop = map[string]any{"type": "array", "items": map[string]any{"type": strings.TrimSuffix(typ, "[]")}}
		} else {
			prop = map[string]any{"type": typ}
		}
		if desc != "" {
			prop["description"] = desc
		}
		if len(enum) > 0 {
			prop["enum"] = enum
		}
		p[name] = prop
	}
	if required == nil {
		required = []string{}
	}
	b, _ := json.Marshal(map[string]any{"type": "object", "properties": p, "required": required})
	return b
}

func decode[T any](args json.RawMessage) (T, error) {
	var v T
	if len(args) == 0 {
		return v, nil
	}
	// Reject unknown keys: silently ignoring a misspelled argument (e.g. "id"
	// for "market") turns a typo into an unrelated empty search and a raw
	// upstream error, which looks like a product bug.
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return v, fmt.Errorf("invalid arguments: %w", err)
	}
	return v, nil
}

// ---- small formatting helpers shared by tools ----

func r(f float64, p int) float64 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	m := math.Pow(10, float64(p))
	return math.Round(f*m) / m
}

func ts(ms int64) string  { return time.UnixMilli(ms).UTC().Format("2006-01-02 15:04") }
func tsec(s int64) string { return time.Unix(s, 0).UTC().Format("2006-01-02 15:04") }

func pctChange(a, b float64) float64 {
	if a == 0 {
		return 0
	}
	return r((b/a-1)*100, 2)
}

func short(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}
