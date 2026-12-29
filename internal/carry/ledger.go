package carry

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	_ "modernc.org/sqlite"
)

// v1Columns are the original mira-lab carry_ledger.db columns, kept in the
// same order and types so a v1 file can be opened, migrated additively and
// read without losing old rows.
var v1Columns = []string{
	"ts", "taken_at", "symbol", "token", "session", "token_price", "oracle_price", "oracle_age_h",
	"premium_bps", "perp_coin", "perp_mark", "funding_apr_pct", "funding_hourly_rate",
	"token_vs_perp_bps", "perp_vs_close_pct", "perp_bid", "perp_ask", "perp_spread_bps",
	"perp_bid_depth_usd", "perp_ask_depth_usd", "fund_mean_apr_pct", "fund_stdev_apr_pct",
	"fund_pct_pos", "fund_hours",
}

type columnDef struct{ name, typ string }

var v2Columns = []columnDef{
	{"fund_mean_7d_apr_pct", "REAL"},
	{"perp_taker_bps", "REAL"},
	{"token_pool", "TEXT"},
	{"token_pool_type", "TEXT"},
	{"token_pool_fee_bps", "REAL"},
	{"token_quote_notional_usd", "REAL"},
	{"token_quote_entry_usd", "REAL"},
	{"token_quote_tokens_out", "REAL"},
	{"token_quote_exit_usd", "REAL"},
	{"token_quote_mid_price", "REAL"},
	{"token_quote_entry_price", "REAL"},
	{"token_quote_exit_price", "REAL"},
	{"token_quote_entry_impact_bps", "REAL"},
	{"token_quote_exit_impact_bps", "REAL"},
	{"token_quote_impact_bps", "REAL"},
	{"token_round_trip_bps", "REAL"},
	{"token_round_trip_cost_usd", "REAL"},
	{"token_depth_usd", "REAL"},
	{"token_depth_cap_bps", "REAL"},
	{"token_depth_capped", "INTEGER"},
	{"token_pool_liquidity", "TEXT"},
	{"token_quote_block", "INTEGER"},
	{"token_quote_source", "TEXT"},
	{"token_quote_at", "INTEGER"},
	{"token_quote_error", "TEXT"},
}

var allColumns = func() []string {
	out := append([]string(nil), v1Columns...)
	for _, c := range v2Columns {
		out = append(out, c.name)
	}
	return out
}()

const createSnapshotsSQL = `CREATE TABLE IF NOT EXISTS carry_snapshots (
  ts INTEGER NOT NULL,
  taken_at INTEGER NOT NULL,
  symbol TEXT NOT NULL,
  token TEXT,
  session TEXT,
  token_price REAL,
  oracle_price REAL,
  oracle_age_h REAL,
  premium_bps REAL,
  perp_coin TEXT,
  perp_mark REAL,
  funding_apr_pct REAL,
  funding_hourly_rate REAL,
  token_vs_perp_bps REAL,
  perp_vs_close_pct REAL,
  perp_bid REAL,
  perp_ask REAL,
  perp_spread_bps REAL,
  perp_bid_depth_usd REAL,
  perp_ask_depth_usd REAL,
  fund_mean_apr_pct REAL,
  fund_stdev_apr_pct REAL,
  fund_pct_pos REAL,
  fund_hours INTEGER,
  fund_mean_7d_apr_pct REAL,
  perp_taker_bps REAL,
  token_pool TEXT,
  token_pool_type TEXT,
  token_pool_fee_bps REAL,
  token_quote_notional_usd REAL,
  token_quote_entry_usd REAL,
  token_quote_tokens_out REAL,
  token_quote_exit_usd REAL,
  token_quote_mid_price REAL,
  token_quote_entry_price REAL,
  token_quote_exit_price REAL,
  token_quote_entry_impact_bps REAL,
  token_quote_exit_impact_bps REAL,
  token_quote_impact_bps REAL,
  token_round_trip_bps REAL,
  token_round_trip_cost_usd REAL,
  token_depth_usd REAL,
  token_depth_cap_bps REAL,
  token_depth_capped INTEGER,
  token_pool_liquidity TEXT,
  token_quote_block INTEGER,
  token_quote_source TEXT,
  token_quote_at INTEGER,
  token_quote_error TEXT,
  PRIMARY KEY (ts, symbol)
);
CREATE INDEX IF NOT EXISTS carry_snapshots_symbol ON carry_snapshots(symbol, ts);
`

// Ledger is the carry v2 SQLite database. The default file is
// data/carry_ledger_v2.db so the existing mira-lab carry_ledger.db is never
// touched; opening a v1 file instead migrates it additively.
type Ledger struct{ db *sql.DB }

func OpenLedgerPath(path string) (*Ledger, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("carry ledger: empty path")
	}
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	l := &Ledger{db: db}
	if err := l.Migrate(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return l, nil
}

func (l *Ledger) Close() error {
	if l == nil || l.db == nil {
		return nil
	}
	return l.db.Close()
}

func (l *Ledger) DB() *sql.DB {
	if l == nil {
		return nil
	}
	return l.db
}

// Migrate creates the table and adds every v2 column that is missing. On a
// v1 file this preserves all existing rows with NULL in the new columns.
func (l *Ledger) Migrate(ctx context.Context) error {
	if l == nil || l.db == nil {
		return errors.New("carry ledger: nil db")
	}
	if _, err := l.db.ExecContext(ctx, createSnapshotsSQL); err != nil {
		return fmt.Errorf("carry ledger migrate: %w", err)
	}
	rows, err := l.db.QueryContext(ctx, `PRAGMA table_info(carry_snapshots)`)
	if err != nil {
		return fmt.Errorf("carry ledger table_info: %w", err)
	}
	have := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		have[strings.ToLower(name)] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range v2Columns {
		if have[c.name] {
			continue
		}
		if _, err := l.db.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE carry_snapshots ADD COLUMN %s %s`, c.name, c.typ)); err != nil {
			return fmt.Errorf("carry ledger add column %s: %w", c.name, err)
		}
	}
	return nil
}

func nilF(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func nilI(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func nilB(p *bool) any {
	if p == nil {
		return nil
	}
	if *p {
		return 1
	}
	return 0
}

func nilS(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

// StoreSnapshot writes rows idempotently per (ts, symbol), replacing an
// earlier snapshot for the same hourly bucket.
func (l *Ledger) StoreSnapshot(ctx context.Context, rows []SnapshotRow) (int, error) {
	if l == nil || l.db == nil {
		return 0, errors.New("carry ledger: nil db")
	}
	if len(rows) == 0 {
		return 0, nil
	}
	placeholders := strings.TrimRight(strings.Repeat("?,", len(allColumns)), ",")
	query := fmt.Sprintf(`INSERT OR REPLACE INTO carry_snapshots (%s) VALUES (%s)`, strings.Join(allColumns, ","), placeholders)
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	n := 0
	for _, r := range rows {
		args := []any{
			r.TS, r.TakenAt, r.Symbol, nilS(r.Token), nilS(r.Session),
			nilF(r.TokenPrice), nilF(r.OraclePrice), nilF(r.OracleAgeH), nilF(r.PremiumBps),
			nilS(r.PerpCoin), nilF(r.PerpMark), nilF(r.FundingAPR), nilF(r.FundingHourly),
			nilF(r.TokenVsPerpBps), nilF(r.PerpVsClosePct), nilF(r.PerpBid), nilF(r.PerpAsk),
			nilF(r.PerpSpreadBps), nilF(r.PerpBidDepthUSD), nilF(r.PerpAskDepthUSD),
			nilF(r.FundMeanAPR), nilF(r.FundStdevAPR), nilF(r.FundPctPos), nilI(r.FundHours),
			nilF(r.FundMean7dAPR), nilF(r.PerpTakerBps),
			nilS(r.TokenPool), nilS(r.TokenPoolType), nilF(r.TokenPoolFeeBps),
			nilF(r.TokenQuoteNotionalUSD), nilF(r.TokenQuoteEntryUSD), nilF(r.TokenQuoteTokensOut),
			nilF(r.TokenQuoteExitUSD), nilF(r.TokenQuoteMidPrice), nilF(r.TokenQuoteEntryPrice),
			nilF(r.TokenQuoteExitPrice), nilF(r.TokenQuoteEntryImpact), nilF(r.TokenQuoteExitImpact),
			nilF(r.TokenQuoteImpactBps), nilF(r.TokenRoundTripBps), nilF(r.TokenRoundTripCostUSD),
			nilF(r.TokenDepthUSD), nilF(r.TokenDepthCapBps), nilB(r.TokenDepthCapped),
			nilS(r.TokenPoolLiquidity), nilI(r.TokenQuoteBlock), nilS(r.TokenQuoteSource),
			nilI(r.TokenQuoteAt), nilS(r.TokenQuoteError),
		}
		if len(args) != len(allColumns) {
			return 0, fmt.Errorf("carry ledger: column/arg mismatch %d vs %d", len(allColumns), len(args))
		}
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return 0, fmt.Errorf("store carry snapshot %s: %w", r.Symbol, err)
		}
		n++
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}

// scanRow carries the nullable SQL destinations for the full v2 row.
type scanRow struct {
	ts, takenAt                                                      int64
	symbol                                                           string
	token, session                                                   sql.NullString
	tokenPrice, oraclePrice, oracleAgeH, premiumBps                  sql.NullFloat64
	perpCoin                                                         sql.NullString
	perpMark, fundingAPR, fundingHourly, tokenVsPerp, perpVsClose    sql.NullFloat64
	perpBid, perpAsk, perpSpread, perpBidDepth, perpAskDepth         sql.NullFloat64
	fundMean, fundStdev, fundPctPos                                  sql.NullFloat64
	fundHours                                                        sql.NullInt64
	fundMean7d, perpTaker                                            sql.NullFloat64
	tokenPool, tokenPoolType                                         sql.NullString
	tokenPoolFee                                                     sql.NullFloat64
	tokenQuoteNotional, tokenQuoteEntry, tokenQuoteTokensOut         sql.NullFloat64
	tokenQuoteExit, tokenQuoteMid, tokenQuoteEntryPrice              sql.NullFloat64
	tokenQuoteExitPrice, tokenQuoteEntryImpact, tokenQuoteExitImpact sql.NullFloat64
	tokenQuoteImpact, tokenRoundTrip, tokenRoundTripCost             sql.NullFloat64
	tokenDepth, tokenDepthCap                                        sql.NullFloat64
	tokenDepthCapped                                                 sql.NullInt64
	tokenPoolLiquidity                                               sql.NullString
	tokenQuoteBlock, tokenQuoteAt                                    sql.NullInt64
	tokenQuoteSource, tokenQuoteError                                sql.NullString
}

func (r *scanRow) dests() []any {
	return []any{
		&r.ts, &r.takenAt, &r.symbol, &r.token, &r.session,
		&r.tokenPrice, &r.oraclePrice, &r.oracleAgeH, &r.premiumBps,
		&r.perpCoin, &r.perpMark, &r.fundingAPR, &r.fundingHourly,
		&r.tokenVsPerp, &r.perpVsClose, &r.perpBid, &r.perpAsk, &r.perpSpread,
		&r.perpBidDepth, &r.perpAskDepth, &r.fundMean, &r.fundStdev, &r.fundPctPos,
		&r.fundHours, &r.fundMean7d, &r.perpTaker,
		&r.tokenPool, &r.tokenPoolType, &r.tokenPoolFee,
		&r.tokenQuoteNotional, &r.tokenQuoteEntry, &r.tokenQuoteTokensOut,
		&r.tokenQuoteExit, &r.tokenQuoteMid, &r.tokenQuoteEntryPrice, &r.tokenQuoteExitPrice,
		&r.tokenQuoteEntryImpact, &r.tokenQuoteExitImpact, &r.tokenQuoteImpact,
		&r.tokenRoundTrip, &r.tokenRoundTripCost, &r.tokenDepth, &r.tokenDepthCap,
		&r.tokenDepthCapped, &r.tokenPoolLiquidity, &r.tokenQuoteBlock, &r.tokenQuoteSource,
		&r.tokenQuoteAt, &r.tokenQuoteError,
	}
}

func pf(n sql.NullFloat64) *float64 {
	if !n.Valid {
		return nil
	}
	v := n.Float64
	return &v
}

func pi(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}

func ps(n sql.NullString) string {
	if !n.Valid {
		return ""
	}
	return n.String
}

func (r *scanRow) row() SnapshotRow {
	out := SnapshotRow{
		TS: r.ts, TakenAt: r.takenAt, Symbol: r.symbol, Token: ps(r.token), Session: ps(r.session),
		TokenPrice: pf(r.tokenPrice), OraclePrice: pf(r.oraclePrice), OracleAgeH: pf(r.oracleAgeH),
		PremiumBps: pf(r.premiumBps), PerpCoin: ps(r.perpCoin), PerpMark: pf(r.perpMark),
		FundingAPR: pf(r.fundingAPR), FundingHourly: pf(r.fundingHourly),
		TokenVsPerpBps: pf(r.tokenVsPerp), PerpVsClosePct: pf(r.perpVsClose),
		PerpBid: pf(r.perpBid), PerpAsk: pf(r.perpAsk), PerpSpreadBps: pf(r.perpSpread),
		PerpBidDepthUSD: pf(r.perpBidDepth), PerpAskDepthUSD: pf(r.perpAskDepth),
		FundMeanAPR: pf(r.fundMean), FundMean7dAPR: pf(r.fundMean7d),
		FundStdevAPR: pf(r.fundStdev), FundPctPos: pf(r.fundPctPos), FundHours: pi(r.fundHours),
		PerpTakerBps: pf(r.perpTaker),
		TokenPool:    ps(r.tokenPool), TokenPoolType: ps(r.tokenPoolType),
		TokenPoolFeeBps:       pf(r.tokenPoolFee),
		TokenQuoteNotionalUSD: pf(r.tokenQuoteNotional), TokenQuoteEntryUSD: pf(r.tokenQuoteEntry),
		TokenQuoteTokensOut: pf(r.tokenQuoteTokensOut), TokenQuoteExitUSD: pf(r.tokenQuoteExit),
		TokenQuoteMidPrice: pf(r.tokenQuoteMid), TokenQuoteEntryPrice: pf(r.tokenQuoteEntryPrice),
		TokenQuoteExitPrice: pf(r.tokenQuoteExitPrice), TokenQuoteEntryImpact: pf(r.tokenQuoteEntryImpact),
		TokenQuoteExitImpact: pf(r.tokenQuoteExitImpact), TokenQuoteImpactBps: pf(r.tokenQuoteImpact),
		TokenRoundTripBps: pf(r.tokenRoundTrip), TokenRoundTripCostUSD: pf(r.tokenRoundTripCost),
		TokenDepthUSD: pf(r.tokenDepth), TokenDepthCapBps: pf(r.tokenDepthCap),
		TokenPoolLiquidity: ps(r.tokenPoolLiquidity), TokenQuoteBlock: pi(r.tokenQuoteBlock),
		TokenQuoteSource: ps(r.tokenQuoteSource), TokenQuoteAt: pi(r.tokenQuoteAt),
		TokenQuoteError: ps(r.tokenQuoteError),
	}
	if r.tokenDepthCapped.Valid {
		v := r.tokenDepthCapped.Int64 != 0
		out.TokenDepthCapped = &v
	}
	return out
}

const selectCols = `ts,taken_at,symbol,token,session,token_price,oracle_price,oracle_age_h,premium_bps,
 perp_coin,perp_mark,funding_apr_pct,funding_hourly_rate,token_vs_perp_bps,perp_vs_close_pct,
 perp_bid,perp_ask,perp_spread_bps,perp_bid_depth_usd,perp_ask_depth_usd,
 fund_mean_apr_pct,fund_stdev_apr_pct,fund_pct_pos,fund_hours,fund_mean_7d_apr_pct,perp_taker_bps,
 token_pool,token_pool_type,token_pool_fee_bps,token_quote_notional_usd,token_quote_entry_usd,
 token_quote_tokens_out,token_quote_exit_usd,token_quote_mid_price,token_quote_entry_price,
 token_quote_exit_price,token_quote_entry_impact_bps,token_quote_exit_impact_bps,
 token_quote_impact_bps,token_round_trip_bps,token_round_trip_cost_usd,token_depth_usd,
 token_depth_cap_bps,token_depth_capped,token_pool_liquidity,token_quote_block,
 token_quote_source,token_quote_at,token_quote_error`

func scanOne(sc interface{ Scan(...any) error }) (SnapshotRow, error) {
	var r scanRow
	if err := sc.Scan(r.dests()...); err != nil {
		return SnapshotRow{}, err
	}
	return r.row(), nil
}

// LatestRows returns the newest snapshot per symbol, ordered by trailing 30d
// funding APR descending (matching the v1 report).
func (l *Ledger) LatestRows(ctx context.Context) ([]SnapshotRow, error) {
	if l == nil || l.db == nil {
		return nil, errors.New("carry ledger: nil db")
	}
	q := fmt.Sprintf(`SELECT %s FROM carry_snapshots s
		JOIN (SELECT symbol AS msymbol, MAX(ts) AS mts FROM carry_snapshots GROUP BY symbol) m
		  ON m.msymbol = s.symbol AND m.mts = s.ts
		ORDER BY s.fund_mean_apr_pct DESC, s.symbol ASC`, selectCols)
	rows, err := l.db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SnapshotRow
	for rows.Next() {
		r, err := scanOne(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RowsAt returns all rows for one hourly bucket ts.
func (l *Ledger) RowsAt(ctx context.Context, ts int64) ([]SnapshotRow, error) {
	if l == nil || l.db == nil {
		return nil, errors.New("carry ledger: nil db")
	}
	q := fmt.Sprintf(`SELECT %s FROM carry_snapshots WHERE ts=? ORDER BY symbol`, selectCols)
	rows, err := l.db.QueryContext(ctx, q, ts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SnapshotRow
	for rows.Next() {
		r, err := scanOne(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Count returns the number of snapshot rows.
func (l *Ledger) Count(ctx context.Context) (int, error) {
	if l == nil || l.db == nil {
		return 0, errors.New("carry ledger: nil db")
	}
	var n int
	err := l.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM carry_snapshots`).Scan(&n)
	return n, err
}

// Distances returns the number of hourly buckets in the ledger (for the
// report's data-coverage note).
func (l *Ledger) Buckets(ctx context.Context) (int, error) {
	if l == nil || l.db == nil {
		return 0, errors.New("carry ledger: nil db")
	}
	var n int
	err := l.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT ts) FROM carry_snapshots`).Scan(&n)
	return n, err
}
