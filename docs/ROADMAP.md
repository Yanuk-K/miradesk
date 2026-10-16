# MiraDesk roadmap

Prioritised from two surveys of similar projects (both October 2026). The first covered open-source trading terminals, LLM chart generation, performance analytics and research-to-strategy agents; everything it proposed has shipped or been dropped. The second (2026-10-15) ran four tracks in parallel: prediction-market tooling and forecasting research; trading terminals and Hyperliquid analytics; AI trading agents and finance MCP servers; backtesting, execution and risk. It only looked for things MiraDesk doesn't already have. **License rule:** MIT/Apache/BSD code can be ported; GPL/AGPL/unlicensed/unstated repos are ideas only. ✔ marks a data source checked against the live API on 2026-10-15.

## Next, in priority order

| # | What | Why it helps a Miramarket trader | Effort | Sources |
|---|---|---|---|---|
| 1 | **Overfitting scorecard and honest baselines** on every backtest and sweep: deflated Sharpe (trials = values swept), probability of backtest overfitting (CSCV), minimum backtest length; a stationary block bootstrap of trade PnL (max-drawdown distribution, P(loss), risk of ruin); a random-entry p-value; "hold to resolution" and "buy the favourite" baselines; a two-parameter sweep heatmap ranked by its neighbourhood (plateaus), not its peak | Turns today's "beware overfitting" note into numbers, and shows whether a rule beats the free favourite–longshot bias | S–M | Bailey & López de Prado (SSRN 2460551, 2326253); skfolio CombinatorialPurgedCV (BSD-3); quantstats Monte Carlo (Apache-2.0); Bürgi, Deng & Whelan on Kalshi; vectorbt (ideas only) |
| 2 | **Cohort backtests.** Compile one spec template against 50–500 closed markets of the same kind (BTC above X daily, Fed decisions, weekly ranges) and report the distribution of per-market PnL and the hit rate, with leave-one-event-out folds | A single-market backtest is n=1; for recurring markets this is the only real estimate of an edge | M | evan-kolberg/prediction-market-backtesting (ideas; mixed licenses); jon-becker/prediction-market-analysis (MIT code) |
| 3 | **Backtest data-quality gate and latency.** Flag bars too coarse for the trigger's distance, gaps and flat runs, wide spreads at the trigger (Polymarket's displayed price switches to the last trade above a $0.10 spread) and estimated resolution times. Inject trigger-to-fill latency sampled from replays | Stops a backtest being trusted when its data can't support its trigger | S | Polymarket docs (how prices are calculated); hftbacktest latency models (MIT) |
| 4 | **Options-implied fair value and hedge sizer.** Price crypto and stock threshold markets as digital options from the implied-vol smile (Deribit public API; Cboe delayed option chains). Extend the scanner to Polymarket stock markets ("Will NVDA close above ___"). Size a digital-delta hedge in Hyperliquid perps or Base stocks | Replaces the realized-vol guess (`internal/opps/crypto.go` already says options would settle it), and the hedge legs are executable on Miramarket | M | Deribit API; Cboe delayed quotes (unofficial) |
| 5 | **Hyperliquid positioning.** Daily leaderboard (`stats-data.hyperliquid.xyz`, 39 MB ✔) → `clearinghouseState` for the top accounts (weight 2; the ~2.7k accounts over $1M refresh in about 5 min) → net long/short by cohort, and a liquidation map from real liquidation prices drawn over the candles. A whale tape from the trades feed's `users` field, with a trader drill-down (`portfolio`, `userFillsByTime`, `frontendOpenOrders`) | The perps version of the Flow tab. CoinGlass, Hyperdash and HyperTracker sell this; no open-source equivalent was found | M–L | Hyperliquid API and rate-limit docs |
| 6 | **Market recorder.** Snapshot `metaAndAssetCtxs` (all dexes) every minute and persist the trades the streams already carry. That unlocks open-interest history (OI change vs price quadrant, funding/OI divergence, OI in the scanner and backtests), then CVD, volume profile and a book heatmap | Hyperliquid has no OI or trade history endpoint: history only exists once we record it | S (recorder), M (studies) | lightweight-charts plugin examples (Apache-2.0); nssanta/quant-order-book (MIT); flowsurface (GPL, ideas only) |
| 7 | **A decision journal that settles itself.** When a thesis resolves or a run closes, write a reflection (PnL, closing-line value, Brier, what moved the price). A curator merges it into a playbook of tagged lessons with helpful/harmful counts, retrieved by category, venue and market type, not only for the same event | Lessons are manual today and only reused on the same event | M | TauricResearch/TradingAgents (Apache-2.0); ACE playbooks (Apache-2.0, arXiv 2510.04618) |
| 8 | **Portfolio event exposure, stress and correlated Kelly.** Group positions and drafts by what drives them (the LLM-labelled relations plus Jev's scenario table); joint scenario PnL, CVaR and worst case; "what if P(Fed cut) = 0.9" by entropy pooling; a stress ladder (−20% … +20%) with margin ratio and liquidation order; Kelly over joint outcomes with a drawdown constraint | Quarter-Kelly per thesis over-bets three Fed-linked markets | M | Busseti, Ryu & Boyd (arXiv 1603.06183); skfolio EntropyPooling (BSD-3); Midas RHEAT/VAR (AGPL, ideas only) |
| 9 | **Calibration you can act on.** A realized-frequency table by price bucket × category × time to close × volume from resolved markets (a favourite–longshot prior for the thesis blend and longshot sizing). Shrink the model's blend weight near expiry. After ~50 resolutions, fit Platt scaling and blend weights per category. Consistency checks (forecast the negation and linked markets) as a quality signal that needs no outcome | The market price isn't perfectly calibrated either, and fitted weights beat the fixed defaults | S–M | Bürgi, Deng & Whelan; AIA Forecaster (arXiv 2511.07678); Prophet Arena (arXiv 2510.17638: LLMs absorb news more slowly than markets near resolution); Paleka et al., ICLR 2025 (ideas only) |
| 10 | **Scheduled briefs.** Cron rows in SQLite run the agent headless on the fast model with a budget: a morning brief (watchlist moves, theses near catalysts, runs that need attention, new opportunities, held markets under UMA review), saved as a report. Never posts drafts | Research is waiting when you open the desk | M | ChatGPT Pulse pattern (idea) |
| 11 | **Hindcast eval harness.** Freeze each thesis's evidence bundle; replay resolved theses with another model or prompt and compare Brier/log-loss against the market at entry; admit only questions opened after the model's training cutoff, and warn when asked to forecast the past | Pick models and prompts on evidence, without look-ahead | M | arXiv 2607.14051, 2602.00758, 2510.07920 |

### Later

- **Polymarket's real fee everywhere:** the arbitrage kinds, longshot yields, theses' Kelly sizing and backtests still charge the flat 3.36% observed on the account's fills; Polymarket charges shares × rate × p(1−p) per market (now parsed, used by settlement carry), which is far less near 0 or 1 and more near 0.5 on 5% markets. S.
- **Resolution follow-ups:** a clarification watcher (on-chain `AncillaryDataUpdated` events on the UMA CTF adapter) and an LLM dispute reader that checks a proposal against the rules and the resolution source. S–M.

- **Informed-flow scoring:** a per-wallet test of skill vs luck, an insider screen (fresh wallet, shared funder, size vs volume, close to resolution), wallet clustering by first USDC/pUSD funder from Polygon logs, and net flow from skilled wallets only. Upgrades the Flow tab from "big trade" to "informed trade". M. Gómez-Cram et al. 2026 (3% of accounts drive price discovery); Bitquery's published weights (paid API, so use RPC); ForesightFlow (ideas only).
- **HIP-4 outcome markets as a reference venue** for the `cross_venue` scanner (`outcomeMeta` ✔: 310 outcomes, 33 questions, including BTC binaries, Fed decisions and sports). Miramarket can't trade them. S.
- **Holding-rewards carry:** add Polymarket's 4% APY on eligible long-dated markets (`holding_rewards_enabled` ✔) to the longshot NO yield and the carry scanner; first confirm rewards accrue to the deposit wallet. S.
- **Weather ensemble model** for the daily temperature markets: 31 GFS ensemble members (Open-Meteo, free for non-commercial use) vote for a bucket. M. suislanchez/polymarket-kalshi-weather-bot (MIT).
- **Macro nowcast brackets** for CPI and GDP markets: GDPNow is on FRED (`GDPNOW`); the Cleveland Fed inflation nowcast needs a scrape. S–M.
- **Agent plumbing:** stub out old tool results (context editing), load rarely used tools on demand (`find_tools`), track cached tokens; parallel sub-researchers in deep mode. S–M / M. Anthropic context management and tool search (patterns); langchain-ai/open_deep_research (MIT); gpt-researcher (Apache-2.0).
- **More robustness:** walk-forward on perp and stock sweeps (purge and embargo), regime tagging (Bayesian online changepoint), synthetic probability paths (logit jump-diffusion, arXiv 2510.15205). S–M each.
- **Historical order-book slippage** from the pmxt Polymarket book archive (from 2026-04-13; license not stated), capped at a share of bar volume (Lean's VolumeShareSlippageModel, Apache-2.0). M–L.
- **Desk UX:** pop-out widgets for a second monitor (linked over BroadcastChannel), layout export/import and share links, undo close, maximize. S–M. dockview (MIT); Tyche (Apache-2.0).
- **HLP and vault monitor** (HLP's net exposure as a crowd signal; vaults by APR, TVL and drawdown). S–M, lower value.

### Parked or skipped

- **Limitless venue:** an MIT Go SDK exists and it may be the only venue some accounts can trade, but Miramarket stores LIMITLESS with no interpreter path (`serverSupported.ts`). Revisit when execution ships.
- **Sports lines without the bookmaker margin:** needs paid odds data.
- **Liquidity rewards, market making, queue-position models:** Miramarket strategies send marketable orders, so resting-order rewards and queue position don't apply.
- **Bull/bear debate and investor personas** (majority voting gets most of debate's gain; MiraDesk already samples five times and red-teams), FinGPT-style fine-tuning, static benchmarks, live arenas, **trading MCP servers** (their read tools are covered and their order tools conflict with drafts-only), mean-variance/HRP optimisers (continuous-return assumptions don't fit binary payoffs), Optuna-style search (more search, more overfitting).
- **Already covered by MiraDesk:** cross-venue odds sites (Oddpool, EventArb, …), whale and copy-trade alerts, smart-money screeners, Polyseer-style one-shot research, notebook UIs, the alerts engine (dropped: Miramarket's triggers cover it).

## Shipped

From the second survey (2026-10-15), the first two rows:

| What | Where | Sources |
|---|---|---|
| **HIP-3 builder-dex perps.** The main dex plus every USDC-margined HIP-3 dex Miramarket trades (xyz, para, mkts, io; 340 perps on 2026-10-15) in the screener (dex and category filters, taker fee, margin mode), coin lookup (`NVDA` → `xyz:NVDA`, as Miramarket's resolver does), candles, funding, books, tapes, streaming topics, the treemap, the palette, backtests (each asset's own fee: 0.9 bps in growth mode, 9 bps on xyz:GOLD), pre-flight (open-interest caps, isolated margin, closed underlying, the lot-aware $10 minimum from Miramarket #420) and the owner wallet's positions on every dex. A **Token vs Perp vs Close** board lines each Base stock token up with its 24/7 perp and the equity's last price | `venues/hyperliquid/dex.go`, `markets/basis.go`, `mm_stock_basis` | Hyperliquid info API; prediction_market #419, #420 |
| **Resolution risk and settlement carry.** Each market's UMA state (proposed outcome, expected settlement, bond, disputes, early proposals, stale oracle records) in `polymarket_market`, the Polymarket tables and the Account positions. Pre-flight fails a BUY on a disputed market or against a proposed outcome and flags carry trades. Scanner kind `settlement_carry`, priced with Polymarket's own fee schedule (shares × rate × p(1−p)) plus Miramarket's 10 bps. Backtests, replays and leg metrics settle at the market's real close time | `venues/polymarket/resolution.go`, `opps/carry.go`, `preflight` | Gamma `uma_resolution_status`, data API `/v2/resolutions` |

From the first survey, all built on 2026-10-15 except #5:

| # | What | Where | Sources |
|---|---|---|---|
| 1–2 | Thesis pipeline with blind forecasts blended with the market in code, quarter Kelly, red-team invalidations → exits, Brier scoring | `internal/thesis`, `thesis_forecast`, Theses tab | OctagonAI/kalshi-trading-bot-cli (MIT), TradingAgents (Apache-2.0), Metaculus/forecasting-tools (MIT), AIA Forecaster, Halawi et al., Schoenegger et al. |
| 3 | Opportunity scanner: sum-to-one, ladders, linked markets across events, Polymarket↔Kalshi, crypto vs vol model, longshots, funding, news lag | `internal/opps`, `internal/links`, `internal/venues/kalshi` | gnosis prediction-market-agent (ideas), Saguillo et al. |
| 4 | Replay vs live, execution calibration (backtests charge the fees and slippage measured on live fills) | `internal/replay`, `runs.Calibration` | Lean report generator (Apache-2.0), pyfolio-reloaded (Apache-2.0) |
| 5 | Alerts engine — dropped: Miramarket's own triggers cover it | | |
| 6 | Polymarket flow: whale feed, holders, tape, leaderboard, trader drill-down | `internal/flow`, Flow tab | humanplane/terminal (MIT), polymarket-whales (MIT) |
| 7 | Pre-flight X-ray of drafts against today's books | `internal/preflight`, `strategy_preflight` | Ghostfolio X-ray, OpenAlgo (ideas) |
| 8 | ⌘K command palette | `ui/static/palette.js` | Ayyitskevin/Tyche (Apache-2.0) |
| 9 | Event calendar | `internal/calendar` | Tyche `EVT` |
| 10 | Chart follow-ups: `data_query`, `update_chart`, chart focus, MCP Apps `render_chart` | `internal/agent`, `internal/mcp` | microsoft/flint-chart (MIT), modelcontextprotocol/ext-apps (Apache-2.0) |
| 11 | Lightweight Charts 5.2.1 for live candles and probability lines | `ui/static/vendor` | tradingview/lightweight-charts (Apache-2.0) |
| 12 | Treemaps (Market Map tab) | `internal/widgets/maps.go` | Tyche `HEAT` |
| 13 | Streaming over SSE (Hyperliquid and Polymarket WebSockets) | `internal/stream` | humanplane/terminal (MIT) |
| 14 | Run metrics phase 2: MAE/MFE, closing-line value, Brier and reliability, real perp funding, liquidation distance, Sharpe/Sortino gated at 30 days | `runs.Stats`, `runs.Quality` | quantstats, Lean TradeStatistics (Apache-2.0), jon-becker/prediction-market-analysis (MIT) |
| 15 | Freshness badges | `httpx.AsOf`, `board.js` | Midas (ideas) |

Also shipped: agent charts (`internal/viz`; Flint/LIDA design), run analysis and the track record (`internal/runs`), blind-forecast hygiene in `polymarket_judge`, and the **account view across both wallets** (`internal/account`; Polymarket fills land in the CLOB V2 deposit wallet, stocks and perps in the owner wallet).

Fixes along the way: closed Polymarket markets are found by id, slug, token and condition, including in the backtest loader and the agent's market lookups (Gamma omits them unless `closed=true`); empty backtest charts show a message; saved dashboards pick up new app tabs and new widgets inside existing tabs; the backtester funds a BUY below another BUY by selling its share of that position, as the runtime's `__autosell` does, and the capital estimate follows; Polymarket price history is fetched in 14-day chunks because the CLOB rejects longer ranges (this had broken 30-day Polymarket backtests).

## Asks for Miramarket

- Record each condition fire as `{nodeKey, firedAt, observedValue}`. With it we can measure slippage against the trigger, latency, and "already true when armed" directly instead of inferring them.
- Record funding paid per perp run. MiraDesk now reads the owner wallet's funding payments, but can't split them when two runs hold the same coin.
- Settlements carry no fill price or shares. MiraDesk derives the exit price as (proceeds + fee) / shares held.
- Say when LIMITLESS gets an execution path (it is stored but not interpreted today).

## Verified

- Polymarket moved to CLOB V2 with pUSD, and Miramarket trades through the CLOB client with a deposit (proxy) wallet. `miramarket-cli portfolio` reports it as `walletAddress` and the owner wallet as `stockWalletAddress`, but reads Polymarket positions from the deposit wallet only. MiraDesk's Account view and `action=portfolio` read both.
- Polymarket price history: explicit `startTs`/`endTs` ranges are capped at about 15 days (MiraDesk chunks them), but 1-minute fidelity is still served for windows at least 90 days old (checked 2026-10-15), so replays and leg metrics of older runs keep minute data. One survey read the docs as limiting fine fidelity to the last 30 days; that limit applies to `interval` queries, not explicit ranges.
- Miramarket supports HIP-3 builder-dex perps with ids like `hl:xyz:NVDA` (prediction_market #419/#420, 2026-10-13), and so does MiraDesk now. The installed miramarket-cli was built on 2026-10-12, before #419, and rejects those ids; MiraDesk keeps such drafts for backtests and pre-flight, but posting them needs a rebuilt CLI.
- Polymarket's taker fee is shares × rate × p(1−p) (rate 4–5% on the markets checked, `feeSchedule` on Gamma), plus Miramarket's 10 bps builder fee. The account's observed 3.36% per side came from fills near p = 0.2 and is far too high near 0 or 1.
- UMA prices on `/v2/resolutions`: 1e18 is the first outcome, 0 the second, 0.5e18 a 50-50 split; 69 marks an unset field. Gamma's `umaResolutionStatuses` repeats states, so disputes are counted as changes into "disputed". On 2026-10-15 about 2,100 open markets had a proposed outcome; none of the 40 most liquid offered the proposed side below 0.99 (carry is swept quickly).
