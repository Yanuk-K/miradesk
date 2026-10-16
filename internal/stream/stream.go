// Package stream fans venue WebSockets out to MiraDesk's browsers over SSE.
// One Hyperliquid connection carries every Hyperliquid topic; Polymarket
// opens one market-channel connection per token. Upstream subscriptions
// are reference-counted: they start with the first subscriber and stop a
// minute after the last one leaves. Payloads are normalized so the client
// doesn't care about the venue.
//
// Topics:
//
//	hl:mids                 {"BTC": 81234.5, …}            (≤ 1/s)
//	hl:book:BTC             {"bids":[[px,sz]…],"asks":…,"mid","spread","time"}
//	hl:book:xyz:NVDA        a HIP-3 perp (any hl: topic but mids)
//	hl:trades:BTC           [{"time","side","price","size"}…]
//	hl:candle:BTC:1h        {"time","open","high","low","close","volume"}
//	pm:book:<token>         same shape as hl:book
//	pm:trades:<token>       same shape as hl:trades
package stream

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"
)

type Event struct {
	Topic string
	Data  json.RawMessage
}

// A Hyperliquid coin may carry a HIP-3 dex prefix: hl:book:xyz:NVDA,
// hl:candle:xyz:NVDA:1h.
var topicRe = regexp.MustCompile(`^(hl:mids|hl:(book|trades):` + hlCoin + `|hl:candle:` + hlCoin + `:(1m|5m|15m|30m|1h|4h|1d)|pm:(book|trades):[0-9]{10,100})$`)

const hlCoin = `(?:[a-z0-9]{1,8}:)?[A-Za-z0-9]{1,20}`

// Valid reports whether a topic is one the hub can serve.
func Valid(topic string) bool { return topicRe.MatchString(topic) }

type subscriber struct {
	ch chan Event
}

type Hub struct {
	HLURL string // default wss://api.hyperliquid.xyz/ws
	PMURL string // default wss://ws-subscriptions-clob.polymarket.com/ws/market
	// Linger keeps an upstream subscription alive after its last
	// subscriber leaves (default 1 minute), so tab switches are cheap.
	Linger time.Duration

	mu    sync.Mutex
	subs  map[string]map[*subscriber]bool
	last  map[string]json.RawMessage // last payload per topic, for new subscribers
	hl    *hlConn
	pm    map[string]*pmConn // token -> conn
	stops map[string]*time.Timer
	ctx   context.Context
}

func New(ctx context.Context) *Hub {
	return &Hub{ctx: ctx, subs: map[string]map[*subscriber]bool{}, last: map[string]json.RawMessage{}, pm: map[string]*pmConn{}, stops: map[string]*time.Timer{}}
}

func (h *Hub) linger() time.Duration {
	if h.Linger > 0 {
		return h.Linger
	}
	return time.Minute
}

// Subscribe returns a channel of events for the topics; cancel stops it.
// Topics that fail Valid are rejected.
func (h *Hub) Subscribe(topics []string) (<-chan Event, func(), error) {
	for _, t := range topics {
		if !Valid(t) {
			return nil, nil, fmt.Errorf("unknown topic %q", t)
		}
	}
	s := &subscriber{ch: make(chan Event, 256)}
	h.mu.Lock()
	for _, t := range topics {
		if h.subs[t] == nil {
			h.subs[t] = map[*subscriber]bool{}
		}
		first := len(h.subs[t]) == 0
		h.subs[t][s] = true
		if timer := h.stops[t]; timer != nil {
			timer.Stop()
			delete(h.stops, t)
		} else if first {
			h.startLocked(t)
		}
		if d, ok := h.last[t]; ok {
			select {
			case s.ch <- Event{Topic: t, Data: d}:
			default:
			}
		}
	}
	h.mu.Unlock()
	var once sync.Once
	cancel := func() {
		once.Do(func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			for _, t := range topics {
				delete(h.subs[t], s)
				if len(h.subs[t]) == 0 {
					topic := t
					h.stops[t] = time.AfterFunc(h.linger(), func() {
						h.mu.Lock()
						defer h.mu.Unlock()
						if len(h.subs[topic]) == 0 {
							delete(h.stops, topic)
							h.stopLocked(topic)
						}
					})
				}
			}
		})
	}
	return s.ch, cancel, nil
}

// publish sends to every subscriber of a topic, dropping for slow ones.
func (h *Hub) publish(topic string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.last[topic] = b
	for s := range h.subs[topic] {
		select {
		case s.ch <- Event{Topic: topic, Data: b}:
		default:
		}
	}
}

func (h *Hub) startLocked(topic string) {
	switch {
	case strings.HasPrefix(topic, "hl:"):
		if h.hl == nil {
			h.hl = newHL(h)
		}
		h.hl.add(topic)
	case strings.HasPrefix(topic, "pm:"):
		token := topic[strings.LastIndex(topic, ":")+1:]
		c := h.pm[token]
		if c == nil {
			c = newPM(h, token)
			h.pm[token] = c
		}
		c.refs++
	}
}

func (h *Hub) stopLocked(topic string) {
	delete(h.last, topic)
	switch {
	case strings.HasPrefix(topic, "hl:"):
		if h.hl != nil && h.hl.remove(topic) == 0 {
			h.hl.close()
			h.hl = nil
		}
	case strings.HasPrefix(topic, "pm:"):
		token := topic[strings.LastIndex(topic, ":")+1:]
		if c := h.pm[token]; c != nil {
			c.refs--
			if c.refs <= 0 {
				c.close()
				delete(h.pm, token)
			}
		}
	}
}

// Stats is a snapshot for /status.
func (h *Hub) Stats() map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	topics := map[string]int{}
	for t, s := range h.subs {
		if len(s) > 0 {
			topics[t] = len(s)
		}
	}
	return map[string]any{"topics": topics, "hyperliquid": h.hl != nil, "polymarket_tokens": len(h.pm)}
}

// throttle keeps the newest value per topic and emits at most every d.
type throttle struct {
	mu      sync.Mutex
	pending map[string]any
	timers  map[string]bool
	d       time.Duration
	emit    func(topic string, v any)
}

func newThrottle(d time.Duration, emit func(string, any)) *throttle {
	return &throttle{pending: map[string]any{}, timers: map[string]bool{}, d: d, emit: emit}
}

func (t *throttle) put(topic string, v any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pending[topic] = v
	if t.timers[topic] {
		return
	}
	t.timers[topic] = true
	time.AfterFunc(t.d, func() {
		t.mu.Lock()
		v := t.pending[topic]
		delete(t.pending, topic)
		delete(t.timers, topic)
		t.mu.Unlock()
		t.emit(topic, v)
	})
}

// backoff waits before a reconnect attempt; false when ctx is done.
func backoff(ctx context.Context, attempt int) bool {
	d := time.Duration(1<<min(attempt, 5)) * time.Second
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func logErr(venue string, err error) {
	if err != nil && !strings.Contains(err.Error(), "context canceled") {
		slog.Debug("stream", "venue", venue, "err", err)
	}
}
