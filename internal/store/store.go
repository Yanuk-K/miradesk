// Package store persists strategies, backtests, reports, sentiment history,
// the watchlist and small key/value state in a single SQLite file (pure Go
// driver, no cgo).
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS strategies (
  id TEXT PRIMARY KEY, name TEXT NOT NULL, spec_json TEXT, graph_json TEXT NOT NULL,
  summary TEXT, validation_json TEXT, labels_json TEXT,
  miramarket_id TEXT, miramarket_status TEXT,
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS backtests (
  id TEXT PRIMARY KEY, strategy_id TEXT NOT NULL, params_json TEXT, metrics_json TEXT,
  result_json TEXT, created_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS backtests_strategy ON backtests(strategy_id, created_at);
CREATE TABLE IF NOT EXISTS reports (
  id TEXT PRIMARY KEY, title TEXT NOT NULL, markdown TEXT NOT NULL, tags TEXT, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS sentiment_snapshots (
  id INTEGER PRIMARY KEY AUTOINCREMENT, subject TEXT NOT NULL, ts INTEGER NOT NULL, score REAL,
  news_score REAL, social_score REAL, n INTEGER, bullish INTEGER, bearish INTEGER, method TEXT, summary_json TEXT);
CREATE INDEX IF NOT EXISTS sentiment_subject ON sentiment_snapshots(subject, ts);
CREATE TABLE IF NOT EXISTS watchlist (
  subject TEXT PRIMARY KEY, symbol TEXT, crypto INTEGER, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS kv (k TEXT PRIMARY KEY, v TEXT NOT NULL, updated_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS theses (
  id TEXT PRIMARY KEY, status TEXT NOT NULL, market_id TEXT, question TEXT, json TEXT NOT NULL,
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS theses_status ON theses(status, updated_at);
CREATE TABLE IF NOT EXISTS opportunities (
  id TEXT PRIMARY KEY, kind TEXT NOT NULL, status TEXT NOT NULL, score REAL NOT NULL, json TEXT NOT NULL,
  found_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS opportunities_status ON opportunities(status, score);
CREATE TABLE IF NOT EXISTS agent_runs (
  id TEXT PRIMARY KEY, started_at INTEGER, finished_at INTEGER, model TEXT, system_hash TEXT,
  steps INTEGER, outcome TEXT, question TEXT);
CREATE TABLE IF NOT EXISTS trace_spans (
  id INTEGER PRIMARY KEY AUTOINCREMENT, run_id TEXT, seq INTEGER, kind TEXT, name TEXT,
  args_hash TEXT, args_preview TEXT, ok INTEGER, ms INTEGER, detail TEXT);
CREATE INDEX IF NOT EXISTS trace_run_seq ON trace_spans(run_id, seq);
CREATE INDEX IF NOT EXISTS agent_runs_started ON agent_runs(started_at);
`

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	dsn := "file:" + filepath.Join(dir, "mmr.db") + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if _, err := db.Exec(schema); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// DB exposes the underlying SQLite handle so packages that keep their own
// tables in the same file (the edge ledger) can migrate and query them. The
// caller must not close it; Close closes the store.
func (s *Store) DB() *sql.DB { return s.db }

func NewID(prefix string) string {
	return prefix + "_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
}

var ErrNotFound = errors.New("not found")

func js(v any) string {
	if v == nil {
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// ---- strategies ----

type StrategyRow struct {
	ID               string          `json:"id"`
	Name             string          `json:"name"`
	Spec             json.RawMessage `json:"spec,omitempty"`
	Graph            json.RawMessage `json:"graph"`
	Summary          string          `json:"summary"`
	Validation       json.RawMessage `json:"validation,omitempty"`
	Labels           json.RawMessage `json:"labels,omitempty"`
	MiramarketID     string          `json:"miramarket_id,omitempty"`
	MiramarketStatus string          `json:"miramarket_status,omitempty"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
}

func (s *Store) SaveStrategy(ctx context.Context, r *StrategyRow) error {
	now := time.Now()
	if r.ID == "" {
		r.ID = NewID("stg")
		r.CreatedAt = now
	}
	r.UpdatedAt = now
	_, err := s.db.ExecContext(ctx, `INSERT INTO strategies (id,name,spec_json,graph_json,summary,validation_json,labels_json,miramarket_id,miramarket_status,created_at,updated_at)
	VALUES (?,?,?,?,?,?,?,?,?,?,?)
	ON CONFLICT(id) DO UPDATE SET name=excluded.name, spec_json=excluded.spec_json, graph_json=excluded.graph_json, summary=excluded.summary,
	  validation_json=excluded.validation_json, labels_json=excluded.labels_json, miramarket_id=excluded.miramarket_id,
	  miramarket_status=excluded.miramarket_status, updated_at=excluded.updated_at`,
		r.ID, r.Name, string(r.Spec), string(r.Graph), r.Summary, string(r.Validation), string(r.Labels), r.MiramarketID, r.MiramarketStatus,
		r.CreatedAt.Unix(), r.UpdatedAt.Unix())
	return err
}

const strategyCols = `id,name,COALESCE(spec_json,''),graph_json,COALESCE(summary,''),COALESCE(validation_json,''),COALESCE(labels_json,''),COALESCE(miramarket_id,''),COALESCE(miramarket_status,''),created_at,updated_at`

func scanStrategy(sc interface{ Scan(...any) error }) (*StrategyRow, error) {
	var r StrategyRow
	var spec, graph, val, labels string
	var c, u int64
	if err := sc.Scan(&r.ID, &r.Name, &spec, &graph, &r.Summary, &val, &labels, &r.MiramarketID, &r.MiramarketStatus, &c, &u); err != nil {
		return nil, err
	}
	r.Spec, r.Graph, r.Validation, r.Labels = raw(spec), raw(graph), raw(val), raw(labels)
	r.CreatedAt, r.UpdatedAt = time.Unix(c, 0).UTC(), time.Unix(u, 0).UTC()
	return &r, nil
}

func raw(s string) json.RawMessage {
	if s == "" {
		return nil
	}
	return json.RawMessage(s)
}

func (s *Store) GetStrategy(ctx context.Context, id string) (*StrategyRow, error) {
	r, err := scanStrategy(s.db.QueryRowContext(ctx, `SELECT `+strategyCols+` FROM strategies WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("strategy %s: %w", id, ErrNotFound)
	}
	return r, err
}

func (s *Store) ListStrategies(ctx context.Context, limit int) ([]StrategyRow, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+strategyCols+` FROM strategies ORDER BY updated_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StrategyRow
	for rows.Next() {
		r, err := scanStrategy(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (s *Store) DeleteStrategy(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM strategies WHERE id=?`, id)
	return err
}

// ---- backtests ----

type BacktestRow struct {
	ID         string          `json:"id"`
	StrategyID string          `json:"strategy_id"`
	Params     json.RawMessage `json:"params"`
	Metrics    json.RawMessage `json:"metrics"`
	Result     json.RawMessage `json:"result,omitempty"`
	CreatedAt  time.Time       `json:"created_at"`
}

func (s *Store) SaveBacktest(ctx context.Context, strategyID string, params, metrics, result any) (string, error) {
	id := NewID("bt")
	_, err := s.db.ExecContext(ctx, `INSERT INTO backtests (id,strategy_id,params_json,metrics_json,result_json,created_at) VALUES (?,?,?,?,?,?)`,
		id, strategyID, js(params), js(metrics), js(result), time.Now().Unix())
	return id, err
}

func (s *Store) GetBacktest(ctx context.Context, id string) (*BacktestRow, error) {
	var r BacktestRow
	var p, m, res string
	var c int64
	err := s.db.QueryRowContext(ctx, `SELECT id,strategy_id,COALESCE(params_json,''),COALESCE(metrics_json,''),COALESCE(result_json,''),created_at FROM backtests WHERE id=?`, id).
		Scan(&r.ID, &r.StrategyID, &p, &m, &res, &c)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("backtest %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	r.Params, r.Metrics, r.Result, r.CreatedAt = raw(p), raw(m), raw(res), time.Unix(c, 0).UTC()
	return &r, nil
}

// ListBacktests returns metadata (without the heavy result) newest first.
func (s *Store) ListBacktests(ctx context.Context, strategyID string, limit int) ([]BacktestRow, error) {
	if limit <= 0 {
		limit = 50
	}
	q := `SELECT id,strategy_id,COALESCE(params_json,''),COALESCE(metrics_json,''),created_at FROM backtests`
	args := []any{}
	if strategyID != "" {
		q += ` WHERE strategy_id=?`
		args = append(args, strategyID)
	}
	q += ` ORDER BY created_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BacktestRow
	for rows.Next() {
		var r BacktestRow
		var p, m string
		var c int64
		if err := rows.Scan(&r.ID, &r.StrategyID, &p, &m, &c); err != nil {
			return nil, err
		}
		r.Params, r.Metrics, r.CreatedAt = raw(p), raw(m), time.Unix(c, 0).UTC()
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---- reports ----

type Report struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Markdown  string    `json:"markdown,omitempty"`
	Tags      string    `json:"tags,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

func (s *Store) SaveReport(ctx context.Context, title, md, tags string) (string, error) {
	id := NewID("rpt")
	_, err := s.db.ExecContext(ctx, `INSERT INTO reports (id,title,markdown,tags,created_at) VALUES (?,?,?,?,?)`, id, title, md, tags, time.Now().Unix())
	return id, err
}

func (s *Store) GetReport(ctx context.Context, id string) (*Report, error) {
	var r Report
	var c int64
	err := s.db.QueryRowContext(ctx, `SELECT id,title,markdown,COALESCE(tags,''),created_at FROM reports WHERE id=?`, id).Scan(&r.ID, &r.Title, &r.Markdown, &r.Tags, &c)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("report %s: %w", id, ErrNotFound)
	}
	r.CreatedAt = time.Unix(c, 0).UTC()
	return &r, err
}

func (s *Store) ListReports(ctx context.Context, limit int) ([]Report, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,title,COALESCE(tags,''),created_at FROM reports ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Report
	for rows.Next() {
		var r Report
		var c int64
		if err := rows.Scan(&r.ID, &r.Title, &r.Tags, &c); err != nil {
			return nil, err
		}
		r.CreatedAt = time.Unix(c, 0).UTC()
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---- sentiment history ----

type SentimentPoint struct {
	Subject     string    `json:"subject"`
	Time        time.Time `json:"time"`
	Score       float64   `json:"score"`
	NewsScore   *float64  `json:"news_score,omitempty"`
	SocialScore *float64  `json:"social_score,omitempty"`
	N           int       `json:"n"`
	Bullish     int       `json:"bullish"`
	Bearish     int       `json:"bearish"`
	Method      string    `json:"method"`
}

func (s *Store) SaveSentiment(ctx context.Context, p SentimentPoint, summary any) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO sentiment_snapshots (subject,ts,score,news_score,social_score,n,bullish,bearish,method,summary_json) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		strings.ToLower(p.Subject), p.Time.Unix(), p.Score, p.NewsScore, p.SocialScore, p.N, p.Bullish, p.Bearish, p.Method, js(summary))
	return err
}

func (s *Store) SentimentHistory(ctx context.Context, subject string, since time.Time) ([]SentimentPoint, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT subject,ts,score,news_score,social_score,n,bullish,bearish,COALESCE(method,'') FROM sentiment_snapshots WHERE subject=? AND ts>=? ORDER BY ts`,
		strings.ToLower(subject), since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SentimentPoint
	for rows.Next() {
		var p SentimentPoint
		var ts int64
		var ns, ss sql.NullFloat64
		if err := rows.Scan(&p.Subject, &ts, &p.Score, &ns, &ss, &p.N, &p.Bullish, &p.Bearish, &p.Method); err != nil {
			return nil, err
		}
		p.Time = time.Unix(ts, 0).UTC()
		if ns.Valid {
			p.NewsScore = &ns.Float64
		}
		if ss.Valid {
			p.SocialScore = &ss.Float64
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ---- watchlist ----

type WatchItem struct {
	Subject   string    `json:"subject"`
	Symbol    string    `json:"symbol,omitempty"`
	Crypto    bool      `json:"crypto"`
	CreatedAt time.Time `json:"created_at"`
}

func (s *Store) AddWatch(ctx context.Context, w WatchItem) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO watchlist (subject,symbol,crypto,created_at) VALUES (?,?,?,?)
	ON CONFLICT(subject) DO UPDATE SET symbol=excluded.symbol, crypto=excluded.crypto`, strings.ToLower(w.Subject), w.Symbol, w.Crypto, time.Now().Unix())
	return err
}

func (s *Store) RemoveWatch(ctx context.Context, subject string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM watchlist WHERE subject=?`, strings.ToLower(subject))
	return err
}

func (s *Store) Watchlist(ctx context.Context) ([]WatchItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT subject,COALESCE(symbol,''),crypto,created_at FROM watchlist ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WatchItem
	for rows.Next() {
		var w WatchItem
		var c int64
		if err := rows.Scan(&w.Subject, &w.Symbol, &w.Crypto, &c); err != nil {
			return nil, err
		}
		w.CreatedAt = time.Unix(c, 0).UTC()
		out = append(out, w)
	}
	return out, rows.Err()
}

// ---- kv ----

func (s *Store) Put(ctx context.Context, k, v string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO kv (k,v,updated_at) VALUES (?,?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v, updated_at=excluded.updated_at`, k, v, time.Now().Unix())
	return err
}

func (s *Store) Get(ctx context.Context, k string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT v FROM kv WHERE k=?`, k).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return v, err
}

// ListPrefix returns every kv entry whose key starts with prefix. Callers use
// it to read a family of cached rows (for example the run history) without
// asking the CLI to list them again.
func (s *Store) ListPrefix(ctx context.Context, prefix string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT k,v FROM kv WHERE k>=? AND k<? ORDER BY k`, prefix, prefix+"\xff")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

func (s *Store) Delete(ctx context.Context, k string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM kv WHERE k=?`, k)
	return err
}

// ---- theses (research → forecast → strategy; see internal/thesis) ----

type ThesisRow struct {
	ID        string
	Status    string
	MarketID  string
	Question  string
	JSON      json.RawMessage
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (s *Store) SaveThesis(ctx context.Context, r *ThesisRow) error {
	if r.ID == "" {
		r.ID = NewID("th")
	}
	now := time.Now()
	if r.CreatedAt.IsZero() {
		r.CreatedAt = now
	}
	r.UpdatedAt = now
	_, err := s.db.ExecContext(ctx, `INSERT INTO theses(id,status,market_id,question,json,created_at,updated_at) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET status=excluded.status, market_id=excluded.market_id, question=excluded.question, json=excluded.json, updated_at=excluded.updated_at`,
		r.ID, r.Status, r.MarketID, r.Question, string(r.JSON), r.CreatedAt.Unix(), r.UpdatedAt.Unix())
	return err
}

func scanThesis(sc interface{ Scan(...any) error }) (*ThesisRow, error) {
	var r ThesisRow
	var js string
	var c, u int64
	if err := sc.Scan(&r.ID, &r.Status, &r.MarketID, &r.Question, &js, &c, &u); err != nil {
		return nil, err
	}
	r.JSON, r.CreatedAt, r.UpdatedAt = json.RawMessage(js), time.Unix(c, 0).UTC(), time.Unix(u, 0).UTC()
	return &r, nil
}

const thesisCols = `id,status,COALESCE(market_id,''),COALESCE(question,''),json,created_at,updated_at`

func (s *Store) GetThesis(ctx context.Context, id string) (*ThesisRow, error) {
	r, err := scanThesis(s.db.QueryRowContext(ctx, `SELECT `+thesisCols+` FROM theses WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("thesis %s: %w", id, ErrNotFound)
	}
	return r, err
}

// ListTheses returns theses, newest first; statuses filters when non-empty.
func (s *Store) ListTheses(ctx context.Context, statuses []string, limit int) ([]ThesisRow, error) {
	if limit <= 0 {
		limit = 200
	}
	q := `SELECT ` + thesisCols + ` FROM theses`
	var args []any
	if len(statuses) > 0 {
		q += ` WHERE status IN (` + strings.TrimSuffix(strings.Repeat("?,", len(statuses)), ",") + `)`
		for _, st := range statuses {
			args = append(args, st)
		}
	}
	q += ` ORDER BY updated_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ThesisRow
	for rows.Next() {
		r, err := scanThesis(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// ---- opportunities (scanner hits; see internal/opps) ----

type OpportunityRow struct {
	ID        string
	Kind      string
	Status    string
	Score     float64
	JSON      json.RawMessage
	FoundAt   time.Time
	UpdatedAt time.Time
}

// UpsertOpportunity inserts a scanner hit or refreshes its numbers. A known
// hit keeps its found time and its status, except that an expired one comes
// back as new.
func (s *Store) UpsertOpportunity(ctx context.Context, r *OpportunityRow) error {
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx, `INSERT INTO opportunities(id,kind,status,score,json,found_at,updated_at) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET score=excluded.score, json=excluded.json, updated_at=excluded.updated_at,
		status=CASE WHEN opportunities.status='expired' THEN 'new' ELSE opportunities.status END`,
		r.ID, r.Kind, r.Status, r.Score, string(r.JSON), now, now)
	return err
}

// OpportunityExpire describes one kind's expiry pass: 'new' hits of Kind whose
// IDs are not in Keep become expired.
type OpportunityExpire struct {
	Kind string
	Keep []string
}

// SaveOpportunityBatch applies a whole scanner pass — upserts followed by
// per-kind expiries — in one SQLite transaction, so a concurrent reader never
// observes a half-applied scan or waits through one autocommit write per row.
// Upsert semantics match UpsertOpportunity, and a kind whose upsert fails is
// not expired (as in the previous per-row loop). It returns the number of
// rows expired, how many upserts failed per kind, the first upsert error per
// kind, and any transaction/commit error.
func (s *Store) SaveOpportunityBatch(ctx context.Context, rows []OpportunityRow, expires []OpportunityExpire) (expired int64, failed map[string]int, saveErrs map[string]error, err error) {
	failed = map[string]int{}
	saveErrs = map[string]error{}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, failed, saveErrs, err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	for i := range rows {
		r := &rows[i]
		if _, e := tx.ExecContext(ctx, `INSERT INTO opportunities(id,kind,status,score,json,found_at,updated_at) VALUES(?,?,?,?,?,?,?)
			ON CONFLICT(id) DO UPDATE SET score=excluded.score, json=excluded.json, updated_at=excluded.updated_at,
			status=CASE WHEN opportunities.status='expired' THEN 'new' ELSE opportunities.status END`,
			r.ID, r.Kind, r.Status, r.Score, string(r.JSON), now, now); e != nil {
			failed[r.Kind]++
			if _, ok := saveErrs[r.Kind]; !ok {
				saveErrs[r.Kind] = e
			}
		}
	}
	for _, ex := range expires {
		if saveErrs[ex.Kind] != nil {
			continue
		}
		q := `UPDATE opportunities SET status='expired', updated_at=? WHERE kind=? AND status='new'`
		args := []any{now, ex.Kind}
		if len(ex.Keep) > 0 {
			q += ` AND id NOT IN (` + strings.TrimSuffix(strings.Repeat("?,", len(ex.Keep)), ",") + `)`
			for _, k := range ex.Keep {
				args = append(args, k)
			}
		}
		res, e := tx.ExecContext(ctx, q, args...)
		if e != nil {
			// Expire errors were non-fatal in the scanner's per-row loop.
			continue
		}
		n, _ := res.RowsAffected()
		expired += n
	}
	if err = tx.Commit(); err != nil {
		return 0, failed, saveErrs, err
	}
	return expired, failed, saveErrs, nil
}

const oppCols = `id,kind,status,score,json,found_at,updated_at`

func scanOpp(sc interface{ Scan(...any) error }) (*OpportunityRow, error) {
	var r OpportunityRow
	var js string
	var f, u int64
	if err := sc.Scan(&r.ID, &r.Kind, &r.Status, &r.Score, &js, &f, &u); err != nil {
		return nil, err
	}
	r.JSON, r.FoundAt, r.UpdatedAt = json.RawMessage(js), time.Unix(f, 0).UTC(), time.Unix(u, 0).UTC()
	return &r, nil
}

func (s *Store) GetOpportunity(ctx context.Context, id string) (*OpportunityRow, error) {
	r, err := scanOpp(s.db.QueryRowContext(ctx, `SELECT `+oppCols+` FROM opportunities WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("opportunity %s: %w", id, ErrNotFound)
	}
	return r, err
}

// ListOpportunities returns hits by edge tier, then score; statuses and kinds
// filter when set. The tier is applied before LIMIT so truncation sees an
// already-ranked set.
func (s *Store) ListOpportunities(ctx context.Context, statuses, kinds []string, limit int) ([]OpportunityRow, error) {
	if limit <= 0 {
		limit = 200
	}
	q := `SELECT ` + oppCols + ` FROM opportunities WHERE 1=1`
	var args []any
	in := func(col string, vals []string) {
		if len(vals) == 0 {
			return
		}
		q += ` AND ` + col + ` IN (` + strings.TrimSuffix(strings.Repeat("?,", len(vals)), ",") + `)`
		for _, v := range vals {
			args = append(args, v)
		}
	}
	in("status", statuses)
	in("kind", kinds)
	// Tier before score: LIMIT is applied inside SQLite, so ordering by score
	// alone truncates a 7.5-score book contradiction below a 92-score lead
	// before Go ever sees it. Keep this CASE in step with opps.EdgeTier.
	q += ` ORDER BY CASE kind
		WHEN 'sum_to_one' THEN 1 WHEN 'ladder' THEN 1 WHEN 'logical' THEN 1
		WHEN 'settlement_carry' THEN 1 WHEN 'basis' THEN 1
		WHEN 'funding' THEN 2
		WHEN 'cross_venue' THEN 3 WHEN 'flow' THEN 3 WHEN 'news_lag' THEN 3 WHEN 'catalyst' THEN 3
		WHEN 'crypto_threshold' THEN 4 WHEN 'longshot' THEN 4
		ELSE 4 END ASC, score DESC, updated_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OpportunityRow
	for rows.Next() {
		r, err := scanOpp(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (s *Store) SetOpportunityStatus(ctx context.Context, id, status string, js json.RawMessage) error {
	q, args := `UPDATE opportunities SET status=?, updated_at=? WHERE id=?`, []any{status, time.Now().Unix(), id}
	if js != nil {
		q, args = `UPDATE opportunities SET status=?, json=?, updated_at=? WHERE id=?`, []any{status, string(js), time.Now().Unix(), id}
	}
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("opportunity %s: %w", id, ErrNotFound)
	}
	return nil
}

// ExpireOpportunities marks new hits of a kind that the latest scan didn't
// find again as expired; dismissed and forecast ones keep their status.
func (s *Store) ExpireOpportunities(ctx context.Context, kind string, keep []string) (int64, error) {
	q := `UPDATE opportunities SET status='expired', updated_at=? WHERE kind=? AND status='new'`
	args := []any{time.Now().Unix(), kind}
	if len(keep) > 0 {
		q += ` AND id NOT IN (` + strings.TrimSuffix(strings.Repeat("?,", len(keep)), ",") + `)`
		for _, k := range keep {
			args = append(args, k)
		}
	}
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ---- agent decision traces ----

const (
	maxTraceQuestion = 300
	maxTracePreview  = 400
	maxTraceDetail   = 1000
)

// AgentRun is one Handle call recorded by the agent loop. StartedAt is when
// the run began; FinishedAt is zero while the run is still in flight.
type AgentRun struct {
	ID         string    `json:"id"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at,omitempty"`
	Model      string    `json:"model"`
	SystemHash string    `json:"system_hash"`
	Steps      int       `json:"steps"`
	Outcome    string    `json:"outcome"`
	Question   string    `json:"question"`
}

// TraceSpan is one event in a run: a tool call, an LLM round-trip, or the
// final outcome.
type TraceSpan struct {
	ID          int64  `json:"id"`
	RunID       string `json:"run_id"`
	Seq         int    `json:"seq"`
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	ArgsHash    string `json:"args_hash,omitempty"`
	ArgsPreview string `json:"args_preview,omitempty"`
	OK          bool   `json:"ok"`
	MS          int64  `json:"ms"`
	Detail      string `json:"detail,omitempty"`
}

// clipTrace truncates s to at most n bytes without splitting a UTF-8 rune.
func clipTrace(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := n
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

// StartAgentRun inserts a running agent_runs row. It fills ID and StartedAt
// when empty and clips Question to maxTraceQuestion bytes.
func (s *Store) StartAgentRun(ctx context.Context, r *AgentRun) error {
	if r.ID == "" {
		r.ID = NewID("run")
	}
	if r.StartedAt.IsZero() {
		r.StartedAt = time.Now()
	}
	r.Question = clipTrace(r.Question, maxTraceQuestion)
	_, err := s.db.ExecContext(ctx, `INSERT INTO agent_runs (id,started_at,finished_at,model,system_hash,steps,outcome,question)
		VALUES (?,?,?,?,?,?,?,?)`,
		r.ID, r.StartedAt.Unix(), 0, r.Model, r.SystemHash, 0, "", r.Question)
	return err
}

// FinishAgentRun closes a run with its final tool-call count and outcome.
func (s *Store) FinishAgentRun(ctx context.Context, id string, steps int, outcome string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE agent_runs SET finished_at=?, steps=?, outcome=? WHERE id=?`,
		time.Now().Unix(), steps, outcome, id)
	return err
}

// AddTraceSpan appends a span to a run, clipping the preview and detail. It
// fills sp.ID with the assigned rowid.
func (s *Store) AddTraceSpan(ctx context.Context, sp *TraceSpan) error {
	sp.ArgsPreview = clipTrace(sp.ArgsPreview, maxTracePreview)
	sp.Detail = clipTrace(sp.Detail, maxTraceDetail)
	ok := 0
	if sp.OK {
		ok = 1
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO trace_spans (run_id,seq,kind,name,args_hash,args_preview,ok,ms,detail)
		VALUES (?,?,?,?,?,?,?,?,?)`,
		sp.RunID, sp.Seq, sp.Kind, sp.Name, sp.ArgsHash, sp.ArgsPreview, ok, sp.MS, sp.Detail)
	if err != nil {
		return err
	}
	if sp.ID == 0 {
		sp.ID, _ = res.LastInsertId()
	}
	return nil
}

// TraceFor returns one run's spans in seq order.
func (s *Store) TraceFor(ctx context.Context, runID string) ([]TraceSpan, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,run_id,seq,kind,COALESCE(name,''),COALESCE(args_hash,''),COALESCE(args_preview,''),COALESCE(ok,0),COALESCE(ms,0),COALESCE(detail,'')
		FROM trace_spans WHERE run_id=? ORDER BY seq ASC, id ASC`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TraceSpan
	for rows.Next() {
		var sp TraceSpan
		if err := rows.Scan(&sp.ID, &sp.RunID, &sp.Seq, &sp.Kind, &sp.Name, &sp.ArgsHash, &sp.ArgsPreview, &sp.OK, &sp.MS, &sp.Detail); err != nil {
			return nil, err
		}
		out = append(out, sp)
	}
	return out, rows.Err()
}

// RecentAgentRuns returns the newest runs first.
func (s *Store) RecentAgentRuns(ctx context.Context, limit int) ([]AgentRun, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,started_at,COALESCE(finished_at,0),COALESCE(model,''),COALESCE(system_hash,''),COALESCE(steps,0),COALESCE(outcome,''),COALESCE(question,'')
		FROM agent_runs ORDER BY started_at DESC, rowid DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentRun
	for rows.Next() {
		var r AgentRun
		var started, finished int64
		if err := rows.Scan(&r.ID, &started, &finished, &r.Model, &r.SystemHash, &r.Steps, &r.Outcome, &r.Question); err != nil {
			return nil, err
		}
		r.StartedAt = time.Unix(started, 0).UTC()
		if finished != 0 {
			r.FinishedAt = time.Unix(finished, 0).UTC()
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
