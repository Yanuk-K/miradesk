package agent

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Yanuk-K/miradesk/internal/store"
)

const traceWriteTimeout = 2 * time.Second

// runTrace writes one agent_runs row and its trace_spans for a Handle call.
// Every write is best-effort: the first failure logs once and disables
// tracing for the rest of the run so the agent behaves exactly as before.
type runTrace struct {
	st        *store.Store
	id        string
	mu        sync.Mutex
	seq       int
	disabled  bool
	logged    bool
	toolCalls atomic.Int64
}

func newRunTrace(st *store.Store, id string) *runTrace {
	return &runTrace{st: st, id: id}
}

func (rt *runTrace) writeCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), traceWriteTimeout)
}

func (rt *runTrace) failLocked(err error) {
	rt.disabled = true
	if rt.logged {
		return
	}
	rt.logged = true
	slog.Warn("agent trace write failed; continuing without traces", "run_id", rt.id, "err", err)
}

func (rt *runTrace) start(r *store.AgentRun) {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	r.ID = rt.id
	ctx, cancel := rt.writeCtx()
	defer cancel()
	if err := rt.st.StartAgentRun(ctx, r); err != nil {
		rt.failLocked(err)
	}
}

func (rt *runTrace) add(sp *store.TraceSpan) {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.disabled {
		return
	}
	sp.RunID = rt.id
	sp.Seq = rt.seq
	rt.seq++
	ctx, cancel := rt.writeCtx()
	defer cancel()
	if err := rt.st.AddTraceSpan(ctx, sp); err != nil {
		rt.failLocked(err)
	}
}

func (rt *runTrace) span(kind, name, argsHash, argsPreview string, ok bool, ms int64, detail string) {
	rt.add(&store.TraceSpan{
		Kind:        kind,
		Name:        name,
		ArgsHash:    argsHash,
		ArgsPreview: argsPreview,
		OK:          ok,
		MS:          ms,
		Detail:      detail,
	})
}

func (rt *runTrace) finish(steps int, outcome string) {
	if rt == nil {
		return
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.disabled {
		return
	}
	ctx, cancel := rt.writeCtx()
	defer cancel()
	if err := rt.st.FinishAgentRun(ctx, rt.id, steps, outcome); err != nil {
		rt.failLocked(err)
	}
}

func sha256Hex(s string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(s)))
}

func traceArgsHash(raw string) string { return sha256Hex(raw) }
