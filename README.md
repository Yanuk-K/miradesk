# MiraDesk

**A research desk for Miramarket traders.** MiraDesk is a single Go binary for researching **Polymarket**, **Hyperliquid perps** (including the HIP-3 stock, index and commodity perps) and **tokenized stocks on Base**. It finds trades, forecasts them, and turns ideas into **Miramarket strategies** that you can backtest, check against today's order books and post to your account as drafts (or, with the dock's **Live** switch on, as running strategies).

You can use it in three ways:

- **In the browser.** MiraDesk is a live trading-desk UI with 15 dashboard tabs, 60 widgets and an AI agent docked beside them.
- **From an MCP client.** Its 50 tools work in Claude Code, Claude Desktop, Cursor and any other MCP client.
- **From the terminal**, with `miradesk ask "…"`.

It is pure Go, with no Python, no cgo and no frontend build step. The HTTP layer pools connections, coalesces duplicate requests, caches with a TTL and paces each host, so most widgets load in under a second.

> [!IMPORTANT]
> By default MiraDesk never starts a live strategy. It only posts **drafts**, and only when you ask; you review and start them in the Miramarket app. The agent dock has a **Live** switch (off on every page load) that makes pushes start real-money runs instead. See [Safety boundary](#miramarket-account--safety-boundary).

## Contents

- [Highlights](#highlights)
- [Quick start](#quick-start)
- [The desk](#the-desk)
- [The agent](#the-agent)
- [MCP server](#mcp-server)
- [Feature guide](#feature-guide)
- [Miramarket account & safety boundary](#miramarket-account--safety-boundary)
- [Configuration](#configuration)
- [Agent protocol & API](#agent-protocol--api)
- [Development](#development)
- [Notes & limitations](#notes--limitations)

## Highlights

| | |
|---|---|
| **Live desk** | Dashboards of linked widgets on a 40-column grid. Hyperliquid and Polymarket data streams in over WebSockets. A ⌘K command palette takes you to any symbol, and every widget shows how fresh its data is. |
| **AI agent** | Streams answers, tables, charts and sources. It can draw charts from the data it gathered, query that data with SQL, read the widgets on your screen and pin results to the board. |
| **Opportunity scanner** | Eleven scanners covering sum-to-one, ladder and linked-market arbitrage, settlement carry, Polymarket vs Kalshi, crypto markets vs a volatility model, longshots, funding extremes, stock-vs-perp carry, news lag and whale flow. Arbitrage hits are re-priced from live order books. |
| **Theses** | Blind forecasts from several models, which never see the market price, blended with the market in code. Edge after fees, quarter-Kelly sizing, a red team, and invalidations that compile into strategy exits. Brier-scored once the market resolves. |
| **Strategies** | A compact spec compiles to a validated Miramarket graph. The backtester follows Miramarket's execution semantics. A pre-flight X-ray walks today's order books before you post. |
| **Run analysis** | Your track record on Miramarket, per-leg PnL rebuilt from real fills, replay vs live diffs, and slippage and fees measured from your own fills, which backtests then charge by default. |
| **Account** | Your holdings across both Miramarket wallets (the CLOB V2 deposit wallet and the owner wallet), including Hyperliquid positions on every HIP-3 dex. |
| **Research** | News, social media, web search, FRED macro data, SEC filings and financials, LLM and Jev sentiment, and Jev fair-value checks with the market price withheld. |

```mermaid
flowchart LR
  UI["MiraDesk web UI<br/>dashboards + agent dock"] --> SRV
  MCPC["MCP clients<br/>Claude, Cursor, …"] --> SRV
  TERM["Terminal<br/>miradesk ask"] --> AG
  subgraph SRV["miradesk serve"]
    AG["Agent loop<br/>(OpenAI-compatible LLM)"]
    WG["60 widgets + live streams"]
    BG["Background jobs<br/>scanner, watchlist, thesis monitor"]
  end
  AG --> TOOLS["Tools"]
  WG --> TOOLS
  BG --> TOOLS
  TOOLS --> MK["Markets<br/>Polymarket, Hyperliquid + HIP-3,<br/>Base stocks, Kalshi"]
  TOOLS --> RS["Research<br/>news, social, web, FRED, SEC, Jev"]
  TOOLS --> ST["Strategy<br/>compiler, backtester, pre-flight"]
  ST --> CLI["miramarket-cli<br/>(drafts; live via dock switch)"]
  SRV --- DB[("SQLite")]
```

## Quick start

**Requirements:** Go 1.24 or newer. For account features (login, posting drafts, run analysis, holdings) you also need Node.js and the official Miramarket CLI. For the agent you need an API key for an OpenAI-compatible LLM; [OpenCode Go](https://opencode.ai) is the default.

```bash
git clone https://github.com/Yanuk-K/miradesk.git && cd miradesk
cp .env.example .env              # set LLM_API_KEY; everything else is optional
npm install -g @miramarket/cli    # optional: account features
make build                        # -> bin/miradesk
./bin/miradesk serve              # open http://localhost:7070
```

Then connect your Miramarket account, either with `./bin/miradesk miramarket login` or by asking the agent to "connect my Miramarket account".

- Without `LLM_API_KEY`, the widgets and the MCP data tools still work. Only the agent needs the key.
- The server listens on loopback (`127.0.0.1:7070`) by default. Set `MMR_API_KEYS` before you expose it, because the agent spends your LLM key and can post strategies (live ones too, when a request sets `live`).
- SEC tools need `SEC_USER_AGENT` set to your name and email, as the SEC requires. Until it is set, they explain how.

### Command line

```bash
miradesk serve                            # web UI, agent, widgets and MCP over HTTP (the default)
miradesk ask [-v] [-model m] [-deep] "…"  # run the agent in the terminal
miradesk mcp                              # MCP server on stdio
miradesk miramarket <args…>               # any miramarket-cli command, e.g. login, account status
miradesk scan                             # score the sentiment watchlist once
miradesk relations measure --market <id> --token … --venue hyperliquid --symbol BTC [--bucket auto|5m|15m|30m|1h|4h|1d] [--days N] [--as-of RFC3339]
miradesk relations candidates [--min-volume-24h 20000] [--min-changes 20] [--window-days 30]
miradesk relations list                   # saved lead/lag metrics from data/relations.json
miradesk xvenue scan --market <id>        # check the Kalshi relations as arithmetic bounds
                                          # (--fees live|flat:0.02, --hold, --label-budget 0 for cached labels)
miradesk edge carry snapshot --symbols NVDA,GOOGL,MU --notional 500
miradesk edge carry report --hold-days 30 # measured-cost net-carry report from data/carry_ledger_v2.db
miradesk edge carry scan --live           # deterministic eligible-pair scan (no LLM, no live orders)
miradesk edge carry backtest --proxy      # historical carry backtest + stability + cost stress
miradesk edge carry post --dry-run        # gate check; --dry-run off paper-posts via the demo path
miradesk tools                            # list the agent's tools
```

```bash
./bin/miradesk ask "What's driving HYPE funding this week and how crowded is the long side?"
./bin/miradesk ask -v "Build a strategy: long ETH 3x if Polymarket odds of an ETH ETF staking approval pass 70%, stop at -8%, take half at +10%"
```

### Docker

```bash
make docker
docker run --rm -p 127.0.0.1:7070:7070 -v miradesk-data:/data \
  --env-file .env -e MMR_ADDR=:7070 -e MMR_DATA_DIR=/data miradesk
```

The image is distroless and does not include `miramarket-cli`. Market data, research, the agent, backtests and the built-in strategy validator all work in it, but account features need the native binary.

## The desk

`miradesk serve` serves the desk at `/`. It is embedded in the binary, so there is no build step and no Node needed for the UI. It opens on the **Miramarket Research** dashboard:

| Tab | What's on it |
|---|---|
| **Overview** | Top Polymarket markets, Hyperliquid perps screener, news, sentiment watchlist, crypto Fear & Greed |
| **Polymarket** | Search, probability chart, order book, Polymarket vs Kalshi, comments |
| **Hyperliquid** | Candles with SMAs and volume, funding history, a perps screener covering the main dex and the HIP-3 dexes |
| **Tokenized Stocks** | Base tokens vs Chainlink oracle, token vs HIP-3 perp vs listed close, price charts, SEC filings and financials, social feed |
| **Macro** | Key FRED indicators (rates, inflation, jobs, growth, liquidity) and a chart of any FRED series |
| **Sentiment & News** | Sentiment watchlist and history, news and social feeds |
| **Live** | Streaming candles, order books and tapes for one perp and one Polymarket market |
| **Market Map** | Treemaps of Polymarket events by volume and move, and of Hyperliquid perps by open interest. Click a tile to load it. |
| **Calendar** | FOMC, US macro releases, earnings for tokenized stocks, large resolutions, your thesis dates |
| **Flow** | Polymarket whale trades, leaderboard, trader drill-down, top holders, tape |
| **Opportunities** | Scanner status, a ranked inbox of opportunities, and a detail view with legs, depth and a basket spec |
| **Theses** | Forecast record, thesis pipeline, thesis cards, forecast samples vs market, calibration |
| **Strategies** | Drafts, strategy detail (flow, warnings, JSON), pre-flight X-ray, backtests and equity curves, research reports |
| **Runs** | Track record, every run on your account, run analysis, fills on price, cumulative PnL, trading quality, replay vs live, execution calibration |
| **Account** | Cash, positions, activity and settled positions across both wallets |

You can add tabs and dashboards, drag and resize widgets, and change each widget's parameters. Layouts are saved in SQLite, so they survive restarts and work in any browser. When a new version adds a tab or a widget, it is added once to your saved dashboards, and stays deleted if you remove it.

- **Linked widgets.** Clicking a market, coin, stock, indicator, strategy or run updates every widget in the same group. For example, a stock row updates its chart, filings and financials. Market questions and strategy names also send a ready-made prompt to the agent.
- **Widget library (＋ Widget).** Lists all 60 widgets, searchable and filterable by area.
- **Freshness badges.** Each widget header shows its data source and how old the data is, measured from when the upstream data was fetched, cache included. The badge turns amber when a widget falls behind its refresh cadence and red when a refresh fails; the last good data stays on screen. Streaming widgets show "live".
- **Ticker.** Hyperliquid movers and the top Polymarket markets, refreshed every minute.

### Command palette (⌘K / Ctrl K)

Type a symbol and a function to point every linked widget at that symbol and open the right tab:

| Example | Opens |
|---|---|
| `HL:BTC GP` | Candles, SMAs and funding |
| `HL:ETH BOOK` | Live order book and tape |
| `HL:NVDA GP` | Finds the HIP-3 perp `xyz:NVDA` |
| `PM:fed cut KAL` | Searches Polymarket, then opens the Kalshi comparison |
| `TSLA FIN` | Reported financials |
| `RUN <name> REPLAY` | Replay vs live for a run |
| `STRAT <name> XRAY` | Pre-flight X-ray for a draft |

The functions are `GP BOOK TAPE FUND MAP HOLD FLOW KAL LIVE FIN SEC DES XRAY RUN REPLAY LEGS`. Typing a tab or widget name jumps there or adds the widget, and `? your question` asks the agent.

If `MMR_API_KEYS` is set, the desk asks for a key once and keeps it in the browser.

## The agent

The agent sits in a dock beside the dashboards. It streams Markdown and shows each tool step as it runs. It puts tables and charts inline, and you can **Pin** them to the board or download them as **CSV**. It also cites sources and suggests follow-up questions. Other dock features:

- A model picker, a **deep research** toggle, a **Live** posting switch and a Stop button. Live is off on every page load; while it is on the composer turns red and `miramarket_push` starts real-money runs instead of importing drafts.
- **Attach** sends a widget's live data along with your question. The agent can also read any widget on the open tab on its own.
- Every table or chart a tool returns becomes a dataset (`d1`, `d2`, …) for the rest of the chat. The agent charts datasets by id rather than copying numbers, joins and resamples them with SQL, and edits charts in place.
- **Chart focus.** If you zoom or box-select a chart in the chat, that range or those points are attached to your next message, so a question like "why did it drop here?" works.
- Generated dashboards come with an **Open as dashboard** button.

The agent has 52 tools. The 46 that don't need the browser are also served over MCP.

<details>
<summary><b>All agent tools</b></summary>

| Area | Tools |
|---|---|
| Polymarket | `polymarket_search`, `polymarket_top`, `polymarket_market` (rules, book depth, large trades, holders, fee schedule, UMA resolution state), `polymarket_history`, `polymarket_comments`, `polymarket_flow` |
| Hyperliquid | `hyperliquid_perps` (main dex plus the HIP-3 dexes xyz, para, mkts and io), `hyperliquid_chart` (candles, SMA, RSI, ATR, realized vol), `hyperliquid_funding` (history and predicted funding vs Binance and Bybit), `hyperliquid_orderbook` |
| Stocks | `stocks_overview` (Base token vs oracle vs HIP-3 perp vs listed equity, and whether the US session is open), `stock_chart` |
| Cross-venue | `compare_assets` (aligned series, return correlations, lead/lag), `kalshi` (Kalshi prices as a second opinion), `xvenue` (turn the labelled relations into checkable bounds; reports `bound_violation`, fees and net edge after fees, never a locked trade) |
| Measurement | `relations` (does a Polymarket probability lead an instrument? `candidates` ranks markets by 24h/lifetime volume and observed movement — distinct prices, bucket-return stdev, largest bucket move — with no age filter; `measure` uses auto buckets from 5m to 1d, the market's own creation window capped at 180 days, bounded lag, hit rate, shifted-null z, scan-wide permutation p_scan/significance, sample size, activity context, an explicit `as_of` cutoff (a window ending after it is rejected), and live fee/cost-of-expression for both legs; hyperliquid only — base_stocks has history but no live execution fee schedule) |
| Macro & filings | `fred_series`, `fred_search`, `sec_filings`, `sec_financials`, `sec_search` |
| Research | `news_search`, `social_search`, `web_search`, `read_url`, `crypto_fear_greed`, `sentiment_analysis`, `sentiment_history`, `watchlist` |
| Jev | `polymarket_judge` (P(YES) with the price withheld, then edge and a trade or pass decision in code), `market_drivers` (related markets, scenario table, hedge leg) |
| Forecasting | `thesis_forecast`, `thesis`, `opportunities`, `calendar` |
| Strategies | `strategy_create`, `strategy_backtest`, `strategy_sweep`, `strategy_get`, `strategy_preflight`, `strategy_runs` |
| Miramarket | `miramarket_account` (status, connect, list, show, pull, portfolio), `miramarket_generate` (Miramarket's own text-to-strategy pipeline), `miramarket_push` (drafts; live runs only with the dock's Live switch), `strategy_edit` (change a running strategy in place; a waiting stop or take-profit moves with its armed trigger), `miramarket_close` (cancel a run, or exit a completed strategy, closing what it holds). Edits and closes of a live run need the Live switch too |
| Reports | `report_save`, `report_get` |
| Charts & data (desk only) | `chart`, `data_query`, `update_chart` |
| Dashboard (desk only) | `dashboard_widget_read`, `dashboard_add_widget`, `create_dashboard_app` |

</details>

## MCP server

The agent's tools are exposed over the Model Context Protocol in two ways:

- **Streamable HTTP** at `POST http://127.0.0.1:7070/mcp`, served by `miradesk serve`. It is stateless and replies with JSON. To guard against DNS rebinding, it refuses browser origins other than loopback and `MMR_CORS_ORIGINS`.
- **stdio** with `miradesk mcp`. It finds `.env` and `data/` in the project folder (`bin/..`), so it works from any working directory. Set `MMR_ENV_FILE` to point it elsewhere.

There are 50 tools: the 48 data, research, strategy and account tools, plus **`ask_miramarket_agent`**, which hands a whole question to the agent (this one needs `LLM_API_KEY`), and **`render_chart`**, which returns a chart that MCP Apps hosts render inline through a `ui://miradesk/chart.html` view. The safety boundary applies to MCP too: over MCP `miramarket_push` always creates drafts, and `strategy_edit` and `miramarket_close` leave live runs alone, because the Live switch exists only in the MiraDesk dock.

```bash
# Claude Code
claude mcp add --transport http miramarket http://127.0.0.1:7070/mcp    # while `miradesk serve` runs
claude mcp add miramarket -- /path/to/miradesk/bin/miradesk mcp        # or over stdio, no server needed
```

```jsonc
// Claude Desktop (claude_desktop_config.json), Cursor (.cursor/mcp.json) and most other clients
{ "mcpServers": { "miramarket": { "command": "/path/to/miradesk/bin/miradesk", "args": ["mcp"] } } }

// HTTP clients (FinceptTerminal, LibreChat, …): URL http://127.0.0.1:7070/mcp, transport "streamable-http".
// With MMR_API_KEYS set, add the header  "Authorization": "Bearer <key>"
```

## Feature guide

### Markets, research and sentiment

- **Polymarket.** Search, top markets by category, full market detail (rules, order-book depth, large trades, top holders, the taker fee schedule) and the UMA resolution state: proposed outcome, expected settlement and disputes.
- **Hyperliquid.** A screener for funding, open interest, movers and taker fees across the main dex and the HIP-3 builder dexes Miramarket trades (stocks, indices, commodities, FX, rates and pre-IPO, with ids like `hl:xyz:NVDA`). Also candles with technicals, funding history and order books.
- **Tokenized stocks.** Each stock across venues: the Base token, its Chainlink oracle, the 24/7 HIP-3 perp and the listed equity's last price, with the gaps between them.
- **Sentiment.** `sentiment_analysis` gathers news, social posts and optionally Polymarket comments, and scores each item toward a subject. It uses Jev, falling back to the LLM and then a lexicon. Scores are weighted by relevance and engagement and split by source, and each run is saved. A background scanner builds history for your watchlist.
- **Jev fair value.** `polymarket_judge` estimates P(YES) with the market price withheld, and redacts odds quoted in the evidence too ("traders give it 62%"). Code then computes the edge against the live ask and makes a trade or pass decision, with take-profit and stop levels. `market_drivers` maps related markets, rates how much each one moves the target, and suggests a hedge leg and a thesis-break exit.
- **Free sources by default.** Google News, CoinDesk, Cointelegraph, Decrypt, The Block, GDELT, Reddit, Bluesky, Hacker News, StockTwits, FRED and SEC EDGAR all work without keys. Finnhub, CryptoPanic, X and paid web search are optional.

### Charts and live data

- **Agent charts.** These are compiled on the server from a small spec into Plotly. Types: line, step, area, bar, stacked bar, scatter with a trendline, histogram, box, candlestick with volume, heatmap, treemap, correlation matrix, pie and waterfall. Series from different venues can share a chart, for example a perp price against a Polymarket probability on a second axis.
- **Streaming.** `/v1/stream` is a Server-Sent Events (SSE) endpoint. It fans out one Hyperliquid WebSocket, and one WebSocket per Polymarket token, to every subscriber. It carries mid prices, order books, trades and candles. Upstream sockets open with the first subscriber and close a minute after the last one leaves.
- **Candle and probability widgets.** These use TradingView Lightweight Charts™ and keep the last bar current from the stream.

### Opportunity scanner

The scanner runs in the background, every 15 minutes by default, and fills the **Opportunities** inbox. The three **arbitrage** kinds are re-priced from the live order books after your actual fee rate. They come with a ready-made basket strategy, the number of baskets the top of the book can fill, and the smallest principal that meets every leg's minimum. The other kinds are **leads**: link one to a thesis with `thesis_forecast opportunity_id=…`.

<details>
<summary><b>Scanner kinds</b></summary>

| Kind | Type | What it looks for |
|---|---|---|
| `sum_to_one` | Arbitrage | Mutually exclusive outcomes whose YES asks sum below $1 (buy every YES; only when the outcomes are exhaustive), or whose YES bids sum above $1 (buy every NO). |
| `ladder` | Arbitrage | Nested markets priced out of order, such as "by Oct 31" above "by Dec 31", or a higher strike above a lower one. YES on the wider rung plus NO on the narrower one pays at least $1. |
| `logical` | Arbitrage | Markets in *different* events that constrain each other ("Trump wins" implies "a Republican wins"). Pairs come from a word index and an LLM labels them; only labels with at least 80% confidence count. |
| `settlement_carry` | Lead | An outcome has been proposed to UMA and still trades under 0.99 while the dispute window runs out. The risk is a dispute. |
| `cross_venue` | Lead | Polymarket vs Kalshi on the same question, flagged when the gap is at least 3 points after fees. Kalshi can't be traded from Miramarket. |
| `crypto_threshold` | Lead | Polymarket crypto price markets vs a lognormal model built from the Hyperliquid mark price and 30-day realized volatility. An edge that disappears when volatility moves ±25% is flagged as fragile. |
| `longshot` | Lead | YES at 12% or less, within 60 days and not rising. It shows what NO returns after fees if nothing changes. |
| `funding` | Lead | Perps with over $10M of open interest and funding at least 2.5σ from its 30-day mean and above 20% APR. |
| `basis` | Lead | A Base stock token and the same ticker's HIP-3 perp, long token / short perp, when positive funding clears a 29 bps round trip inside 30 days. A token-vs-perp gap over 100 bps is flagged as an entry wait. |
| `news_lag` | Lead | A burst of news on a liquid market whose price hasn't moved. |
| `catalyst` | Lead | A liquid market that resolves within 72 hours after a scheduled, important event (FOMC, a FRED release, earnings) while YES hasn't moved more than 2 points in a week. One row per market, against its nearest event; the event's "Moves" line can name the question but never filters it. |
| `flow` | Lead | Unusual whale trades from the Flow scanner. |

</details>

### Cross-venue bound checker

`xvenue scan` takes the relations the `kalshi` comparison already labels and checks the arithmetic they impose: `same` pairs must agree inside a tolerance, `a_implies_b`/`b_implies_a` must be ordered, `opposite` pairs must sum to 1, and a set of `exclusive` legs must sum to at most 1. Each violated row is a `bound_violation`: it shows both (or all) quotes, the mid violation in cents, the executable basket, each venue's taker fee at the quoted price with `takerOnly` and the reported maker rebate, the fee total, the cheapest venue, and the net edge after fees. A row that does not clear its fees stays visible as `not_tradeable` with the shortfall. Relations come from the same cached LLM labels as the `kalshi` tool, and the report counts cached versus fresh labels. Kalshi is read-only from Miramarket, and a bound is only as good as the rulebook reading, so these are checks rather than locked trades.

### Tokenized-stock ↔ HIP-3 perp carry desk

`miradesk edge carry` runs the delta-neutral carry desk for Base tokenized stocks (NVDAc, GOOGLc, MUc …) against the same ticker's Hyperliquid HIP-3 perp (e.g. `xyz:NVDA`), long the Base token and short the perp at 1x. It never submits live orders.

- **Token-side round trip, measured.** `snapshot` reads the live Aerodrome Slipstream CL pool on Base over JSON-RPC (`BASE_RPC_URL`), checks `slot0`/`liquidity`/`fee`/decimals, and runs Aerodrome's Metaquoter `quoteExactInputSingleV3` for a configured notional (default $500): buy token with USDC, then sell the exact tokens back to USDC at the same pinned block. It records the pool, pool type, dynamic fee, quoted amounts, entry/exit prices, price impact bps, round-trip bps, measured token depth (largest notional whose round trip stays within `--depth-cap-bps`), block and source. Missing quotes stay `NULL` with the error string; no 10 bps/side assumption or interpolation is used. Classic stable/volatile pools without Slipstream `slot0` are refused rather than approximated. The default output is `data/carry_ledger_v2.db`, which has all v1 `carry_snapshots` columns plus the measured token fields; opening an existing v1 file migrates additively without touching its rows, so the mira-lab `carry_ledger.db` remains untouched. The existing hourly Python timer still writes v1; repoint it to `miradesk edge carry snapshot` (or run both) to collect measured history.
- **Report.** `report` prints per-name basis, funding now/7d/30d mean, measured token round-trip, measured token depth and perp top-10 depth/capacity, and the net-carry columns for a holding period: `netFund` (trailing-30d mean funding APR minus annualised measured round-trip cost; basis unchanged) and `netConv` (the same with a positive token premium converging to zero). If the measured token quote is missing the net columns stay blank.
- **Rules.** Entry: trailing 7d **and** 30d mean funding APR ≥ `--entry-funding-apr` (default 5%) and |token vs perp basis| ≤ `--entry-basis-max-bps` (default 100). Exit: either trailing mean funding APR < `--exit-funding-apr` (default 0 = funding flip), |basis| > `--exit-basis-blowout-bps` (default 300), or holding ≥ `--max-holding-days` (default 30). All thresholds are flags shared by `scan`, `post` and `backtest`.
- **Scanner, compiler, paper posting.** `scan` is deterministic: it reads live snapshots (or the latest ledger rows), applies the exact rules plus token/perp depth ≥ the target notional, and returns eligible and rejected pairs with reasons, break-even days, expected net over the hold and capacity in JSON/CSV. The compiler builds a 2-leg `hedged_pair` demo graph (`BUY_MARKET_OUTCOME` on `BASE_STOCKS` LONG + `HYPERLIQUID` SHORT `hl:xyz:*` at 1x, 50/50 allocation, protective take-profit and max-hold time exit, `is_demo: true`) and verifies validation, shape and demo status; funding-flip and basis-blowout exits stay desk-side rules because Miramarket conditions cannot express a cross-venue funding/basis signal. `post` only calls `PostGated(..., demo=true, start=true)` after the desk's exposure, pre-flight and shape gates (and the lab STATE switches), and `--dry-run` stops after the gates; tests prove a refused or single-leg mutation never reaches the fake venue.
- **Backtest.** `backtest` loads daily token-pool OHLCV from GeckoTerminal, daily perp candles and hourly funding from Hyperliquid, and SPY/^GSPC daily bars from Yahoo, measures each name's live token cost (or takes `--token-costs`), and simulates per name and as an equal-weight basket on fixed per-leg notional (return/drawdown on cash capital at 1x is halved; Sharpe/vol/correlation unchanged). Signals use the prior completed daily close and hourly funding up to the daily open; entries/exits fill at the daily open; an open position is closed at the final completed close. It reports net CAGR/APR, annualised vol, Sharpe, max drawdown, worst month, hit rate, average holding days, annualised turnover, capacity, SPY/SPX correlations, two-halves stability with per-name rank Spearman, monthly returns, trades and cost stress scenarios (measured, 2× measured, legacy 20 bps round trip), with `--proxy` running a separately labelled underlying-equity proxy over the longer perp/funding history. It states the exact data window and what is missing.

### Theses: from research to a strategy

`thesis_forecast` turns a Polymarket market into a tracked thesis in five steps:

1. **Frame:** resolution criteria and source, edge cases, the status quo, a reference class and a base rate.
2. **Evidence:** news and web results. Prediction-market sites are dropped and quoted odds are redacted.
3. **Blind forecasts:** each model forecasts from an outside view and from an inside view, and Jev joins when configured. No model sees the market price. The median becomes `p_blind`.
4. **Pricing, in code:** the forecast is blended with the market price, weighting the market more when it is liquid. From that come the edge per side after your real fee rate, the return to resolution, and quarter-Kelly sizing on your Miramarket cash, capped by liquidity.
5. **Red team:** risks, kill criteria, catalysts and invalidations. Price and date invalidations name real markets, so they compile into strategy exits.

Each thesis comes with a suggested strategy spec. `strategy_create … thesis_id=…` links the two and checks that every invalidation has a matching exit. A background monitor scores theses when their markets resolve. It records Brier scores for the blind, market and blended forecasts, and notes invalidations and catalysts as they happen. `thesis action=calibration` shows whether the forecaster beats the market. The method follows the forecasting literature (Halawi et al. 2024; Schoenegger et al. 2024; AIA Forecaster 2025); sources are in [`docs/ROADMAP.md`](docs/ROADMAP.md).

### Strategies

`strategy_create` compiles a compact **spec** into a Miramarket `ConditionalActionStrategy` and resolves every market id for real: Gamma numeric ids, CLOB token ids, `hl:COIN` and B20 addresses. The result is then:

- validated by **`miramarket-cli validate`**, with a built-in port of the validator as a fallback;
- linted for runtime pitfalls that the CLI accepts;
- described in plain English;
- checked by Jev against what you asked for;
- saved locally as a draft.

```jsonc
{
  "name": "ETH long on staking ETF odds",
  "principal_usd": 200,
  "entry_conditions": [   // sequential gates; any venue (cross-venue triggers)
    {"venue": "polymarket", "market": "<gamma id | slug | url | description>", "outcome": "Yes",
     "signal": "probability", "op": "above", "threshold": 0.7}
  ],
  "legs": [{
    "venue": "hyperliquid", "market": "ETH", "outcome": "LONG", "leverage": 3,
    "entry_tiers": [{"op": "below", "threshold": 2900, "pct": 50}, {"op": "below", "threshold": 2700, "pct": 50}], // optional ladder
    "take_profits": [{"threshold": 3300, "close_pct": 50}, {"threshold": 3600}],
    "stop_loss": {"threshold": 2500},
    "exit_when": [{"venue": "polymarket", "market": "…", "outcome": "Yes", "signal": "probability", "op": "below", "threshold": 0.4}]
  }]
  // or "branches": [{ "when": {...}, "legs": [...] }, ...]   for either/or entries
}
```

Polymarket thresholds are probabilities from 0 to 1, while stocks and perps use USD prices. A Polymarket take-profit threshold of `0` means *auto*, using Miramarket's `(p+1)/2` floor rule. A stop-loss threshold of `0` no longer does: `p/2` is an arbitrary level that sits inside the noise band on a volatile contract, so a zero stop emits **no stop** (hold to resolution) unless the spec explicitly sets `auto_floor: true`. Thesis exits are volatility-scaled instead: the stop is pushed `1.8σ√H` beyond today's premium and omitted entirely when it would sit inside the spread. `ROI_PCT` is now read by the runtime, but only when it is chained under the BUY it measures: it is a **signed percent** (`+20` = 20% gain, `-15` = 15% stop) priced from that BUY's fill plus entry fee. It is the compact way to express "take profit / stop" — one condition instead of a threshold per level — and a strategy with no BUY above it is rejected. `PNL_USD` is still never read, so MiraDesk does not emit it. By default MiraDesk emits absolute thresholds.

- **`strategy_backtest`** replays the graph with Miramarket's execution semantics: sibling races, a BUY forwards $0, HOLD re-slices the position, a trigger that is already true fires at once, Polymarket's $1 / 5-share minimums, the $10 perp minimum, leverage, hourly funding and liquidation. It reports metrics, equity vs buy-and-hold and a trade log. By default it charges the fees and slippage measured on your live fills. `fill_model=maker` instead rests BUY entries at the touch behind `queue_ahead` shares, with feed 250ms and order 1500ms defaults; a print fills only the volume that exceeds the queue, partial fills leave the remainder working, and maker entries pay no taker fee (no rebate is credited). Exits stay taker. Every result records `fills` and `as_of`.
- **`strategy_sweep`** varies a threshold to test how robust the strategy is.
- **`miramarket_generate`** runs Miramarket's own text-to-strategy pipeline and saves the result for backtesting.
- **`report_save`** saves a research report written for non-traders: a short verdict first, then the idea, the strategy, the evidence, the risks and the sources. Each `{{strategy:<id>}}` line in the report is replaced with a plain-English description generated from the saved graph (budget, when it buys and for how much, when it sells, what happens if nothing triggers, risk notes), the latest backtest in plain words and the Miramarket status. Because the text comes from the graph, it can't drift from what will actually run. The report appears as a card in the chat and in the Research Reports widget.

### Pre-flight X-ray

`strategy_preflight`, also shown in the **Pre-flight X-ray** widget, checks a draft against today's markets and gives a verdict of ok, warn or fail:

- **Liquidity:** walks each BUY's live order book for the capital it would receive and reports the average and worst fill, impact, unfilled size and the cost of selling back into today's bids.
- **Rules:** spreads, a stop inside the spread's noise band (`tight_stop`, a warning not a rejection), the $1 / 5-share and $10 minimums (after lot rounding), closed or ending markets, triggers that are already true, positions with no exit, leveraged perps without a stop, leverage limits, distance to liquidation, adverse funding, concentration, and round-trip costs as a share of principal.
- **Resolution:** a BUY on a disputed market, or against an outcome that has already been proposed, fails.
- **HIP-3:** open-interest caps, isolated margin, the asset's own taker fee, and whether the underlying market is closed.

`miramarket_push` runs the X-ray automatically and returns its findings with the post. With Live on, a **fail** verdict keeps the strategy a draft instead of starting it.

### Run analysis

`strategy_runs` and the **Runs** tab analyse the strategies that already ran on your Miramarket account:

- **Summary:** your track record, with live and demo runs kept apart. It covers PnL, win rate, profit factor, fees and failure rate by venue, mode and failure cause, plus a cumulative PnL chart.
- **Analyze:** one run in depth. PnL per leg is rebuilt from real fills and settlements and reconciled with Miramarket's own figures. You also get hold times, fill latency, a fills table, a PnL waterfall and plain-English findings such as "fees were 90% of the loss".
- **Replay:** backtests the graph that ran over the run's exact window and diffs it node by node. The PnL gap is split into **execution**, meaning fill prices, and **logic**, meaning everything else.
- **Calibration:** compares every live fill with the market price when the order was decided, giving slippage and fee rates per venue. Backtests charge these by default.
- **Quality:** the worst and best move while each leg was held (MAE and MFE), closing-line value, the funding you actually paid, distance to liquidation, the Brier score of your entry prices, and Sharpe and Sortino once there are 30 days of finished runs.

Finished runs are cached in SQLite after one sync. The first sync runs in the background, because the CLI takes about 1.5 s per strategy.

### Account

`miramarket_account action=portfolio` and the **Account** tab show your holdings. Since Miramarket moved to Polymarket's CLOB V2, Polymarket fills land in a deposit ("proxy") wallet, while the owner wallet holds stocks, Hyperliquid margin and older positions. MiraDesk reads both wallets and tags each row with its wallet. It shows the CLI's balances and cash, and Hyperliquid positions on every dex with leverage, liquidation price and funding paid. Positions on markets with a proposed or disputed outcome are flagged. Resolved losers count as realized losses once, and redeemable winners are listed separately.

## Miramarket account & safety boundary

Everything that touches your Miramarket account runs through the **official `miramarket-cli`** as a subprocess, using its `--json` output and exit codes. MiraDesk has no separate API client, so the integration follows whatever CLI version you install.

- **Login:** `miradesk miramarket login`, or ask the agent to "connect my Miramarket account". The agent runs the CLI's device login and shows you the approval link and code. MiraDesk shares your normal CLI login unless you set `MIRAMARKET_CONFIG_DIR`.
- **Drafts by default:** the agent posts with `miramarket-cli post --no-start`, only when you explicitly ask. You review and start drafts in the Miramarket app. A *demo* (paper) run can be started for strategies created with `demo: true`.
- **Live switch:** with **Live** on in the agent dock, a push runs `miramarket-cli post` without `--no-start`, so Miramarket's server health-checks the markets and starts a real-money run at once. The switch is per browser tab and off on every page load; the agent can't turn it on, and MCP and `miradesk ask` never post live. A push stays a draft when the pre-flight fails, and when the server refuses to start the run (for example region, delegation or USDC blockers) the draft it saved is recorded with the reason.
- **Readiness:** `miramarket_account action=status` relays the CLI's account blockers (wallet delegation, policies, region, capital). You have to resolve those yourself; the agent can't.

### Self-hosted Miramarket

MiraDesk can drive a self-hosted Miramarket service (one container, `docker compose up`) instead of the hosted product. Set its address and API token, and every account and strategy operation goes to its HTTP API; no CLI or login is needed:

```bash
MIRAMARKET_SELFHOST_URL=http://127.0.0.1:8080
MIRAMARKET_SELFHOST_TOKEN=$(docker compose exec miramarket miramarket token)
```

- **The service decides what a run is.** In simulate mode, its default, every run is simulated on live prices and no funds move, whatever the strategy or the Live switch says; a push reports it as a demo run. In live mode, a demo (paper) run is refused rather than started live.
- **Posting stays gated.** `miradesk miramarket post <file> --name <name> [--demo] [--json]` (the command behind `miramarket-cli-selfhost`) runs the same desk gates as `miramarket_push` — underlying/expiry exposure, mandatory take-profit, and class calibration — before calling `POST /v1/strategies`. A refused post returns `ok:false, posted:false` with the gate and reason and is never sent to the service.
- **Validation and pull** use the service's own checks (`POST /v1/strategies/validate`, `GET /v1/strategies/{id}/pull`).
- **Account and Runs.** In simulate mode, the Account tab shows the service's simulated positions and trades, and the Runs tab analyses its runs. In live mode, holdings are read from the service's wallet, as for the hosted product.
- **Readiness** reports the service's mode, its market allowlist per venue, and the kill switch, which only the operator can release.
- **Not available:** device login (the token replaces it) and `preview`. Other `miradesk miramarket` commands are answered by the service's API (posting through the gates above); text to strategy (`miramarket_generate`) works once the service has `DEEPSEEK_API_KEY`. Strategy links point at the service's API.

## Configuration

Everything is set through environment variables or `.env`. See [`.env.example`](.env.example) for the full annotated list.

| Area | Variables | Notes |
|---|---|---|
| LLM | `LLM_API_KEY`, `LLM_BASE_URL`, `LLM_MODEL`, `LLM_FAST_MODEL`, `LLM_MODELS`, `LLM_FORECAST_MODELS`, `LLM_MAX_TOKENS`, `AGENT_MAX_STEPS` | Defaults to OpenCode Go (`deepseek-v4.1-flash`). Any OpenAI-compatible API works. Models that OpenCode serves via `/messages` (Qwen, MiniMax, Claude) are detected automatically. `LLM_MODELS` fills the model picker; `LLM_FORECAST_MODELS` lists the distinct models `thesis_forecast` samples (at least two models × outside/inside views, defaults to `LLM_MODELS`). |
| Jev | `TYPESAFE_API_KEY`, `TYPESAFE_MODEL` | Enables Jev sentiment, market ranking, `polymarket_judge`, `market_drivers` and the strategy critic. |
| Web search | `TAVILY_API_KEY`, `EXA_API_KEY`, `BRAVE_API_KEY` | The first one configured is used. DuckDuckGo is the fallback. |
| News & social | `FINNHUB_API_KEY`, `CRYPTOPANIC_API_KEY`, `X_BEARER_TOKEN`, `REDDIT_CLIENT_ID`, `REDDIT_CLIENT_SECRET` | All optional. |
| Macro & filings | `FRED_API_KEY`, `SEC_USER_AGENT` | FRED series work without a key; a free key adds search across all series. SEC EDGAR requires `SEC_USER_AGENT`, e.g. `"Jane Doe jane@example.com"`. |
| Miramarket | `MIRAMARKET_CLI`, `MIRAMARKET_CONFIG_DIR`, `MIRAMARKET_API_URL`, `MIRAMARKET_WEB_URL` | `MIRAMARKET_CLI` defaults to `miramarket-cli` and can also be e.g. `node /path/to/miramarket-cli/bin/run.js`. Other `MIRAMARKET_*` variables pass through to the CLI unchanged. |
| Self-hosted Miramarket | `MIRAMARKET_SELFHOST_URL`, `MIRAMARKET_SELFHOST_TOKEN` | Both set: account and strategy operations go to a self-hosted service's API instead of the CLI (see [Self-hosted Miramarket](#self-hosted-miramarket)). |
| Server | `MMR_ADDR`, `MMR_PUBLIC_URL`, `MMR_API_KEYS`, `MMR_CORS_ORIGINS`, `MMR_DATA_DIR`, `MMR_ENV_FILE`, `MMR_LOG_LEVEL` | Binds `127.0.0.1:7070` by default. Set `MMR_API_KEYS` before binding beyond loopback. A relative `MMR_DATA_DIR` resolves against the `.env` folder. |
| Background jobs | `MMR_WATCH_INTERVAL_MINUTES` (default 60), `MMR_OPPS_INTERVAL_MINUTES` (default 15) | Sentiment watchlist and opportunity scanner intervals. `0` turns a job off. |
| Position sizing | `MMR_BANKROLL_USD` (default 250) | Bankroll the forecast sizes from when neither `thesis_forecast`'s `bankroll_usd` nor a connected Miramarket account supplies one. `sizing.usd` is quarter Kelly on a probability shrunk halfway to the market, net of the side's fee and half the spread, capped at 10% of this book, 10% of the market's liquidity, and $100 while fewer than 20 theses have resolved; below the venue minimum it skips instead of rounding up. |

## Agent protocol & API

The desk talks to the agent over a small HTTP and SSE protocol (`internal/protocol`):

- `GET /v1/agent` returns the agent's name and the models for the picker.
- `POST /v1/query` takes `{messages, widgets, dashboard, model, deep, live, timezone}` and streams these events: `chunk`, `status` (reasoning steps), `artifact` (tables, charts, HTML, dashboards), `citations` and `suggestions`.
- When the agent needs the browser, for example to read or pin a widget, it emits `function_call` and ends the stream. The desk runs the call and posts the result back as a `tool` message, and the turn resumes where it stopped.
- `GET /widgets.json`, `GET /apps.json` and `/widgets/*` serve the widget catalog, the default dashboard and the widget data. `/v1/stream` serves the live SSE streams.

If `MMR_API_KEYS` is set, every API route needs `Authorization: Bearer <key>` or `X-API-KEY: <key>`.

## Development

```bash
make test           # unit and protocol tests (mock LLM, mock Jev, synthetic backtests)
make live           # smoke tests against the real public APIs (needs network)
make lint           # go vet
go test -race ./...
```

<details>
<summary><b>Project layout</b></summary>

```
cmd/miradesk/            entrypoint: serve | ask | mcp | miramarket | scan | tools
internal/agent/          agent loop, system prompt, tools, chat datasets
internal/ui/             the desk: embedded static UI and dashboards API
internal/mcp/            MCP server (Streamable HTTP + stdio) and MCP Apps chart view
internal/protocol/       agent wire protocol (query request, SSE events, client function calls)
internal/server/         HTTP routes, CORS/auth, widget round trip
internal/widgets/        widget catalog, default dashboards, widget endpoints
internal/viz/            chart spec → Plotly compiler
internal/stream/         venue WebSockets (Hyperliquid, Polymarket) fanned out over SSE
internal/opps/           opportunity scanner
internal/links/          related-question matching and cached LLM relation labels
internal/thesis/         thesis pipeline, monitor and calibration
internal/flow/           whale scoring, net flow, trader lookups
internal/calendar/       FOMC, FRED releases, earnings, resolutions, thesis dates
internal/strategy/       Miramarket strategy model, validator, spec compiler, describer
internal/backtest/       event-driven simulator with Miramarket semantics
internal/preflight/      pre-flight X-ray of a draft against today's books
internal/runs/           run analysis, track record, slippage calibration, MAE/MFE/CLV/Brier
internal/replay/         replay vs live, diffed node by node
internal/account/        holdings across the deposit (proxy) and owner wallets
internal/markets/        cross-venue resolver, stock basis, backtest data loading
internal/research/       news, social, web search, fetch, sentiment
internal/scanner/        background watchlist sentiment scans
internal/fred/           FRED macro series
internal/sec/            SEC EDGAR: company lookup, filings, XBRL financials, full-text search
internal/typesafe/       TypeSafe System One (Jev) client
internal/miramarket/     miramarket-cli wrapper
internal/venues/         Polymarket, Hyperliquid (incl. HIP-3), Base stocks, Kalshi (read-only)
internal/llm/            streaming chat completions + Anthropic messages with tool calls
internal/store/          SQLite (pure Go)
internal/httpx/          pooled HTTP client, TTL cache, singleflight, pacing, retries
```

</details>

What's next is tracked in [`docs/ROADMAP.md`](docs/ROADMAP.md).

## Notes & limitations

- **Carry history is short and costs are point-in-time.** Base stock-token Aerodrome pool OHLCV on GeckoTerminal starts 2026-10-22, so the token-pool carry backtest has only ~68 completed daily bars (6–12 months needs 182–365 days); Hyperliquid xyz funding/candle history goes back to listing (NVDA 2025-11-12, GOOGL 2025-11-18, MU 2025-12-19, ~12–13 months). Historical per-snapshot pool quotes/depth are unavailable, so the backtest uses one documented measured per-name token round-trip plus stress scenarios; historical perp spread/slippage is excluded. Aerodrome Slipstream fees on these pools are dynamic (`fee()` varied 1–16 bps during 2026-12-29), so the measured cost is a point-in-time observation. The older static pool addresses in the stock catalog were superseded; `Quotes()` now overrides the pool from `/api/base-stocks` and the catalog points at the current CLFactory pools. Session-closed token prices still reflect 24/7 pool trading versus a frozen Chainlink oracle, so basis outside US hours is indicative.
- **Backtests are approximate.** The taker model fills at the bar close, or the trigger level when a bar touches it, plus slippage. The maker model needs a tick tape: Polymarket loads the data API's latest 500 taker prints (so older maker fills are understated), and venues without a tape cannot fill a maker entry at all. Polymarket history is close-only. Stock history uses the on-chain pool for windows of 40 days or less, and the underlying equity from Yahoo for longer ones. `ABSOLUTE_TIME` triggers are replayed relative to the backtest start. Polymarket positions settle at the market's actual close time, which is often days away from its listed end date. Every backtest and relations result records `as_of`; a requested window ending after it, or a series the engine is handed with a point after it, is rejected with `look_ahead: <what> <when> > as_of <as_of>` rather than truncated.
- **Replays** have bar-level timing (1-minute bars at best). A replay pulls the strategy as it is now, so a strategy edited after it ran replays the edited version.
- **Miramarket** validates `conjuncts`, `stabilizers` and `risk_guards` but drops them at import, so the validator warns about them.
- **HIP-3 perps** need a `miramarket-cli` recent enough to accept ids like `hl:xyz:NVDA`. With an older CLI, MiraDesk still saves, backtests and pre-flights the draft, with a warning, but can't post it.
- **LLM-labelled relations** (linked markets and Kalshi matches) only produce hits when the label is confident. Still, read both rulebooks before trading one, because a wrong label loses money.
- **SEC financials** come from calendar-aligned XBRL frames, so fiscal years that don't end in December are labelled by the calendar year they mostly cover. Quarterly cash-flow items are often missing.
- **Scraped sources:** earnings dates come from Nasdaq and macro release times from FRED's release calendar. Both are best effort and cached for 12 hours. GDELT is rate-limited and slow, so it is optional. X needs a paid API tier.
- **Offline:** fonts load from Google Fonts and fall back to system fonts. Plotly, Lightweight Charts (Apache-2.0, license included), marked and DOMPurify are vendored and embedded.

---

MiraDesk is a research tool. Nothing it produces is financial advice.
