package edge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Yanuk-K/miradesk/internal/store"
)

const ledgerSchema = `
CREATE TABLE IF NOT EXISTS edge_opportunities (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  ts INTEGER NOT NULL,
  kind TEXT NOT NULL,
  event_id TEXT NOT NULL,
  event_title TEXT,
  legs_json TEXT NOT NULL,
  sets REAL NOT NULL DEFAULT 0,
  min_sets REAL NOT NULL DEFAULT 0,
  fillable_sets REAL NOT NULL DEFAULT 0,
  vwap_cost_usd REAL NOT NULL DEFAULT 0,
  total_cost_usd REAL NOT NULL DEFAULT 0,
  fee_usd REAL NOT NULL DEFAULT 0,
  fee_source TEXT NOT NULL DEFAULT '',
  gross_ev_usd REAL NOT NULL DEFAULT 0,
  net_ev_usd REAL NOT NULL DEFAULT 0,
  net_pct REAL NOT NULL DEFAULT 0,
  apr_pct REAL NOT NULL DEFAULT 0,
  days_left REAL NOT NULL DEFAULT 0,
  depth_ratio REAL NOT NULL DEFAULT 0,
  action TEXT NOT NULL DEFAULT 'shadow',
  strategy_id TEXT NOT NULL DEFAULT '',
  run_id TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'open',
  realized_pnl_usd REAL NOT NULL DEFAULT 0,
  reason TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS edge_opportunities_ts ON edge_opportunities(ts);
CREATE INDEX IF NOT EXISTS edge_opportunities_kind ON edge_opportunities(kind, ts);
CREATE INDEX IF NOT EXISTS edge_opportunities_event ON edge_opportunities(event_id);

CREATE TABLE IF NOT EXISTS edge_paper_trades (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  opportunity_id INTEGER,
  ts INTEGER NOT NULL,
  kind TEXT NOT NULL DEFAULT '',
  event_id TEXT NOT NULL DEFAULT '',
  legs_json TEXT NOT NULL DEFAULT '[]',
  sets REAL NOT NULL DEFAULT 0,
  cost_usd REAL NOT NULL DEFAULT 0,
  fee_usd REAL NOT NULL DEFAULT 0,
  fee_source TEXT NOT NULL DEFAULT '',
  expected_payout_usd REAL NOT NULL DEFAULT 0,
  net_ev_usd REAL NOT NULL DEFAULT 0,
  apr_pct REAL NOT NULL DEFAULT 0,
  action TEXT NOT NULL DEFAULT 'shadow',
  strategy_id TEXT NOT NULL DEFAULT '',
  run_id TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'open',
  realized_pnl_usd REAL NOT NULL DEFAULT 0,
  opened_at INTEGER NOT NULL DEFAULT 0,
  settled_at INTEGER NOT NULL DEFAULT 0,
  note TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS edge_paper_trades_ts ON edge_paper_trades(ts);
CREATE INDEX IF NOT EXISTS edge_paper_trades_status ON edge_paper_trades(status);
`

// Ledger keeps the deterministic edge desk's opportunity and paper-trade
// history in the same SQLite file as the rest of the desk.
type Ledger struct{ db *sql.DB }

// NewLedger wraps db and applies the idempotent edge migrations.
func NewLedger(db *sql.DB) (*Ledger, error) {
	if db == nil {
		return nil, errors.New("edge ledger: nil db")
	}
	l := &Ledger{db: db}
	if err := l.Migrate(context.Background()); err != nil {
		return nil, err
	}
	return l, nil
}

// OpenLedger reuses the desk store's SQLite file (its own tables).
func OpenLedger(st *store.Store) (*Ledger, error) {
	if st == nil || st.DB() == nil {
		return nil, errors.New("edge ledger: store is not open")
	}
	return NewLedger(st.DB())
}

// OpenLedgerPath opens (or creates) a SQLite file with the same pragmas as the
// desk store and migrates the edge tables.
func OpenLedgerPath(path string) (*Ledger, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("edge ledger: empty path")
	}
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	l, err := NewLedger(db)
	if err != nil {
		db.Close()
		return nil, err
	}
	return l, nil
}

// Close closes an independently opened ledger only; use CloseDB carefully
// when the DB is shared with the store. Provided for OpenLedgerPath callers.
func (l *Ledger) Close() error {
	if l == nil || l.db == nil {
		return nil
	}
	return l.db.Close()
}

// Migrate applies the edge tables and indexes. Every statement is
// IF NOT EXISTS, so repeated calls are idempotent.
func (l *Ledger) Migrate(ctx context.Context) error {
	if _, err := l.db.ExecContext(ctx, ledgerSchema); err != nil {
		return fmt.Errorf("edge ledger migrate: %w", err)
	}
	return nil
}

// OpportunityRecord is one edge_opportunities row.
type OpportunityRecord struct {
	ID             int64           `json:"id"`
	TS             int64           `json:"ts"`
	Kind           string          `json:"kind"`
	EventID        string          `json:"event_id"`
	EventTitle     string          `json:"event_title,omitempty"`
	LegsJSON       json.RawMessage `json:"legs"`
	Sets           float64         `json:"sets"`
	MinSets        float64         `json:"min_sets,omitempty"`
	FillableSets   float64         `json:"fillable_sets,omitempty"`
	VWAPCostUSD    float64         `json:"vwap_cost_usd"`
	TotalCostUSD   float64         `json:"total_cost_usd"`
	FeeUSD         float64         `json:"fee_usd"`
	FeeSource      string          `json:"fee_source"`
	GrossEVUSD     float64         `json:"gross_ev_usd"`
	NetEVUSD       float64         `json:"net_ev_usd"`
	NetPct         float64         `json:"net_pct"`
	APR            float64         `json:"apr_pct"`
	DaysLeft       float64         `json:"days_left"`
	DepthRatio     float64         `json:"depth_ratio"`
	Action         string          `json:"action"`
	StrategyID     string          `json:"strategy_id"`
	RunID          string          `json:"run_id"`
	Status         string          `json:"status"`
	RealizedPnLUSD float64         `json:"realized_pnl_usd"`
	Reason         string          `json:"reason,omitempty"`
}

// TradeRecord is one edge_paper_trades row.
type TradeRecord struct {
	ID                int64           `json:"id"`
	OpportunityID     int64           `json:"opportunity_id,omitempty"`
	TS                int64           `json:"ts"`
	Kind              string          `json:"kind"`
	EventID           string          `json:"event_id"`
	LegsJSON          json.RawMessage `json:"legs,omitempty"`
	Sets              float64         `json:"sets"`
	CostUSD           float64         `json:"cost_usd"`
	FeeUSD            float64         `json:"fee_usd"`
	FeeSource         string          `json:"fee_source"`
	ExpectedPayoutUSD float64         `json:"expected_payout_usd"`
	NetEVUSD          float64         `json:"net_ev_usd"`
	APR               float64         `json:"apr_pct"`
	Action            string          `json:"action"`
	StrategyID        string          `json:"strategy_id"`
	RunID             string          `json:"run_id"`
	Status            string          `json:"status"`
	RealizedPnLUSD    float64         `json:"realized_pnl_usd"`
	OpenedAt          int64           `json:"opened_at,omitempty"`
	SettledAt         int64           `json:"settled_at,omitempty"`
	Note              string          `json:"note,omitempty"`
}

// RecordFromOpportunity builds an opportunity ledger row from a scan hit.
func RecordFromOpportunity(opp Opportunity, ts time.Time, action, strategyID, runID, status string) OpportunityRecord {
	if ts.IsZero() {
		ts = time.Now()
	}
	if action == "" {
		action = opp.Action
	}
	if action == "" {
		action = ActionShadow
	}
	if status == "" {
		status = "open"
	}
	legs, _ := json.Marshal(opp.Legs)
	return OpportunityRecord{
		TS: ts.Unix(), Kind: opp.Kind, EventID: opp.EventID, EventTitle: opp.EventTitle, LegsJSON: legs,
		Sets: opp.Sets, MinSets: opp.MinSets, FillableSets: opp.FillableSets,
		VWAPCostUSD: opp.VWAPCostUSD, TotalCostUSD: opp.CostUSD, FeeUSD: opp.TotalFeeUSD, FeeSource: opp.FeeSource,
		GrossEVUSD: opp.GrossPayoutUSD, NetEVUSD: opp.NetEVUSD, NetPct: opp.NetPct, APR: opp.APR,
		DaysLeft: opp.DaysLeft, DepthRatio: opp.DepthRatio, Action: action, StrategyID: strategyID,
		RunID: runID, Status: status,
	}
}

func (l *Ledger) LogOpportunity(ctx context.Context, rec OpportunityRecord) (int64, error) {
	if rec.TS == 0 {
		rec.TS = time.Now().Unix()
	}
	if rec.Action == "" {
		rec.Action = ActionShadow
	}
	if rec.Status == "" {
		rec.Status = "open"
	}
	if len(rec.LegsJSON) == 0 {
		rec.LegsJSON = json.RawMessage("[]")
	}
	res, err := l.db.ExecContext(ctx, `INSERT INTO edge_opportunities
	  (ts,kind,event_id,event_title,legs_json,sets,min_sets,fillable_sets,vwap_cost_usd,total_cost_usd,fee_usd,fee_source,
	   gross_ev_usd,net_ev_usd,net_pct,apr_pct,days_left,depth_ratio,action,strategy_id,run_id,status,realized_pnl_usd,reason)
	  VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		rec.TS, rec.Kind, rec.EventID, rec.EventTitle, string(rec.LegsJSON), rec.Sets, rec.MinSets, rec.FillableSets,
		rec.VWAPCostUSD, rec.TotalCostUSD, rec.FeeUSD, rec.FeeSource, rec.GrossEVUSD, rec.NetEVUSD, rec.NetPct, rec.APR,
		rec.DaysLeft, rec.DepthRatio, rec.Action, rec.StrategyID, rec.RunID, rec.Status, rec.RealizedPnLUSD, rec.Reason)
	if err != nil {
		return 0, fmt.Errorf("log opportunity: %w", err)
	}
	return res.LastInsertId()
}

func (l *Ledger) LogTrade(ctx context.Context, rec TradeRecord) (int64, error) {
	if rec.TS == 0 {
		rec.TS = time.Now().Unix()
	}
	if rec.Action == "" {
		rec.Action = ActionShadow
	}
	if rec.Status == "" {
		rec.Status = "open"
	}
	if len(rec.LegsJSON) == 0 {
		rec.LegsJSON = json.RawMessage("[]")
	}
	res, err := l.db.ExecContext(ctx, `INSERT INTO edge_paper_trades
	  (opportunity_id,ts,kind,event_id,legs_json,sets,cost_usd,fee_usd,fee_source,expected_payout_usd,net_ev_usd,apr_pct,
	   action,strategy_id,run_id,status,realized_pnl_usd,opened_at,settled_at,note)
	  VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		nullableID(rec.OpportunityID), rec.TS, rec.Kind, rec.EventID, string(rec.LegsJSON), rec.Sets, rec.CostUSD,
		rec.FeeUSD, rec.FeeSource, rec.ExpectedPayoutUSD, rec.NetEVUSD, rec.APR, rec.Action, rec.StrategyID,
		rec.RunID, rec.Status, rec.RealizedPnLUSD, rec.OpenedAt, rec.SettledAt, rec.Note)
	if err != nil {
		return 0, fmt.Errorf("log paper trade: %w", err)
	}
	return res.LastInsertId()
}

func nullableID(id int64) any {
	if id <= 0 {
		return nil
	}
	return id
}

// SettleTrade records the final status/realized P&L for a paper trade.
func (l *Ledger) SettleTrade(ctx context.Context, id int64, status string, realizedPnlUSD float64, note string) error {
	if id <= 0 {
		return errors.New("settle trade: missing id")
	}
	if status == "" {
		status = "settled"
	}
	res, err := l.db.ExecContext(ctx, `UPDATE edge_paper_trades SET status=?, realized_pnl_usd=?, settled_at=?, note=CASE WHEN ?='' THEN note ELSE ? END WHERE id=?`,
		status, realizedPnlUSD, time.Now().Unix(), note, note, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("paper trade %d: %w", id, sql.ErrNoRows)
	}
	return nil
}

// ListOpportunities returns newest-first ledger rows.
func (l *Ledger) ListOpportunities(ctx context.Context, limit int) ([]OpportunityRecord, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := l.db.QueryContext(ctx, `SELECT id,ts,kind,event_id,COALESCE(event_title,''),legs_json,sets,min_sets,fillable_sets,
	  vwap_cost_usd,total_cost_usd,fee_usd,COALESCE(fee_source,''),gross_ev_usd,net_ev_usd,net_pct,apr_pct,days_left,depth_ratio,
	  action,COALESCE(strategy_id,''),COALESCE(run_id,''),status,realized_pnl_usd,COALESCE(reason,'')
	  FROM edge_opportunities ORDER BY ts DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OpportunityRecord
	for rows.Next() {
		var r OpportunityRecord
		var legs string
		if err := rows.Scan(&r.ID, &r.TS, &r.Kind, &r.EventID, &r.EventTitle, &legs, &r.Sets, &r.MinSets, &r.FillableSets,
			&r.VWAPCostUSD, &r.TotalCostUSD, &r.FeeUSD, &r.FeeSource, &r.GrossEVUSD, &r.NetEVUSD, &r.NetPct, &r.APR,
			&r.DaysLeft, &r.DepthRatio, &r.Action, &r.StrategyID, &r.RunID, &r.Status, &r.RealizedPnLUSD, &r.Reason); err != nil {
			return nil, err
		}
		if legs != "" {
			r.LegsJSON = json.RawMessage(legs)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListTrades returns newest-first paper-trade rows.
func (l *Ledger) ListTrades(ctx context.Context, limit int) ([]TradeRecord, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := l.db.QueryContext(ctx, `SELECT id,COALESCE(opportunity_id,0),ts,kind,event_id,legs_json,sets,cost_usd,fee_usd,
	  COALESCE(fee_source,''),expected_payout_usd,net_ev_usd,apr_pct,action,COALESCE(strategy_id,''),COALESCE(run_id,''),
	  status,realized_pnl_usd,opened_at,settled_at,COALESCE(note,'')
	  FROM edge_paper_trades ORDER BY ts DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TradeRecord
	for rows.Next() {
		var r TradeRecord
		var legs string
		if err := rows.Scan(&r.ID, &r.OpportunityID, &r.TS, &r.Kind, &r.EventID, &legs, &r.Sets, &r.CostUSD, &r.FeeUSD,
			&r.FeeSource, &r.ExpectedPayoutUSD, &r.NetEVUSD, &r.APR, &r.Action, &r.StrategyID, &r.RunID, &r.Status,
			&r.RealizedPnLUSD, &r.OpenedAt, &r.SettledAt, &r.Note); err != nil {
			return nil, err
		}
		if legs != "" {
			r.LegsJSON = json.RawMessage(legs)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// KindSummary aggregates one opportunity kind for the report command.
type KindSummary struct {
	Kind           string  `json:"kind"`
	Opportunities  int     `json:"opportunities"`
	NetEVUSD       float64 `json:"net_ev_usd"`
	RealizedPnLUSD float64 `json:"realized_pnl_usd"`
	AvgAPR         float64 `json:"avg_apr_pct"`
}

// Report is the ledger summary printed by `miradesk edge report`.
type Report struct {
	Opportunities   int                     `json:"opportunities"`
	PaperTrades     int                     `json:"paper_trades"`
	ByAction        map[string]int          `json:"by_action"`
	ByKind          map[string]*KindSummary `json:"by_kind"`
	TotalNetEVUSD   float64                 `json:"total_net_ev_usd"`
	TotalRealized   float64                 `json:"total_realized_pnl_usd"`
	OpportunityRows []OpportunityRecord     `json:"opportunities_detail,omitempty"`
	Trades          []TradeRecord           `json:"trades,omitempty"`
}

// Report summarises the ledger, optionally including detail rows.
func (l *Ledger) Report(ctx context.Context, includeDetails bool, limit int) (*Report, error) {
	if limit <= 0 {
		limit = 50
	}
	rep := &Report{ByAction: map[string]int{}, ByKind: map[string]*KindSummary{}}
	opps, err := l.ListOpportunities(ctx, limit)
	if err != nil {
		return nil, err
	}
	// Counts/totals cover all rows even when detail is limited.
	rows, err := l.db.QueryContext(ctx, `SELECT kind,action,COALESCE(net_ev_usd,0),COALESCE(apr_pct,0),COALESCE(realized_pnl_usd,0) FROM edge_opportunities`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var kind, action string
		var net, apr, realized float64
		if err := rows.Scan(&kind, &action, &net, &apr, &realized); err != nil {
			rows.Close()
			return nil, err
		}
		rep.Opportunities++
		rep.ByAction[action]++
		rep.TotalNetEVUSD += net
		rep.TotalRealized += realized
		ks := rep.ByKind[kind]
		if ks == nil {
			ks = &KindSummary{Kind: kind}
			rep.ByKind[kind] = ks
		}
		ks.Opportunities++
		ks.NetEVUSD += net
		ks.RealizedPnLUSD += realized
		ks.AvgAPR += apr
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for _, ks := range rep.ByKind {
		ks.NetEVUSD = round(ks.NetEVUSD, 6)
		ks.RealizedPnLUSD = round(ks.RealizedPnLUSD, 6)
		if ks.Opportunities > 0 {
			ks.AvgAPR = round(ks.AvgAPR/float64(ks.Opportunities), 2)
		}
	}
	trades, err := l.ListTrades(ctx, limit)
	if err != nil {
		return nil, err
	}
	if err := l.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM edge_paper_trades`).Scan(&rep.PaperTrades); err != nil {
		return nil, err
	}
	rep.TotalNetEVUSD = round(rep.TotalNetEVUSD, 6)
	rep.TotalRealized = round(rep.TotalRealized, 6)
	if includeDetails {
		rep.OpportunityRows = opps
		rep.Trades = trades
	}
	return rep, nil
}

// RealizationRatio is realized P&L over modeled net EV for the resolved paper
// book (0 when nothing modeled).
func (r *Report) RealizationRatio() float64 {
	if r == nil || math.Abs(r.TotalNetEVUSD) < 1e-12 {
		return 0
	}
	return r.TotalRealized / r.TotalNetEVUSD
}
