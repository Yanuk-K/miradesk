package hyperliquid

import (
	"context"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/venues"
)

// Public per-account reads (no signature needed): open positions and margin
// (clearinghouseState) and funding payments (userFunding).

type AccountPosition struct {
	Coin          string  `json:"coin"`
	Dex           string  `json:"dex,omitempty"` // HIP-3 dex; empty on the main dex
	Size          float64 `json:"size"`          // signed: negative = short
	EntryPx       float64 `json:"entry_px"`
	MarkPx        float64 `json:"mark_px"`
	ValueUSD      float64 `json:"position_value_usd"`
	UnrealizedPnL float64 `json:"unrealized_pnl_usd"`
	ROEPct        float64 `json:"roe_pct"`
	Leverage      float64 `json:"leverage"`
	LevType       string  `json:"leverage_type"`
	LiqPx         float64 `json:"liquidation_px,omitempty"`
	MarginUSD     float64 `json:"margin_used_usd"`
	FundingOpen   float64 `json:"funding_since_open_usd"` // paid (+) or received (−) since open
}

type AccountState struct {
	AccountValue float64            `json:"account_value_usd"`
	Withdrawable float64            `json:"withdrawable_usd"`
	MarginUsed   float64            `json:"margin_used_usd"`
	Positions    []AccountPosition  `json:"positions"`
	ByDex        map[string]float64 `json:"account_value_by_dex,omitempty"` // HIP-3 dexes holding value ("" = main)
}

// UserState is clearinghouseState for an address, summed over the main dex
// and every HIP-3 dex: each keeps its own balance and positions, and
// Miramarket moves a HIP-3 leg's margin onto its dex for the life of the
// position. A HIP-3 dex that fails to load is left out.
func (c *Client) UserState(ctx context.Context, user string) (*AccountState, error) {
	dexes, err := c.Dexes(ctx)
	if err != nil || len(dexes) == 0 {
		dexes = []Dex{{}}
	}
	states := make([]*AccountState, len(dexes))
	errs := make([]error, len(dexes))
	var wg sync.WaitGroup
	for i, d := range dexes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			states[i], errs[i] = c.dexUserState(ctx, user, d.Name)
		}()
	}
	wg.Wait()
	out := &AccountState{Positions: []AccountPosition{}}
	for i, d := range dexes {
		st := states[i]
		if errs[i] != nil {
			if d.Name == "" {
				return nil, errs[i]
			}
			continue
		}
		out.AccountValue += st.AccountValue
		out.Withdrawable += st.Withdrawable
		out.MarginUsed += st.MarginUsed
		out.Positions = append(out.Positions, st.Positions...)
		if d.Name != "" && st.AccountValue != 0 {
			if out.ByDex == nil {
				out.ByDex = map[string]float64{"": states[0].AccountValue}
			}
			out.ByDex[d.Name] = st.AccountValue
		}
	}
	return out, nil
}

func (c *Client) dexUserState(ctx context.Context, user, dex string) (*AccountState, error) {
	var raw struct {
		MarginSummary struct {
			AccountValue    venues.Num `json:"accountValue"`
			TotalMarginUsed venues.Num `json:"totalMarginUsed"`
		} `json:"marginSummary"`
		Withdrawable   venues.Num `json:"withdrawable"`
		AssetPositions []struct {
			Position struct {
				Coin     string     `json:"coin"`
				Szi      venues.Num `json:"szi"`
				EntryPx  venues.Num `json:"entryPx"`
				Value    venues.Num `json:"positionValue"`
				UPnL     venues.Num `json:"unrealizedPnl"`
				ROE      venues.Num `json:"returnOnEquity"`
				LiqPx    venues.Num `json:"liquidationPx"`
				Margin   venues.Num `json:"marginUsed"`
				Leverage struct {
					Type  string     `json:"type"`
					Value venues.Num `json:"value"`
				} `json:"leverage"`
				CumFunding struct {
					SinceOpen venues.Num `json:"sinceOpen"`
				} `json:"cumFunding"`
			} `json:"position"`
		} `json:"assetPositions"`
	}
	body := map[string]string{"type": "clearinghouseState", "user": user}
	if dex != "" {
		body["dex"] = dex
	}
	if err := c.info(ctx, body, 15*time.Second, &raw); err != nil {
		return nil, err
	}
	st := &AccountState{AccountValue: raw.MarginSummary.AccountValue.F(), Withdrawable: raw.Withdrawable.F(), MarginUsed: raw.MarginSummary.TotalMarginUsed.F(),
		Positions: []AccountPosition{}}
	for _, ap := range raw.AssetPositions {
		p := ap.Position
		sz := p.Szi.F()
		if sz == 0 {
			continue
		}
		mark := 0.0
		if sz != 0 {
			mark = p.Value.F() / abs(sz)
		}
		st.Positions = append(st.Positions, AccountPosition{Coin: p.Coin, Dex: dex, Size: sz, EntryPx: p.EntryPx.F(), MarkPx: mark, ValueUSD: p.Value.F(),
			UnrealizedPnL: p.UPnL.F(), ROEPct: p.ROE.F() * 100, Leverage: p.Leverage.Value.F(), LevType: p.Leverage.Type, LiqPx: p.LiqPx.F(),
			MarginUSD: p.Margin.F(), FundingOpen: p.CumFunding.SinceOpen.F()})
	}
	return st, nil
}

// FundingPayment is one hourly funding settlement on an account. USD is
// what the account received (+) or paid (−).
type FundingPayment struct {
	Time int64   `json:"time"` // ms
	Coin string  `json:"coin"`
	USD  float64 `json:"usd"`
	Size float64 `json:"size"`
	Rate float64 `json:"rate"`
}

// UserFunding lists an account's funding payments in [start, end].
func (c *Client) UserFunding(ctx context.Context, user string, start, end time.Time) ([]FundingPayment, error) {
	var raw []struct {
		Time  int64 `json:"time"`
		Delta struct {
			Coin string     `json:"coin"`
			USDC venues.Num `json:"usdc"`
			Szi  venues.Num `json:"szi"`
			Rate venues.Num `json:"fundingRate"`
		} `json:"delta"`
	}
	body := map[string]any{"type": "userFunding", "user": user, "startTime": start.UnixMilli(), "endTime": end.UnixMilli()}
	if err := c.info(ctx, body, 5*time.Minute, &raw); err != nil {
		return nil, err
	}
	out := make([]FundingPayment, 0, len(raw))
	for _, r := range raw {
		out = append(out, FundingPayment{Time: r.Time, Coin: r.Delta.Coin, USD: r.Delta.USDC.F(), Size: r.Delta.Szi.F(), Rate: r.Delta.Rate.F()})
	}
	return out, nil
}

func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}
