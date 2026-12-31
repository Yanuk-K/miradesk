package pmstudy

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// EnrichOptions controls the public data-api enrichment pass.
type EnrichOptions struct {
	DBPath  string
	Wallet  string // wallet whose activity is recorded (read-only public feed)
	MaxPage int
	Logf    func(string, ...any)
}

// Enrich pulls public data-api trade tapes for every captured market, the
// wallet's activity (splits/merges/redeems/trades) in the capture window, and
// Gamma resolution state for markets that have ended. All calls are public,
// unauthenticated reads.
func Enrich(ctx context.Context, h *HTTPClient, opt EnrichOptions) error {
	if opt.MaxPage <= 0 {
		opt.MaxPage = 60
	}
	if opt.Logf == nil {
		opt.Logf = func(string, ...any) {}
	}
	db, err := OpenDB(opt.DBPath)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS wallet_activity (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		wallet TEXT, ts INTEGER, type TEXT, slug TEXT, condition_id TEXT, token_id TEXT,
		outcome TEXT, side TEXT, price REAL, size REAL, usdc_size REAL, tx_hash TEXT, title TEXT);
		CREATE INDEX IF NOT EXISTS wallet_activity_ts ON wallet_activity(wallet, ts);
	`); err != nil {
		return err
	}
	type mrow struct {
		Slug, Asset, Dur, CondID string
		Start, End, First, Last  int64
	}
	rows, err := db.Query(`SELECT slug,asset,dur_label,COALESCE(condition_id,''),start_unix,end_unix,COALESCE(raw_first_ms,0),COALESCE(raw_last_ms,0) FROM markets ORDER BY start_unix`)
	if err != nil {
		return err
	}
	var markets []mrow
	for rows.Next() {
		var m mrow
		if err := rows.Scan(&m.Slug, &m.Asset, &m.Dur, &m.CondID, &m.Start, &m.End, &m.First, &m.Last); err != nil {
			rows.Close()
			return err
		}
		markets = append(markets, m)
	}
	rows.Close()
	totalAPI := 0
	for _, m := range markets {
		if m.CondID == "" || m.First == 0 {
			continue
		}
		n, err := enrichMarketTrades(ctx, h, db, m.Slug, m.CondID, m.First-120_000, m.Last+120_000, opt.MaxPage)
		if err != nil {
			opt.Logf("enrich trades %s: %v", m.Slug, err)
			continue
		}
		totalAPI += n
	}
	opt.Logf("enrich: %d api trades for %d markets", totalAPI, len(markets))
	if opt.Wallet != "" {
		from := int64(0)
		for _, m := range markets {
			if m.First > 0 && (from == 0 || m.First-300_000 < from) {
				from = m.First - 300_000
			}
		}
		n, err := enrichWalletActivity(ctx, h, db, opt.Wallet, from, opt.MaxPage*20)
		if err != nil {
			opt.Logf("enrich wallet: %v", err)
		} else {
			opt.Logf("enrich: %d wallet activity rows", n)
		}
	}
	// Resolutions for markets whose window has ended.
	resolved := 0
	for _, m := range markets {
		if time.Now().Unix() < m.End+2 {
			continue
		}
		outcome, closedAt, ok, err := FetchResolution(ctx, h, m.Slug)
		if err != nil {
			opt.Logf("resolution %s: %v", m.Slug, err)
			continue
		}
		if !ok {
			continue
		}
		var closedMS int64
		if ts, ok2 := ParseTime(closedAt); ok2 {
			closedMS = ts.UnixMilli()
		}
		var lag any
		if closedMS > 0 {
			lag = float64(closedMS)/1000 - float64(m.End)
		}
		_, _ = db.Exec(`INSERT OR REPLACE INTO resolutions (slug,winner,closed_time,closed_ts_ms,end_unix,resolution_lag_s,fetched_at) VALUES (?,?,?,?,?,?,?)`,
			m.Slug, outcome, closedAt, closedMS, m.End, lag, time.Now().Unix())
		_, _ = db.Exec(`UPDATE markets SET winner=?, closed_time=? WHERE slug=?`, outcome, closedAt, m.Slug)
		resolved++
	}
	opt.Logf("enrich: %d resolutions recorded", resolved)
	return nil
}

func enrichMarketTrades(ctx context.Context, h *HTTPClient, db *sql.DB, slug, cond string, fromMs, toMs int64, maxPages int) (int, error) {
	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM trades_api WHERE slug=? AND source='api'`, slug); err != nil {
		return 0, err
	}
	stmt, err := tx.Prepare(`INSERT INTO trades_api (slug,condition_id,token_id,outcome,side,price,size,usd,ts,proxy_wallet,tx_hash,source) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	cursor := ""
	n := 0
	for page := 0; page < maxPages; page++ {
		q := url.Values{"condition": {cond}, "limit": {"500"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		body, err := h.Get(ctx, DataURL+"/v2/trades?"+q.Encode())
		if err != nil {
			return n, err
		}
		var resp struct {
			Data []struct {
				ProxyWallet string  `json:"proxy_wallet"`
				Side        string  `json:"side"`
				TokenID     string  `json:"token_id"`
				Size        float64 `json:"size"`
				Price       float64 `json:"price"`
				Timestamp   int64   `json:"timestamp"`
				Outcome     string  `json:"outcome"`
				TxHash      string  `json:"transaction_hash"`
			} `json:"data"`
			Pagination struct {
				HasMore    bool   `json:"has_more"`
				NextCursor string `json:"next_cursor"`
			} `json:"pagination"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return n, err
		}
		if len(resp.Data) == 0 {
			break
		}
		oldest := int64(0)
		for _, r := range resp.Data {
			if oldest == 0 || r.Timestamp < oldest {
				oldest = r.Timestamp
			}
			if _, err := stmt.Exec(slug, cond, r.TokenID, r.Outcome, r.Side, r.Price, r.Size, r.Price*r.Size, r.Timestamp, r.ProxyWallet, r.TxHash, "api"); err != nil {
				return n, err
			}
			n++
		}
		if !resp.Pagination.HasMore || resp.Pagination.NextCursor == "" || oldest*1000 < fromMs {
			break
		}
		cursor = resp.Pagination.NextCursor
		time.Sleep(15 * time.Millisecond)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}

func enrichWalletActivity(ctx context.Context, h *HTTPClient, db *sql.DB, wallet string, fromMs int64, maxPages int) (int, error) {
	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM wallet_activity WHERE wallet=?`, wallet); err != nil {
		return 0, err
	}
	stmt, err := tx.Prepare(`INSERT INTO wallet_activity (wallet,ts,type,slug,condition_id,token_id,outcome,side,price,size,usdc_size,tx_hash,title) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	cursor := ""
	n := 0
	for page := 0; page < maxPages; page++ {
		q := url.Values{"user": {wallet}, "limit": {"500"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		body, err := h.Get(ctx, DataURL+"/v2/activity?"+q.Encode())
		if err != nil {
			return n, err
		}
		var resp struct {
			Data []struct {
				Timestamp int64   `json:"timestamp"`
				Type      string  `json:"type"`
				Slug      string  `json:"slug"`
				Condition string  `json:"condition_id"`
				TokenID   string  `json:"token_id"`
				Outcome   string  `json:"outcome"`
				Side      string  `json:"side"`
				Price     float64 `json:"price"`
				Size      float64 `json:"size"`
				USDCSize  float64 `json:"usdc_size"`
				TxHash    string  `json:"transaction_hash"`
				Title     string  `json:"title"`
			} `json:"data"`
			Pagination struct {
				HasMore    bool   `json:"has_more"`
				NextCursor string `json:"next_cursor"`
			} `json:"pagination"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return n, err
		}
		if len(resp.Data) == 0 {
			break
		}
		oldest := int64(0)
		for _, r := range resp.Data {
			if oldest == 0 || r.Timestamp < oldest {
				oldest = r.Timestamp
			}
			if _, err := stmt.Exec(wallet, r.Timestamp, r.Type, r.Slug, r.Condition, r.TokenID, r.Outcome, r.Side, r.Price, r.Size, r.USDCSize, r.TxHash, r.Title); err != nil {
				return n, err
			}
			n++
		}
		if !resp.Pagination.HasMore || resp.Pagination.NextCursor == "" || oldest*1000 < fromMs {
			break
		}
		cursor = resp.Pagination.NextCursor
		time.Sleep(20 * time.Millisecond)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}

// ParseTime reads Gamma's timestamp spellings.
func ParseTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		time.RFC3339Nano, "2006-01-02 15:04:05.999999-07:00", "2006-01-02 15:04:05.999999-07",
		"2006-01-02 15:04:05-07:00:00", "2006-01-02 15:04:05-07:00", "2006-01-02 15:04:05-07",
		"2006-01-02 15:04:05.999999+00", "2006-01-02T15:04:05-07:00:00",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 1e9 {
		return time.Unix(n, 0), true
	}
	return time.Time{}, false
}

var _ = fmt.Sprintf
