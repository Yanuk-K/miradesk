// Package flow scores large Polymarket trades ("whales") so unusual flow
// stands out: size, size relative to the market's daily volume, fresh or
// concentrated wallets, longshot buys and trades close to resolution. Ideas
// from humanplane/terminal and al1enjesus/polymarket-whales (both MIT);
// "fresh wallet bets big" is the insider pattern Unusual Predictions
// (Hashdive) popularised.
package flow

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

type Whale struct {
	polymarket.FlowTrade
	MarketID  string   `json:"market_id,omitempty"` // Gamma id
	Question  string   `json:"question"`
	URL       string   `json:"url,omitempty"`
	EndDate   string   `json:"end_date,omitempty"`
	DaysLeft  float64  `json:"days_left"`
	Volume24h float64  `json:"volume_24h"`
	Liquidity float64  `json:"liquidity"`
	Mid       float64  `json:"mid,omitempty"` // current mid of the traded outcome
	Sports    bool     `json:"sports,omitempty"`
	Traded    int      `json:"wallet_markets_traded,omitempty"` // 0 = unknown
	Value     float64  `json:"wallet_value_usd,omitempty"`
	Share     float64  `json:"share_of_volume"` // trade $ / market 24h volume
	Score     float64  `json:"score"`
	Flags     []string `json:"flags"`
}

type Options struct {
	MinUSD        float64 // default 5000
	Hours         float64 // look-back (default 6)
	IncludeSports bool
	Limit         int // results (default 40)
	Wallets       int // wallets to look up for freshness (default 15)
}

// Score rates one trade 0–100. Wallet stats count only when known.
func Score(w *Whale) {
	w.Flags = w.Flags[:0]
	s := 0.0
	if w.USD > 0 {
		s += clamp(25*math.Log10(w.USD/1000), 0, 50)
	}
	if w.USD >= 25000 {
		w.Flags = append(w.Flags, "large")
	}
	if w.Volume24h > 0 {
		w.Share = w.USD / w.Volume24h
		s += math.Min(30, w.Share*100)
		if w.Share >= 0.1 {
			w.Flags = append(w.Flags, fmt.Sprintf("%.0f%% of 24h volume", w.Share*100))
		}
	}
	switch {
	case w.Traded > 0 && w.Traded <= 5:
		s += 20
		w.Flags = append(w.Flags, fmt.Sprintf("fresh wallet (%d markets)", w.Traded))
	case w.Traded > 0 && w.Traded <= 20:
		s += 8
		w.Flags = append(w.Flags, fmt.Sprintf("new-ish wallet (%d markets)", w.Traded))
	}
	if w.Side == "BUY" && w.Price > 0 && w.Price <= 0.2 {
		s += 10
		w.Flags = append(w.Flags, "longshot buy")
	}
	if w.DaysLeft > 0 && w.DaysLeft <= 2 {
		s += 5
		w.Flags = append(w.Flags, "near resolution")
	}
	if w.Value > 0 && w.USD/w.Value >= 0.5 {
		s += 5
		w.Flags = append(w.Flags, "concentrated bet")
	}
	w.Score = math.Round(clamp(s, 0, 100)*10) / 10
}

var gameRe = regexp.MustCompile(`(?i)\bvs\.?\s|\(BO\d\)|\bO/U\s\d|\bwin on \d{4}-\d{2}-\d{2}|\bspread\b|\bmap \d winner|\bup or down\b`)

// IsGame spots match, game and short-interval markets by their title when
// Gamma doesn't mark them as sports (esports, tennis, "Up or Down").
func IsGame(title string) bool { return gameRe.MatchString(title) }

func clamp(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }

// Whales pulls recent large trades, joins market context, looks up the most
// interesting wallets and returns them by score.
func Whales(ctx context.Context, pm *polymarket.Client, o Options, now time.Time) ([]Whale, error) {
	if o.MinUSD <= 0 {
		o.MinUSD = 5000
	}
	if o.Hours <= 0 {
		o.Hours = 6
	}
	if o.Limit <= 0 {
		o.Limit = 40
	}
	if o.Wallets <= 0 {
		o.Wallets = 15
	}
	trades, err := pm.Tape(ctx, polymarket.TapeFilter{MinUSD: o.MinUSD, Limit: 500})
	if err != nil {
		return nil, err
	}
	since := now.Add(-time.Duration(o.Hours * float64(time.Hour))).Unix()
	var ids []string
	seen := map[string]bool{}
	for _, t := range trades {
		k := strings.ToLower(t.ConditionID)
		if t.Time >= since && !seen[k] {
			seen[k] = true
			ids = append(ids, t.ConditionID)
		}
	}
	mkts, _ := pm.MarketsByCondition(ctx, ids) // best effort: scoring works without
	var ws []Whale
	for _, t := range trades {
		if t.Time < since {
			continue
		}
		w := Whale{FlowTrade: t, Question: t.Title}
		if m := mkts[strings.ToLower(t.ConditionID)]; m != nil {
			w.MarketID, w.Question, w.URL, w.EndDate, w.Volume24h, w.Liquidity, w.Sports = m.ID, m.Question, m.URL, m.EndDate, m.Volume24h, m.Liquidity, m.Sports
			if end, err := time.Parse(time.RFC3339, m.EndDate); err == nil {
				w.DaysLeft = math.Round(end.Sub(now).Hours()/24*10) / 10
			}
			if m.BestBid > 0 && m.BestAsk > 0 {
				mid := (m.BestBid + m.BestAsk) / 2
				if t.OutcomeIndex == 1 {
					mid = 1 - mid
				}
				w.Mid = math.Round(mid*1000) / 1000
			}
		}
		if (w.Sports || IsGame(w.Question) || IsGame(t.Title)) && !o.IncludeSports {
			continue
		}
		Score(&w)
		ws = append(ws, w)
	}
	sort.SliceStable(ws, func(i, j int) bool { return ws[i].Score > ws[j].Score })

	// Wallet lookups for the top trades only (two cheap calls each).
	stats := map[string]polymarket.WalletStats{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	n := 0
	for _, w := range ws {
		if n == o.Wallets {
			break
		}
		mu.Lock()
		_, done := stats[w.Wallet]
		if !done {
			stats[w.Wallet] = polymarket.WalletStats{}
		}
		mu.Unlock()
		if done {
			continue
		}
		n++
		wg.Add(1)
		go func(wallet string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if st, err := pm.WalletStats(ctx, wallet); err == nil {
				mu.Lock()
				stats[wallet] = st
				mu.Unlock()
			}
		}(w.Wallet)
	}
	wg.Wait()
	for i := range ws {
		if st, ok := stats[ws[i].Wallet]; ok && st.Traded > 0 {
			ws[i].Traded, ws[i].Value = st.Traded, st.ValueUS
			Score(&ws[i])
		}
	}
	sort.SliceStable(ws, func(i, j int) bool { return ws[i].Score > ws[j].Score })
	if len(ws) > o.Limit {
		ws = ws[:o.Limit]
	}
	return ws, nil
}

// Net sums the window's flow per market outcome: dollars bought minus sold.
type Net struct {
	MarketID string  `json:"market_id"`
	Question string  `json:"question"`
	Outcome  string  `json:"outcome"`
	BuyUSD   float64 `json:"buy_usd"`
	SellUSD  float64 `json:"sell_usd"`
	NetUSD   float64 `json:"net_usd"`
	Trades   int     `json:"trades"`
}

func NetFlow(ws []Whale, n int) []Net {
	by := map[string]*Net{}
	var order []string
	for _, w := range ws {
		k := w.ConditionID + "|" + w.Outcome
		x := by[k]
		if x == nil {
			x = &Net{MarketID: w.MarketID, Question: w.Question, Outcome: w.Outcome}
			by[k] = x
			order = append(order, k)
		}
		x.Trades++
		if w.Side == "SELL" {
			x.SellUSD += w.USD
		} else {
			x.BuyUSD += w.USD
		}
		x.NetUSD = x.BuyUSD - x.SellUSD
	}
	out := make([]Net, 0, len(order))
	for _, k := range order {
		x := *by[k]
		x.BuyUSD, x.SellUSD, x.NetUSD = math.Round(x.BuyUSD), math.Round(x.SellUSD), math.Round(x.NetUSD)
		out = append(out, x)
	}
	sort.Slice(out, func(i, j int) bool { return math.Abs(out[i].NetUSD) > math.Abs(out[j].NetUSD) })
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// Trader is one wallet's summary.
type Trader struct {
	Wallet    string                 `json:"wallet"`
	Name      string                 `json:"name"`
	Profile   string                 `json:"profile_url"`
	Value     float64                `json:"portfolio_value_usd"`
	Traded    int                    `json:"markets_traded"`
	OpenPnL   float64                `json:"open_pnl_usd"`
	Realized  float64                `json:"realized_pnl_top_settled_usd"`
	Positions []polymarket.Position  `json:"open_positions"`
	Settled   []polymarket.Position  `json:"best_settled"`
	Activity  []polymarket.FlowTrade `json:"recent_activity"`
}

func LookupTrader(ctx context.Context, pm *polymarket.Client, wallet string) (*Trader, error) {
	wallet = strings.ToLower(strings.TrimSpace(wallet))
	if !strings.HasPrefix(wallet, "0x") || len(wallet) != 42 {
		return nil, fmt.Errorf("a trader is a 0x… wallet address (42 characters), got %q", wallet)
	}
	st, err := pm.WalletStats(ctx, wallet)
	if err != nil {
		return nil, err
	}
	t := &Trader{Wallet: wallet, Name: wallet, Profile: "https://polymarket.com/profile/" + wallet, Value: st.ValueUS, Traded: st.Traded}
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); t.Positions, _ = pm.Positions(ctx, wallet, 15) }()
	go func() { defer wg.Done(); t.Settled, _ = pm.ClosedPositions(ctx, wallet, 10) }()
	go func() { defer wg.Done(); t.Activity, _ = pm.Activity(ctx, wallet, 12) }()
	wg.Wait()
	for _, a := range t.Activity {
		if a.Name != "" {
			t.Name = a.Name
			break
		}
	}
	for _, p := range t.Positions {
		t.OpenPnL += p.CashPnL
	}
	sort.Slice(t.Settled, func(i, j int) bool { return t.Settled[i].RealizedPnL > t.Settled[j].RealizedPnL })
	for _, p := range t.Settled {
		t.Realized += p.RealizedPnL
	}
	t.OpenPnL, t.Realized = math.Round(t.OpenPnL), math.Round(t.Realized)
	return t, nil
}
