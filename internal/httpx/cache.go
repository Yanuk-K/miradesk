package httpx

import (
	"container/list"
	"context"
	"errors"
	"sync"
	"time"
)

// Cache is a bounded LRU with per-entry TTL and singleflight loading.
type Cache struct {
	mu       sync.Mutex
	max      int
	ll       *list.List
	items    map[string]*list.Element
	inflight map[string]*call
}

type entry struct {
	key     string
	val     []byte
	expires time.Time
	stored  time.Time
}

type call struct {
	wg  sync.WaitGroup
	val []byte
	at  time.Time
	err error
}

func NewCache(max int) *Cache {
	return &Cache{max: max, ll: list.New(), items: map[string]*list.Element{}, inflight: map[string]*call{}}
}

func (c *Cache) GetOrLoad(key string, ttl time.Duration, load func() ([]byte, error)) ([]byte, error) {
	v, _, err := c.GetOrLoadAt(key, ttl, load)
	return v, err
}

// GetOrLoadAt is GetOrLoad that also returns when the value was loaded.
func (c *Cache) GetOrLoadAt(key string, ttl time.Duration, load func() ([]byte, error)) ([]byte, time.Time, error) {
	for attempt := 0; ; attempt++ {
		val, at, shared, err := c.getOrLoad(key, ttl, load)
		// A shared load fails with the leader's context error when that caller
		// goes away; the waiters' own requests are still live, so load again.
		if shared && attempt < 2 && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			continue
		}
		return val, at, err
	}
}

func (c *Cache) getOrLoad(key string, ttl time.Duration, load func() ([]byte, error)) ([]byte, time.Time, bool, error) {
	c.mu.Lock()
	if el, ok := c.items[key]; ok {
		e := el.Value.(*entry)
		if time.Now().Before(e.expires) {
			c.ll.MoveToFront(el)
			c.mu.Unlock()
			return e.val, e.stored, false, nil
		}
		c.ll.Remove(el)
		delete(c.items, key)
	}
	if cl, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		cl.wg.Wait()
		return cl.val, cl.at, true, cl.err
	}
	cl := &call{}
	cl.wg.Add(1)
	c.inflight[key] = cl
	c.mu.Unlock()

	cl.val, cl.err = load()
	cl.at = time.Now()
	cl.wg.Done()

	c.mu.Lock()
	delete(c.inflight, key)
	if cl.err == nil {
		c.items[key] = c.ll.PushFront(&entry{key: key, val: cl.val, expires: cl.at.Add(ttl), stored: cl.at})
		for c.ll.Len() > c.max {
			old := c.ll.Back()
			c.ll.Remove(old)
			delete(c.items, old.Value.(*entry).key)
		}
	}
	c.mu.Unlock()
	return cl.val, cl.at, false, cl.err
}
