package miramarket

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
)

// Portfolio is `miramarket-cli portfolio --json`. Since Miramarket moved to
// Polymarket's CLOB V2 client, Polymarket fills land in a deposit (proxy)
// wallet while stocks, Hyperliquid and older Polymarket positions belong to
// the owner wallet; the CLI reports each address but reads Polymarket
// positions from the deposit wallet only.
type Portfolio struct {
	DepositWallet string            `json:"walletAddress"`      // Polymarket CLOB V2 funder (proxy)
	OwnerWallet   string            `json:"stockWalletAddress"` // owner EOA: stocks, perps, pre-V2 Polymarket
	Balances      []Balance         `json:"balances"`
	OpenOrders    []json.RawMessage `json:"openOrders"`
	StockPos      []StockPosition   `json:"stockPositions"`
	StockValueUSD float64           `json:"stockValueUsd"`
	StockUnknown  bool              `json:"stockPositionsUnavailable"`
	Cash          struct {
		CashAtomic   int64 `json:"cashAtomic"`
		LockedAtomic int64 `json:"lockedLiquidAtomic"`
	} `json:"cash"`
}

type Balance struct {
	Chain   string `json:"chain"`
	Token   string `json:"token"`
	Balance string `json:"balance"`
}

func (b Balance) Amount() float64 {
	f, _ := strconv.ParseFloat(b.Balance, 64)
	return f
}

// StockPosition is one tokenized stock held by the owner wallet. Fields are
// read leniently: the CLI's shape for stocks has changed before.
type StockPosition struct {
	Symbol   string  `json:"symbol"`
	Token    string  `json:"tokenAddress"`
	Balance  float64 `json:"balance"`
	PriceUSD float64 `json:"priceUsd"`
	ValueUSD float64 `json:"valueUsd"`
}

func (s *StockPosition) UnmarshalJSON(b []byte) error {
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	str := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := m[k].(string); ok && v != "" {
				return v
			}
		}
		return ""
	}
	num := func(keys ...string) float64 {
		for _, k := range keys {
			switch v := m[k].(type) {
			case float64:
				return v
			case string:
				if f, err := strconv.ParseFloat(v, 64); err == nil {
					return f
				}
			}
		}
		return 0
	}
	s.Symbol = str("symbol", "ticker", "name")
	s.Token = str("tokenAddress", "address", "token")
	s.Balance = num("balance", "shares", "amount", "formatted")
	s.PriceUSD = num("priceUsd", "price", "midUsd")
	s.ValueUSD = num("valueUsd", "value", "usdValue")
	return nil
}

// CashUSD is the spendable cash Miramarket reports (USD).
func (p *Portfolio) CashUSD() float64 { return float64(p.Cash.CashAtomic) / 1e6 }

func (c *CLI) Portfolio(ctx context.Context) (*Portfolio, error) {
	env, err := c.Run(ctx, "portfolio")
	var p Portfolio
	if err := decodeEnv(env, err, &p); err != nil {
		return nil, fmt.Errorf("miramarket-cli portfolio: %w", err)
	}
	return &p, nil
}
