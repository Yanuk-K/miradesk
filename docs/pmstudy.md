# pmstudy — Polymarket short-duration crypto Up/Down research kit

`cmd/pmstudy` + `internal/pmstudy` are the Phase 1 market-making feasibility
tooling for Polymarket's 5-minute and 15-minute crypto Up/Down binaries
(BTC/ETH/SOL/DOGE/XRP/BNB). It is **paper-only and read-only**: public Gamma,
CLOB REST, Data API and market WebSocket reads, no API keys, no signing, no
order submission, no real money. The feasibility findings and measured facts
are in [`polymarket-mm-phase1.md`](polymarket-mm-phase1.md).

## Commands

```bash
# 1) Capture live market-channel frames + metadata (all 12 families by default,
#    starting 15 minutes before each window; ctrl-c to stop).
go run ./cmd/pmstudy capture --out data/pm-mm --series all --lead 15m --grace 20s

# 2) Public read-only latency probe suite (REST, TCP/TLS, WS, reference regions).
go run ./cmd/pmstudy latency --out data/pm-mm/reports/latency.json

# 3) Normalize raw frames into SQLite (idempotent; raw files remain the truth).
go run ./cmd/pmstudy normalize --out data/pm-mm --db data/pm-mm/capture.db

# 4) Enrich with public Data API trades, wallet activity and Gamma resolutions.
go run ./cmd/pmstudy enrich --db data/pm-mm/capture.db \
  --wallet 0x5916ce250c0b3e32eed3303ffb2938cab0b42a0b

# 5) Compute book/trade/convergence/queue/fee analytics.
go run ./cmd/pmstudy analyze --db data/pm-mm/capture.db --out data/pm-mm/reports

# 6) Replay the paper PMM simulator, parameter grid, holdout and sensitivities.
go run ./cmd/pmstudy sim --db data/pm-mm/capture.db --out data/pm-mm/reports --holdout 0.35
```

`--series` accepts `btc-5m,eth-15m,…` or `all`. `data/` is gitignored; raw
captures and SQLite stay outside git.

## Capture layout and schemas

### Raw files (source of truth)

`<out>/raw/<asset>-<dur>/<slug>.jsonl.gz`

- One gzip member per connection segment; appends create concatenated members.
- Each line: `<recv_ms> <exact WebSocket text frame>` (local Unix ms, a space,
  then the untouched JSON frame or `PONG`).
- `recv_ms` is taken immediately after `conn.Read` on the capture box; the
  venue's exchange timestamp is inside the frame (`timestamp` field, ms).
- Market slugs are deterministic: `<asset>-updown-<5m|15m>-<window_start_unix>`
  (event and market share the slug). Windows list ~24h before their
  resolution window; capture starts `--lead` before the resolution window.
- Subscription frame: `{"assets_ids":[up,down],"type":"market","custom_feature_enabled":true}`
  on `wss://ws-subscriptions-clob.polymarket.com/ws/market`; `PING` every 10s.
- `ReadRawTolerant` recovers a truncated gzip member followed by a later
  appended member (useful if a capture process is interrupted and restarted).

`<out>/meta/markets.jsonl` — one JSON record per discovered window: asset,
duration, series, event/market/condition ids, outcomes, `clob_token_ids`,
start/end unix, tick size, min order size, fees, fee schedule, neg-risk,
rewards settings, question.

`<out>/meta/connections.jsonl` — one record per WS connection: dial time,
subscribe-to-first-frame time, first-book time, first exchange/local
timestamps, frame/byte counts, error.

### Normalized SQLite (`capture.db`)

- `markets`: metadata plus raw window bounds, frame counts, seq gaps, mirror
  mismatch count, winner/closed time (from WS `market_resolved` and Gamma).
- `book_samples`: 1s grid on the canonical **Up** token book, local receive
  time: bid/ask/sizes, mid/spread, touch imbalance, cumulative depth within
  1c/2c/5c (shares and USD), level counts, top 5 bid/ask levels JSON
  (`[{"p":price,"s":size}]`). One-sided books are kept with the missing side
  at 0 so liquidity gaps near expiry are measurable. Mid/spread are 0 when
  one-sided.
- `trades_ws`: every market-channel `last_trade_price` fill, deduplicated by
  `(exchange_ts, asset, side, price, size, tx_hash)`: token/outcome/side,
  price, size, USD, exchange ms, local receive ms.
- `trades_api`: public Data API `/v2/trades` rows for captured markets
  (`source='api'`), with taker wallet and tx hash. Data API timestamps are
  coarser/lagging relative to the WS tape and rows are aggregated differently,
  so analytics use `trades_ws` for the exchange tape and `trades_api` for
  reconciliation/wallet attribution.
- `wallet_activity`: public Data API `/v2/activity` rows for the configured
  wallet (TRADE/SPLIT/REDEEM/MERGE, size, USDC size, price, slug, tx).
- `resolutions`: Gamma resolution winner/closedTime and
  `resolution_lag_s = closedTime - endDate`.
- `raw_latency`: per-market percentiles of `recv_ms - exchange_ts_ms` from the
  raw capture.

## Analytics

`analyze` writes `reports/analysis.json` with:

- per-asset/duration spreads (cents and bps, p10/median/p90, fraction ≤1c/≤2c/≥5c,
  one-sided fraction), depth at touch and within 1/2/5c, level counts;
- in-window vs pre-window vs post-window phases; TTE buckets
  (0–15s/15–30s/30–60s/60–120s/120–300s/300s+); mid-price buckets;
- convergence to 0/1: indicative price (mid when two-sided, remaining touch
  when one-sided) vs outcome, decisive/extreme fractions, two-sided
  above/below/straddle 50c fractions, one-sided fraction;
- trade stats from the WS exchange tape (counts, shares, USD, medians/p90,
  frequency, Up-space taker buy fraction, effective vs quoted half-spread,
  at-or-worse-than-quote and price-improvement fractions) and API trade counts;
- book-imbalance buckets and next 5s/15s mid moves / direction hit rate;
- empirical queue/fill model: for samples every 5s, initial queue ahead is the
  resting size at touch; counts cumulative aggressive volume over the next
  5/15/30s at/through the quote; reports queue-clear and 10-share fill
  fractions. This is the calibration for the simulator's queue assumption;
- fee and maker-rebate economics by price bucket and totals using each
  market's live `feeSchedule` (taker fee `C × rate × p(1−p)` rounded to 5
  decimals; maker fee 0; rebate = fee-equivalent × maker-tier rate);
- wallet cross-check from `wallet_activity`: activity counts, trade sizes and
  prices, split/redeem sizes, fee estimate, and share of captured-market tape
  trades/volume.

## Paper simulator (`sim`)

Reads complete resolved windows from SQLite (`book_samples` 1s grid +
`trades_ws` fills + resolutions). Each market is replayed deterministically:

- **Quotes** (Hummingbot PMM style): `bid_spread_cents` / `ask_spread_cents`
  from the book mid, `order_levels` with `level_spacing_cents`,
  `order_refresh_time_sec`, `inventory_skew_cents` shifting both prices
  against net Up inventory (clamped by `max_inventory_shares`), tick rounding
  (`0.01`, post-only clamps), min order size, max spread to quote, price bounds.
- **Queue and fills**: no fill on touch or mid move. When a quote becomes
  active (after `order_latency_ms`), its initial `queue_ahead` is the observed
  resting size at its price from the latest sample (0 if it improves the
  touch). A WS taker print fills it only when its price is at/through our quote
  and cumulative print volume has consumed the queue; a print's volume is
  allocated to eligible orders in price priority. Cancel-and-replace keeps
  old quotes live until `cancel_latency_ms`, so stale quotes can be picked off.
- **Inventory/collateral**: sleeve starts with `capital_usd` cash. Ask quotes
  require Up tokens; the simulator splits pUSD into complete sets as needed
  (cash −1, Up+1, Down+1), merges excess complete sets when `auto_merge` is on
  (cash +1, Up−1, Down−1), clamps fills to available cash/tokens, and pays
  `split_merge_fee_usd` per operation. At resolution, winning tokens redeem
  for $1 (`redeem_fee_usd`), losers $0. Net PnL is final cash − starting cash;
  rebates are accrued on maker fills and credited at the end.
- **Fees/rebates**: maker fee 0; maker rebate per fill =
  `shares × feeRate × p(1−p) × maker_tier_rebate_rate` (default 0% because a
  new account is below the $200k/30d maker weighted-volume Tier 1 threshold).
  Splits/merges/redeem fees are separate ops costs.
- **Outputs**: net PnL, return on sleeve, fills, bid/ask fills and shares,
  rebates, ops cost, split/merge ops, max drawdown (equity curve marked at
  mid), peak deployed USD, max/avg |net inventory|, participation vs observed
  tape shares, markouts at 1s/5s/30s/end, APR on sleeve cash.
- **APR definition**: per-market sleeve `return = netPnL / capital_usd`;
  `APR = return × 365d / (window_seconds + settlement_lag_sec)`. Portfolio
  APR weights each series by its average PnL per window × windows/day and
  capital `capital_usd × (window + settlement_lag)/window`.
- **Grid and holdout**: chronological split by market start time; grid
  selection uses in-sample only; holdout is reported separately. Grid:
  bid/ask spreads (0.5/1/1.5/2/3/5/8/10c symmetric + 0.5/1 and 1/0.5 asymmetric),
  refreshes 1/2/5/15/30s, levels 1/2, skew 0/0.5/1c = 300 configs. Sensitivity
  sweeps around the best in-sample config (and default config for latency):
  order/cancel latency (0–600ms), maker tier (0–15%), stop-before-end
  (0–15s), order size (5–100 shares), inventory cap (25–500), settlement lag
  (30–300s). Outputs: `reports/sim_grid.json`, `reports/sim_grid.csv`,
  `reports/sim_summary.json`.

### Model assumptions and limits (read before trusting numbers)

- Replay clock uses recorded **local receive timestamps** (San Francisco box:
  ~77ms one-way from venue), aligned with the 1s book grid. Order/cancel
  latency is additional after observation. A London VM would see data ~70ms
  earlier; the simulator does not shift the whole replay earlier by 70ms, but
  sensitivity covers order latency 0–600ms. This is conservative/transparent
  rather than a claim of exact exchange-clock replay.
- Book state is the 1s grid, not event-level; quotes refresh at ≥1s and may be
  up to 1s stale relative to the true book. Queue ahead is initial observed
  level size (stored top-5 levels per side; deep non-touch levels beyond the
  top 5 are treated as zero queue, so wide-order queue estimates are
  approximate); cancellations ahead of us are not credited (conservative), and
  new orders joining ahead are not modeled. Our own fills are replayed against
  recorded public fills; we do not simulate the extra flow our quotes would
  attract or crowd out.
- Only the **resolution window** (5m/15m) is simulated, not the ~24h pre-window
  listing period. Splits/merges are applied at refresh with a fixed batch fee;
  on-chain confirmation latency is not modeled (measured batch gas is
  ~$0.006–0.008 per batched tx).
- Tick is treated as constant 0.01; live `tick_size_change` to 0.001 near
  extremes is not replayed.
- Sample windows are short; parameter grid results are noisy. Holdout
  numbers are the honest out-of-sample guide, not the in-sample best.

## Tests

`go test ./internal/pmstudy` covers fee/rebate math, frame parsing, book
deltas and depth, queue-gated fills/no free touch fills, latency gating,
split/merge/inventory caps and resolution, chronological holdout splitting,
and tolerant multi-member gzip raw recovery.
