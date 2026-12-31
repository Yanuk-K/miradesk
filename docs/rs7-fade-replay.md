# RSI(7) extreme fade on Polymarket 5m crypto Up/Down — paper replay (item 10)

**Verdict (short): NO-GO for the "Alpha RSI7 Extreme Fade" taker bot on
current Polymarket 5m crypto Up/Down markets.** The rule as shown
(RSI(7) <= 30 -> bet Up, RSI(7) >= 70 -> bet Down, pay any live ask, hold to
official result) replicated on Binance perp data gives the owner's 54.6-56.6%
directional win rate, but that is **not** what current Polymarket 5m markets
settle on: since **2026-08-14 00:00 UTC** they resolve on the **60-second
Chainlink TWAP at the end vs the 60-second Chainlink TWAP at the start**
(previously 30s TWAP from 2026-08-07, and plain Chainlink spot before that).
Against the official Polymarket winner, the RSI(7) fade side wins only
**50.82% BTC / 51.48% ETH / 51.08% SOL** in the current regime (n = 8,588 /
8,419 / 8,520 signals, Aug 14–Dec 31 2026 11:25 UTC; exact table below),
versus Binance direction 54.39–55.02% (Binance-to-official match only
87.3–87.6%). Average live entry ask is achievable near the claimed **~51c**
(pooled mean 50.5c; per asset 50.1–50.8c), yet at ~51c the taker fee raises
break-even to 51.25–52.25%, so the current-regime expected value is **~flat
to slightly negative**,
and a 1m-RSI variant
is clearly worse (official win 45.2–46.3%). The screenshot's 518 trades /
290W–228L / 56% / +$376.70 is arithmetically self-consistent and matches the
**Binance-direction or pre-Aug-7 point-resolution** win rate, not the
current TWAP official winners; it cannot be reproduced with current
Polymarket settlement. The dashboard's 239-settled curve is inconsistent
with 518 trades in the same stats and needs the raw trade log to reconcile
(possible chart truncation/subset or different settlement basis).

The 52c average entry claim itself is realistic: historical Data API trade
prints in the first 5s after window start give mean ask **~50.1–50.8c**
(pooled 50.5c; median 51–52c) across BTC/ETH/SOL, with a wide p10–p90 range
(~33–66c).
The failure is not the entry price—it is resolution semantics, fees, and
the fact that official TWAP outcomes do not preserve the Binance RSI edge.

## 1. What was replayed, exact formula and data sources

### Rule definition

* Data: Binance **USDⓈ-M perpetual** 5m klines (open/close, UTC), loaded from
  `data.binance.vision` monthly/daily archives; Dec 31 live bars from
  `https://www.binance.com/fapi/v1/klines` (checked against the same symbol
  on Binance perp; USDT-margined).
* **RSI(7): Wilder's RSI on 5m closes.** Differences `d_i = close_i -
  close_{i-1}`, gains `max(d,0)`, losses `max(-d,0)`. Seed `avg_gain` and
  `avg_loss` as the simple mean of the first 7 differences, then Wilder
  smoothing `avg = (prev_avg * 6 + current) / 7` for every later bar. RSI =
  100 − 100/(1 + avg_gain/avg_loss); if `avg_loss == 0`, RSI = 100.
* **Signal / no lookahead:** for a 5m Polymarket window with start epoch `t`,
  use the RSI value at the close of the Binance 5m bar whose open time is
  `t - 300s` (i.e. the bar `[t-5m, t]` closes exactly at `t`). If RSI <= 30
  the fade side is **Up**; if RSI >= 70 it is **Down**; otherwise no trade.
  No bars starting at or after `t` are used for the signal, and the
  result/outcome of window `t` is never used to compute the signal.
* **Entry:** the Polymarket 5m market with slug
  `<asset>-updown-5m-<t>` (window `[t, t+5m]`). We model a taker buying the
  fade side at the live best ask (and sweeping ask levels for larger clips),
  entering at/just after `t`; historical trade-tape replay uses prints in
  the first 5s after `t` (30s/60s shown as sensitivity). We test captured
  book lags 0s/1s/2s/5s separately.
* **Settlement:** official Polymarket winner from Gamma closed event
  `outcomePrices` (Up/Down 1/0). We do **not** settle on Binance direction
  for any PnL/win-rate result; Binance direction is reported only as the
  comparison that shows why the old backtest looked better.
* **Fees/rebates:** taker fee per share for a fill at price `p` is
  `C * feeRate * p * (1-p)` with `C=1` per share; live fee rates BTC 5m/15m
  `0.05`, other crypto `0.01` (Phase 1 verified live; fee schedule on the
  captured Dec 31 markets matches: `fee_rate=0.05` BTC, `0.01` others;
  fee exponent 1; maker fee 0). A $1-stake return is `payout / all_in_cost -
  1`, where payout is $1/share if the side wins; "$10/$50/$100 clip" applies
  the same sweep/fee to that dollar clip. Two account assumptions are shown:
  **new tier (0% taker rebate)** and **Gold tier (10% taker rebate)**; maker
  rebates are irrelevant for a taker paying live asks.

### Resolution regime chronology (crucial)

Verified from live Gamma market descriptions and the Polymarket docs
changelog:

| period (UTC) | resolution source for 5m Up/Down | Binance 5m dir → official match (BTC/ETH/SOL) |
|---|---|---|
| 2025-12-18 → 2026-08-06 23:55 | Chainlink **spot** data stream: end price >= start price | **96.6% / 97.4% / 96.3%** |
| 2026-08-07 00:00 → 2026-08-13 23:55 | Chainlink **30-second TWAP** at start/end (docs changelog Aug 7) | 89.0% / 89.8% / 89.8% |
| 2026-08-14 00:00 → now | Chainlink **60-second TWAP** at start/end (docs changelog Aug 14) | **87.4% / 87.6% / 87.3%** |

The current descriptions explicitly say: *"Up if the 60-second TWAP of
[asset] at the end of the specified time range is greater than or equal to
the 60-second TWAP at the beginning of that range"*, with
`resolutionSource = https://data.chain.link/streams/<asset>-usd-twap-60s-streams`.
The 12-month Binance backtest the owner has (2025-12 → 2026-11) spans ~8
months of the old **spot** resolution regime and only ~4.5 months of TWAP;
that regime difference is why the 12-month Binance edge does not carry into
today's markets.

### Data captured / downloaded (all public, paper only)

* Binance USDⓈ-M perp 5m klines: monthly 2025-11 through 2026-11 and daily
  2026-12-01..30 for BTCUSDT, ETHUSDT, SOLUSDT; daily 2026-12-29..30 and
  monthly 2025-12..2026-11 for DOGEUSDT, XRPUSDT, BNBUSDT; live Dec 31
  bars via Binance web fapi endpoint cached in
  `data/fade-rs7/klines/live-*-5m.json`. 1m perp klines for Aug–Dec 2026
  (BTC/ETH/SOL) for the 1m-RSI sensitivity (`data/fade-rs7/klines1m`).
  All raw data lives under gitignored `data/fade-rs7/`.
* Official Gamma 5m outcomes (`data/fade-rs7/gamma/<asset>.jsonl`): BTC
  104,259 windows, ETH 102,298, SOL 102,303 loaded (2025-12-18 04:25 UTC →
  2026-12-31 11:25 UTC; last Dec-31 windows not yet closed by Gamma at
  fetch time are excluded). Gamma's 5m series begins 2025-12-18. Against a full 288 windows/day
  calendar, BTC has 362 active days and 16 zero days (2026-01-27..02-11),
  missing 0.13% of windows on active days; ETH/SOL have 356 active days
  (22 zero days, 2026-01-27..02-17) and 0.36% missing on active days.
  DOGE/XRP/BNB Gamma 5m outcomes also fetched for 2026-11-01..12-31
  (17,394 each) and used only for the 6-asset current-regime check below.
  Gamma 15m outcomes (`data/fade-rs7/gamma15m`): 13,382 windows/asset,
  2026-08-13 23:45 UTC → 2026-12-31 11:15 UTC.
* Historical entry-ask sample: Data API v2 `/v2/trades` for sampled RSI
  signal markets, paginated newest-first to window start (condition shape
  ignores start/end bounds, so each market is paged back through all trades
  newer than `t`, cap 15 pages; no orders/keys). For each trade in the
  first 5s we infer the fade-side ask: for Up, Up BUY at `p` or Down SELL at
  `1-p`; for Down, Down BUY at `p` or Up SELL at `1-p`. We sample 300
  randomly chosen Nov–Dec 2026 signals per asset, extend by 1,000/asset
  (Nov–Dec) and 300/asset (Aug–Oct) (`data/fade-rs7/trade_asks/`); after
  the current-regime filter, rows with a first-5s ask print are 1,554 BTC /
  1,405 ETH / 1,081 SOL. A signal with no trade in the first 5s is absent
  from the 5s ask sample; the raw cache also stores 30s/60s fallback columns.
* Captured books: existing Phase 1 DB `data/pm-mm/capture.db` (Dec 30
  06:32–07:31 UTC; 132 markets, 117,634 1s book samples; opened read-only)
  plus a separated follow-up capture in `data/pm-mm-followup` run
  2026-12-31 10:29–11:30 UTC (new raw/meta dir and separate normalized DB;
  no writes to the old DB). Details and counts are in §5.
* **Up/Down book mirror verified live:** simultaneous CLOB `/book` reads
  on a Dec 31 BTC 5m market gave Up best bid 0.99 size 3195.39 ↔ Down best
  ask 0.01 size 3195.39, and Up best ask 0.992 size 244.65 ↔ Down best bid
  0.008 size 244.65 (sums 1.000 exactly). Therefore the canonical Up-token
  book's bids are a valid mirror for Down-token asks: `down_ask =
  1 - up_bid`, same sizes; `book_samples` is the Up-token book and Down
  sweeps use reversed Up bid levels.

## 2. Binance-only RSI(7) replication (matches the owner's known facts)

Before testing Polymarket outcomes, we reproduced the 12-month Binance perp
directional result with Wilder RSI(7) on 5m closes, entering the next 5m
open and settling on the next 5m close vs open (ties Up; 2025-12..2026-11,
all months):

| asset | our n | our win | owner stated n | owner stated win | months >50% |
|---|---:|---:|---:|---:|---:|
| BTC | 22,721 | 54.59% | 22,704 | 54.65% | 12/12 |
| ETH | 21,610 | 56.58% | 21,597 | 56.62% | 12/12 |
| SOL | 22,614 | 55.08% | 22,595 | 55.10% | 12/12 |

Differences of ~10-17 signals and 0.02-0.06pp are explained by RSI warmup
(we seed with Nov 2025 bars; owner's series may start one bar differently).
This confirms the signal/RSI formula and that the owner's 12-month numbers
are correct **as a Binance directional statistic**—they are just not the
official Polymarket settlement statistic.

Those Binance-only win rates imply gross EV per $1 stake at 52c of
+5.0% BTC / +8.8% ETH / +5.9% SOL (owner stated +5.1 / +8.9 / +6.0), i.e.
the arithmetic in the known-facts note is correct—but it ignores both
taker fees/BTC 0.05 and the TWAP resolution change.

## 3. Official Polymarket outcome replay

### By resolution regime (all available 5m windows)

| asset | regime | n signals | official win | 95% CI | Binance dir win | Binance→official match |
|---|---|---:|---:|---|---:|---:|
| BTC | pre-Aug-7 spot | 13,636 | 53.77% | 52.93–54.61% | 54.73% | 96.6% |
| BTC | Aug 7–13 TWAP-30s | 483 | 48.86% | 44.43–53.31% | 53.21% | 89.0% |
| BTC | **Aug 14+ TWAP-60s** | **8,588** | **50.82%** | **49.76–51.87%** | 54.39% | **87.5%** |
| ETH | pre-Aug-7 spot | 12,490 | 56.49% | 55.61–57.35% | 57.14% | 97.4% |
| ETH | Aug 7–13 TWAP-30s | 432 | 53.94% | 49.22–58.58% | 55.79% | 89.8% |
| ETH | **Aug 14+ TWAP-60s** | **8,419** | **51.48%** | **50.41–52.55%** | 55.02% | **87.6%** |
| SOL | pre-Aug-7 spot | 13,005 | 54.73% | 53.87–55.58% | 55.49% | 96.3% |
| SOL | Aug 7–13 TWAP-30s | 471 | 47.35% | 42.88–51.86% | 48.20% | 89.8% |
| SOL | **Aug 14+ TWAP-60s** | **8,520** | **51.08%** | **50.02–52.14%** | 54.85% | **87.3%** |

**Current TWAP-60s regime monthly official win rate:**

| asset | 2026-08 (from Aug 14) | 2026-09 | 2026-10 | 2026-11 | 2026-12 |
|---|---:|---:|---:|---:|---:|
| BTC | 51.17% (n=1069) | 51.27% (1816) | 49.77% (1925) | 50.96% (1780) | 51.10% (1998) |
| ETH | 53.02% (943) | 50.91% (1823) | 50.98% (1885) | 54.07% (1707) | 49.59% (2061) |
| SOL | 49.68% (1085) | 51.23% (1786) | 51.55% (1909) | 51.94% (1779) | 50.48% (1961) |

The current regime is **not** showing the old 54–57% win rate; pooled
current-regime official win is ~51.1% (n = 25,527 signals) with individual
asset 95% CIs centered within ~0.7pp of 51%. The old-regime 53.8–56.5%
numbers are real but belong to a resolution rule Polymarket no longer uses
for 5m crypto markets.

By side in the current regime, the **Down** fade (RSI >= 70) is slightly
better than the **Up** fade (RSI <= 30): BTC Down 51.41% / Up 50.25%
(n=4,198/4,390), ETH 51.88% / 51.07% (4,223/4,196), SOL 52.21% / 50.01%
(4,143/4,377). The difference is ~1–2pp, close to the edge of noise, and
still leaves Down only around break-even at 51–52c before fees; it is not
enough for a GO without a dedicated out-of-sample test.

The other three captured assets (DOGE/XRP/BNB, Gamma data only from
2026-11-01) are no better in the current regime: official win 49.8–50.1%
(n≈3,900–3,950 each), i.e. below break-even before fees. All six capture
assets point the same way.

### 1m RSI(7) variant (sensitivity, same 5m boundary, current regime)

Using Wilder RSI(7) on Binance perp **1m** closes evaluated at each 5m
window start (last closed 1m bar before `t`; same thresholds and 5m market):

| asset | n signals | official win | 95% CI | Binance dir win | match |
|---|---:|---:|---|---:|---:|
| BTC | 9,282 | **45.24%** | 44.23–46.25% | 54.56% | 85.7% |
| ETH | 8,679 | **46.30%** | 45.25–47.35% | 54.68% | 87.1% |
| SOL | 8,924 | **46.17%** | 45.14–47.20% | 54.12% | 86.8% |

The 1m-RSI variant is clearly worse than the 5m-RSI variant under TWAP-60s;
it is not an improvement.

### Entry price feasibility: is 52c average achievable?

Using historical Data API trades in the first 5s after window start for
randomly sampled Aug–Dec 2026 current-regime signals, fade-side ask:

| asset | n with 5s print | mean ask | median ask | p10–p90 | frac <=52c |
|---|---:|---:|---:|---|---:|
| BTC | 1,554 | 50.4c | 51.0c | 35.0–64.0c | 55.0% |
| ETH | 1,405 | 50.8c | 51.5c | 36.0–65.5c | 53.7% |
| SOL | 1,081 | 50.1c | 51.0c | 33.0–65.0c | 54.9% |
| pooled | 4,040 | 50.5c | 51.0c | 35.0–65.0c | 54.5% |

(Current-regime samples: 1,608 BTC, 1,600 ETH, 1,600 SOL signal markets
sampled Aug–Dec 2026; markets with no trade in the first 5s are absent from
this table, 30s fallback exists in the JSON/tables.) So paying "any live
ask" gives an average around 50.5c, not 52c, and a large dispersion: a material fraction of
signals happen when the fade side trades far from 50c. `52c average entry`
is therefore realistic as a rough average, but not a constant price, and
the market's price at entry is informative about the win probability
(see calibration in §4).

## 4. EV, fees, clips, and the 518-trade claim

### Break-even and fixed-price sensitivity (full current-regime official win rate)

Taker fees are charged per share: `fee = feeRate * p * (1-p)`; BTC 0.05,
others 0.01. Break-even win rate equals all-in cost per share. At 50–52c:

| asset | entry | break-even win (new 0%) | EV/$1 new | EV/$1 Gold 10% | $10 EV/trade new |
|---|---:|---:|---:|---:|---:|
| BTC | 50c | 51.25% | -0.85% | -0.61% | -$0.085 |
| BTC | 51c | 52.25% | -2.75% | -2.51% | -$0.275 |
| BTC | 52c | 53.25% | -4.57% | -4.34% | -$0.457 |
| BTC | 54c | 55.24% | -8.01% | -7.81% | -$0.801 |
| ETH | 50c | 50.25% | +2.45% | +2.50% | +$0.245 |
| ETH | 51c | 51.25% | +0.45% | +0.50% | +$0.045 |
| ETH | 52c | 52.25% | -1.48% | -1.43% | -$0.148 |
| ETH | 54c | 54.25% | -5.11% | -5.06% | -$0.511 |
| SOL | 50c | 50.25% | +1.65% | +1.70% | +$0.165 |
| SOL | 51c | 51.25% | -0.33% | -0.28% | -$0.033 |
| SOL | 52c | 52.25% | -2.24% | -2.19% | -$0.224 |
| SOL | 54c | 54.25% | -5.84% | -5.80% | -$0.584 |

Read this carefully: the table uses the full current-regime official win
rate (BTC 50.82%, ETH 51.48%, SOL 51.08%) and a fixed entry price. BTC is
negative even at 50c because its 0.05 taker rate costs ~1.25c/share; ETH/SOL
are only slightly positive at 50c and turn negative by 51–52c. Since the
observed average entry is ~50.1–50.8c and a large share of entries are above
52c, and because the ask price is correlated with the actual outcome, the
realistic expectation is **flat-to-slightly-negative pooled** (BTC clearly
negative; ETH/SOL marginal and sign-flipping month to month); the
historical sampled realized EV below is negative.

### Historical trade-tape realized EV (matched official outcomes)

Using `ask_med_5s` (median inferred ask in the first 5s after `t`) and the
sampled market's actual official winner (extended ~1,000/asset sample):

| asset | n | avg ask | win rate | EV/$1 new [95% CI] | EV/$1 Gold | $10 EV/trade new | $50 clip | $100 clip |
|---|---:|---:|---:|---|---:|---:|---:|---:|
| BTC | 1,554 | 50.38c | 49.74% | -4.45% [-9.48, +0.41] | -4.22% | -$0.45 | -$2.23 | -$4.45 |
| ETH | 1,405 | 50.84c | 51.25% | -0.08% [-5.35, +5.23] | -0.04% | -$0.01 | -$0.04 | -$0.08 |
| SOL | 1,081 | 50.14c | 48.75% | -2.44% [-8.88, +3.83] | -2.39% | -$0.24 | -$1.22 | -$2.44 |
| pooled | 4,040 | 50.47c | 50.00% | -2.39% [-5.62, +0.62] | -2.28% | -$0.24 | -$1.20 | -$2.39 |

The realized sample EV is slightly negative (pooled -2.4%/trade, 95% CI
-5.6% to +0.6%); it is not statistically distinguishable from zero, but
there is no positive taker edge in this evidence, and low-ask entries are
not free money (e.g., pooled `<=45c` buckets win ~35–37% at avg ask
~36–37c; market calibration is close to the ask, not to the unconditional
~51%). Note
this trade-tape EV assumes the first-5s ask proxy is fillable at the
sampled print price for a $10 clip (top-of-book size check comes from the
captured books below; $50/$100 clips here are the same % scaled, not a
sweep, because public historical L2 depth is not archived).

Month split of the pooled entry sample is inconsistent: Aug +3.5% (n=139),
Sep -8.1% (n=203), Oct -4.4% (n=288), Nov +1.2% (n=1,513), Dec -4.8%
(n=1,897); per asset it also flips sign between months (e.g. BTC Nov -2.3%
/ Dec -5.5%, ETH Nov +4.7% / Dec -4.9%). This is further evidence against a
stable, extractable edge.

### The claim arithmetic and 518 vs 239

* 290W–228L = 518 settled trades; 290/518 = 56.0%.
* 290 × $9.27 − 228 × $10.14 = **$376.38**, matching the claimed $376.70
  (rounding / variable position sizing). Claimed avg entry 52c is consistent
  with the win/loss ratio: implied p = 10.14 / (9.27 + 10.14) = 52.2c, and
  stake ≈ $10 implies win ≈ (1-0.522)/0.522 × $10 = $9.16 vs loss ~$10.
  The screenshot's own statistics are internally consistent with 518
  trades, 56% win, ~52c entry, ~$10 clip.
* **239 settled curve:** if the same 56% win and avg ±$9.27/$10.14 are
  applied to 239 trades, expected PnL is 133.8×9.27 − 105.2×10.14 ≈ $174,
  not $376.70. The 239-point curve cannot be the same 518-trade series
  unless the chart is truncated/sampled (e.g., last 239 or an API point
  cap), a different subset/asset, or only on-chain settled vs
  paper/logged. 518 trades ≈ 2.8 days of all-three-asset signals (~184
  signals/day; see capacity) and 239 ≈ 1.3 days; a chart display cap is
  plausible but must be confirmed from the trade log. Without the log
  (timestamps, slugs, side, fill price/size, fee, settlement winner/source)
  this cannot be resolved exactly.
* **Expected PnL over 518 $10 trades under current official outcomes:**
  at the claimed fixed 52c entry with new taker fees, the current-regime
  official win rates give BTC -$0.457/trade, ETH -$0.148, SOL -$0.224,
  equal-mix -$0.276/trade → **-$143 over 518 trades** (all-BTC -$237;
  Gold tier ≈ -$137). Using the observed mean asks (~50.1–50.8c) with the
  full-sample current-regime official win rates rather than the noisy
  matched sample gives roughly **-$82 (all BTC), ≈+$10 (equal mix), +$71
  (all SOL)**; the direct historical realized sample is -$124
  [95% CI -$291 to +$32] over 518 $10 trades. None of these ever
  approaches +$376.70; a 56% win rate would be needed, which is the
  Binance/pre-Aug-7 number, not the current TWAP official number. This is
  strong evidence the paper bot's stats settled on Binance 5m direction or
  an older resolution regime (or mislabelled outcomes), not on current
  Polymarket winners.

## 5. New capture, exact book replay and capacity

### Capture coverage

* Follow-up capture ran **2026-12-31 10:29–11:30 UTC** (~61 min) in the
  separate `data/pm-mm-followup/` root (all 12 5m/15m series, `--lead 15m
  --grace 20s`). It produced 132 gzip raw files / 132 markets (**96 5m,
  36 15m**), normalized into a separate DB
  `data/pm-mm-followup/capture.db`: **131,267 1s book samples, 52,329 WS
  trades**. The old `data/pm-mm/capture.db` was only opened read-only
  (unchanged); normalize logged one partial active file
  (`xrp-updown-5m-1798717200`, pre-window, 50 frames) which its tolerant
  reader skipped safely.
* Of the 96 captured 5m markets (including the 15m pre-window lead and
  future-unopened windows), **78 have a Gamma official winner** (starts
  10:25–11:25 UTC), **72 have a complete book snapshot at start+1s**
  (the 6 start-10:25 markets were opened mid-window and excluded), and
  **13 RSI signal windows** are among those 72 (all 13 have an official
  winner). Adding the 1 signal with a usable book from the Dec-30 DB gives
  **14 signal markets** in the exact-book replay. The 15m capture has 24
  started 15m markets with a start+1s book; only 3 variant-A signals were
  captured (2 wins), too few to analyze separately.
* This is one 61-minute session; with the earlier Dec-30 59-minute session
  that is ~2 hours total across two days. It is adequate for
  ask/depth/sweep/latency validation, not for a separate long-run win-rate
  estimate; the win-rate conclusion rests on the ~25.5k official signals
  and 4,040 trade-ask samples above.

### Exact captured-book replay (14 RSI signal markets, old+follow-up DB)

Entry at start + lag (`book_samples` recv-aligned seconds); fade-side ask
sweep of top-5 levels with taker fees; official Gamma winner:

| lag | n | wins | avg best ask | median top size (sh) | $10 avg all-in / EV per $1 [95% CI] | $50 fillable / avg all-in / EV per $1 | $100 fillable / avg all-in / EV per $1 |
|---|---:|---:|---:|---:|---|---|---|
| 0s | 14 | 9 (64.3%) | 56.6c | 31.0 | 58.33c / +11.92% [-35.7, +54.1] | 71.4% / 62.32c / +5.69% | 35.7% / 63.10c / +4.42% |
| 1s | 14 | 9 | 50.9c | 44.5 | 51.37c / +27.04% [-27.4, +79.8] | 85.7% / 52.70c / +22.29% | 64.3% / 53.73c / +20.39% |
| 2s | 14 | 9 | 51.1c | 41.6 | 51.58c / +27.70% [-25.4, +79.3] | 92.9% / 52.96c / +22.70% | 71.4% / 53.59c / +21.60% |
| 5s | 14 | 9 | 50.6c | 56.0 | 51.02c / +28.21% [-26.4, +79.4] | 100% / 51.83c / +24.98% | 71.4% / 52.36c / +23.50% |

**Do not read the positive EV in this small sample as an edge:** 9/14 wins
(64.3%, 95% CI **38.8–83.7%**) is only 14 trades and every EV CI spans
roughly -25% to +80%. It validates mechanics: the 1s entry-lag difference
matters (avg ask 56.6c at boundary vs 50.9c at +1s), $10 clips fill fully,
$50 clips fit top-5 ~86–100% (rounding/partial at 1s), and $100 clips
exhaust top-5 in ~29–64% of cases. For comparison, the 4,040-trade
historical sample has pooled EV -2.4% and no positive edge.

### Signal-time depth across all captured 5m markets (start+1s)

Follow-up capture only (`n=72` started 5m markets with a book snapshot at
start+1s; combined old+new `n=144` is similar and in the JSON):

| side | best ask median (p10–p90) | top ask notional median | depth within 5c median | $10 fill / avg entry | $50 fill / avg entry | $100 fill / avg entry (avg filled) |
|---|---:|---:|---:|---|---|---|
| Up | 52.0c (42–70) | $29.75 | $99.46 | 100% / 54.55c | 93.1% / 56.23c | 56.9% / 57.36c ($86.5) |
| Down | 53.0c (37–66) | $28.57 | $83.58 | 100% / 51.93c | 94.4% / 53.77c | 55.6% / 52.62c ($87.3) |

15m follow-up books (`n=24` at start+1s) are tighter: Up ask median 53.5c
(49–57), top notional $21.0, depth 5c $105.3, $10 100%/53.54c, $50
100%/54.24c, $100 54.2%/54.69c; Down median 51.5c (46–56), top $17.0,
depth 5c $85.7, $10 100%/50.96c, $50 100%/51.59c, $100 54.2%/53.33c.

So the owner's listing-snapshot depth ($175.7 within 5c) overstates
signal-time depth (~$84–105 at start+1s); top ask notional at start is
~$21–30 (spreads are wider with larger size at top levels), and
$100 clips are only ~55–57% fillable in top-5 levels even on 5m. Per-market
capacity is small; at $10 clips the strategy can deploy ~183 signals/day ×
$10 ≈ $1.8k/day of paper turnover across the three primary assets, at $50
≈ $9k/day before depth/slippage constraints, and at $100 ~half of top-5
attempts are partial or worse. With EV ~flat-to-negative there is no
profitable capacity to scale.

### Capacity / signal frequency (from the large sample)

* Current-regime signals per asset per day: BTC ≈ 61.6/day, ETH ≈ 60.4/day,
  SOL ≈ 61.1/day (n / ~139.5 days Aug 14–Dec 31; about 21% of all 288
  five-minute windows per day). All three assets together ≈ 183
  signals/day.
* 5m market depth at listing (old capture, verified): median top ask
  notional **$15.4** (p10 $2.8, p90 $88.1), ask-side depth within 5c
  **$175.7** median (p10 $89.8, p90 $1,417), matching the owner's $15.5 /
  $176 facts. At window start, however, spreads widen and asks move away
  from 50c: in the old capture first sample at/after start, ask median 49c
  (p10 34c, p90 74c), spread median 4c (p90 32c), ask depth within 5c
  median only $46.9. The new capture sweep numbers in the capture section
  give the exact $10/$50/$100 clip fill rates and VWAPs.
* Per-market capacity is therefore small: $10 clips usually fit top-of-book,
  $50 clips require multiple levels/liquidity, $100 clips often exhaust
  the top 5 levels or pay substantial slippage; per-day capacity at
  $10/$50/$100 is bounded by signal count × fillable depth, and because
  EV is ~flat-to-negative there is no profitable capacity to scale.

## 6. Reproducibility, gaps and owner inputs

### Code, branch, commands, tests

* Branch: `feat/polymarket-mm-feasibility` (continuing Phase 1 branch,
  PR https://github.com/Yanuk-K/miradesk/pull/19). New files:
  `scripts/rs7_fade_replay.py`, `scripts/test_rs7_fade_replay.py`,
  `docs/rs7-fade-replay.md` (this report); Phase 1 files unchanged.
* Reusable script does: Binance kline load/RSI (5m/1m; Wilder formula),
  Gamma outcome fetch/load + resolution-regime split, Data API trade-ask
  sampling (cached), historical EV/calibration/fixed-price sensitivity,
  captured-book sweep replay at multiple lags with fees/rebates, capacity,
  Markdown/JSON tables.
* Commands used (scratch data under gitignored `data/fade-rs7/`, capture
  under `data/pm-mm-followup/`):
  ```bash
  # data download (Binance vision monthly/daily zips, Gamma, Data API)
  curl -O https://data.binance.vision/data/futures/um/monthly/klines/BTCUSDT/5m/BTCUSDT-5m-2026-11.zip
  curl -O https://data.binance.vision/data/futures/um/daily/klines/BTCUSDT/5m/BTCUSDT-5m-2026-12-30.zip
  python3 scripts/rs7_fade_replay.py --fetch-gamma 2025-12-18 2026-12-31 btc,eth,sol
  python3 scripts/rs7_fade_replay.py --sample-trades 1000 --sample-trades-months 2026-08,2026-09,2026-10,2026-11,2026-12 \
      --klines-dir data/fade-rs7/klines --gamma-dir data/fade-rs7/gamma \
      --trade-asks-dir data/fade-rs7/trade_asks
  # capture + normalize separated follow-up DB (old capture.db untouched)
  ./data/pm-mm/pmstudy capture --out data/pm-mm-followup --series all --lead 15m --grace 20s
  ./data/pm-mm/pmstudy normalize --out data/pm-mm-followup --db data/pm-mm-followup/capture.db
  # analysis (old DB read-only + separated follow-up DB + live perp cache)
  python3 scripts/rs7_fade_replay.py \
      --klines-dir data/fade-rs7/klines --klines1m-dir data/fade-rs7/klines1m \
      --gamma-dir data/fade-rs7/gamma --gamma15m-dir data/fade-rs7/gamma15m \
      --trade-asks-dir data/fade-rs7/trade_asks --trade-asks15m-dir data/fade-rs7/trade_asks15m \
      --capture-db data/pm-mm/capture.db \
      --capture-db data/pm-mm-followup/capture.db \
      --assets btc,eth,sol --out data/fade-rs7/report --write-md
  python3 -m unittest scripts/test_rs7_fade_replay.py
  go test ./internal/pmstudy ./cmd/pmstudy -count=1
  ```
  (`pmstudy normalize` wrote only `data/pm-mm-followup/capture.db`; old
  `data/pm-mm/capture.db` was opened read-only. Dec-31 live perp bars were
  fetched via the script's `--fetch-live-klines-end 2026-12-29` path from
  `https://www.binance.com/fapi/v1/klines`.)
* Tests: 11 stdlib unit tests pass (Wilder RSI/no-lookahead/thresholds,
  fee formula, ask sweep and complement, Wilson CI, Binance/Gamma parsing,
  regime boundaries, 1m signal alignment, fixed-price break-even). Go suite
  from Phase 1 remains green; no Go files changed in this follow-up.

### Data gaps / honesty

* Gamma 5m series starts 2025-12-18 (not Dec 1); 16–22 calendar days have
  zero 5m events (Jan 27–Feb 11/17 2026) and ~0.1–0.4% of windows on active
  days are absent; official outcomes are the Gamma `outcomePrices` when
  closed/resolved (no split/ambiguous rows used for PnL).
* We do not have historical L2 order books (Polymarket does not serve
  historical books publicly; a paid archive is needed for full historical
  depth). Historical entry prices are **trade-print-derived** (first-5s
  trades only, with 30s fallback); a market with no trade in the first 5s
  is missing from the 5s sample (in the final current-regime samples,
  1,554/1,557 BTC, 1,405/1,552 ETH and 1,081/1,548 SOL valid signals had a
  first-5s print). That biases toward more active markets; captured-book replay
  is the exact check but the fresh capture is one session/day.
* Captured follow-up window is 61 minutes on a single day (Dec 31,
  10:29–11:30 UTC) across all 6 assets; combined with the Dec-30 59-minute
  capture that is ~2 hours total. Exact-book signal count is 14 (13 from
  Dec 31, 1 from Dec 30), far too small for win-rate inference; it
  validates ask/depth/sweep mechanics. The win-rate conclusion rests on
  25,527 current-regime official signals from Gamma over 4.5 months and
  4,040 historical trade-ask samples.
* 15m markets were captured and preliminary 15m rule variants were checked
  (see supplementary below), with only a 200/asset historical trade-ask
  sample and no full historical L2/depth study; treat 15m as a lead needing
  a dedicated run, not a conclusion.
* No live orders, API keys, credentials, signing or real money were used;
  only public read-only endpoints; `~/miramarket/prediction_market` and
  `mira-lab/STATE.md`/`RUNBOOK.md` were not touched.

### What would raise confidence / owner inputs

1. **The paper bot's actual trade log** (all 518 rows: timestamp, market
   slug, asset, side, requested/actual fill price and size, fee, settlement
   timestamp, official winner used and its source/resolution description).
   That alone resolves 518 vs 239, whether it traded 5m or 15m, whether it
   existed before/after Aug 7/14 2026, and whether it settled on Binance
   direction/open-close instead of Polymarket's Chainlink TWAP.
2. A **London/Dublin VM** (same as Phase 1) for live order-path latency and
   event-level capture if this moves to Phase 2; our entry replay used
   historical prints and captured books from this box.
3. A **paid historical L2 book archive** (or a multi-week self-capture with
   event-level quotes) to measure historical top-of-book depth and
   $10/$50/$100 sweeps directly rather than trade-print proxies.
4. Confirm **fee tier/rebates** (new 0% vs Gold 10% taker rebate; BTC taker
   rate 0.05 vs others 0.01) and whether the bot actually paid taker or
   posted maker; confirm whether the strategy is intended for 5m or 15m
   markets.
5. If the owner wants to pursue a **TWAP-aware** strategy, that is a new
   research question (predict the 60s TWAP difference at window end vs
   start, not the Binance bar close-vs-open); the current RSI fade rule is
   not that.

## Supplementary: 15m markets and 15m RSI variants (current TWAP-60s regime)

Gamma 15m outcomes for BTC/ETH/SOL were also pulled for 2026-08-14..12-31
11:15 UTC (13,382 windows/asset; 60s-TWAP resolutionSource). Two cheap
variants:

* Variant A: same **5m-close RSI(7)** signal at the start of a 15m window,
  hold the 15m Polymarket market to its official winner.
* Variant B: Wilder RSI(7) on **15m closes** built from Binance perp 5m
  bars (UTC-aligned), enter the next 15m Polymarket market.

| asset | variant | n signals | official win | 95% CI | Binance 15m dir win | match |
|---|---|---:|---:|---|---:|---:|
| BTC | A: 5m RSI at 15m boundary | 2,772 | 53.25% | 51.39–55.10% | 55.09% | 93.2% |
| BTC | B: 15m RSI next 15m | 3,036 | 52.08% | 50.30–53.85% | 53.03% | 93.6% |
| ETH | A: 5m RSI at 15m boundary | 2,648 | 52.30% | 50.40–54.20% | 54.87% | 92.6% |
| ETH | B: 15m RSI next 15m | 3,049 | 53.72% | 51.95–55.49% | 55.07% | 93.6% |
| SOL | A: 5m RSI at 15m boundary | 2,732 | 52.53% | 50.65–54.39% | 54.32% | 92.5% |
| SOL | B: 15m RSI next 15m | 3,093 | 52.54% | 50.78–54.29% | 53.77% | 92.4% |

15m official outcomes retain more of the Binance directional edge than 5m
because a 15m move is large relative to the 60s TWAP endpoint noise
(match 92.4–93.6% vs 87.3–87.6% for 5m). We also sampled 200 variant-A
signals per asset for first-5s trade-tape entry asks (same method as 5m):

| asset | n with 5s print | avg ask | median | p10–p90 | sample win | EV/$1 new [95% CI] |
|---|---:|---:|---:|---|---:|---|
| BTC | 191 | 51.56c | 52.0c | 44.0–58.0c | 58.64% | +10.07% [-2.85, +23.35] |
| ETH | 164 | 52.64c | 53.2c | 46.0–59.0c | 51.83% | -2.43% [-17.06, +12.03] |
| SOL | 99 | 50.68c | 52.0c | 43.0–58.8c | 55.56% | +8.79% [-11.31, +27.75] |
| pooled | 454 | 51.76c | 52.0c | 44.0–59.0c | 55.51% | +5.28% [-3.85, +13.98] |

This is **preliminary and not a go**: sample sizes with first-5s prints are
small (99–191), all CIs cross zero widely, the first-5s selection is
biased toward more active markets, and 15m markets are thin/lower capacity.
The 15m description wording changed on Dec 5, 2026 (to explicit 60s-TWAP
at both ends); pre/post Dec-5 official win estimates are noisy (e.g. ETH
~52.8% pre vs ~50.4–52.7% after, n≈546–674 post). 15m is the one adjacent
area that merits a dedicated multi-week capture / L2-depth and execution
replay before dismissing; the 5m bot claim as stated is a NO-GO.
