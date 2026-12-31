package pmstudy

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// CaptureConfig bounds a raw market-data capture run.
type CaptureConfig struct {
	OutDir string        // output root: raw/<asset>-<dur>/<slug>.jsonl.gz, meta/
	Series []Series      // series to capture; default DefaultSeries
	Lead   time.Duration // start capturing a window this long before its start
	Grace  time.Duration // keep a window's connection this long after its end
	Tick   time.Duration // discovery cadence
	Logger *log.Logger
}

// Capturer runs one goroutine per live/upcoming window per series. Raw WS
// frames are stored as "<recv_ms> <raw frame>\n" inside per-market gzip files,
// so every timestamp and every byte of the venue feed is preserved. Lead
// includes the pre-window period: these markets list ~24h before their
// resolution window and have an active book for hours before it starts.
type Capturer struct {
	cfg Config
	h   *HTTPClient

	mu      sync.Mutex
	started map[string]bool
	meta    *os.File
	conns   *os.File
	connMu  sync.Mutex
	wg      sync.WaitGroup
}

// Config is an alias kept internal-friendly; CaptureConfig is the public name.
type Config = CaptureConfig

func NewCapturer(cfg CaptureConfig) *Capturer {
	if cfg.OutDir == "" {
		cfg.OutDir = "data/pmstudy"
	}
	if len(cfg.Series) == 0 {
		cfg.Series = DefaultSeries
	}
	if cfg.Lead <= 0 {
		cfg.Lead = 15 * time.Minute
	}
	if cfg.Grace <= 0 {
		cfg.Grace = 20 * time.Second
	}
	if cfg.Tick <= 0 {
		cfg.Tick = 2 * time.Second
	}
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	return &Capturer{cfg: cfg, h: NewHTTPClient(), started: map[string]bool{}}
}

func (c *Capturer) Run(ctx context.Context) error {
	if err := os.MkdirAll(filepath.Join(c.cfg.OutDir, "raw"), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(c.cfg.OutDir, "meta"), 0o755); err != nil {
		return err
	}
	var err error
	c.meta, err = os.OpenFile(filepath.Join(c.cfg.OutDir, "meta", "markets.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer c.meta.Close()
	c.conns, err = os.OpenFile(filepath.Join(c.cfg.OutDir, "meta", "connections.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer c.conns.Close()

	c.cfg.Logger.Printf("pmstudy capture: out=%s series=%d lead=%s grace=%s", c.cfg.OutDir, len(c.cfg.Series), c.cfg.Lead, c.cfg.Grace)
	t := time.NewTicker(c.cfg.Tick)
	defer t.Stop()
	for {
		c.discover(ctx)
		select {
		case <-ctx.Done():
			c.wg.Wait()
			return nil
		case <-t.C:
		}
	}
}

// discover starts a capture for every window whose [start-lead, end+grace]
// interval contains now and that is not already running.
func (c *Capturer) discover(ctx context.Context) {
	now := time.Now()
	nowUnix := now.Unix()
	for _, s := range c.cfg.Series {
		dur := int64(s.DurationSec)
		cur := (nowUnix / dur) * dur
		leadSec := int64(c.cfg.Lead / time.Second)
		graceSec := int64(c.cfg.Grace / time.Second)
		// windows from current up to lead ahead
		for start := cur; start <= nowUnix+leadSec; start += dur {
			end := start + dur
			if nowUnix >= end+graceSec || nowUnix < start-leadSec {
				continue
			}
			slug := s.SlugAt(start)
			c.mu.Lock()
			if c.started[slug] {
				c.mu.Unlock()
				continue
			}
			c.mu.Unlock()
			fctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			m, err := FetchMarket(fctx, c.h, s, start)
			cancel()
			if err != nil {
				// Upcoming windows may not be listed yet; stay quiet while far out.
				if nowUnix < start-10 {
					continue
				}
				c.cfg.Logger.Printf("discover %s: %v", slug, err)
				continue
			}
			c.mu.Lock()
			if c.started[slug] {
				c.mu.Unlock()
				continue
			}
			c.started[slug] = true
			c.appendMeta(m)
			c.mu.Unlock()
			c.wg.Add(1)
			go func() {
				defer c.wg.Done()
				c.captureMarket(ctx, m)
			}()
			c.cfg.Logger.Printf("capture start %s (%s, tokens %s/%s, fee=%.2f tick=%.3f min=%.0f)", slug, m.Series.Asset+"-"+m.Series.DurLabel, short(m.UpToken()), short(m.DownToken()), m.Fee.Rate, m.TickSize, m.MinOrder)
		}
	}
}

func short(s string) string {
	if len(s) > 10 {
		return s[:10] + "…"
	}
	return s
}

type metaRecord struct {
	RecvMs     int64       `json:"recv_ms"`
	Asset      string      `json:"asset"`
	Dur        int         `json:"dur_s"`
	Series     string      `json:"series"`
	EventID    string      `json:"event_id"`
	Title      string      `json:"title"`
	EndDate    string      `json:"end_date"`
	Slug       string      `json:"slug"`
	MarketID   string      `json:"market_id"`
	CondID     string      `json:"condition_id"`
	Outcomes   []string    `json:"outcomes"`
	Tokens     []string    `json:"clob_token_ids"`
	StartUnix  int64       `json:"start_unix"`
	EndUnix    int64       `json:"end_unix"`
	TickSize   float64     `json:"tick_size"`
	MinSize    float64     `json:"min_size"`
	Fees       bool        `json:"fees_enabled"`
	Fee        FeeSchedule `json:"fee_schedule"`
	Delay      int         `json:"seconds_delay"`
	NegRisk    bool        `json:"neg_risk"`
	RewardsMin float64     `json:"rewards_min_size"`
	RewardsMax float64     `json:"rewards_max_spread"`
	Question   string      `json:"question"`
	Verified   bool        `json:"verified_pmstudy"`
}

func (c *Capturer) appendMeta(m *Market) {
	rec := metaRecord{
		RecvMs: time.Now().UnixMilli(), Asset: m.Series.Asset, Dur: m.Series.DurationSec, Series: m.Series.SeriesSlug,
		EventID: m.EventID, Title: m.Question, EndDate: m.EndDate, Slug: m.Slug, MarketID: m.MarketID, CondID: m.ConditionID,
		Outcomes: m.Outcomes, Tokens: m.Tokens, StartUnix: m.StartUnix, EndUnix: m.EndUnix, TickSize: m.TickSize,
		MinSize: m.MinOrder, Fees: m.FeesEnabled, Fee: m.Fee, Delay: m.SecondsDelay, NegRisk: m.NegRisk,
		RewardsMin: m.RewardsMin, RewardsMax: m.RewardsMaxSpread, Question: m.Question, Verified: true,
	}
	b, _ := json.Marshal(rec)
	c.meta.Write(append(b, '\n'))
	c.meta.Sync()
}

type connRecord struct {
	RecvMs      int64  `json:"recv_ms"`
	Slug        string `json:"slug"`
	Asset       string `json:"asset"`
	Dur         int    `json:"dur_s"`
	Attempt     int    `json:"attempt"`
	DialMs      int64  `json:"dial_ms"`
	FirstMsgMs  int64  `json:"first_msg_ms"`
	FirstBookMs int64  `json:"first_book_ms"`
	FirstExchTS int64  `json:"first_exch_ts_ms"`
	FirstRecvTS int64  `json:"first_recv_ms"`
	Frames      int64  `json:"frames"`
	Bytes       int64  `json:"bytes"`
	Err         string `json:"error,omitempty"`
}

func (c *Capturer) appendConn(r connRecord) {
	b, _ := json.Marshal(r)
	c.connMu.Lock()
	c.conns.Write(append(b, '\n'))
	c.conns.Sync()
	c.connMu.Unlock()
}

func (c *Capturer) captureMarket(ctx context.Context, m *Market) {
	dir := filepath.Join(c.cfg.OutDir, "raw", m.Series.Asset+"-"+m.Series.DurLabel)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		c.cfg.Logger.Printf("capture %s: mkdir: %v", m.Slug, err)
		return
	}
	path := filepath.Join(dir, m.Slug+".jsonl.gz")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		c.cfg.Logger.Printf("capture %s: open: %v", m.Slug, err)
		return
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	defer gz.Close()

	deadline := time.Unix(m.EndUnix, 0).Add(c.cfg.Grace)
	mctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	// If the window already ended while we were discovering it, still take a
	// snapshot connection for the remaining grace; otherwise loop with reconnects.
	for attempt := 0; mctx.Err() == nil; attempt++ {
		start := time.Now()
		dialCtx, dcancel := context.WithTimeout(mctx, 10*time.Second)
		conn, _, err := websocket.Dial(dialCtx, WSMarket, nil)
		dcancel()
		if err != nil {
			c.cfg.Logger.Printf("capture %s: dial: %v", m.Slug, err)
			if !sleepCtx(mctx, backoff(attempt)) {
				break
			}
			continue
		}
		dialMs := time.Since(start).Milliseconds()
		conn.SetReadLimit(32 << 20)
		sub, _ := json.Marshal(map[string]any{
			"assets_ids": []string{m.UpToken(), m.DownToken()}, "type": "market", "custom_feature_enabled": true,
		})
		if err := conn.Write(mctx, websocket.MessageText, sub); err != nil {
			conn.CloseNow()
			if !sleepCtx(mctx, backoff(attempt)) {
				break
			}
			continue
		}
		rec := connRecord{RecvMs: time.Now().UnixMilli(), Slug: m.Slug, Asset: m.Series.Asset, Dur: m.Series.DurationSec, Attempt: attempt, DialMs: dialMs}
		connStart := time.Now()
		var sawFirstMsg bool
		err = func() error {
			pingCtx, stopPing := context.WithCancel(mctx)
			defer stopPing()
			go func() {
				t := time.NewTicker(10 * time.Second)
				defer t.Stop()
				for {
					select {
					case <-pingCtx.Done():
						return
					case <-t.C:
						wctx, wcancel := context.WithTimeout(pingCtx, 4*time.Second)
						_ = conn.Write(wctx, websocket.MessageText, []byte("PING"))
						wcancel()
					}
				}
			}()
			lastFlush := time.Now()
			for {
				_, msg, err := conn.Read(mctx)
				if err != nil {
					return err
				}
				recv := time.Now().UnixMilli()
				line := make([]byte, 0, len(msg)+16)
				line = strconv.AppendInt(line, recv, 10)
				line = append(line, ' ')
				line = append(line, msg...)
				line = append(line, '\n')
				if _, werr := gz.Write(line); werr != nil {
					return werr
				}
				rec.Frames++
				rec.Bytes += int64(len(msg))
				if !sawFirstMsg {
					sawFirstMsg = true
					rec.FirstMsgMs = time.Since(connStart).Milliseconds()
					if msgs, perr := ParseFrame(msg); perr == nil {
						for _, mm := range msgs {
							if mm.ExchangeTS > 0 && rec.FirstExchTS == 0 {
								rec.FirstExchTS, rec.FirstRecvTS = mm.ExchangeTS, recv
							}
							if mm.Type == "book" {
								rec.FirstBookMs = time.Since(connStart).Milliseconds()
							}
						}
					}
				}
				if time.Since(lastFlush) > time.Second {
					_ = gz.Flush()
					lastFlush = time.Now()
				}
			}
		}()
		_ = gz.Flush()
		conn.CloseNow()
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			rec.Err = err.Error()
		}
		rec.RecvMs = time.Now().UnixMilli()
		c.appendConn(rec)
		if mctx.Err() != nil {
			break
		}
		c.cfg.Logger.Printf("capture %s: ws ended (%v), reconnecting", m.Slug, err)
		if !sleepCtx(mctx, backoff(attempt)) {
			break
		}
	}
}

func backoff(attempt int) time.Duration {
	d := time.Duration(200*(attempt+1)) * time.Millisecond
	if d > 2*time.Second {
		d = 2 * time.Second
	}
	return d
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// ReadRawFile streams one raw capture file (possibly multi-member gzip) and
// calls fn for every line. recvMs is the local receive time in milliseconds.
func ReadRawFile(path string, fn func(recvMs int64, raw []byte) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer zr.Close()
	// gzip.Reader handles concatenated members by default (Multistream true).
	br := bufio.NewReaderSize(zr, 256*1024)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			line = bytesTrimRight(line, "\r\n")
			if len(line) > 0 {
				returnIfErr := func() error {
					sp := 0
					for sp < len(line) && line[sp] != ' ' {
						sp++
					}
					if sp == 0 || sp >= len(line)-1 {
						return nil
					}
					recv, perr := strconv.ParseInt(string(line[:sp]), 10, 64)
					if perr != nil {
						return nil
					}
					return fn(recv, line[sp+1:])
				}()
				if returnIfErr != nil {
					return returnIfErr
				}
			}
		}
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}

func bytesTrimRight(b []byte, cutset string) []byte {
	for len(b) > 0 {
		last := b[len(b)-1]
		if last == '\n' || last == '\r' {
			b = b[:len(b)-1]
			continue
		}
		break
	}
	return b
}
