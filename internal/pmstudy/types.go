// Package pmstudy holds the Phase 1 market-making feasibility tooling for
// Polymarket's short-duration crypto Up/Down binaries: market discovery, raw
// WebSocket capture, latency probes, normalization, book/trade analytics and a
// paper maker simulator. It is read-only against the venue: nothing here signs
// or submits an order.
package pmstudy

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

const (
	GammaURL = "https://gamma-api.polymarket.com"
	ClobURL  = "https://clob.polymarket.com"
	DataURL  = "https://data-api.polymarket.com"
	WSMarket = "wss://ws-subscriptions-clob.polymarket.com/ws/market"
)

// Series identifies one recurring Up/Down market family.
type Series struct {
	Asset       string `json:"asset"`
	DurationSec int    `json:"duration_sec"`
	DurLabel    string `json:"dur_label"`
	SeriesSlug  string `json:"series_slug"`
}

func (s Series) SlugAt(startUnix int64) string {
	return fmt.Sprintf("%s-updown-%s-%d", s.Asset, s.DurLabel, startUnix)
}

// DefaultSeries is the twelve live crypto Up/Down families verified on Gamma
// on 2026-12-30 (series ids: BTC 5m 10684 / 15m 10192, ETH 10683 / 10191,
// SOL 10686 / 10423, DOGE 11325 / 11328, XRP 10685 / 10422, BNB 11326 / 11330).
var DefaultSeries = []Series{
	{"btc", 300, "5m", "btc-up-or-down-5m"}, {"btc", 900, "15m", "btc-up-or-down-15m"},
	{"eth", 300, "5m", "eth-up-or-down-5m"}, {"eth", 900, "15m", "eth-up-or-down-15m"},
	{"sol", 300, "5m", "sol-up-or-down-5m"}, {"sol", 900, "15m", "sol-up-or-down-15m"},
	{"doge", 300, "5m", "doge-up-or-down-5m"}, {"doge", 900, "15m", "doge-up-or-down-15m"},
	{"xrp", 300, "5m", "xrp-up-or-down-5m"}, {"xrp", 900, "15m", "xrp-up-or-down-15m"},
	{"bnb", 300, "5m", "bnb-up-or-down-5m"}, {"bnb", 900, "15m", "bnb-up-or-down-15m"},
}

// SeriesByKey returns a series from its "asset-dur" key, e.g. "btc-5m".
func SeriesByKey(key string) (Series, bool) {
	for _, s := range DefaultSeries {
		if s.Asset+"-"+s.DurLabel == key {
			return s, true
		}
	}
	return Series{}, false
}

// FeeSchedule mirrors Gamma's feeSchedule for one market.
type FeeSchedule struct {
	Rate       float64 `json:"rate"`
	Exponent   float64 `json:"exponent"`
	TakerOnly  bool    `json:"takerOnly"`
	RebateRate float64 `json:"rebateRate"`
}

// TakerFeePerShare is Polymarket's taker fee per share at price p:
// rate × (p(1−p))^exponent, rounded to 5 decimal places (docs: fees round to
// 0.00001 and the smallest charged fee is 0.00001).
func (f FeeSchedule) TakerFeePerShare(p float64) float64 {
	if f.Rate <= 0 || p <= 0 || p >= 1 {
		return 0
	}
	exp := f.Exponent
	if exp <= 0 {
		exp = 1
	}
	fee := f.Rate * math.Pow(p*(1-p), exp)
	return math.Round(fee*1e5) / 1e5
}

// MakerRebatePerShare is the maker rebate per share at price p for an account
// at the given maker tier rate (0.03, 0.07, 0.10 or 0.15; 0 below $200k of
// 30-day maker weighted volume). The rebate is a percentage of the taker fee
// the fill would have generated: C × rate × p(1−p) × tier.
func (f FeeSchedule) MakerRebatePerShare(p, makerTierRate float64) float64 {
	return f.TakerFeePerShare(p) * makerTierRate
}

// MakerTierRates are the standard Maker Rebates Program tiers.
var MakerTierRates = []struct {
	Name  string
	MinWV float64
	Rate  float64
}{
	{"none", 0, 0}, {"tier1", 200_000, 0.03}, {"tier2", 1_000_000, 0.07},
	{"tier3", 4_000_000, 0.10}, {"tier4", 10_000_000, 0.15},
}

// Market is the metadata needed to capture and simulate one Up/Down window.
type Market struct {
	Series           Series      `json:"series"`
	Slug             string      `json:"slug"`
	EventID          string      `json:"event_id"`
	MarketID         string      `json:"market_id"`
	ConditionID      string      `json:"condition_id"`
	Question         string      `json:"question"`
	StartUnix        int64       `json:"start_unix"`
	EndUnix          int64       `json:"end_unix"`
	EndDate          string      `json:"end_date"`
	Outcomes         []string    `json:"outcomes"`
	Tokens           []string    `json:"clob_token_ids"` // [Up, Down] in outcome order
	TickSize         float64     `json:"tick_size"`
	MinOrder         float64     `json:"min_order_size"`
	FeesEnabled      bool        `json:"fees_enabled"`
	Fee              FeeSchedule `json:"fee_schedule"`
	SecondsDelay     int         `json:"seconds_delay"`
	NegRisk          bool        `json:"neg_risk"`
	RewardsMin       float64     `json:"rewards_min_size"`
	RewardsMaxSpread float64     `json:"rewards_max_spread"`
	DiscoveredAt     time.Time   `json:"discovered_at"`
}

// UpToken returns the token id for the "Up" outcome (first outcome).
func (m Market) UpToken() string {
	if len(m.Tokens) > 0 {
		return m.Tokens[0]
	}
	return ""
}

func (m Market) DownToken() string {
	if len(m.Tokens) > 1 {
		return m.Tokens[1]
	}
	return ""
}

// flexFloat parses a JSON value that may be a number or a numeric string.
func flexFloat(raw json.RawMessage) float64 {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0
	}
	if s[0] == '"' {
		var str string
		if json.Unmarshal(raw, &str) != nil {
			return 0
		}
		s = strings.TrimSpace(str)
	}
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

// flexStrings parses either a JSON array of strings or a JSON-encoded string
// containing an array (Gamma uses the latter for outcomes and clobTokenIds).
func flexStrings(raw json.RawMessage) []string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return nil
	}
	if s[0] == '"' {
		var enc string
		if json.Unmarshal(raw, &enc) != nil {
			return nil
		}
		s = strings.TrimSpace(enc)
	}
	var out []string
	if json.Unmarshal([]byte(s), &out) != nil {
		return nil
	}
	return out
}
