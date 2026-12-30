package pmstudy

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	_ "modernc.org/sqlite"
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS markets (
  slug TEXT PRIMARY KEY,
  asset TEXT NOT NULL,
  dur_label TEXT NOT NULL,
  duration_s INTEGER NOT NULL,
  start_unix INTEGER NOT NULL,
  end_unix INTEGER NOT NULL,
  event_id TEXT, market_id TEXT, condition_id TEXT,
  question TEXT, outcomes TEXT, up_token TEXT, down_token TEXT,
  tick_size REAL, min_order REAL, fees_enabled INTEGER,
  fee_rate REAL, fee_exponent REAL, taker_only INTEGER, rebate_rate REAL,
  seconds_delay INTEGER, neg_risk INTEGER,
  rewards_min REAL, rewards_max_spread REAL,
  winner TEXT, closed_time TEXT,
  raw_first_ms INTEGER, raw_last_ms INTEGER,
  frames INTEGER, bytes INTEGER,
  ws_trades INTEGER, seq_gaps INTEGER, mirror_mismatch INTEGER,
  book_samples INTEGER
);
CREATE TABLE IF NOT EXISTS book_samples (
  slug TEXT NOT NULL,
  ts_ms INTEGER NOT NULL,
  exch_ts_ms INTEGER,
  bid REAL, bid_size REAL, ask REAL, ask_size REAL,
  mid REAL, spread REAL, imbalance REAL,
  bid_depth_1c REAL, ask_depth_1c REAL,
  bid_depth_2c REAL, ask_depth_2c REAL,
  bid_depth_5c REAL, ask_depth_5c REAL,
  bid_usd_5c REAL, ask_usd_5c REAL,
  bid_levels INTEGER, ask_levels INTEGER,
  top_bids TEXT, top_asks TEXT,
  PRIMARY KEY (slug, ts_ms)
);
CREATE TABLE IF NOT EXISTS trades_ws (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  slug TEXT NOT NULL,
  asset TEXT, dur_label TEXT,
  token_id TEXT, outcome TEXT, side TEXT,
  price REAL, size REAL, usd REAL,
  ts_exchange_ms INTEGER, ts_recv_ms INTEGER, tx_hash TEXT
);
CREATE INDEX IF NOT EXISTS trades_ws_slug_ts ON trades_ws(slug, ts_exchange_ms);
CREATE TABLE IF NOT EXISTS trades_api (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  slug TEXT NOT NULL,
  condition_id TEXT,
  token_id TEXT, outcome TEXT, side TEXT,
  price REAL, size REAL, usd REAL,
  ts INTEGER, proxy_wallet TEXT, tx_hash TEXT, source TEXT DEFAULT 'api'
);
CREATE INDEX IF NOT EXISTS trades_api_slug_ts ON trades_api(slug, ts);
CREATE INDEX IF NOT EXISTS trades_api_wallet_ts ON trades_api(proxy_wallet, ts);
CREATE TABLE IF NOT EXISTS resolutions (
  slug TEXT PRIMARY KEY,
  winner TEXT, closed_time TEXT, closed_ts_ms INTEGER,
  end_unix INTEGER, resolution_lag_s REAL, fetched_at INTEGER
);
CREATE TABLE IF NOT EXISTS raw_latency (
  slug TEXT PRIMARY KEY,
  asset TEXT, dur_label TEXT,
  n INTEGER, min_ms REAL, p10_ms REAL, p50_ms REAL, p90_ms REAL, p99_ms REAL, max_ms REAL
);
`

func OpenDB(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schemaSQL); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return db, nil
}

type metaLine struct {
	RecvMs     int64           `json:"recv_ms"`
	Asset      string          `json:"asset"`
	Dur        int             `json:"dur_s"`
	Series     string          `json:"series"`
	EventID    string          `json:"event_id"`
	Title      string          `json:"title"`
	Question   string          `json:"question"`
	EndDate    string          `json:"end_date"`
	Slug       string          `json:"slug"`
	MarketID   string          `json:"market_id"`
	CondID     string          `json:"condition_id"`
	Outcomes   json.RawMessage `json:"outcomes"`
	Tokens     json.RawMessage `json:"clob_token_ids"`
	StartUnix  int64           `json:"start_unix"`
	EndUnix    int64           `json:"end_unix"`
	TickSize   json.RawMessage `json:"tick_size"`
	MinSize    json.RawMessage `json:"min_size"`
	Fees       *bool           `json:"fees_enabled"`
	Fee        json.RawMessage `json:"fee_schedule"`
	Delay      *int            `json:"seconds_delay"`
	NegRisk    *bool           `json:"neg_risk"`
	RewardsMin json.RawMessage `json:"rewards_min_size"`
	RewardsMax json.RawMessage `json:"rewards_max_spread"`
	Verified   bool            `json:"verified_pmstudy"`
}

// LoadMarkets reads meta/markets.jsonl (compatible with the early rawcap
// format), dedupes by slug preferring the pmstudy-written verified record,
// and derives missing fields from the deterministic slug.
func LoadMarkets(outDir string) (map[string]*Market, error) {
	path := filepath.Join(outDir, "meta", "markets.jsonl")
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	out := map[string]*Market{}
	for {
		var ml metaLine
		if err := dec.Decode(&ml); err != nil {
			break
		}
		if ml.Slug == "" {
			continue
		}
		m := marketFromMeta(ml)
		if old, ok := out[ml.Slug]; ok {
			if old.Tokens != nil && len(old.Tokens) >= 2 && !ml.Verified {
				continue
			}
			if !ml.Verified && old.StartUnix != 0 {
				continue
			}
		}
		out[ml.Slug] = m
	}
	// Include any raw file whose metadata was never written (e.g. crash).
	rawRoot := filepath.Join(outDir, "raw")
	entries, _ := os.ReadDir(rawRoot)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		asset, durLabel, ok := parseDirKey(e.Name())
		if !ok {
			continue
		}
		files, _ := os.ReadDir(filepath.Join(rawRoot, e.Name()))
		for _, ff := range files {
			name := ff.Name()
			if !strings.HasSuffix(name, ".jsonl.gz") {
				continue
			}
			slug := strings.TrimSuffix(name, ".jsonl.gz")
			if _, ok := out[slug]; ok {
				continue
			}
			start, ok := slugStart(slug)
			if !ok {
				continue
			}
			dur := 300
			if durLabel == "15m" {
				dur = 900
			}
			s := Series{Asset: asset, DurationSec: dur, DurLabel: durLabel, SeriesSlug: asset + "-up-or-down-" + durLabel}
			out[slug] = &Market{Series: s, Slug: slug, StartUnix: start, EndUnix: start + int64(dur)}
		}
	}
	return out, nil
}

func parseDirKey(dir string) (asset, durLabel string, ok bool) {
	i := strings.LastIndex(dir, "-")
	if i <= 0 || i >= len(dir)-1 {
		return "", "", false
	}
	asset, durLabel = dir[:i], dir[i+1:]
	if durLabel != "5m" && durLabel != "15m" {
		return "", "", false
	}
	return asset, durLabel, true
}

func slugStart(slug string) (int64, bool) {
	i := strings.LastIndex(slug, "-")
	if i < 0 {
		return 0, false
	}
	n, err := strconv.ParseInt(slug[i+1:], 10, 64)
	if err != nil || n < 1e9 {
		return 0, false
	}
	return n, true
}

func marketFromMeta(ml metaLine) *Market {
	dur := ml.Dur
	asset := ml.Asset
	durLabel := "5m"
	if dur == 900 {
		durLabel = "15m"
	} else if dur == 0 {
		if _, dl, ok := parseDirKeyFromSlug(ml.Slug); ok {
			durLabel = dl
		}
		if durLabel == "15m" {
			dur = 900
		} else {
			dur = 300
		}
	}
	start := ml.StartUnix
	if start == 0 {
		start, _ = slugStart(ml.Slug)
	}
	end := ml.EndUnix
	if end == 0 {
		end = start + int64(dur)
	}
	m := &Market{
		Series: Series{Asset: asset, DurationSec: dur, DurLabel: durLabel, SeriesSlug: asset + "-up-or-down-" + durLabel},
		Slug:   ml.Slug, EventID: ml.EventID, MarketID: ml.MarketID, ConditionID: ml.CondID,
		Question: firstNonEmpty(ml.Question, ml.Title), StartUnix: start, EndUnix: end, EndDate: ml.EndDate,
		Outcomes: flexStrings(ml.Outcomes), Tokens: flexStrings(ml.Tokens),
		TickSize: flexFloat(ml.TickSize), MinOrder: flexFloat(ml.MinSize),
		RewardsMin: flexFloat(ml.RewardsMin), RewardsMaxSpread: flexFloat(ml.RewardsMax),
	}
	if ml.Fees != nil {
		m.FeesEnabled = *ml.Fees
	}
	if len(ml.Fee) > 0 && string(ml.Fee) != "null" {
		var fs FeeSchedule
		if err := json.Unmarshal(ml.Fee, &fs); err != nil {
			// Some early records stored the schedule as a JSON string.
			var enc string
			if json.Unmarshal(ml.Fee, &enc) == nil {
				_ = json.Unmarshal([]byte(enc), &fs)
			}
		}
		m.Fee = fs
	}
	if ml.Delay != nil {
		m.SecondsDelay = *ml.Delay
	}
	if ml.NegRisk != nil {
		m.NegRisk = *ml.NegRisk
	}
	return m
}

func parseDirKeyFromSlug(slug string) (asset, durLabel string, ok bool) {
	// e.g. btc-updown-5m-1798612200
	parts := strings.Split(slug, "-")
	if len(parts) < 4 {
		return "", "", false
	}
	if parts[1] != "updown" {
		return "", "", false
	}
	if parts[2] != "5m" && parts[2] != "15m" {
		return "", "", false
	}
	return parts[0], parts[2], true
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

type normalizedStats struct {
	Slug            string
	FirstMs, LastMs int64
	Frames, Bytes   int64
	WSTrades        int
	BookSamples     int
	SeqGaps         int
	MirrorMismatch  int
	Winner          string
	PartialErr      string
	Latency         []int64
}

// Normalize parses all raw files under outDir into SQLite. It is idempotent:
// each slug's derived rows are replaced on every run. Raw files are the source
// of truth; SQLite is a queryable derived store.
func Normalize(outDir, dbPath string, logf func(string, ...any)) error {
	markets, err := LoadMarkets(outDir)
	if err != nil {
		return err
	}
	db, err := OpenDB(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	rawRoot := filepath.Join(outDir, "raw")
	entries, err := os.ReadDir(rawRoot)
	if err != nil {
		return err
	}
	// deterministic order
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	totalTrades, totalSamples, nFiles := 0, 0, 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		files, _ := os.ReadDir(filepath.Join(rawRoot, e.Name()))
		for _, ff := range files {
			if ff.IsDir() || !strings.HasSuffix(ff.Name(), ".jsonl.gz") {
				continue
			}
			slug := strings.TrimSuffix(ff.Name(), ".jsonl.gz")
			m, ok := markets[slug]
			if !ok || len(m.Tokens) < 2 {
				logf("normalize: skip %s (no metadata/tokens)", slug)
				continue
			}
			st, err := normalizeFile(db, rawRoot, m, filepath.Join(rawRoot, e.Name(), ff.Name()))
			if err != nil {
				logf("normalize: %s: %v", slug, err)
				continue
			}
			nFiles++
			totalTrades += st.WSTrades
			totalSamples += st.BookSamples
			if st.PartialErr != "" {
				logf("normalize: %s partial (%s), %d frames", slug, st.PartialErr, st.Frames)
			}
		}
	}
	logf("normalize: %d files, %d ws trades, %d book samples -> %s", nFiles, totalTrades, totalSamples, dbPath)
	return nil
}

func normalizeFile(db *sql.DB, rawRoot string, m *Market, path string) (*normalizedStats, error) {
	st := &normalizedStats{Slug: m.Slug}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM markets WHERE slug=?`, `DELETE FROM book_samples WHERE slug=?`,
		`DELETE FROM trades_ws WHERE slug=?`, `DELETE FROM raw_latency WHERE slug=?`,
	} {
		if _, err := tx.Exec(q, m.Slug); err != nil {
			return nil, err
		}
	}
	upToken, downToken := m.UpToken(), m.DownToken()
	upBook, downBook := NewBook(), NewBook()
	haveUp := false
	seenTrades := map[string]bool{}
	seenSamples := map[int64]bool{}
	nextSample := int64(0)
	lastExchTS := int64(0)
	lastSeq := map[string]int64{}
	epoch := ""
	var sampleStmt, tradeStmt *sql.Stmt
	sampleStmt, err = tx.Prepare(`INSERT OR REPLACE INTO book_samples
		(slug,ts_ms,exch_ts_ms,bid,bid_size,ask,ask_size,mid,spread,imbalance,
		 bid_depth_1c,ask_depth_1c,bid_depth_2c,ask_depth_2c,bid_depth_5c,ask_depth_5c,bid_usd_5c,ask_usd_5c,
		 bid_levels,ask_levels,top_bids,top_asks) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return nil, err
	}
	tradeStmt, err = tx.Prepare(`INSERT INTO trades_ws
		(slug,asset,dur_label,token_id,outcome,side,price,size,usd,ts_exchange_ms,ts_recv_ms,tx_hash) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return nil, err
	}
	emitSample := func(ts int64) {
		if !haveUp || upBook == nil || (len(upBook.Bids) == 0 && len(upBook.Asks) == 0) {
			return
		}
		if seenSamples[ts] {
			return
		}
		bb, bsz, okB := upBook.BestBid()
		ba, asz, okA := upBook.BestAsk()
		// One-sided books are real near expiry/at extremes; keep the sample
		// with the missing side at 0 so liquidity gaps are measurable.
		mid, spread := 0.0, 0.0
		imbalance := 0.0
		if okB && okA {
			mid = (bb + ba) / 2
			spread = ba - bb
		}
		if okB && okA && bsz+asz > 0 {
			imbalance = (bsz - asz) / (bsz + asz)
		} else if okB && !okA {
			imbalance = 1
		} else if !okB && okA {
			imbalance = -1
		}
		b1, _ := upBook.DepthWithin(true, 0.01+1e-9)
		a1, _ := upBook.DepthWithin(false, 0.01+1e-9)
		b2, _ := upBook.DepthWithin(true, 0.02+1e-9)
		a2, _ := upBook.DepthWithin(false, 0.02+1e-9)
		b5, b5usd := upBook.DepthWithin(true, 0.05+1e-9)
		a5, a5usd := upBook.DepthWithin(false, 0.05+1e-9)
		topB := topLevelsJSON(upBook.SortedLevels(true), 5)
		topA := topLevelsJSON(upBook.SortedLevels(false), 5)
		_, _ = sampleStmt.Exec(m.Slug, ts, lastExchTS, bb, bsz, ba, asz, mid, spread, imbalance,
			b1, a1, b2, a2, b5, a5, b5usd, a5usd, len(upBook.Bids), len(upBook.Asks), topB, topA)
		seenSamples[ts] = true
		st.BookSamples++
	}

	var lineErr error
	err = ReadRawTolerant(path, func(recvMs int64, raw []byte) error {
		if st.FirstMs == 0 || recvMs < st.FirstMs {
			st.FirstMs = recvMs
		}
		if recvMs > st.LastMs {
			st.LastMs = recvMs
		}
		st.Frames++
		st.Bytes += int64(len(raw))
		if nextSample == 0 {
			nextSample = ((recvMs / 1000) + 1) * 1000
		}
		for recvMs >= nextSample {
			emitSample(nextSample)
			nextSample += 1000
		}
		msgs, perr := ParseFrame(raw)
		if perr != nil {
			return nil
		}
		for _, msg := range msgs {
			if msg.ExchangeTS > 0 {
				lastExchTS = msg.ExchangeTS
				if st.FirstMs > 0 && (msg.Type == "price_change" || msg.Type == "last_trade_price") {
					st.Latency = append(st.Latency, recvMs-msg.ExchangeTS)
				}
			}
			switch msg.Type {
			case "book":
				book := upBook
				if msg.AssetID == downToken {
					book = downBook
				} else if msg.AssetID != upToken {
					continue
				}
				book.ApplySnapshot(msg.Bids, msg.Asks)
				if msg.HasSeq {
					lastSeq[msg.AssetID] = msg.Seq
				}
				if msg.AssetID == upToken {
					haveUp = true
				}
			case "price_change":
				changes := msg.Changes
				if len(changes) == 0 {
					continue
				}
				for _, pc := range changes {
					if pc.AssetID == upToken {
						upBook.ApplyChange(pc)
						haveUp = true
					} else if pc.AssetID == downToken {
						downBook.ApplyChange(pc)
					}
					if pc.Seq > 0 && pc.Epoch != "" {
						if epoch != pc.Epoch {
							epoch = pc.Epoch
							lastSeq = map[string]int64{}
						}
						prev := lastSeq[pc.AssetID]
						if prev > 0 && pc.Seq > prev+1 {
							st.SeqGaps++
						}
						if pc.Seq > lastSeq[pc.AssetID] {
							lastSeq[pc.AssetID] = pc.Seq
						}
					}
				}
				// Mirror sanity: every Up bid at p should equal Down ask at 1-p.
				if msg.SequenceOK() {
					if mm := mirrorMismatch(upBook, downBook); mm {
						st.MirrorMismatch++
					}
				}
			case "last_trade_price":
				if msg.Price <= 0 || msg.Size <= 0 {
					continue
				}
				outcome := ""
				if msg.AssetID == upToken {
					outcome = "Up"
				} else if msg.AssetID == downToken {
					outcome = "Down"
				}
				key := fmt.Sprintf("%d|%s|%s|%.6f|%.6f|%s", msg.ExchangeTS, msg.AssetID, msg.Side, msg.Price, msg.Size, msg.TxHash)
				if seenTrades[key] {
					continue
				}
				seenTrades[key] = true
				if _, err := tradeStmt.Exec(m.Slug, m.Series.Asset, m.Series.DurLabel, msg.AssetID, outcome, msg.Side,
					msg.Price, msg.Size, msg.Price*msg.Size, msg.ExchangeTS, recvMs, msg.TxHash); err != nil {
					return err
				}
				st.WSTrades++
			case "market_resolved":
				if msg.WinnerOutcome != "" {
					st.Winner = msg.WinnerOutcome
				}
			}
		}
		return nil
	})
	if err != nil {
		st.PartialErr = err.Error()
		// Report partial data for files still being written; only fail when
		// nothing was read at all.
		if st.Frames == 0 {
			lineErr = err
		}
	}
	if lineErr != nil {
		return st, lineErr
	}
	// final sample at last state
	if st.LastMs > 0 {
		emitSample((st.LastMs / 1000) * 1000)
	}
	_ = sampleStmt.Close()
	_ = tradeStmt.Close()
	// latency stats
	var lat []int64
	lat = st.Latency
	if len(lat) > 0 {
		cp := append([]int64(nil), lat...)
		sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
		pct := func(p float64) float64 {
			i := int(p * float64(len(cp)-1))
			return float64(cp[i])
		}
		_, _ = tx.Exec(`INSERT OR REPLACE INTO raw_latency (slug,asset,dur_label,n,min_ms,p10_ms,p50_ms,p90_ms,p99_ms,max_ms) VALUES (?,?,?,?,?,?,?,?,?,?)`,
			m.Slug, m.Series.Asset, m.Series.DurLabel, len(cp), float64(cp[0]), pct(0.10), pct(0.50), pct(0.90), pct(0.99), float64(cp[len(cp)-1]))
	}
	// resolution from book/gamma handled by enrich; keep existing if any
	_, err = tx.Exec(`INSERT OR REPLACE INTO markets
		(slug,asset,dur_label,duration_s,start_unix,end_unix,event_id,market_id,condition_id,question,outcomes,up_token,down_token,
		 tick_size,min_order,fees_enabled,fee_rate,fee_exponent,taker_only,rebate_rate,seconds_delay,neg_risk,
		 rewards_min,rewards_max_spread,winner,raw_first_ms,raw_last_ms,frames,bytes,ws_trades,seq_gaps,mirror_mismatch,book_samples)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		m.Slug, m.Series.Asset, m.Series.DurLabel, m.Series.DurationSec, m.StartUnix, m.EndUnix,
		m.EventID, m.MarketID, m.ConditionID, m.Question, strings.Join(m.Outcomes, ","), upToken, downToken,
		m.TickSize, m.MinOrder, boolInt(m.FeesEnabled), m.Fee.Rate, m.Fee.Exponent, boolInt(m.Fee.TakerOnly), m.Fee.RebateRate,
		m.SecondsDelay, boolInt(m.NegRisk), m.RewardsMin, m.RewardsMaxSpread, st.Winner,
		st.FirstMs, st.LastMs, st.Frames, st.Bytes, st.WSTrades, st.SeqGaps, st.MirrorMismatch, st.BookSamples)
	if err != nil {
		return st, err
	}
	if err := tx.Commit(); err != nil {
		return st, err
	}
	return st, nil
}

// ReadRawTolerant reads one raw capture file and tolerates a truncated gzip
// member followed by another appended member (which happens when a capture
// process is interrupted and a new one appends to the same file). It scans for
// gzip headers, decompresses every member it can, and forwards lines that look
// like "<recv_ms> <json|PONG>". Normal single-member files take the fast path.
func ReadRawTolerant(path string, fn func(recvMs int64, raw []byte) error) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	// Fast path: a clean single member.
	if zr, zerr := gzip.NewReader(bytes.NewReader(data)); zerr == nil {
		lines, rerr := readGzipLines(zr)
		zr.Close()
		if rerr == nil && len(lines) > 0 {
			for _, ln := range lines {
				if rerr := emitRawLine(ln, fn); rerr != nil {
					return rerr
				}
			}
			return nil
		}
	}
	// Recovery path: try every gzip header offset and keep members that decode
	// to plausible capture lines.
	if len(data) < 3 {
		return io.ErrUnexpectedEOF
	}
	var firstErr error
	decodedAny := false
	for i := 0; i+2 < len(data); i++ {
		if data[i] != 0x1f || data[i+1] != 0x8b || data[i+2] != 0x08 {
			continue
		}
		zr, zerr := gzip.NewReader(bytes.NewReader(data[i:]))
		if zerr != nil {
			continue
		}
		lines, rerr := readGzipLines(zr)
		zr.Close()
		if len(lines) == 0 {
			continue
		}
		// Require the first line to look like our raw record format.
		if !plausibleRawLine(lines[0]) {
			continue
		}
		decodedAny = true
		for _, ln := range lines {
			if rerr := emitRawLine(ln, fn); rerr != nil {
				return rerr
			}
		}
		if rerr == nil {
			break // a complete member ends at EOF; no later member can follow
		}
		if firstErr == nil {
			firstErr = rerr
		}
	}
	if !decodedAny {
		if firstErr != nil {
			return firstErr
		}
		return errors.New("no gzip member decoded")
	}
	return firstErr
}

func readGzipLines(zr *gzip.Reader) ([][]byte, error) {
	br := bufio.NewReaderSize(zr, 128*1024)
	var lines [][]byte
	var rerr error
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			line = bytesTrimRight(line, "\r\n")
			if len(line) > 0 {
				lines = append(lines, append([]byte(nil), line...))
			}
		}
		if err != nil {
			if err != io.EOF {
				rerr = err
			}
			return lines, rerr
		}
	}
}

func emitRawLine(line []byte, fn func(recvMs int64, raw []byte) error) error {
	sp := 0
	for sp < len(line) && line[sp] != ' ' {
		sp++
	}
	if sp == 0 || sp >= len(line)-1 {
		return nil
	}
	recv, err := strconv.ParseInt(string(line[:sp]), 10, 64)
	if err != nil {
		return nil
	}
	return fn(recv, line[sp+1:])
}

func plausibleRawLine(line []byte) bool {
	if len(line) < 3 || line[0] < '0' || line[0] > '9' {
		return false
	}
	sp := 0
	for sp < len(line) && line[sp] >= '0' && line[sp] <= '9' {
		sp++
	}
	if sp < 10 || sp >= len(line)-1 || line[sp] != ' ' {
		return false
	}
	c := line[sp+1]
	return c == '{' || c == '[' || c == 'P'
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func topLevelsJSON(levels []Level, n int) string {
	if len(levels) > n {
		levels = levels[:n]
	}
	type lv struct {
		P float64 `json:"p"`
		S float64 `json:"s"`
	}
	out := make([]lv, 0, len(levels))
	for _, l := range levels {
		out = append(out, lv{l.Price, l.Size})
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// mirrorMismatch reports whether one stray Up level has no matching Down
// mirror at 1-p (sampled cheaply on a few interesting best levels).
func mirrorMismatch(up, down *Book) bool {
	if len(up.Bids) == 0 || len(down.Asks) == 0 {
		return false
	}
	bb, bsz, ok := up.BestBid()
	if !ok {
		return false
	}
	mirrorKey := priceMicro(1 - bb)
	if dsz, ok := down.Asks[mirrorKey]; ok {
		return abs(bsz-dsz) > 1e-6 && abs(bsz-dsz) > 0.01*maxf(bsz, dsz)
	}
	return true
}

func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}
func maxf(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

// SequenceOK exists only to keep mirror checks independent of sequence gaps
// (currently always true; kept for clarity in normalizeFile).
func (m Message) SequenceOK() bool { return true }
