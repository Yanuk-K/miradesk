package stream

import (
	"context"
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// ---- Hyperliquid: one connection, many subscriptions ----

type hlConn struct {
	h      *Hub
	mu     sync.Mutex
	topics map[string]bool
	conn   *websocket.Conn
	cancel context.CancelFunc
	thr    *throttle
}

func newHL(h *Hub) *hlConn {
	ctx, cancel := context.WithCancel(h.ctx)
	c := &hlConn{h: h, topics: map[string]bool{}, cancel: cancel}
	c.thr = newThrottle(500*time.Millisecond, h.publish)
	go c.run(ctx)
	return c
}

func hlSub(topic string) map[string]any {
	switch {
	case topic == "hl:mids":
		return map[string]any{"type": "allMids"}
	case strings.HasPrefix(topic, "hl:book:"):
		return map[string]any{"type": "l2Book", "coin": strings.TrimPrefix(topic, "hl:book:")}
	case strings.HasPrefix(topic, "hl:trades:"):
		return map[string]any{"type": "trades", "coin": strings.TrimPrefix(topic, "hl:trades:")}
	case strings.HasPrefix(topic, "hl:candle:"):
		rest := strings.TrimPrefix(topic, "hl:candle:")
		i := strings.LastIndexByte(rest, ':') // the coin may hold a dex prefix
		if i <= 0 {
			return nil
		}
		return map[string]any{"type": "candle", "coin": rest[:i], "interval": rest[i+1:]}
	}
	return nil
}

func (c *hlConn) send(ctx context.Context, method, topic string) {
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn == nil {
		return // subscribed on (re)connect
	}
	b, _ := json.Marshal(map[string]any{"method": method, "subscription": hlSub(topic)})
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	logErr("hyperliquid", conn.Write(wctx, websocket.MessageText, b))
}

func (c *hlConn) add(topic string) {
	c.mu.Lock()
	c.topics[topic] = true
	c.mu.Unlock()
	go c.send(c.h.ctx, "subscribe", topic)
}

func (c *hlConn) remove(topic string) int {
	c.mu.Lock()
	delete(c.topics, topic)
	n := len(c.topics)
	c.mu.Unlock()
	if n > 0 {
		go c.send(c.h.ctx, "unsubscribe", topic)
	}
	return n
}

func (c *hlConn) close() { c.cancel() }

func (c *hlConn) run(ctx context.Context) {
	url := c.h.HLURL
	if url == "" {
		url = "wss://api.hyperliquid.xyz/ws"
	}
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return
		}
		conn, _, err := websocket.Dial(ctx, url, nil)
		if err != nil {
			logErr("hyperliquid", err)
			if !backoff(ctx, attempt) {
				return
			}
			continue
		}
		conn.SetReadLimit(8 << 20)
		c.mu.Lock()
		c.conn = conn
		topics := make([]string, 0, len(c.topics))
		for t := range c.topics {
			topics = append(topics, t)
		}
		c.mu.Unlock()
		for _, t := range topics {
			c.send(ctx, "subscribe", t)
		}
		attempt = 0
		pctx, stopPing := context.WithCancel(ctx)
		go func() {
			t := time.NewTicker(30 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-pctx.Done():
					return
				case <-t.C:
					wctx, cancel := context.WithTimeout(pctx, 5*time.Second)
					_ = conn.Write(wctx, websocket.MessageText, []byte(`{"method":"ping"}`))
					cancel()
				}
			}
		}()
		for {
			_, msg, err := conn.Read(ctx)
			if err != nil {
				logErr("hyperliquid", err)
				break
			}
			c.handle(msg)
		}
		stopPing()
		c.mu.Lock()
		c.conn = nil
		c.mu.Unlock()
		_ = conn.CloseNow()
		if !backoff(ctx, attempt) {
			return
		}
	}
}

func fnum(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case string:
		f, _ := strconv.ParseFloat(x, 64)
		return f
	}
	return 0
}

// Book is the normalized order book (top 15 levels).
type Book struct {
	Bids   [][2]float64 `json:"bids"`
	Asks   [][2]float64 `json:"asks"`
	Mid    float64      `json:"mid,omitempty"`
	Spread float64      `json:"spread,omitempty"`
	Time   int64        `json:"time"`
}

type Trade struct {
	Time  int64   `json:"time"` // ms
	Side  string  `json:"side"` // BUY | SELL (taker)
	Price float64 `json:"price"`
	Size  float64 `json:"size"`
}

func (b *Book) finish() {
	if len(b.Bids) > 15 {
		b.Bids = b.Bids[:15]
	}
	if len(b.Asks) > 15 {
		b.Asks = b.Asks[:15]
	}
	if len(b.Bids) > 0 && len(b.Asks) > 0 {
		b.Mid = math.Round((b.Bids[0][0]+b.Asks[0][0])/2*1e8) / 1e8
		b.Spread = math.Round((b.Asks[0][0]-b.Bids[0][0])*1e8) / 1e8
	}
}

func (c *hlConn) handle(msg []byte) {
	var m struct {
		Channel string          `json:"channel"`
		Data    json.RawMessage `json:"data"`
	}
	if json.Unmarshal(msg, &m) != nil {
		return
	}
	switch m.Channel {
	case "allMids":
		var d struct {
			Mids map[string]string `json:"mids"`
		}
		if json.Unmarshal(m.Data, &d) == nil {
			out := map[string]float64{}
			for k, v := range d.Mids {
				if k != "" && !strings.ContainsAny(k[:1], "@#") { // spot pairs, outcome markets
					out[k] = fnum(v)
				}
			}
			c.thr.put("hl:mids", out)
		}
	case "l2Book":
		var d struct {
			Coin   string `json:"coin"`
			Time   int64  `json:"time"`
			Levels [2][]struct {
				Px string `json:"px"`
				Sz string `json:"sz"`
			} `json:"levels"`
		}
		if json.Unmarshal(m.Data, &d) == nil {
			b := Book{Time: d.Time}
			for _, l := range d.Levels[0] {
				b.Bids = append(b.Bids, [2]float64{fnum(l.Px), fnum(l.Sz)})
			}
			for _, l := range d.Levels[1] {
				b.Asks = append(b.Asks, [2]float64{fnum(l.Px), fnum(l.Sz)})
			}
			b.finish()
			c.thr.put("hl:book:"+d.Coin, b)
		}
	case "trades":
		var d []struct {
			Coin string `json:"coin"`
			Side string `json:"side"` // B | A
			Px   string `json:"px"`
			Sz   string `json:"sz"`
			Time int64  `json:"time"`
		}
		if json.Unmarshal(m.Data, &d) == nil && len(d) > 0 {
			var ts []Trade
			for _, t := range d {
				side := "BUY"
				if t.Side == "A" {
					side = "SELL"
				}
				ts = append(ts, Trade{Time: t.Time, Side: side, Price: fnum(t.Px), Size: fnum(t.Sz)})
			}
			c.h.publish("hl:trades:"+d[0].Coin, ts)
		}
	case "candle":
		var d struct {
			T     int64  `json:"t"`
			Close int64  `json:"T"` // without its own field, "T" would land in T (keys match case-insensitively)
			S     string `json:"s"`
			I     string `json:"i"`
			O     string `json:"o"`
			C     string `json:"c"`
			H     string `json:"h"`
			L     string `json:"l"`
			V     string `json:"v"`
		}
		if json.Unmarshal(m.Data, &d) == nil && d.S != "" {
			c.thr.put("hl:candle:"+d.S+":"+d.I, map[string]any{"time": d.T / 1000, "open": fnum(d.O), "high": fnum(d.H), "low": fnum(d.L), "close": fnum(d.C), "volume": fnum(d.V)})
		}
	}
}

// ---- Polymarket: one market-channel connection per token ----

type pmConn struct {
	h      *Hub
	token  string
	refs   int
	cancel context.CancelFunc
	thr    *throttle
	mu     sync.Mutex
	bids   map[float64]float64
	asks   map[float64]float64
}

func newPM(h *Hub, token string) *pmConn {
	ctx, cancel := context.WithCancel(h.ctx)
	c := &pmConn{h: h, token: token, cancel: cancel, bids: map[float64]float64{}, asks: map[float64]float64{}}
	c.thr = newThrottle(500*time.Millisecond, h.publish)
	go c.run(ctx)
	return c
}

func (c *pmConn) close() { c.cancel() }

func (c *pmConn) run(ctx context.Context) {
	url := c.h.PMURL
	if url == "" {
		url = "wss://ws-subscriptions-clob.polymarket.com/ws/market"
	}
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return
		}
		conn, _, err := websocket.Dial(ctx, url, nil)
		if err != nil {
			logErr("polymarket", err)
			if !backoff(ctx, attempt) {
				return
			}
			continue
		}
		conn.SetReadLimit(8 << 20)
		sub, _ := json.Marshal(map[string]any{"assets_ids": []string{c.token}, "type": "market"})
		if err := conn.Write(ctx, websocket.MessageText, sub); err != nil {
			_ = conn.CloseNow()
			if !backoff(ctx, attempt) {
				return
			}
			continue
		}
		attempt = 0
		pctx, stopPing := context.WithCancel(ctx)
		go func() {
			t := time.NewTicker(10 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-pctx.Done():
					return
				case <-t.C:
					wctx, cancel := context.WithTimeout(pctx, 5*time.Second)
					_ = conn.Write(wctx, websocket.MessageText, []byte("PING"))
					cancel()
				}
			}
		}()
		for {
			_, msg, err := conn.Read(ctx)
			if err != nil {
				logErr("polymarket", err)
				break
			}
			c.handle(msg)
		}
		stopPing()
		_ = conn.CloseNow()
		if !backoff(ctx, attempt) {
			return
		}
	}
}

type pmLevel struct {
	Price string `json:"price"`
	Size  string `json:"size"`
}

type pmMsg struct {
	EventType string    `json:"event_type"`
	AssetID   string    `json:"asset_id"`
	Bids      []pmLevel `json:"bids"`
	Asks      []pmLevel `json:"asks"`
	Buys      []pmLevel `json:"buys"`
	Sells     []pmLevel `json:"sells"`
	Changes   []struct {
		AssetID string `json:"asset_id"`
		Price   string `json:"price"`
		Side    string `json:"side"`
		Size    string `json:"size"`
	} `json:"changes"`
	PriceChanges []struct {
		AssetID string `json:"asset_id"`
		Price   string `json:"price"`
		Side    string `json:"side"`
		Size    string `json:"size"`
	} `json:"price_changes"`
	Price     string `json:"price"`
	Side      string `json:"side"`
	Size      string `json:"size"`
	Timestamp string `json:"timestamp"`
}

func (c *pmConn) handle(raw []byte) {
	if len(raw) == 0 || raw[0] == 'P' { // PONG
		return
	}
	var msgs []pmMsg
	if raw[0] == '[' {
		if json.Unmarshal(raw, &msgs) != nil {
			return
		}
	} else {
		var m pmMsg
		if json.Unmarshal(raw, &m) != nil {
			return
		}
		msgs = []pmMsg{m}
	}
	bookChanged := false
	for _, m := range msgs {
		switch m.EventType {
		case "book":
			if m.AssetID != "" && m.AssetID != c.token {
				continue
			}
			bids, asks := m.Bids, m.Asks
			if len(bids) == 0 && len(asks) == 0 {
				bids, asks = m.Buys, m.Sells
			}
			c.mu.Lock()
			c.bids, c.asks = map[float64]float64{}, map[float64]float64{}
			for _, l := range bids {
				c.bids[fnum(l.Price)] = fnum(l.Size)
			}
			for _, l := range asks {
				c.asks[fnum(l.Price)] = fnum(l.Size)
			}
			c.mu.Unlock()
			bookChanged = true
		case "price_change":
			changes := m.PriceChanges
			for _, ch := range m.Changes {
				changes = append(changes, struct {
					AssetID string `json:"asset_id"`
					Price   string `json:"price"`
					Side    string `json:"side"`
					Size    string `json:"size"`
				}{m.AssetID, ch.Price, ch.Side, ch.Size})
			}
			c.mu.Lock()
			for _, ch := range changes {
				if ch.AssetID != "" && ch.AssetID != c.token {
					continue
				}
				side := c.bids
				if strings.EqualFold(ch.Side, "SELL") {
					side = c.asks
				}
				if sz := fnum(ch.Size); sz <= 0 {
					delete(side, fnum(ch.Price))
				} else {
					side[fnum(ch.Price)] = sz
				}
				bookChanged = true
			}
			c.mu.Unlock()
		case "last_trade_price":
			if m.AssetID != "" && m.AssetID != c.token {
				continue
			}
			ts, _ := strconv.ParseInt(m.Timestamp, 10, 64)
			if ts == 0 {
				ts = time.Now().UnixMilli()
			}
			c.h.publish("pm:trades:"+c.token, []Trade{{Time: ts, Side: strings.ToUpper(m.Side), Price: fnum(m.Price), Size: fnum(m.Size)}})
		}
	}
	if bookChanged {
		c.thr.put("pm:book:"+c.token, c.snapshot())
	}
}

func (c *pmConn) snapshot() Book {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := Book{Time: time.Now().UnixMilli()}
	for p, s := range c.bids {
		b.Bids = append(b.Bids, [2]float64{p, s})
	}
	for p, s := range c.asks {
		b.Asks = append(b.Asks, [2]float64{p, s})
	}
	sort.Slice(b.Bids, func(i, j int) bool { return b.Bids[i][0] > b.Bids[j][0] })
	sort.Slice(b.Asks, func(i, j int) bool { return b.Asks[i][0] < b.Asks[j][0] })
	b.finish()
	return b
}
