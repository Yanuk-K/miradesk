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

func (s *Store) Delete(ctx context.Context, k string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM kv WHERE k=?`, k)
	return err
}
