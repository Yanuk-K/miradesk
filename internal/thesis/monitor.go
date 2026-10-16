package thesis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// Repo persists theses in the store's theses table.
type Repo struct{ Store *store.Store }

func (r *Repo) Save(ctx context.Context, t *Thesis) error {
	if t.CreatedAt == "" {
		t.CreatedAt = time.Now().UTC().Format("2006-01-02 15:04")
	}
	row := &store.ThesisRow{ID: t.ID, Status: t.Status, MarketID: t.MarketID, Question: t.Question}
	if t.ID != "" {
		if old, err := r.Store.GetThesis(ctx, t.ID); err == nil {
			row.CreatedAt = old.CreatedAt
		}
	} else {
		t.ID = store.NewID("th")
		row.ID = t.ID
	}
	js, err := json.Marshal(t)
	if err != nil {
		return err
	}
	row.JSON = js
	return r.Store.SaveThesis(ctx, row)
}

func (r *Repo) Get(ctx context.Context, id string) (*Thesis, error) {
	row, err := r.Store.GetThesis(ctx, strings.TrimSpace(id))
	if err != nil {
		return nil, err
	}
	var t Thesis
	if err := json.Unmarshal(row.JSON, &t); err != nil {
		return nil, err
	}
	return &t, nil
}

func (r *Repo) List(ctx context.Context, statuses []string, limit int) ([]Thesis, error) {
	rows, err := r.Store.ListTheses(ctx, statuses, limit)
	if err != nil {
		return nil, err
	}
	out := make([]Thesis, 0, len(rows))
	for _, row := range rows {
		var t Thesis
		if json.Unmarshal(row.JSON, &t) == nil {
			out = append(out, t)
		}
	}
	return out, nil
}

// Lessons returns post-mortem lessons from resolved theses on the same event.
func (r *Repo) Lessons(ctx context.Context, eventID string, limit int) []string {
	if eventID == "" {
		return nil
	}
	ts, err := r.List(ctx, []string{StatusResolved}, 500)
	if err != nil {
		return nil
	}
	var out []string
	for _, t := range ts {
		if t.EventID == eventID && t.Lesson != "" {
			out = append(out, t.Lesson)
			if len(out) == limit {
				break
			}
		}
	}
	return out
}

func (r *Repo) ResolvedCount(ctx context.Context) int {
	ts, err := r.List(ctx, []string{StatusResolved}, 10000)
	if err != nil {
		return 0
	}
	return len(ts)
}

// Monitor watches open theses: scores them when their market resolves, marks
// triggered price/date invalidations and passed catalysts, and notices when
// a linked draft starts running on Miramarket.
type Monitor struct {
	Repo    *Repo
	Markets *markets.Hub
	// RunState reports a posted strategy's latest run (status, realized PnL);
	// optional.
	RunState func(ctx context.Context, miramarketID string) (status string, pnl *float64, err error)
	Every    time.Duration
	Now      func() time.Time
}

func (m *Monitor) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Monitor) Run(ctx context.Context) {
	if m.Every <= 0 {
		m.Every = 30 * time.Minute
	}
	t := time.NewTimer(45 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		c, cancel := context.WithTimeout(ctx, 5*time.Minute)
		n, err := m.CheckAll(c)
		cancel()
		if err != nil || n > 0 {
			slog.Info("thesis monitor", "updated", n, "err", err)
		}
		t.Reset(m.Every)
	}
}

// CheckAll checks every open thesis and returns how many changed.
func (m *Monitor) CheckAll(ctx context.Context) (int, error) {
	ts, err := m.Repo.List(ctx, Open, 500)
	if err != nil {
		return 0, err
	}
	n := 0
	for i := range ts {
		if ctx.Err() != nil {
			return n, ctx.Err()
		}
		changed, err := m.Check(ctx, &ts[i])
		if err != nil {
			slog.Debug("thesis check", "id", ts[i].ID, "err", err)
			continue
		}
		if changed {
			n++
		}
	}
	return n, nil
}

// Check updates one thesis from live data and saves it when it changed.
func (m *Monitor) Check(ctx context.Context, t *Thesis) (bool, error) {
	if m.Markets == nil || m.Markets.PM == nil {
		return false, errors.New("no market data")
	}
	ids := []string{t.MarketID}
	for _, inv := range t.Invalidations {
		if inv.Kind == "price" && inv.Venue == "polymarket" && inv.MarketID != "" && inv.MarketID != t.MarketID {
			ids = append(ids, inv.MarketID)
		}
	}
	ms, err := m.Markets.PM.MarketsByIDAny(ctx, ids)
	if err != nil {
		return false, err
	}
	byID := map[string]*polymarket.Market{}
	for i := range ms {
		byID[ms[i].ID] = &ms[i]
	}
	now := m.now().UTC()
	stamp := now.Format("2006-01-02 15:04")
	changed := false

	// Linked strategy posted → running?
	if t.StrategyID != "" && t.MiramarketID == "" && m.Repo.Store != nil {
		if row, err := m.Repo.Store.GetStrategy(ctx, t.StrategyID); err == nil && row.MiramarketID != "" {
			t.MiramarketID, changed = row.MiramarketID, true
		}
	}
	var runPnL *float64
	if t.MiramarketID != "" && m.RunState != nil {
		if st, pnl, err := m.RunState(ctx, t.MiramarketID); err == nil && st != "" {
			runPnL = pnl
			if t.Status == StatusDrafted {
				t.Status, changed = StatusLive, true
				t.AddNote("The linked strategy started running on Miramarket (" + st + ").")
			}
		}
	}

	target := byID[t.MarketID]
	if target != nil && target.Closed && len(target.Prices) == 2 && (target.Prices[0] >= 0.99 || target.Prices[0] <= 0.01) {
		outcome := math.Round(target.Prices[0])
		t.Scores = Score(t, outcome)
		t.Scores.PnLUSD = runPnL
		t.Status, t.ResolvedAt = StatusResolved, stamp
		res := t.OutcomeLabel("YES")
		if outcome == 0 {
			res = t.OutcomeLabel("NO")
		}
		t.AddNote(fmt.Sprintf("Resolved %s. Brier: blind %.3f, market %.3f, blend %.3f.", res, t.Scores.BrierBlind, t.Scores.BrierMarket, t.Scores.BrierBlend))
		return true, m.Repo.Save(ctx, t)
	}

	for i := range t.Invalidations {
		inv := &t.Invalidations[i]
		if inv.Triggered != "" {
			continue
		}
		hit := false
		switch inv.Kind {
		case "date":
			if d, err := time.Parse("2006-01-02", inv.Date); err == nil && !now.Before(d) {
				hit = true
			}
		case "price":
			px, ok := m.price(ctx, inv, byID)
			if ok && (inv.Op == "above" && px >= inv.Threshold || inv.Op == "below" && px <= inv.Threshold) {
				hit = true
			}
		}
		if hit {
			inv.Triggered, changed = stamp, true
			t.AddNote("Invalidation triggered: " + inv.Description)
			if t.Status == StatusForecast {
				t.Status = StatusInvalidated
			}
		}
	}
	for i := range t.Catalysts {
		if d, err := time.Parse("2006-01-02", dateOnly(t.Catalysts[i].Date)); err == nil && !t.Catalysts[i].Passed && now.After(d.Add(24*time.Hour)) {
			t.Catalysts[i].Passed, changed = true, true
		}
	}
	if changed {
		return true, m.Repo.Save(ctx, t)
	}
	return false, nil
}

func (m *Monitor) price(ctx context.Context, inv *Invalidation, byID map[string]*polymarket.Market) (float64, bool) {
	switch inv.Venue {
	case "polymarket", "":
		mk := byID[inv.MarketID]
		if mk == nil || mk.Closed {
			return 0, false
		}
		for i, o := range mk.Outcomes {
			if strings.EqualFold(o, inv.Outcome) && i < len(mk.Prices) {
				return mk.Prices[i], true
			}
		}
	case "hyperliquid":
		if m.Markets.HL == nil {
			return 0, false
		}
		ps, err := m.Markets.HL.Perps(ctx)
		if err != nil {
			return 0, false
		}
		for _, p := range ps {
			if strings.EqualFold(p.Coin, strings.TrimPrefix(inv.Market, "hl:")) {
				return p.MarkPx, true
			}
		}
	case "base_stocks":
		if m.Markets.BS == nil {
			return 0, false
		}
		qs, err := m.Markets.BS.Quotes(ctx)
		if err != nil {
			return 0, false
		}
		for _, q := range qs {
			if strings.EqualFold(q.Symbol, inv.Market) || strings.EqualFold(q.Underlying, inv.Market) {
				return q.TokenPrice, true
			}
		}
	}
	return 0, false
}
