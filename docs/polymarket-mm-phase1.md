# Polymarket short-duration crypto Up/Down — Phase 1 market-making feasibility

Status: Phase 1 paper-only study (capture + measurement + replay simulator). No
live orders, no API keys/credentials, no real money. Repo branch
`feat/polymarket-mm-feasibility` from `origin/main` (`fc43e95`); PR #18's
`feat/carry-delta-neutral` branch was left untouched. No `AGENTS.md`/`CLAUDE.md`
was found in `miradesk`.

## Verdict (short)

**NO-GO for a simple Hummingbot-PMM-style passive two-sided maker on these
markets from this machine / with a new account's fee tier.** On the final
sample (132 captured windows, 76 complete resolved windows across all 12
families) **0 of 300 grid configurations was positive on all 76 markets**;
only 3/300 were positive in-sample and 8/300 in holdout, and **none was
positive in both**. The conservative queue/fill replay makes the touch-quoting
default (0.5c/0.5c spreads, 5s refresh, 1 level, 0.5c skew, 150ms
order/cancel latency, 0% maker rebate) lose **-$4.47/market** (SE $0.85,
t=-5.3) with 1,723 fills, a 19.7% win rate, mean 5s markout -3.46c/share and
resolution markout -4.63c/share. The best in-sample config (wide 5c/5c, 1s
refresh, 2 levels, skew 1c) is **+$0.30/market** in-sample (SE $1.65,
t=0.18) but **-$4.99** on holdout (SE $2.40, t=-2.1); the best all-markets
config is **-$0.26/market** (SE $0.66); the best holdout config is +$1.35 in
holdout (SE $2.54) but -$3.05 in-sample. Portfolio APR on cash is -25% to
-1,591% across these configs (all negative); none approaches the ~10% target.
The mechanism is stale-quote adverse selection: fills only occur when
aggressive flow prints at/through a resting quote, and at 1s+ refresh the
default config's fills have -1.04c immediate edge vs the sampled mid and
-2.42c post-fill 5s drift versus a 1c quoted spread (0.5c half-spread).
Latency confirms the location problem: from this San Francisco box the venue's
market WebSocket is ~77ms one-way (p50) and CLOB REST TTFB is ~161ms; the
matching engine/CLOB origin is in London (`eu-west-2`, inferred from the
published `nex-gateway.prod.defi.euw2.polymarket.sh` endpoint and the measured
~151ms SF↔London RTT matching 77ms one-way). A Dublin/AWS PrivateLink setup is
documented at ~11–14ms RTT to London.

The one genuinely positive observation is narrower: **fresh touch prints**
observed in the tape (15,343 trades that printed at the then-current best
bid/ask, the fills a fast maker at the touch would receive) earned **+0.66c
immediate edge vs mid**, **-0.12c mean 5s markout** (median ~0.00c), **-0.59c
mean 30s** and **-0.24c to resolution** — about +0.42c/share to resolution
before inventory, queue, ops and rebates. That is a thin positive gross edge
at fresh touch, not a verified strategy; capturing it requires sub-second
cancel/replace and queue priority that this box cannot achieve and this
1s-grid replay cannot prove.
Maker rebates are not a rescue at a new account's tier: Maker Rebate Tier 1
starts at $200k 30-day maker weighted volume and pays 3% (max 15% at $10M);
raising the simulated best config from 0% to 15% only moves it from -$1.58 to
-$1.47/market, and on the captured tape's $7,360 taker-fee equivalent the 15%
tier would pay ~$1,104 across the whole sample. Liquidity
rewards are unfunded on these markets (`rewards.rates: null`; the crypto TWAP
reward program ended).

The profitable reference wallet `0x5916…` is **not** a passive two-sided maker
in this sample. Its recent public activity is 100% SELL trades (split complete
sets, sell the rich side into bids, hold residual to resolution, redeem), it is
in **Taker tier Gold (10% rebate, 30d wV 665,035)** and has **Maker tier 0
(0% rebate, 30d maker wV 0)**; its historical maker rebate rows exist in
Aug–Oct 2026 and are null in Nov–Dec 2026. Its all-time edge is ~$0.055/fill /
~0.53c per share on $5.0M volume — the same order as the 1c spread, not a
passive PMM spread-capture edge.

What it would take to revisit (Phase 2 gates), quantified:

- Co-located infra in **AWS eu-west-2 London** (or eu-west-1 Dublin + PrivateLink
  allowlist) to cut data/order round trips from ~77ms one-way / ~161ms REST
  TTFB to single-digit–15ms, with **event-level** book capture and own-order
  queue/fill telemetry (needs authenticated user channel and a small funded
  account, outside Phase 1).
- A fresh-touch/replace model validated on that event tape: observed fresh
  touch fills show ~+0.42c/share to resolution before inventory/fees, so the target
  **~10% net APR on cash** (only ~$0.0002 per $200 sleeve per 5m window, or
  ~$0.75/day total across 12 series with ~$2.7k working cash) is *arithmetically*
  small enough for a genuine fresh-touch edge to clear — but only if the
  maker actually gets fresh fills and queue share, not stale sweeps. Our
  measured queue model says a 10-share order joining the touch clears the
  resting queue within 30s in only ~21–23% of samples (median queue ahead
  39–40 shares; median aggressive volume in 30s at/through the touch is
  ~1.3–3.8 shares; mean 10-share fill ~2.0–2.1 shares in 30s), so fill share
  is the binding constraint, not the spread.
- Maker tier at least Tier 1 (3%) if the account can generate $200k/30d
  weighted maker volume; rebates remain a small add-on (0.0–0.19c/share max).
  Taker-rebate tier matters only for the wallet's taker/split-sell strategy,
  which is a different strategy and needs its own feasibility study.

## 1. Live markets, mechanics and data endpoints (verified against live reads)

Probes were read-only public GET/WebSocket calls on 2026-12-30 06:29–07:31 UTC.
Gamma `GET https://gamma-api.polymarket.com/events?slug=…` and CLOB
`GET https://clob.polymarket.com/markets/{condition_id}` /
`https://clob.polymarket.com/book?token_id=…` were used; market-channel WS is
`wss://ws-subscriptions-clob.polymarket.com/ws/market`. No order endpoint was
called.

### Live families and exact slugs

All twelve requested families are live and discoverable by deterministic slug:
event slug = market slug = `<asset>-updown-<5m|15m>-<window_start_unix>` where
`window_start_unix` is the exact 5- or 15-minute epoch boundary of the
resolution window. Series slugs/series ids:

| Series slug | Gamma series id | Example live market slug |
|---|---|---|
| `btc-up-or-down-5m` | 10684 | `btc-updown-5m-1798612800` |
| `btc-up-or-down-15m` | 10192 | `btc-updown-15m-1798613100` |
| `eth-up-or-down-5m` | 10683 | `eth-updown-5m-1798612800` |
| `eth-up-or-down-15m` | 10191 | `eth-updown-15m-1798613100` |
| `sol-up-or-down-5m` | 10686 | `sol-updown-5m-1798612800` |
| `sol-up-or-down-15m` | 10423 | `sol-updown-15m-1798613100` |
| `doge-up-or-down-5m` | 11325 | `doge-updown-5m-1798612800` |
| `doge-up-or-down-15m` | 11328 | `doge-updown-15m-1798613100` |
| `xrp-up-or-down-5m` | 10685 | `xrp-updown-5m-1798612800` |
| `xrp-up-or-down-15m` | 10422 | `xrp-updown-15m-1798613100` |
| `bnb-up-or-down-5m` | 11326 | `bnb-updown-5m-1798612800` |
| `bnb-up-or-down-15m` | 11330 | `bnb-updown-15m-1798613100` |

Market structure: binary `["Up","Down"]`, `negRisk: false`, Protocol V2
`module: "binary"` (data-api `/v2/tokens`), two outcome token ids (consecutive
ids, Up even ending …256 / Down …257 in samples), outcomes resolve by Chainlink
60s TWAP: Up wins when the final TWAP at window end is ≥ the 60s TWAP at window
start, otherwise Down. `secondsDelay` was **0** in CLOB `/markets/{id}` for all
12 sampled markets (no taker delay active), and `feesEnabled: true` for all.
Markets list/are tradable roughly **24 hours before** their 5m/15m resolution
window (`createdAt` ~24h earlier; data-api prices-history shows ~0.5 for hours),
and the 5m/15m title refers to the final resolution window; the book has active
pre-window quotes (we measured pre-window median spreads of 1–4c, see §3).

### Fees and rebates (exact schedule)

Live Gamma `feeSchedule` for every 5m/15m market (all 12 sampled families):

- **BTC 5m and 15m:** `rate: 0.05`, `exponent: 1`, `takerOnly: true`.
- **ETH/SOL/DOGE/XRP/BNB 5m and 15m:** `rate: 0.01`, `exponent: 1`,
  `takerOnly: true`.
- `rebateRate: 0.2` is the **market-level** rebate configuration reported by
  Gamma, not an account's maker tier (docs explicitly call this out).
- `feesEnabled: true` on all sampled markets; maker fee is **0** everywhere.

Formula and rounding (docs `trading/fees`, `programs/maker-rebates`):
`taker fee (USDC) = C × feeRate × p × (1−p)` where `C` = shares, `p` = share
price; fees are rounded to 5 decimals (0.00001 USDC minimum; below that
rounds to 0). Examples from docs (100 shares, BTC 0.05): at $0.50 fee $1.25; at
$0.10 fee $0.45; at $0.01 fee $0.05. Other-crypto 0.01 is 5× lower ($0.25 at
$0.50 for 100 shares). Makers are never charged fees.

**Maker rebates** (`programs/maker-rebates`): performance-based, paid daily in
pUSD (minimum $1 payout), funded by taker fees. Rebate on each maker fill =
`C × feeRate × p × (1−p) × maker_tier_rate`, where maker tier depends on the
account's own 30-day maker **weighted volume** `wV = C × p × (1−p)`:

| Maker tier | 30-day maker wV | Rebate on taker-fee equivalent |
|---|---|---|
| None | under $200,000 | 0% |
| Tier 1 | $200,000–$1M | 3% |
| Tier 2 | $1M–$4M | 7% |
| Tier 3 | $4M–$10M | 10% |
| Tier 4 | $10M+ | 15% |

Fee-free markets earn no maker wV/rebate. **Taker rebates** are separate
(`programs/taker-rebates`): Gold 10% at $200k 30-day wV, Platinum 25%,
Diamond 40%, Obsidian 50%, Onyx 60% at $75M; paid daily, min $1.

**Liquidity rewards:** CLOB `/rewards/markets/{condition_id}` returned
`data: []` for a sampled BTC 5m market and `rewards.rates: null` for all 12
families (`min_size: 50`, `max_spread: 4.5` configured but unfunded). Docs
`programs/liquidity-rewards` say the crypto TWAP 5m/15m reward allocation
(the August 2026 $1M program) has ended.

### Tick, minimum order, neg-risk, split/merge/redeem, settlement

- **Tick size:** `orderPriceMinTickSize: 0.01` at listing for all 12 families;
  WS `tick_size_change` switches to `0.001` near extreme prices
  (observed in raw btc 5m frames, and Gamma/CLOB showed 0.001 for the expiring
  window). `orderMinSize: 5` shares ("minimum order size"; CLOB
  `minimum_order_size: 5`). GTD orders: minimum 3 minutes in future and expire
  one minute early per docs.
- **Book structure:** one unified complementary binary book. REST `/book` for Up
  and Down mirror each other exactly: Up bid at p with size S ↔ Down ask at
  1−p with size S; Up ask at a ↔ Down bid at 1−a. Consequence: best bid Up +
  best bid Down = 1 − spread < 1, so both tokens cannot simultaneously have
  bids above 50c (and "both bid and ask above 50c" means the Up book is
  entirely on the favorite side). Our normalized capture's mirror check
  reported 0 mirror mismatches and 0 sequence gaps across all 132 captured
  files / 78 complete windows, and REST snapshots matched the reconstructed WS
  book in spot checks.
- **Split/merge/redeem:** split 1 pUSD → 1 Up + 1 Down; merge 1 Up + 1 Down →
  1 pUSD; after resolution winning tokens redeem for $1, losers $0 (docs
  `concepts/positions-tokens`, `migrate/polymarket-v2/overview`). Resolution
  is Chainlink TWAP, not UMA: measured Gamma `closedTime − endDate` across
  94 resolved captured markets was **~24–36s (median ~29.5s)** (see §3), after which winning
  tokens are redeemable. Gas measured from the reference wallet's Polygon txs:
  a batched split tx used 423,518 gas @ 333.3 gwei = 0.1412 POL ≈ **$0.0078**
  at POL $0.055; a batched redeem tx used 327,432 gas = 0.1092 POL ≈ **$0.0060**
  — negligible per market when batched (wallet batches multiple markets per
  tx). Redemptions in the captured window appeared ~2–3 minutes after window
  end (wallet-level batching).
- **Resolution source:** Chainlink 60s TWAP streams for all Up/Down markets
  (market description + docs `concepts/resolution`). Our captured
  `market_resolved`/Gamma outcomes agree with window direction; resolution lag
  is short compared with UMA's ~2h.

### API/WS protocol, auth and rate limits

- **Public, unauthenticated:** Gamma (`/events`, `/markets`, `/public-search`,
  series), CLOB market data (`/ok`, `/time`, `/book`, `/books`, `/price`,
  `/midpoint`, `/markets/{condition_id}`), Data API v2 (`/v2/trades`,
  `/v2/activity`, `/v2/positions`, `/v2/prices-history`, `/v2/tokens`), and
  the market WebSocket. CLOB L2 headers (`POLY_ADDRESS`, `POLY_API_KEY`,
  `POLY_PASSPHRASE`, `POLY_SIGNATURE`, `POLY_TIMESTAMP`) are required for
  trading/user endpoints (`POST /order`, `/trades`, `/orders`, `/rewards/user/…`);
  we did not use them. Auth credentials are not needed for any Phase 1 read.
- **Market WS:** `wss://ws-subscriptions-clob.polymarket.com/ws/market`,
  subscribe `{"assets_ids":[up,down],"type":"market","custom_feature_enabled":true}`,
  send text `PING` every 10s and expect `PONG`. Event types observed:
  `book` (snapshot array on subscribe and periodically; local capture showed
  ~6 book snapshots/s during active windows), `price_change` (price/size/side
  level updates with `epoch`/`seq` and `best_bid`/`best_ask`, both tokens per
  update), `last_trade_price` (per-fill exchange tape; `side` is the taker
  side; `fee_rate_bps:"0"` is deprecated and not the actual fee),
  `tick_size_change`, plus with `custom_feature_enabled`: `best_bid_ask`,
  `market_resolved`, etc. Frames may be a JSON object or array; sizes/prices
  are decimal strings. `last_trade_price` prints per maker-fill level
  (e.g. a sweep prints 0.22/0.23/0.24 at one ms), while Data API v2 `/trades`
  rows are coarser/aggregated and timestamped later — we use WS for the
  exchange tape and Data API for wallet attribution/reconciliation.
- **Rate limits (docs `api-reference/rate-limits`, current):** Gamma general
  4,000 req/10s (`/events` 500, `/markets` 300, listing 900); Data API v2
  general 800 req/10s (`/trades` 300, `/activity` 200, `/prices-history` 200);
  CLOB general 9,000 req/10s (`/book` 1,500, `/books` 500, `/price` 1,500,
  `/midpoint` 1,500, `/trades` ledger 900); WS `/ws/market` and `/ws/user`
  have no application-level connection limit (beta paths are 50/20 per IP).
  Per-signer order/cancel token buckets exist for trading (standard 40
  orders/s burst 60; higher by 30d volume tier), irrelevant to Phase 1.

## 2. Latency and hosting (measured from this box)

Box: San Francisco, CA, AT&T AS7018 (`2600:1700:…`), 2026-12-30 06:40 UTC
probe window (`reports/latency.json`).

| Probe | p50 | p90 | notes |
|---|---|---|---|
| TCP dial + TLS to Cloudflare edge (clob) | 8.6ms / 13.2ms | — | Cloudflare `cf-ray …-SJC`; edge connect ~7–9ms |
| TCP dial + TLS to CloudFront edge (ws-subscriptions) | 6.7ms / 8.0ms | — | `x-amz-cf-pop: LAX50-P1`, edge ~7ms |
| CLOB REST `/ok` (TTFB) | 169ms | 440ms | new connections cold; `/book` 162ms, `/time` 161ms |
| Gamma `/events` | 9.6ms | 12.9ms | CloudFront cached/edge fast |
| Data API `/v2/trades` | 36.9ms | 52.1ms | |
| WS connect handshake | **611ms** | 615ms | including CloudFront→origin upgrade |
| WS subscribe → first frame | **358ms** | 362ms | first `book` snapshot ~970ms |
| WS one-way exchange timestamp → local recv | **77ms** | 202ms | min 74ms; p99 ~304ms in probe; capture-wide p50 ~77ms |
| Local JSON frame parse (price_change, 2 tokens) | 13.5µs/frame | — | i7-8665U benchmark; negligible vs network |
| Reference RTT to AWS `us-west-2` (TCP dial) | 33ms | — | S3 regional endpoint |
| Reference RTT to AWS `us-east-2` | 66ms | — | |
| Reference RTT to AWS `us-east-1` | 87ms | — | |
| Reference RTT to AWS **`eu-west-2` London** | **151ms** | — | one-way ~75ms matches WS 77ms |
| Reference RTT to AWS `eu-west-1` Dublin | 161ms | — | |
| Reference RTT to Tokyo / Singapore | 139ms / 198ms | — | |

Hosting inference: CLOB/Data API sit behind Cloudflare; WS and Gamma behind
CloudFront; the production matching engine (`NEX`) gateway hostname published
in the Dublin PrivateLink docs is `nex-gateway.prod.defi.euw2.polymarket.sh`
with service region **London `eu-west-2`**, and the measured 77ms one-way gap
from SF equals the ~151ms SF↔London RTT. So the origin is in London (eu-west-2)
fronted by CDN edges near this box. **Target region:** AWS `eu-west-2` London
(colocated) for lowest latency; `eu-west-1` Dublin + PrivateLink is documented
at ~11–12ms RTT p50 / ~12–14ms p99 to London (public internet from Dublin
~20–30ms p50, ~50–240ms p99). Current-box vs target: ~77ms one-way data and
~161ms CLOB REST TTFB (WS dial ~611ms) versus single-digit-to-~15ms possible
from London/PrivateLink — a ~100–150ms round-trip improvement, plus far lower
jitter. Capture-wide (132 files, price_change + last_trade_price frames only,
excluding stale first-book snapshot timestamps) per-market mean p50 is 81.7ms,
p90 235.6ms, p99 1.24s, min 73ms (worst outlier 34s during a reconnect); the
p50 is consistently ~77–82ms across all families. Local frame parse is 13.5µs, so
parsing is not the bottleneck — geography is. For a 1s-refresh PMM this does not fix queue/adverse-selection by
itself, but it is a prerequisite for sub-second cancel/replace and queue
priority.

## 3. Live capture and measurements

Capture window and data counts are finalized in `reports/analysis.json` /
`reports/sim_summary.json` at the end of the run; this section reports the
measured facts from the completed capture.

**Capture:** started 2026-12-30 ~06:31 UTC (safety raw capture) and continuous
reusable `pmstudy` capture from 06:39:35 UTC to ~07:40 UTC, all 12 families,
raw WS frames (`<recv_ms> <json>` gzip JSONL) plus metadata/connection logs;
normalized into `capture.db`. Schema and commands are documented in
`docs/pmstudy.md`. Data quality: 0 sequence gaps and 0 mirror mismatches across
the captured files; WS `last_trade_price` fills and Data API trades reconciled
within the expected aggregation/timestamp differences (WS per-fill prints are
more granular; Data API rows lag/aggregate).

### Spreads, depth, trades and structure

| group | complete windows | captured windows | in-win samples | med spread c | p90 spread c | med spread bps | ≤1c | ≥5c | one-sided | WS tape fills | API trades | med trade sh | med trade $ | taker fee c/sh | fee % notional | eff half-sp c | quoted half-sp c | at/worse quote |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| bnb-15m | 3 | 6 | 2700 | 3.00 | 4.00 | 779 | 11.7% | 4.8% | 4.6% | 178 | 146 | 5 | 2.95 | 0.17 | 0.35 | 0.50 | 1.50 | 60.1% |
| bnb-5m | 10 | 16 | 3000 | 4.00 | 14.00 | 911 | 5.1% | 45.1% | 11.8% | 413 | 347 | 5 | 2.70 | 0.18 | 0.32 | 2.00 | 2.00 | 76.9% |
| btc-15m | 3 | 6 | 2700 | 1.00 | 1.00 | 299 | 98.0% | 0.0% | 7.1% | 2360 | 1577 | 10 | 3.90 | 0.71 | 1.10 | 0.50 | 0.50 | 79.9% |
| btc-5m | 10 | 16 | 3000 | 1.00 | 1.00 | 171 | 96.4% | 0.8% | 15.1% | 35669 | 19902 | 10 | 4.64 | 0.89 | 1.61 | 0.50 | 0.50 | 73.4% |
| doge-15m | 3 | 6 | 2700 | 3.00 | 4.00 | 480 | 10.3% | 4.5% | 5.0% | 168 | 152 | 5 | 2.70 | 0.16 | 0.28 | 1.00 | 1.50 | 76.2% |
| doge-5m | 10 | 16 | 3000 | 4.00 | 15.00 | 787 | 3.2% | 42.1% | 12.5% | 448 | 393 | 5 | 3.30 | 0.16 | 0.28 | 2.00 | 2.00 | 77.0% |
| eth-15m | 3 | 6 | 2700 | 1.00 | 2.00 | 465 | 59.7% | 1.0% | 5.7% | 1203 | 895 | 8.55 | 3.80 | 0.18 | 0.34 | 0.50 | 0.50 | 65.4% |
| eth-5m | 10 | 16 | 3000 | 1.00 | 2.00 | 230 | 74.7% | 0.0% | 17.9% | 5046 | 3990 | 5 | 1.94 | 0.17 | 0.25 | 0.50 | 0.50 | 68.3% |
| sol-15m | 3 | 6 | 2700 | 2.00 | 3.00 | 541 | 26.5% | 0.2% | 6.3% | 368 | 297 | 5.79 | 2.91 | 0.17 | 0.35 | 0.50 | 1.00 | 56.9% |
| sol-5m | 10 | 16 | 3000 | 2.00 | 3.00 | 408 | 30.9% | 1.3% | 17.7% | 1283 | 1101 | 5.05 | 3.20 | 0.16 | 0.28 | 1.00 | 1.00 | 69.3% |
| xrp-15m | 3 | 6 | 2700 | 2.00 | 3.00 | 386 | 20.7% | 0.2% | 4.9% | 297 | 247 | 6 | 3 | 0.15 | 0.27 | 0.50 | 1.00 | 65.3% |
| xrp-5m | 10 | 16 | 3000 | 3.00 | 8.00 | 519 | 7.3% | 13.1% | 10.8% | 712 | 600 | 5.05 | 3.35 | 0.15 | 0.27 | 1.50 | 1.50 | 66.2% |
| **all** | 78 | 132 | 34200 | 2.00 | 4.10 | 472 | 36.5% | 9.7% | 10.2% | 48145 | 29647 | 8 | 3.99 | 0.73 | 1.46 | 0.50 | 0.50 | 72.6% |



Key observations from the table (in-window, complete windows):

- BTC 5m/15m are the tightest and deepest: median spread **1c** (96.4% / 98.0%
  of two-sided samples ≤1c), touch depth median ~195 / ~217 shares, 5c depth
  ~1,900 / ~4,600 shares, ~59 / ~34 levels. ETH is ~1c median (74.7% / 59.7%
  ≤1c; touch depth ~40 / ~50 shares); SOL ~2c; XRP 5m ~3c / 15m ~2c; DOGE and
  BNB 5m ~4c / 15m ~3c with 5–10c+ p90 and thinner touch depth (~25–35
  shares). Pooled median bps is ~472 (171–911 by family), but bps is a poor
  metric near 0/1; pooled touch depth 36/35 shares, 1c depth 106/109, 5c depth
  309/311, 31/30 levels.
- Volume/fills are heavily concentrated in BTC 5m (35,669 WS tape fills), then
  ETH 5m (5,046), BTC 15m (2,360), ETH 15m (1,203), SOL 5m (1,283), XRP 5m
  (712), DOGE/BNB/XRP/SOL 15m (~150–370); DOGE/BNB/XRP/BNB are thin. Pooled WS
  tape median trade is 8 shares / $3.99 (p90 $22.50); across groups medians are
  5–10 shares / ~$1.9–4.6. Data API rows (aggregated differently) median ~$4;
  the reference wallet's captured sells are larger (~20 shares / ~$8.76
  median), matching the owner note's ~$8.4 / ~19 shares all-time.
- One-sided books occur mostly near expiry: 0–10s before end 95.8% one-sided
  (verified at 300s+ 0%, 120–300s 0.6%, 30–60s 45.7%); pooled in-window
  one-sided fraction is 10.2% and varies by family (BTC 5m 15.1%, BTC 15m
  7.1%, ETH 5m 17.9%). The book becomes one-sided at extreme prices (e.g.
  bid 0.999/ask absent or
  bid absent/ask 0.01). This is important for maker risk: quotes at stale
  levels can be left alone or swept when the book flips.
- Spread by phase/TTE/price bucket shows the same pattern: pre-window pooled
  median spread 2c around ~0.5 (86% straddle 50c, 0% one-sided); in-window
  pooled median 2c with 43.0% of samples entirely above 50c, 52.7% entirely
  below 50c, 4.3% straddling; spreads widen near expiry (median 7c at 0–15s,
  4c at 15–30s, 3.1c at 30–60s) and are 1.3c at 0.90–1.00. Both tokens cannot
  both have bids >50c because the book is complementary/mirrored.

**By phase (all groups pooled):**

| phase | N | two-sided spread med c | frac one-sided | bid&ask >50c | bid&ask <50c | straddles 50c |
|---|---|---|---|---|---|---|
| pre | 73712 | 2.00 | 0.0% | 11.2% | 2.9% | 85.8% |
| in_window | 42254 | 2.00 | 12.1% | 43.0% | 52.7% | 4.3% |
| post | 1668 | 0.90 | 99.8% | 0.0% | 100.0% | 0.0% |

**By mid-price bucket (in-window):**

| price bucket | N | spread med c | bid&ask >50c | bid&ask <50c | straddles 50c |
|---|---|---|---|---|---|
| 0.00-0.10 | 3410 | 1 | 0.0% | 100.0% | 0.0% |
| 0.10-0.25 | 3630 | 2.00 | 0.0% | 100.0% | 0.0% |
| 0.25-0.50 | 7387 | 2.00 | 0.0% | 92.4% | 7.6% |
| 0.50-0.75 | 9782 | 2.70 | 91.5% | 0.0% | 8.5% |
| 0.75-0.90 | 3572 | 2.00 | 100.0% | 0.0% | 0.0% |
| 0.90-1.00 | 2939 | 1.30 | 100.0% | 0.0% | 0.0% |

**By time-to-expiry (in-window):**

| TTE bucket | N | spread med c | one-sided | bid&ask >50c | bid&ask <50c | straddles |
|---|---|---|---|---|---|---|
| 0-15s | 1092 | 7.00 | 92.3% | 38.1% | 32.1% | 29.8% |
| 15-30s | 1170 | 4.00 | 78.6% | 54.0% | 20.8% | 25.2% |
| 30-60s | 2340 | 3.10 | 47.1% | 52.3% | 36.3% | 11.4% |
| 60-120s | 4680 | 2.00 | 7.8% | 51.3% | 44.6% | 4.1% |
| 120-300s | 14040 | 2.00 | 0.6% | 55.9% | 39.7% | 4.4% |
| 300s+ | 10878 | 2.00 | 0.0% | 42.6% | 54.0% | 3.4% |


### Convergence, imbalance, queue and observed fill markouts

| TTE bucket | N | two-sided | mean indicative price | mean \|price−outcome\| | frac decisive (price>0.9 or <0.1) | frac extreme | frac one-sided | bid&ask >50c (2-sided) | bid&ask <50c | straddles |
|---|---|---|---|---|---|---|---|---|---|---|
| 0-10s | 684 | 29 | 0.52 | 0.02 | 96.3% | 89.6% | 95.8% | 27.6% | 44.8% | 27.6% |
| 10-30s | 1520 | 305 | 0.52 | 0.05 | 88.7% | 72.8% | 79.9% | 52.1% | 21.6% | 26.2% |
| 30-60s | 2280 | 1239 | 0.50 | 0.10 | 76.1% | 49.3% | 45.7% | 52.3% | 36.3% | 11.4% |
| 60-120s | 4560 | 4232 | 0.50 | 0.17 | 55.9% | 23.1% | 7.2% | 52.4% | 43.5% | 4.2% |
| 120-300s | 13680 | 13593 | 0.53 | 0.33 | 20.0% | 2.5% | 0.6% | 57.3% | 38.3% | 4.4% |
| 300s+ | 9676 | 9676 | 0.44 | 0.36 | 3.8% | 0.0% | 0.0% | 41.8% | 55.2% | 3.0% |

- **Convergence to 0/1 is sharp and late.** In the final 0–10s the indicative price (mid when two-sided, otherwise the remaining touch) is within **1.6c of the resolved outcome on average** (mean |price−outcome| 0.016), 96.3% of samples are decisive (>0.9 or <0.1) and 89.6% extreme (>0.99 or <0.01); 95.8% of books are one-sided. By 10–30s the mean error is 5.3c (79.9% one-sided), by 30–60s 10.2c (45.7% one-sided), by 60–120s 17.0c. The process accelerates dramatically inside the final 60s; most of the binary risk crystallises in the last minute.
- **Book imbalance has weak, partly contrarian 5s predictive value** (in-window, two-sided samples):

| imbalance bucket | N | mean next 5s mid move c | next 5s up frac | direction hit | mean next 15s move c |
|---|---|---|---|---|---|
| <-0.7 | 4454 | -0.40 | 31.7% | 68.3% | -0.45 |
| -0.7..-0.3 | 7117 | -0.12 | 39.1% | 60.9% | -0.16 |
| -0.3..0.3 | 13389 | -0.01 | 44.9% | 44.9% | -0.14 |
| 0.3..0.7 | 6849 | -0.04 | 44.1% | 44.1% | -0.21 |
| >0.7 | 4666 | 0.16 | 43.1% | 43.1% | 0.02 |

  Extreme negative imbalance (<-0.7) precedes -0.40c mean 5s move (68.3% direction hit); positive imbalance is nearly flat (+0.16c, 43% up frac) — not a reliable inventory hedge by itself in this sample.

- **Observed touch-fill markouts** (independent of simulator; 15343 WS tape fills that printed at the prior best bid/ask, in Up-space): immediate edge vs mid **+0.66c**, 1s markout 0.06c, 5s mean **-0.12c** (median 0.00c), 30s mean **-0.59c** (median -0.50c), to-resolution **-0.24c**. Fresh touch fills keep most of their immediate edge and drift only mildly against the maker; this is a thin positive gross signal (~+0.42c/share to resolution before inventory/ops/rebates), unlike stale simulated fills.

- **Empirical queue/fill model** (1s samples every 5s; queue ahead = resting size at touch):

| side | samples | queue ahead med sh | aggressive vol 30s med sh | queue cleared 5s | 15s | 30s | 10sh any fill 30s | 10sh mean filled 30s |
|---|---|---|---|---|---|---|---|---|
| bid | 6450 | 40.00 | 1.30 | 7.6% | 14.6% | 21.5% | 21.5% | 1.98 |
| ask | 6567 | 39.00 | 3.75 | 7.7% | 15.7% | 23.1% | 23.1% | 2.14 |

  Median queue ahead is 39–40 shares; median aggressive volume in the next 30s at/through touch is only 1.3–3.8 shares. A 10-share order behind the queue gets at least a partial fill within 30s in only 21.5–23.1% of samples (mean 2.0–2.1 shares filled in 30s); queue clearance in 5s/15s/30s is ~7.6–7.7% / 14.6–15.7% / 21.5–23.1%. Queue position and touch-flow arrival are the binding capacity constraints, not spread width.

### Fee and rebate economics per fill

| price bucket | fills | shares | USD | taker fee $ | fee/sh c | fee/$ | maker rebate 3% c/sh | maker rebate 15% c/sh |
|---|---|---|---|---|---|---|---|---|
| 0.00-0.10 | 2597 | 130433 | 2576 | 112.33 | 0.09 | 4.36% | 0.003 | 0.013 |
| 0.10-0.25 | 3932 | 68981 | 12158 | 441.56 | 0.64 | 3.63% | 0.019 | 0.096 |
| 0.25-0.40 | 7681 | 154119 | 50146 | 1574.05 | 1.02 | 3.14% | 0.031 | 0.153 |
| 0.40-0.60 | 13668 | 280437 | 140857 | 3300.51 | 1.18 | 2.34% | 0.035 | 0.177 |
| 0.60-0.75 | 7222 | 118453 | 79480 | 1210.99 | 1.02 | 1.52% | 0.031 | 0.153 |
| 0.75-0.90 | 5746 | 81424 | 66848 | 535.53 | 0.66 | 0.80% | 0.020 | 0.099 |
| 0.90-1.00 | 7299 | 154902 | 150507 | 185.14 | 0.12 | 0.12% | 0.004 | 0.018 |

Totals: fills=48145, shares=988750, USD=502571, taker fee=$7360.12 (0.74c/share, 1.46% of notional); theoretical maker rebate on that fee-equivalent at 3% = $220.80, at 15% = $1104.02.



- Captured WS in-window taker volume is **988,750 shares / $502,571** over
  48,145 tape fills; taker fee total **$7,360** (1.46% of notional, 0.74c/share,
  mean $0.153/fill) because BTC 5m/15m dominate and prices cluster mid-book
  where `p(1−p)` is high (fee by price bucket ranges 0.12c/sh at 0.90–1.00 to
  1.18c/sh at 0.40–0.60). At a new account's maker tier **0% rebate is $0**;
  if every captured taker fill were our maker fill, the fee-equivalent pool is
  $7,360, of which Tier 1 (3%) would pay **$221** and Tier 4 (15%) **$1,104**
  across the whole sample — versus the same tape's spread/queue economics.
  Per-share max maker rebate at 0.50 is 0.1875c for BTC 5m (0.05×0.25×0.15)
  and 0.0375c for the 1% assets; these cannot offset multi-cent stale adverse
  selection.

### Reference wallet 0x5916… cross-check

- All-time public `user-stats` (Data API): 83,214 distinct-market trades /
  934,527 fills, 9.67M shares / $5.006M USDC, fees −$37,720, maker rebate
  +$9,640, taker rebate +$3,542, realized market PnL $39,043, unrealized
  −$483, economic PnL **+$51,742** (gross trade_pnl +$76,280). Average profit
  per fill **$0.055**; fees/fill $0.040; rebates/fill $0.014; ~10.4 shares /
  ~$5.36 volume per fill. Note monthly lumpiness and max drawdown ~$5.9k as
  given by owner context.
- Our captured window (wallet activity for captured 5m/15m markets,
  05:58–07:34 UTC feed; trades filtered to each captured market window): **120 SPLIT ($45,930 total, median $256)**,
  **191 REDEEM (61,708 shares)** and **350 SELL trades in-window across 42
  markets, zero BUY trades**; median sell 20 shares / **$8.76** at median
  price $0.51 (p10 0.18, p90 0.86, 8.6% at <=0.05 or >=0.95). It is splitting
  sets, selling one side into bids and holding the rest to
  resolution/redeem, not quoting two sides passively. Fee estimate on its
  window sells ~$111 (using market fee schedules); its taker Gold tier
  returns 10% of fees as rebates; its captured fills were 0.66% of WS tape
  trade count / 1.11% of tape volume.
- Tiers/counterparty: maker-tier endpoint returns **tier 0, rebate_bps 0,
  wv_30d 0**; taker-tier endpoint returns **Gold, tier 3, wv_30d 665,035**.
  CLI `/rebates/current` maker rebate rows exist on 2026-08-15/09-15/10-15
  (~$123/$147/$52 per day) and are null on 2026-11-15/12-01/12-15/12-28/29/30
  — its maker rebate income is historical, not current. Its split/redeem
  activity includes some 1h markets too (activity rows in our sampled window
  included `btc-updown-1h-…`); the wallet is broader than the 5m/15m scope.
- Comparison to our measured markets: wallet median sell **$8.76 / 20
  shares** (median price 0.51) matches the owner note's all-time ~$8.4 / 19
  shares and is larger than the pooled WS tape median (~$4 / 8 shares);
  its all-time ~$0.055/fill net equals ~0.53c/share, the same order as the 1c
  BTC spread we measured and consistent with capturing roughly half-spread
  plus rebates on selective taker sells, not evidence of a passive two-sided
  maker edge.

## 4. Paper PMM simulator

Implementation and full parameter definitions are in `docs/pmstudy.md`
(`internal/pmstudy/sim.go`, `cmd/pmstudy sim`). Model in one paragraph: each
complete resolved 5m/15m window is replayed from captured 1s book snapshots +
WS taker fills; quotes are placed Hummingbot-PMM style from mid with
bid/ask spreads, refresh time, levels and inventory skew; orders activate
after `order_latency_ms` and remain live until `cancel_latency_ms` after the
next refresh (stale-quote risk); a resting quote starts behind the observed
resting size at its price and fills only when observed taker prints at/through
its price consume that queue (no free fills on touch/mid moves); inventory is
carried with pUSD cash, Up/Down tokens, splits for asks, merges of excess
complete sets, per-op fees, maker rebates by tier, and resolution redemption;
markouts are measured at 1s/5s/30s/end; APR is per $200 sleeve cash over
window+settlement lag, with portfolio APR across all 12 series.

Sample/parameters: **76 complete resolved windows (bnb-15m:3, bnb-5m:10, btc-15m:3, btc-5m:10, doge-15m:3, doge-5m:10, eth-15m:2, eth-5m:10, sol-15m:3, sol-5m:10, xrp-15m:2, xrp-5m:10); start times 2026-12-30T06:40:00Z to 2026-12-30T07:30:00Z UTC; in-sample/holdout split at 2026-12-30T07:10:00Z (holdout fraction 0.35).**; 300-config grid (spreads
0.5–10c, refresh 1–30s, 1–2 levels, skew 0–1c) with chronological 65/35
in-sample/holdout split; sensitivity sweeps around the best in-sample config
and default config.

### Grid and holdout results

| case | markets | avg net PnL/market $ | std err $ | t-stat | avg APR sleeve | fills | win rate | avg max DD% | participation | immediate edge c | 5s drift c | 5s markout c | end markout c |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| default config (0.5c/0.5c, r5s, L1, skew0.5c) | 76 | -4.47 | 0.85 | -5.3 | -1851.6% | 1723 | 19.7% | 4.6% | 12.1% | -1.04 | -2.42 | -3.46 | -4.63 |
| best in-sample: bid5.0c/ask5.0c/r1s/L2/skew1.0c/inv100/lat150ms/reb0%/sz10/stop0s (in-sample) | 49 | 0.30 | 1.65 | 0.2 | 50.4% | 1018 | 38.8% | 5.5% | 2.4% | 4.96 | -5.98 | -1.02 | 1.64 |
| best in-sample (holdout) | 27 | -4.99 | 2.40 | -2.1 | -2145.9% | 437 | 25.9% | 4.8% | 2.9% | 5.19 | -8.35 | -3.16 | -10.76 |
| best in-sample (all) | 76 | -1.58 | 1.38 | -1.1 | -729.9% | 1455 | 34.2% | 5.3% | 2.6% | 5.03 | -6.69 | -1.66 | -2.08 |
| best holdout: bid10.0c/ask10.0c/r30s/L2/skew0.5c/inv100/lat150ms/reb0%/sz10/stop0s (holdout) | 27 | 1.35 | 2.54 | 0.5 | 570.3% | 350 | 44.4% | 2.3% | 8.0% | 0.84 | -4.50 | -3.66 | -3.19 |
| best all-markets: bid10.0c/ask10.0c/r1s/L1/skew0.5c/inv100/lat150ms/reb0%/sz10/stop0s (all) | 76 | -0.26 | 0.66 | -0.4 | -209.6% | 332 | 28.9% | 2.2% | 1.2% | 8.84 | -10.58 | -1.74 | -3.17 |

Portfolio APR (all 12 families modelled, $200 sleeve, 60s settlement lag): default — daily PnL $-9861.60 on $2720 cash → APR -1323.3%; best in-sample config (all markets) — daily PnL $-2981.90 on $2720.00 cash → APR -400.1%; best in-sample config on holdout — daily PnL $-9996.75 on $2293.33 cash → APR -1591.1%; best all-markets config — daily PnL $-186.05 on $2720.00 cash → APR -25.0%; best holdout config — daily PnL $-3821.69 on $2720.00 cash → APR -512.8%.

Grid configs positive on average: in-sample 3/300, holdout 8/300.

Top 5 by in-sample (selection):

| config | in-sample avg PnL | in fills | holdout avg PnL | holdout fills | holdout win% |
|---|---|---|---|---|---|
| bid5.0c/ask5.0c/r1s/L2/skew1.0c/inv100/lat150ms/reb0%/sz10/stop0s | 0.30 | 1018 | -4.99 | 437 | 25.9% |
| bid5.0c/ask5.0c/r5s/L1/skew0.5c/inv100/lat150ms/reb0%/sz10/stop0s | 0.18 | 812 | -2.06 | 369 | 33.3% |
| bid5.0c/ask5.0c/r5s/L1/skew1.0c/inv100/lat150ms/reb0%/sz10/stop0s | 0.09 | 802 | -2.05 | 360 | 33.3% |
| bid10.0c/ask10.0c/r1s/L1/skew0.5c/inv100/lat150ms/reb0%/sz10/stop0s | -0.25 | 219 | -0.28 | 113 | 25.9% |
| bid10.0c/ask10.0c/r1s/L1/skew1.0c/inv100/lat150ms/reb0%/sz10/stop0s | -0.25 | 219 | -0.28 | 113 | 25.9% |



| metric | default config |
|---|---|
| avg net PnL/market | -4.47 USD |
| median/avg APR sleeve | -1851.6% |
| total fills / fills per market | 1723 / 22.67 |
| fill shares / participation | 9681 / 12.1% |
| win rate | 19.7% |
| avg max drawdown % | 4.6% |
| avg peak deployed USD | 56.1 |
| avg max abs inventory shares | 27.2 |
| immediate edge vs mid | -1.04c |
| post-fill drift 1s/5s/30s | -2.83 / -2.42 / -2.19c |
| markout 1s/5s/30s/end | -3.87 / -3.46 / -3.23 / -4.63c |
| total rebates / ops cost | 0 / 2.07 USD |


**Latency around best in-sample config:**

| value | avg net PnL/market $ | APR sleeve | fills | participation | avg max abs inv |
|---|---|---|---|---|---|
| 0ms | -2.18 | -913.5% | 1351 | 2.4% | 25.8 |
| 10ms (London/PrivateLink target) | -2.09 | -876.0% | 1361 | 2.4% | 25.7 |
| 20ms | -1.66 | -761.9% | 1381 | 2.4% | 25.9 |
| 50ms | -1.51 | -715.9% | 1383 | 2.5% | 26.5 |
| 150ms (current SF box order path) | -1.58 | -729.9% | 1455 | 2.6% | 27.5 |
| 300ms | -2.38 | -1104.8% | 1598 | 2.9% | 29.7 |
| 600ms | -3.59 | -1400.0% | 1789 | 3.3% | 32.7 |

**Latency around default config:**

| value | avg net PnL/market $ | APR sleeve | fills | participation | avg max abs inv |
|---|---|---|---|---|---|
| 0ms | -4.59 | -1899.3% | 1719 | 12.1% | 26.7 |
| 10ms (London/PrivateLink target) | -4.62 | -1910.2% | 1719 | 12.1% | 26.7 |
| 50ms | -4.60 | -1894.6% | 1728 | 12.0% | 27.1 |
| 150ms (current SF box order path) | -4.47 | -1851.6% | 1723 | 12.1% | 27.2 |
| 300ms | -5.20 | -2149.5% | 1730 | 12.1% | 27.9 |

**Maker rebate tier (around best in-sample):**

| value | avg net PnL/market $ | APR sleeve | fills | participation | avg max abs inv |
|---|---|---|---|---|---|
| 0% (under $200k/30d) | -1.58 | -729.9% | 1455 | 2.6% | 27.5 |
| 3% (Tier 1) | -1.56 | -720.1% | 1455 | 2.6% | 27.5 |
| 7% (Tier 2) | -1.53 | -707.1% | 1455 | 2.6% | 27.5 |
| 10% (Tier 3) | -1.51 | -697.3% | 1455 | 2.6% | 27.5 |
| 15% (Tier 4) | -1.47 | -681.0% | 1455 | 2.6% | 27.5 |

**Order size / capacity:**

| value | avg net PnL/market $ | APR sleeve | fills | participation | avg max abs inv |
|---|---|---|---|---|---|
| 5 shares | -1.27 | -573.1% | 1243 | 1.6% | 16.9 |
| 10 shares | -1.58 | -729.9% | 1455 | 2.6% | 27.5 |
| 25 shares | -1.14 | -409.5% | 1698 | 3.6% | 39.6 |
| 50 shares | 0.74 | 392.9% | 1592 | 3.0% | 41.1 |
| 100 shares | -0.47 | -164.9% | 1485 | 3.0% | 40.4 |

**Inventory cap:**

| value | avg net PnL/market $ | APR sleeve | fills | participation | avg max abs inv |
|---|---|---|---|---|---|
| 25 shares | -0.49 | -155.0% | 953 | 2.3% | 15.2 |
| 50 shares | -0.76 | -237.7% | 1243 | 2.5% | 22.1 |
| 100 shares | -1.58 | -729.9% | 1455 | 2.6% | 27.5 |
| 200 shares | -2.32 | -1083.2% | 1569 | 2.7% | 29.4 |
| 500 shares | -2.51 | -1180.1% | 1585 | 2.7% | 29.7 |

**Stop before end:**

| value | avg net PnL/market $ | APR sleeve | fills | participation | avg max abs inv |
|---|---|---|---|---|---|
| 0s | -1.58 | -729.9% | 1455 | 2.6% | 27.5 |
| 3s | -1.64 | -739.2% | 1454 | 2.6% | 27.5 |
| 5s | -1.73 | -754.3% | 1449 | 2.6% | 27.5 |
| 10s | -1.63 | -737.7% | 1445 | 2.6% | 27.5 |
| 15s | -1.79 | -799.9% | 1431 | 2.6% | 27.5 |

**Settlement lag (APR only):**

| value | avg net PnL/market $ | APR sleeve | fills | participation | avg max abs inv |
|---|---|---|---|---|---|
| 30s | -1.58 | -797.5% | 1455 | 2.6% | 27.5 |
| 60s | -1.58 | -729.9% | 1455 | 2.6% | 27.5 |
| 120s | -1.58 | -623.8% | 1455 | 2.6% | 27.5 |
| 300s | -1.58 | -433.6% | 1455 | 2.6% | 27.5 |



Findings:

- The default config (join touch 0.5c/0.5c, refresh 5s, 1 level, skew 0.5c,
  150ms latency, 0% maker rebate) loses **-$4.47/market** (SE $0.85, t=-5.3)
  over the 76 markets with **1,723 fills**, winning only **19.7%** of markets
  (losing 80.3%; avg max drawdown 4.6%). Its fills show immediate edge vs mid
  **-1.04c**, post-fill 5s drift **-2.42c**, 5s markout **-3.46c** and
  to-resolution markout **-4.63c** vs a 0.5c quoted half-spread: the
  simulator's quotes sit for the refresh interval and get swept when the
  market moves. Observed fresh touch fills (§3) do not have this stale-fill
  cost, which is why a sub-second fresh-quote implementation is the key
  untested lever.
- **No grid configuration is robustly profitable:** 0/300 configs are positive
  on all 76 markets; only 3/300 are positive in-sample, 8/300 in holdout, and
  **0/300 in both**. The in-sample best (wide 5c/5c, 1s refresh, 2 levels,
  skew 1c) is +$0.30/market in-sample (SE $1.65, t=0.18 — indistinguishable
  from zero) and -$4.99/market on holdout (SE $2.40, t=-2.1). The best
  all-markets config is -$0.26/market (SE $0.66); the best holdout config is
  +$1.35/market in holdout (SE $2.54) but -$3.05 in-sample. Wide 5c/10c
  quotes look positive in some slices only because fills are sparse and
  inventory held to resolution dominates; on this short sample they are
  indistinguishable from noise/overfit, not an edge to deploy.
- **Portfolio APR on cash** (all 12 families, $200 sleeve, 60s settlement lag,
  $2,720 working cash): default **-1,323%**, best in-sample config on all
  markets **-400%**, best in-sample on holdout **-1,591%**, best all-markets
  config **-25%**, best holdout config **-513%**. The target ~10% net APR is
  not reached (and the best numbers are negative before any statistical
  uncertainty).
- Latency sensitivity around the best in-sample config: 0ms/10ms/20ms/50ms →
  -$2.18 / -$2.09 / -$1.66 / -$1.51 per market; 150ms (current SF order path)
  → -$1.58; 300ms → -$2.38; 600ms → -$3.59. Around the default 5s-refresh
  config, 0–150ms is ~-$4.5 to -$4.6 and 300ms -$5.20. Faster order/cancel
  paths help at the tail (300–600ms) and are required to compete for fresh
  touch queue priority, but latency alone does not turn the passive PMM
  positive in this replay; London/PrivateLink (single-digit–15ms) is a
  prerequisite, not a solution.
- Maker rebate tier sensitivity (best config): 0% → -$1.58/market; 3% →
  -$1.56; 7% → -$1.53; 10% → -$1.51; 15% → -$1.47. Rebates are a small linear
  offset (+$0.11/market at the top tier), not a path to profitability.
- Order-size / capacity: 5 shares -$1.27, 10 shares -$1.58, 25 shares -$1.14,
  50 shares +$0.74, 100 shares -$0.47 per market (single-config sweep; the
  50-share positive is one noisy cell, not a robust result — see grid t-stats).
  Tightening the inventory cap from 100 to 25 shares reduces the loss
  (-$1.58 → -$0.49) but stays negative; 200–500 shares lose more (-$2.32 to
  -$2.51). Participation on the best configs is ~2.6% of tape shares (default
  12.1%, skewed by thin assets); queue depth limits capacity well below the
  $200 sleeve scale. Peak deployed cash averages ~$56 on the default config;
  full per-market details are in `reports/sim_summary.json`.
- The 76-market sample is a single ~59-minute window with one chronological
  holdout; t-statistics are small (|t| <= 2.1 even for the negative default
  and the best holdout slice) and regime/directional luck dominates wide-quote
  results. Treat these as initial robust findings (loss on the tight-spread
  PMM is consistent across configs and statistically significant) and treat
  all positive cells as unproven. Days–weeks of event-level data from the
  target region are needed before any parameter claim.

## 5. What is needed / owner inputs

Phase 1 used only public, read-only endpoints; none of the following is needed
to reproduce this report:

1. **Region VM (recommended for Phase 2):** AWS `eu-west-2` London (or
   `eu-west-1` Dublin with a VPC endpoint request to the documented PrivateLink
   service; allowlist is per AWS account, no KYC/min volume during beta).
   Needed to measure sub-100ms quote/cancel latency, WS handshake/jitter and
   queue priority; this box's 77ms one-way/161ms REST TTFB makes fast
   cancel/replace untestable.
2. **Event-level book + own-order telemetry (Phase 2):** the public market WS
   plus authenticated **user WS** (L2 credentials) on a small funded account
   (outside Phase 1's no-keys/no-money rule) to observe actual own-order
   queue/fill behavior and cancel latency. No official Polymarket paper/
   testnet order endpoint exists in the docs; the only paper path is
   simulation as built here.
3. **Longer recorded history:** Phase 1 captured ~59 minutes continuously
   (2026-12-30 06:32–07:31 UTC; 132 raw files, 198.8 MB gzip; 132 market
   windows, 117,634 1s book samples, 54,721 WS fills, 37,093 API trades,
   1,000 wallet activity rows; 0 seq gaps, 0 mirror mismatches; 94 resolutions
   with lag 23.7–36.1s, median 29.5s). Parameter stability across
   regimes/volatility/days needs days–weeks of
   event-level book + trade capture from the target region (self-record after
   the VM is up, or a licensed historical book archive such as the pmxt
   Polymarket archive mentioned in ROADMAP — license/coverage must be checked;
   not used here). The holdout in this study is only ~35% of a short window and
   is noisy; it is enough to reject robust claims, not enough to fit stable
   parameters.
4. **Maker rebate eligibility/capital:** a new account has Maker tier 0 (0%
   rebate) until $200k 30-day maker weighted volume; confirm whether the owner
   has an account/volume history that changes the tier and whether the
   strategy can be run at the required volume. Also confirm account eligibility
   (Polymarket geoblock/KYC) and working capital per sleeve; the reference
   wallet's capital base is not public (only open positions ~$12.6k and
   drawdown ~$5.9k known from the owner note).
5. **Strategy choice:** if the owner wants to study the wallet's actual
   split-and-sell taker strategy rather than passive PMM, that needs a
   different simulator (taker execution, fill selection, hold-to-resolution
   inventory, taker rebate tiers) and its own Phase 1/2 plan; this report only
   cross-checks it and does not validate copying it.

## 6. Reproducibility

- Repo: `/home/yanuk-k/src/miradesk`, branch `feat/polymarket-mm-feasibility`,
  PR [#19](https://github.com/Yanuk-K/miradesk/pull/19) against
  `Yanuk-K/miradesk` main. Changed files listed below.
- Commands used: `pmstudy capture` (all 12 series, lead 15m, grace 20s),
  `pmstudy latency`, `pmstudy normalize`, `pmstudy enrich --wallet 0x5916…`,
  `pmstudy analyze`, `pmstudy sim --holdout 0.35`, `go test ./... -count=1`,
  `go vet ./...`, `gofmt`.
- Changed files: `cmd/pmstudy/{main,commands,sim}.go`,
  `internal/pmstudy/{types,discover,wire,capture,latency,store,enrich,analyze,sim,pmstudy_test}.go`,
  `docs/pmstudy.md`, `docs/polymarket-mm-phase1.md`, `README.md`.
- Outputs: `data/pm-mm/reports/{latency.json,analysis.json,sim_grid.json,
  sim_grid.csv,sim_summary.json}` (scratch data is gitignored and outside git).
- Tests: `internal/pmstudy` unit tests cover fee/rebate math, WS parsing/book
  application/depth, queue/latency-gated simulator fills, split/merge/redeem
  accounting and inventory caps, chronological holdout split, tolerant raw gzip
  recovery and synthetic normalize; full `go test ./...` passes.
- No live orders, API keys, credentials or real money were used; no secrets
  committed; `mira-lab/STATE.md` and `RUNBOOK.md` were not edited; the
  `~/miramarket/prediction_market` repo was not touched.
