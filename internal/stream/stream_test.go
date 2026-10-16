package stream

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"
)

func TestValid(t *testing.T) {
	for topic, ok := range map[string]bool{"hl:mids": true, "hl:book:BTC": true, "hl:candle:ETH:1h": true, "hl:candle:ETH:2h": false,
		"pm:book:12345678901234567890": true, "pm:trades:abc": false, "hl:book:../x": false, "x": false,
		"hl:book:xyz:NVDA": true, "hl:trades:xyz:XYZ100": true, "hl:candle:xyz:NVDA:1h": true, "hl:book:XYZ:NVDA": false, "hl:book:a:b:c": false} {
		if Valid(topic) != ok {
			t.Errorf("Valid(%q) != %v", topic, ok)
		}
	}
}

func TestHLSubHIP3(t *testing.T) {
	if s := hlSub("hl:candle:xyz:NVDA:1h"); s["coin"] != "xyz:NVDA" || s["interval"] != "1h" {
		t.Fatalf("candle sub %v", s)
	}
	if s := hlSub("hl:book:xyz:NVDA"); s["coin"] != "xyz:NVDA" || s["type"] != "l2Book" {
		t.Fatalf("book sub %v", s)
	}
	if s := hlSub("hl:candle:BTC:5m"); s["coin"] != "BTC" || s["interval"] != "5m" {
		t.Fatalf("main candle sub %v", s)
	}
}

func TestHLParsing(t *testing.T) {
	h := New(context.Background())
	var mu sync.Mutex
	got := map[string]json.RawMessage{}
	c := &hlConn{h: h, topics: map[string]bool{}}
	c.thr = newThrottle(time.Millisecond, func(topic string, v any) {
		b, _ := json.Marshal(v)
		mu.Lock()
		got[topic] = b
		mu.Unlock()
	})
	c.handle([]byte(`{"channel":"candle","data":{"t":1792081260000,"T":1792081319999,"s":"BTC","i":"1m","o":"1","c":"2","h":"3","l":"0.5","v":"10","n":4}}`))
	c.handle([]byte(`{"channel":"allMids","data":{"mids":{"BTC":"82000.5","@1":"1","#102220":"0.7"}}}`))
	time.Sleep(20 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	var candle map[string]float64
	_ = json.Unmarshal(got["hl:candle:BTC:1m"], &candle)
	if candle["time"] != 1792081260 || candle["close"] != 2 {
		t.Fatalf("candle %s", got["hl:candle:BTC:1m"])
	}
	if string(got["hl:mids"]) != `{"BTC":82000.5}` {
		t.Fatalf("mids %s", got["hl:mids"])
	}
}

func TestPMBook(t *testing.T) {
	h := New(context.Background())
	ch, stop, _ := h.Subscribe([]string{}) // no upstream
	defer stop()
	_ = ch
	c := &pmConn{h: h, token: "111", bids: map[float64]float64{}, asks: map[float64]float64{}}
	var mu sync.Mutex
	var last Book
	c.thr = newThrottle(time.Millisecond, func(_ string, v any) { mu.Lock(); last = v.(Book); mu.Unlock() })
	c.handle([]byte(`[{"event_type":"book","asset_id":"111","bids":[{"price":"0.40","size":"100"},{"price":"0.41","size":"50"}],"asks":[{"price":"0.43","size":"70"}]}]`))
	c.handle([]byte(`{"event_type":"price_change","price_changes":[{"asset_id":"111","price":"0.41","side":"BUY","size":"0"},{"asset_id":"111","price":"0.42","side":"SELL","size":"30"},{"asset_id":"999","price":"0.1","side":"BUY","size":"5"}]}`))
	time.Sleep(20 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(last.Bids) != 1 || last.Bids[0] != [2]float64{0.40, 100} || last.Asks[0] != [2]float64{0.42, 30} || last.Mid != 0.41 {
		t.Fatalf("book: %+v", last)
	}
}

func TestSubscribeLifecycle(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := New(ctx)
	h.HLURL = "ws://127.0.0.1:1/none" // never connects; we only test bookkeeping
	h.Linger = 10 * time.Millisecond
	if _, _, err := h.Subscribe([]string{"bogus"}); err == nil {
		t.Fatal("bad topic accepted")
	}
	_, stop, err := h.Subscribe([]string{"hl:book:BTC"})
	if err != nil {
		t.Fatal(err)
	}
	h.publish("hl:book:BTC", Book{Mid: 1})
	ch2, stop2, _ := h.Subscribe([]string{"hl:book:BTC"}) // late joiner gets the last value
	select {
	case ev := <-ch2:
		if ev.Topic != "hl:book:BTC" {
			t.Fatalf("event %v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("no snapshot for a late subscriber")
	}
	stop()
	stop2()
	time.Sleep(50 * time.Millisecond)
	if st := h.Stats(); st["hyperliquid"] != false {
		t.Fatalf("the upstream should close after the linger: %v", st)
	}
}
