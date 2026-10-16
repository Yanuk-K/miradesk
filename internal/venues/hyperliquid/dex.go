package hyperliquid

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/venues"
)

// HIP-3: builder-deployed perp dexes. Hyperliquid spells their coins
// "<dex>:<TICKER>" (xyz:NVDA) and answers meta, metaAndAssetCtxs, allMids
// and clearinghouseState for one dex at a time (the "dex" parameter);
// candles, books, trades and funding history take the prefixed coin as is.
// Miramarket trades the main dex plus every HIP-3 dex margined in USDC
// (prediction_market #419), so that is the set MiraDesk reads.

// BaseTakerFeeBps is the main dex's base-tier taker fee.
const BaseTakerFeeBps = 4.5

// Dex is one perp dex MiraDesk reads. Name is "" for the main dex.
type Dex struct {
	Name     string `json:"name"`
	FullName string `json:"full_name"`
	Index    int    `json:"index"`  // position in perpDexs: the asset-id base
	Listed   int    `json:"listed"` // perps not delisted
}

type dexEntry struct {
	Name     string `json:"name"`
	FullName string `json:"fullName"`
}

type dexMeta struct {
	Universe []struct {
		IsDelisted bool `json:"isDelisted"`
	} `json:"universe"`
	CollateralToken *int `json:"collateralToken"`
}

// Dexes lists the main dex and every HIP-3 dex margined in USDC that still
// lists a perp, in perpDexs order.
func (c *Client) Dexes(ctx context.Context) ([]Dex, error) {
	var entries []*dexEntry
	if err := c.info(ctx, map[string]string{"type": "perpDexs"}, 10*time.Minute, &entries); err != nil {
		return nil, err
	}
	var metas []dexMeta
	if err := c.info(ctx, map[string]string{"type": "allPerpMetas"}, 10*time.Minute, &metas); err != nil {
		return nil, err
	}
	return supportedDexes(entries, metas), nil
}

// supportedDexes keeps the dexes Miramarket can trade: USDC collateral
// (spot token 0) and at least one listed perp. The main dex always stays.
func supportedDexes(entries []*dexEntry, metas []dexMeta) []Dex {
	out := []Dex{}
	for i, m := range metas {
		listed := 0
		for _, u := range m.Universe {
			if !u.IsDelisted {
				listed++
			}
		}
		if i == 0 {
			out = append(out, Dex{Name: "", FullName: "Hyperliquid", Index: 0, Listed: listed})
			continue
		}
		if i >= len(entries) || entries[i] == nil || entries[i].Name == "" {
			continue
		}
		if m.CollateralToken != nil && *m.CollateralToken != 0 {
			continue
		}
		if listed == 0 {
			continue
		}
		e := entries[i]
		full := e.FullName
		if full == "" {
			full = e.Name
		}
		out = append(out, Dex{Name: e.Name, FullName: full, Index: i, Listed: listed})
	}
	if len(out) == 0 {
		out = append(out, Dex{FullName: "Hyperliquid"})
	}
	return out
}

// SplitCoin splits "xyz:NVDA" (or "hl:xyz:NVDA") into its dex ("xyz") and
// ticker ("NVDA"); a main-dex coin has dex "".
func SplitCoin(coin string) (dex, ticker string) {
	s := strings.TrimSpace(coin)
	if len(s) > 3 && strings.EqualFold(s[:3], "hl:") {
		s = s[3:]
	}
	if i := strings.IndexByte(s, ':'); i > 0 {
		return strings.ToLower(s[:i]), s[i+1:]
	}
	return "", s
}

// AssetID is the asset id an order carries: the index on the main dex,
// 100000 + dex index × 10000 + index on a HIP-3 dex.
func AssetID(dexIndex, assetIndex int) int {
	if dexIndex == 0 {
		return assetIndex
	}
	return 100000 + dexIndex*10000 + assetIndex
}

// TakerFeeBps is an asset's base-tier taker fee. HIP-3 scales the main
// dex's by the deployer's share (scale + 1 below a scale of 1, scale × 2
// from 1 up) and growth mode cuts the total by 90% (Miramarket's
// perpTakerFeeBps).
func TakerFeeBps(dex string, deployerFeeScale float64, growth bool) float64 {
	if dex == "" {
		return BaseTakerFeeBps
	}
	s := max(deployerFeeScale, 0)
	mult := s * 2
	if s < 1 {
		mult = s + 1
	}
	if growth {
		mult *= 0.1
	}
	return venues.Round(BaseTakerFeeBps*mult, 3)
}

// normCategory folds perpCategories' spellings ("FX", "stock") together.
func normCategory(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "stock":
		return "stocks"
	case "index":
		return "indices"
	case "commodity":
		return "commodities"
	case "pre-ipo", "pre_ipo":
		return "preipo"
	}
	return s
}

// categories maps HIP-3 coins to their category; empty when unavailable.
func (c *Client) categories(ctx context.Context) map[string]string {
	var raw [][2]string
	if err := c.info(ctx, map[string]string{"type": "perpCategories"}, time.Hour, &raw); err != nil {
		return map[string]string{}
	}
	out := make(map[string]string, len(raw))
	for _, r := range raw {
		out[strings.ToLower(r[0])] = normCategory(r[1])
	}
	return out
}

type universeEntry struct {
	Name             string     `json:"name"`
	SzDecimals       int        `json:"szDecimals"`
	MaxLeverage      int        `json:"maxLeverage"`
	OnlyIsolated     bool       `json:"onlyIsolated"`
	IsDelisted       bool       `json:"isDelisted"`
	MarginMode       string     `json:"marginMode"`
	DeployerFeeScale venues.Num `json:"deployerFeeScale"`
	GrowthMode       string     `json:"growthMode"`
}

type assetCtx struct {
	Funding      venues.Num `json:"funding"`
	OpenInterest venues.Num `json:"openInterest"`
	PrevDayPx    venues.Num `json:"prevDayPx"`
	DayNtlVlm    venues.Num `json:"dayNtlVlm"`
	Premium      venues.Num `json:"premium"`
	OraclePx     venues.Num `json:"oraclePx"`
	MarkPx       venues.Num `json:"markPx"`
	MidPx        venues.Num `json:"midPx"`
}

// perpsOn reads one dex's listed perps with their live contexts.
func (c *Client) perpsOn(ctx context.Context, d Dex, cats map[string]string) ([]Perp, error) {
	body := map[string]string{"type": "metaAndAssetCtxs"}
	ttl := 10 * time.Second
	if d.Name != "" {
		body["dex"] = d.Name
		ttl = 30 * time.Second
	}
	var raw []jsonAny
	if err := c.info(ctx, body, ttl, &raw); err != nil {
		return nil, err
	}
	if len(raw) < 2 {
		return nil, fmt.Errorf("hyperliquid: unexpected metaAndAssetCtxs shape")
	}
	var meta struct {
		Universe []universeEntry `json:"universe"`
	}
	var ctxs []assetCtx
	if err := raw[0].decode(&meta); err != nil {
		return nil, err
	}
	if err := raw[1].decode(&ctxs); err != nil {
		return nil, err
	}
	return buildPerps(d, meta.Universe, ctxs, cats), nil
}

// buildPerps joins a dex's universe with its contexts. Pure, for tests.
func buildPerps(d Dex, uni []universeEntry, ctxs []assetCtx, cats map[string]string) []Perp {
	out := make([]Perp, 0, len(uni))
	for i, u := range uni {
		if u.IsDelisted || i >= len(ctxs) {
			continue
		}
		x := ctxs[i]
		_, ticker := SplitCoin(u.Name)
		growth := strings.EqualFold(u.GrowthMode, "enabled")
		p := Perp{
			Coin: u.Name, Dex: d.Name, Ticker: ticker, AssetIndex: i, AssetID: AssetID(d.Index, i),
			MarkPx: x.MarkPx.F(), MidPx: x.MidPx.F(), OraclePx: x.OraclePx.F(),
			PrevDayPx: x.PrevDayPx.F(), FundingHourly: x.Funding.F(), Premium: x.Premium.F(),
			OpenInterest: x.OpenInterest.F(), Volume24hUSD: x.DayNtlVlm.F(), MaxLeverage: u.MaxLeverage,
			SzDecimals: u.SzDecimals, GrowthMode: growth,
			OnlyIsolated: u.OnlyIsolated || u.MarginMode == "strictIsolated" || u.MarginMode == "noCross",
			TakerFeeBps:  TakerFeeBps(d.Name, u.DeployerFeeScale.F(), growth),
		}
		if d.Name == "" {
			p.Category = "crypto"
		} else {
			p.DexName = d.FullName
			p.Category = cats[strings.ToLower(u.Name)]
		}
		p.OIUSD = p.OpenInterest * p.MarkPx
		p.FundingAPR = venues.Round(p.FundingHourly*24*365*100, 2)
		if p.PrevDayPx > 0 {
			p.Change24hPct = venues.Round((p.MarkPx/p.PrevDayPx-1)*100, 2)
		}
		out = append(out, p)
	}
	return out
}

// Perps returns every listed perp on the main dex and the USDC-margined
// HIP-3 dexes, by 24h volume. A HIP-3 dex that fails to load is left out;
// the main dex failing is an error.
func (c *Client) Perps(ctx context.Context) ([]Perp, error) {
	dexes, err := c.Dexes(ctx)
	if err != nil || len(dexes) == 0 {
		dexes = []Dex{{FullName: "Hyperliquid"}}
	}
	var cats map[string]string
	if len(dexes) > 1 {
		cats = c.categories(ctx)
	}
	res := make([][]Perp, len(dexes))
	errs := make([]error, len(dexes))
	var wg sync.WaitGroup
	for i, d := range dexes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res[i], errs[i] = c.perpsOn(ctx, d, cats)
		}()
	}
	wg.Wait()
	var out []Perp
	for i, d := range dexes {
		if errs[i] != nil {
			if d.Name == "" {
				return nil, errs[i]
			}
			continue
		}
		out = append(out, res[i]...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Volume24hUSD > out[j].Volume24hUSD })
	return out, nil
}

// FilterDex keeps perps on one dex: "main", "hip3" (every builder dex), a
// dex name ("xyz"), or everything for "" / "all".
func FilterDex(ps []Perp, dex string) []Perp {
	dex = strings.ToLower(strings.TrimSpace(dex))
	if dex == "" || dex == "all" {
		return ps
	}
	var out []Perp
	for _, p := range ps {
		switch dex {
		case "main", "hyperliquid":
			if p.Dex == "" {
				out = append(out, p)
			}
		case "hip3", "hip-3":
			if p.Dex != "" {
				out = append(out, p)
			}
		default:
			if p.Dex == dex {
				out = append(out, p)
			}
		}
	}
	return out
}

// FilterCategory keeps perps of one category (crypto, stocks, indices,
// commodities, fx, rates, preipo); "" or "all" keeps everything.
func FilterCategory(ps []Perp, cat string) []Perp {
	cat = normCategory(cat)
	if cat == "" || cat == "all" {
		return ps
	}
	var out []Perp
	for _, p := range ps {
		if p.Category == cat {
			out = append(out, p)
		}
	}
	return out
}

// AtOICap lists the coins on a dex that are at their open-interest cap:
// orders that would grow open interest are rejected until it falls.
func (c *Client) AtOICap(ctx context.Context, dex string) (map[string]bool, error) {
	body := map[string]string{"type": "perpsAtOpenInterestCap"}
	if dex != "" {
		body["dex"] = dex
	}
	var raw []string
	if err := c.info(ctx, body, time.Minute, &raw); err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(raw))
	for _, c := range raw {
		out[strings.ToLower(c)] = true
	}
	return out, nil
}
