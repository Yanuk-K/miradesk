package main

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/Yanuk-K/miradesk/internal/protocol"
)

// termEmitter renders agent output in a terminal: text to stdout, reasoning
// steps and artifacts summarized on stderr so stdout stays pipeable.
type termEmitter struct {
	mu      sync.Mutex
	out     io.Writer
	err     io.Writer
	cites   []protocol.Citation
	verbose bool
}

func newTerm(verbose bool) *termEmitter {
	return &termEmitter{out: os.Stdout, err: os.Stderr, verbose: verbose}
}

const dim, reset = "\033[2m", "\033[0m"

func (t *termEmitter) Chunk(d string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, err := io.WriteString(t.out, d)
	return err
}

func (t *termEmitter) Status(kind, msg string, details ...map[string]any) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	extra := ""
	if t.verbose && len(details) > 0 && details[0] != nil {
		var kv []string
		for k, v := range details[0] {
			kv = append(kv, fmt.Sprintf("%s=%v", k, v))
		}
		sort.Strings(kv)
		extra = " " + strings.Join(kv, " ")
	}
	fmt.Fprintf(t.err, "%s· [%s] %s%s%s\n", dim, kind, msg, extra, reset)
	return nil
}

func (t *termEmitter) Table(name, desc string, rows []map[string]any) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	fmt.Fprintf(t.err, "%s┌ table: %s (%d rows)%s\n", dim, name, len(rows), reset)
	if len(rows) == 0 {
		return nil
	}
	var cols []string
	for k := range rows[0] {
		cols = append(cols, k)
	}
	sort.Strings(cols)
	limit := min(len(rows), 12)
	if !t.verbose {
		limit = min(len(rows), 5)
	}
	for _, r := range rows[:limit] {
		var parts []string
		for _, c := range cols {
			v := fmt.Sprint(r[c])
			if len(v) > 60 {
				v = v[:57] + "…"
			}
			parts = append(parts, c+"="+v)
		}
		fmt.Fprintf(t.err, "%s│ %s%s\n", dim, strings.Join(parts, "  "), reset)
	}
	if len(rows) > limit {
		fmt.Fprintf(t.err, "%s│ … %d more%s\n", dim, len(rows)-limit, reset)
	}
	return nil
}

func (t *termEmitter) Chart(name, desc string, rows []map[string]any, p protocol.ChartParams) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	fmt.Fprintf(t.err, "%s◆ %s chart: %s (%d points; y=%v)%s\n", dim, p.ChartType, name, len(rows), p.YKey, reset)
	return nil
}

func (t *termEmitter) HTML(name, desc, html string) error {
	fmt.Fprintf(t.err, "%s◆ html: %s (%d bytes)%s\n", dim, name, len(html), reset)
	return nil
}

func (t *termEmitter) Citations(cs []protocol.Citation) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(cs) == 0 {
		return nil
	}
	fmt.Fprintf(t.out, "\n\nSources:\n")
	for i, c := range cs {
		url, _ := c.SourceInfo.Metadata["url"].(string)
		fmt.Fprintf(t.out, "  [%d] %s %s\n", i+1, c.SourceInfo.Name, url)
	}
	return nil
}

func (t *termEmitter) FunctionCall(function string, _ map[string]any, _ map[string]any) error {
	fmt.Fprintf(t.err, "%s(%s needs the MiraDesk UI; not available in the terminal)%s\n", dim, function, reset)
	return nil
}

func (t *termEmitter) Artifact(a protocol.Artifact) error {
	fmt.Fprintf(t.err, "%s◆ %s artifact: %s%s\n", dim, a.Type, a.Name, reset)
	return nil
}

func (t *termEmitter) Suggestions(s []string) error {
	if len(s) == 0 {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	fmt.Fprintf(t.err, "%s→ follow-ups: %s%s\n", dim, strings.Join(s, " | "), reset)
	return nil
}
