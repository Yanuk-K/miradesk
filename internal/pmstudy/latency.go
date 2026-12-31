package pmstudy

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"sort"
	"sync"
	"time"

	"github.com/coder/websocket"
)

type Stats struct {
	N    int     `json:"n"`
	Min  float64 `json:"min_ms"`
	P50  float64 `json:"p50_ms"`
	P90  float64 `json:"p90_ms"`
	P99  float64 `json:"p99_ms"`
	Max  float64 `json:"max_ms"`
	Mean float64 `json:"mean_ms"`
}

func summarizeMS(ds []time.Duration) Stats {
	if len(ds) == 0 {
		return Stats{}
	}
	ms := make([]float64, len(ds))
	var sum float64
	for i, d := range ds {
		ms[i] = float64(d.Microseconds()) / 1000
		sum += ms[i]
	}
	sort.Float64s(ms)
	pct := func(p float64) float64 {
		i := int(p * float64(len(ms)-1))
		if i < 0 {
			i = 0
		}
		if i >= len(ms) {
			i = len(ms) - 1
		}
		return ms[i]
	}
	return Stats{N: len(ms), Min: ms[0], P50: pct(0.5), P90: pct(0.9), P99: pct(0.99), Max: ms[len(ms)-1], Mean: sum / float64(len(ms))}
}

type httptraceTimes struct {
	dnsStart, dnsDone, connStart, connDone, tlsStart, tlsDone, gotConn, firstByte, done time.Time
}

type RESTProbe struct {
	Name      string  `json:"name"`
	URL       string  `json:"url"`
	Status    int     `json:"status"`
	Total     Stats   `json:"total"`
	TTFB      Stats   `json:"ttfb"`
	Connect   Stats   `json:"connect"`
	TLS       Stats   `json:"tls"`
	Bytes     int     `json:"bytes"`
	ServerTS  string  `json:"server_timestamp,omitempty"`
	LocalRecv int64   `json:"local_recv_ms,omitempty"`
	ServerGap float64 `json:"server_ts_minus_local_ms,omitempty"`
	Error     string  `json:"error,omitempty"`
}

// ProbeREST measures N GETs against a public endpoint and decomposes the
// latency into connect/TLS/TTFB/total using httptrace.
func ProbeREST(ctx context.Context, name, rawurl string, n int) RESTProbe {
	if n <= 0 {
		n = 15
	}
	out := RESTProbe{Name: name, URL: rawurl}
	var totals, ttfbs, connects, tlss []time.Duration
	tr := &http.Transport{ForceAttemptHTTP2: true}
	client := &http.Client{Timeout: 15 * time.Second, Transport: tr}
	for i := 0; i < n; i++ {
		if ctx.Err() != nil {
			break
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawurl, nil)
		if err != nil {
			out.Error = err.Error()
			break
		}
		req.Header.Set("User-Agent", "miradesk-pmstudy-latency/phase1")
		var trc httptraceTimes
		traceCtx := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			DNSStart:             func(httptrace.DNSStartInfo) { trc.dnsStart = time.Now() },
			DNSDone:              func(httptrace.DNSDoneInfo) { trc.dnsDone = time.Now() },
			ConnectStart:         func(string, string) { trc.connStart = time.Now() },
			ConnectDone:          func(string, string, error) { trc.connDone = time.Now() },
			TLSHandshakeStart:    func() { trc.tlsStart = time.Now() },
			TLSHandshakeDone:     func(tls.ConnectionState, error) { trc.tlsDone = time.Now() },
			GotConn:              func(httptrace.GotConnInfo) { trc.gotConn = time.Now() },
			GotFirstResponseByte: func() { trc.firstByte = time.Now() },
		})
		req = req.WithContext(traceCtx)
		t0 := time.Now()
		resp, err := client.Do(req)
		if err != nil {
			out.Error = err.Error()
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t1 := time.Now()
		out.Status = resp.StatusCode
		out.Bytes = len(body)
		totals = append(totals, t1.Sub(t0))
		if !trc.firstByte.IsZero() {
			ttfbs = append(ttfbs, trc.firstByte.Sub(t0))
		}
		if !trc.connStart.IsZero() && !trc.connDone.IsZero() {
			connects = append(connects, trc.connDone.Sub(trc.connStart))
		}
		if !trc.tlsStart.IsZero() && !trc.tlsDone.IsZero() {
			tlss = append(tlss, trc.tlsDone.Sub(trc.tlsStart))
		}
		if i == 0 {
			out.ServerTS = extractServerTS(body)
			out.LocalRecv = t1.UnixMilli()
			if out.ServerTS != "" {
				var ts float64
				fmt.Sscanf(out.ServerTS, "%g", &ts)
				if ts > 1e11 { // ms
					out.ServerGap = ts - float64(out.LocalRecv)
				} else if ts > 1e9 { // seconds
					out.ServerGap = ts*1000 - float64(out.LocalRecv)
				}
			}
		}
	}
	out.Total = summarizeMS(totals)
	out.TTFB = summarizeMS(ttfbs)
	out.Connect = summarizeMS(connects)
	out.TLS = summarizeMS(tlss)
	return out
}

func extractServerTS(body []byte) string {
	var m struct {
		Timestamp json.RawMessage `json:"timestamp"`
		Time      json.RawMessage `json:"time"`
	}
	if json.Unmarshal(body, &m) != nil {
		return ""
	}
	if len(m.Timestamp) > 0 && string(m.Timestamp) != "null" {
		return string(m.Timestamp)
	}
	if len(m.Time) > 0 {
		return string(m.Time)
	}
	return ""
}

type TCPProbe struct {
	Host  string `json:"host"`
	IP    string `json:"ip"`
	Dial  Stats  `json:"dial"`
	TLS   Stats  `json:"tls"`
	Error string `json:"error,omitempty"`
}

// ProbeTCP measures TCP connect and TLS handshake RTT against host:443.
func ProbeTCP(ctx context.Context, host string, n int) TCPProbe {
	if n <= 0 {
		n = 10
	}
	out := TCPProbe{Host: host}
	var dials, tlss []time.Duration
	for i := 0; i < n; i++ {
		if ctx.Err() != nil {
			break
		}
		d := net.Dialer{Timeout: 5 * time.Second}
		t0 := time.Now()
		conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, "443"))
		if err != nil {
			out.Error = err.Error()
			break
		}
		dials = append(dials, time.Since(t0))
		if out.IP == "" {
			if addr, ok := conn.RemoteAddr().(*net.TCPAddr); ok {
				out.IP = addr.IP.String()
			}
		}
		tlsConn := tls.Client(conn, &tls.Config{ServerName: host})
		t1 := time.Now()
		if err := tlsConn.HandshakeContext(ctx); err == nil {
			tlss = append(tlss, time.Since(t1))
		}
		tlsConn.Close()
	}
	out.Dial = summarizeMS(dials)
	out.TLS = summarizeMS(tlss)
	return out
}

type WSProbe struct {
	Slug           string  `json:"slug"`
	DialMs         Stats   `json:"dial_ms"`
	FirstMsgMs     Stats   `json:"first_msg_ms"`
	FirstBookMs    Stats   `json:"first_book_ms"`
	Frames         int     `json:"frames"`
	FramesPerSec   float64 `json:"frames_per_sec"`
	ExchangeToRecv Stats   `json:"exchange_to_local_recv_ms"`
	SeqGaps        int     `json:"seq_gaps"`
	Books          int     `json:"books"`
	Error          string  `json:"error,omitempty"`
}

// ProbeWS opens the public market channel N times, subscribes to one live
// market's tokens, and measures connect, subscribe-to-first-frame, and the
// one-way gap between venue timestamp and local receive time.
func ProbeWS(ctx context.Context, m *Market, n int, listen time.Duration) WSProbe {
	if n <= 0 {
		n = 3
	}
	if listen <= 0 {
		listen = 3 * time.Second
	}
	out := WSProbe{Slug: m.Slug}
	var dials, firsts, books []time.Duration
	var exchToRecv []time.Duration
	for i := 0; i < n; i++ {
		if ctx.Err() != nil {
			break
		}
		pctx, cancel := context.WithTimeout(ctx, listen+10*time.Second)
		t0 := time.Now()
		conn, _, err := websocket.Dial(pctx, WSMarket, nil)
		if err != nil {
			out.Error = err.Error()
			cancel()
			continue
		}
		dials = append(dials, time.Since(t0))
		conn.SetReadLimit(32 << 20)
		sub, _ := json.Marshal(map[string]any{"assets_ids": []string{m.UpToken(), m.DownToken()}, "type": "market"})
		_ = conn.Write(pctx, websocket.MessageText, sub)
		subT := time.Now()
		var gotFirst, gotBook bool
		start := time.Now()
		lastSeq := map[string]int64{}
		epoch := ""
		type frame struct {
			raw  []byte
			recv time.Time
			err  error
		}
		ch := make(chan frame, 128)
		go func() {
			for {
				_, raw, rerr := conn.Read(pctx)
				if rerr != nil {
					select {
					case ch <- frame{err: rerr}:
					default:
					}
					return
				}
				select {
				case ch <- frame{raw: raw, recv: time.Now()}:
				case <-pctx.Done():
					return
				}
			}
		}()
		timer := time.NewTimer(listen)
	readLoop:
		for {
			select {
			case <-timer.C:
				break readLoop
			case fr := <-ch:
				if fr.err != nil {
					break readLoop
				}
				recv := fr.recv
				msgs, perr := ParseFrame(fr.raw)
				if perr != nil {
					continue
				}
				out.Frames++
				if !gotFirst {
					gotFirst = true
					firsts = append(firsts, recv.Sub(subT))
				}
				for _, mm := range msgs {
					if mm.Type == "book" && !gotBook {
						gotBook = true
						books = append(books, recv.Sub(t0))
					}
					if mm.Type == "book" {
						out.Books++
					}
					if mm.ExchangeTS > 0 {
						exchToRecv = append(exchToRecv, time.Duration(recv.UnixMilli()-mm.ExchangeTS)*time.Millisecond)
					}
					if mm.Seq > 0 && mm.Epoch != "" {
						if epoch == "" {
							epoch = mm.Epoch
						} else if mm.Epoch == epoch {
							prev := lastSeq[mm.AssetID]
							if prev > 0 && mm.Seq > prev+1 {
								out.SeqGaps++
							}
						}
						if mm.Seq > lastSeq[mm.AssetID] {
							lastSeq[mm.AssetID] = mm.Seq
						}
					}
				}
			}
		}
		timer.Stop()
		elapsed := time.Since(start).Seconds()
		if elapsed > 0 {
			out.FramesPerSec = float64(out.Frames) / elapsed
		}
		conn.CloseNow()
		cancel()
	}
	out.DialMs = summarizeMS(dials)
	out.FirstMsgMs = summarizeMS(firsts)
	out.FirstBookMs = summarizeMS(books)
	out.ExchangeToRecv = summarizeMS(exchToRecv)
	return out
}

type ReferenceRTT struct {
	Region string   `json:"region"`
	Host   string   `json:"host"`
	Probe  TCPProbe `json:"probe"`
}

// ReferenceRegions are public AWS S3 regional endpoints used only to estimate
// this box's network distance to candidate hosting regions.
var ReferenceRegions = []struct{ Region, Host string }{
	{"us-west-2 (Oregon)", "s3.us-west-2.amazonaws.com"},
	{"us-west-1 (N. California)", "s3.us-west-1.amazonaws.com"},
	{"us-east-1 (N. Virginia)", "s3.us-east-1.amazonaws.com"},
	{"us-east-2 (Ohio)", "s3.us-east-2.amazonaws.com"},
	{"eu-west-2 (London)", "s3.eu-west-2.amazonaws.com"},
	{"eu-west-1 (Dublin)", "s3.eu-west-1.amazonaws.com"},
	{"ap-southeast-1 (Singapore)", "s3.ap-southeast-1.amazonaws.com"},
	{"ap-northeast-1 (Tokyo)", "s3.ap-northeast-1.amazonaws.com"},
}

type LatencyReport struct {
	ProbedAt  string         `json:"probed_at"`
	Market    string         `json:"market_slug"`
	REST      []RESTProbe    `json:"rest"`
	WS        WSProbe        `json:"ws"`
	TCP       []TCPProbe     `json:"tcp_hosts"`
	Reference []ReferenceRTT `json:"reference_regions"`
	Notes     []string       `json:"notes"`
}

// RunLatencyProbes performs the full public, read-only latency suite.
func RunLatencyProbes(ctx context.Context, h *HTTPClient) (*LatencyReport, error) {
	now := time.Now().UTC()
	// Find the current BTC 5m market for book/WS probes.
	s := DefaultSeries[0]
	start := (now.Unix() / int64(s.DurationSec)) * int64(s.DurationSec)
	m, err := FetchMarket(ctx, h, s, start)
	if err != nil {
		m, err = FetchMarket(ctx, h, s, start-int64(s.DurationSec))
		if err != nil {
			return nil, fmt.Errorf("find live market: %w", err)
		}
	}
	rep := &LatencyReport{ProbedAt: now.Format(time.RFC3339), Market: m.Slug}
	restURLs := []struct{ name, u string }{
		{"clob_ok", ClobURL + "/ok"},
		{"clob_time", ClobURL + "/time"},
		{"clob_book_up", ClobURL + "/book?token_id=" + url.QueryEscape(m.UpToken())},
		{"gamma_event", GammaURL + "/events?slug=" + url.QueryEscape(m.Slug)},
		{"data_api_trades", DataURL + "/v2/trades?condition=" + url.QueryEscape(m.ConditionID) + "&limit=1"},
	}
	for _, r := range restURLs {
		rep.REST = append(rep.REST, ProbeREST(ctx, r.name, r.u, 15))
	}
	rep.WS = ProbeWS(ctx, m, 3, 3*time.Second)
	for _, host := range []string{"clob.polymarket.com", "gamma-api.polymarket.com", "data-api.polymarket.com", "ws-subscriptions-clob.polymarket.com"} {
		rep.TCP = append(rep.TCP, ProbeTCP(ctx, host, 8))
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, rr := range ReferenceRegions {
		rr := rr
		wg.Add(1)
		go func() {
			defer wg.Done()
			p := ProbeTCP(ctx, rr.Host, 5)
			mu.Lock()
			rep.Reference = append(rep.Reference, ReferenceRTT{Region: rr.Region, Host: rr.Host, Probe: p})
			mu.Unlock()
		}()
	}
	wg.Wait()
	sort.Slice(rep.Reference, func(i, j int) bool { return rep.Reference[i].Region < rep.Reference[j].Region })
	rep.Notes = []string{
		"All probes are public, unauthenticated, read-only GET/WebSocket reads; no orders are submitted.",
		"exchange_to_local_recv_ms is local receive time minus the venue's exchange timestamp; it includes one-way network latency plus any clock skew between this host and Polymarket.",
		"Reference region dial/TLS are to public AWS S3 regional endpoints from this host, used only as network-distance indicators.",
	}
	return rep, nil
}
