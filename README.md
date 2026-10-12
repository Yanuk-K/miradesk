# MiraDesk — Miramarket research desk, agent & MCP server (Go)

A single Go binary (`mmr`) for researching **Polymarket**, **Hyperliquid perps** and **tokenized stocks on Base**, and for turning ideas into **Miramarket strategies**. You can use it in three ways:

1. **MiraDesk**, the built-in web UI at `http://localhost:7070`. It has dashboard tabs of live widgets (tables, Plotly charts, news feeds) on a 40-column grid with linked parameters. A docked AI agent streams answers, charts, tables and sources, and can pin results to the board.
2. An **MCP server** (`/mcp` over HTTP, or `mmr mcp` over stdio). Its market, macro, filings, research and strategy tools, plus the whole agent, work in Claude Code / Claude Desktop, Cursor, FinceptTerminal, LibreChat or any other MCP client.
3. The **terminal**: `mmr ask "…"`.

The agent uses market data, US macro data (FRED), SEC filings, news, social media and LLM/Jev sentiment. It draws charts and tables, writes reports, and **builds, backtests and drafts Miramarket strategies** through the official `miramarket-cli`. The stack is pure Go, with no Python or cgo. The HTTP layer is pooled and does request coalescing, TTL caching and per-host pacing, so most widgets answer in 0.1–0.8 s.

```
 MiraDesk UI  (/)                          MCP clients
   │ dashboards + agent dock                 │ /mcp  ·  mmr mcp (stdio)
   ▼                                         ▼
 /v1/query ── agent loop ───────────────── tools ──┐      /widgets/*  (24 widgets, Plotly)
   (OpenCode Go LLM, streaming)                    ▼           │
         ┌──────────── markets ─────────────┐   research ──────────────┐   strategy ───────────┐
         │ Polymarket Gamma/CLOB/data-api   │   Google News, crypto RSS │   spec → graph compiler│
         │ Hyperliquid /info                │   GDELT, Finnhub*, CP*    │   miramarket-cli login │
         │ Base stocks (Miramarket API,     │   Reddit, Bluesky, HN,    │   validate, generate,  │
         │   GeckoTerminal, Yahoo)          │   StockTwits, X*          │   post --no-start, pull│
         │ FRED macro, SEC EDGAR filings    │   web search*, page fetch │   backtester           │
         └──────────────────────────────────┘   Jev* / LLM sentiment    └────────────────────────┘
                                                                  SQLite: strategies, backtests,
                                                                  reports, sentiment, dashboards
 (* optional)
```

## Quick start

```bash
cp .env.example .env          # add LLM_API_KEY (your OpenCode Go key); everything else is optional
npm install -g @miramarket/cli   # account features run through the official Miramarket CLI
make build                    # -> bin/mmr   (Go 1.24+)
./bin/mmr serve               # open http://localhost:7070
```

Without `LLM_API_KEY`, the widgets and MCP data tools still work; only the agent asks for a key. The server listens on loopback (`127.0.0.1:7070`) by default; see `MMR_ADDR` before exposing it.

From the terminal:

```bash
./bin/mmr ask "What's driving HYPE funding this week and how crowded is the long side?"
./bin/mmr ask -v "Build a strategy: long ETH 3x if Polymarket odds of an ETH ETF staking approval pass 70%, stop at -8%, take half at +10%"
./bin/mmr tools               # list agent tools
./bin/mmr miramarket account status   # any miramarket-cli command, passed through
```

## MiraDesk (built-in UI)

`mmr serve` serves it at `/`. It is embedded in the binary, with no build step and no Node.

- **Dashboards:** starts from the *Miramarket Research* app (Overview, Polymarket, Hyperliquid, Tokenized Stocks, Macro, Sentiment & News, Strategies). Add tabs and dashboards, drag and resize widgets, and change parameters per widget. Edits are saved to SQLite, so they survive restarts and browsers.
- **Linked widgets:** clicking a market, coin, stock, macro indicator, strategy or backtest row drives every widget in the same group (e.g. a stock row updates its chart, SEC filings and financials). Market question and strategy name cells send a ready-made prompt to the agent.
- **Widget library (＋ Widget):** every widget, searchable and filterable by area (Polymarket, Hyperliquid, Stocks, FRED, SEC, Research, Strategies, Reports).
- **Agent dock:** streaming Markdown, a reasoning tape of tool steps, inline tables and charts you can **Pin** to the board, generated dashboards you can **Open as dashboard**, sources, follow-up chips, a model picker, a deep-research toggle, and Stop. **Attach** sends a widget's live data with your question. The agent can also read any widget on the open tab by itself.
- **Ticker:** Hyperliquid movers and Polymarket top markets, refreshed every minute.
- If `MMR_API_KEYS` is set, MiraDesk asks for a key once and keeps it in the browser.

## MCP server

The same tools the agent uses are exposed over the Model Context Protocol:

- **Streamable HTTP:** `POST http://127.0.0.1:7070/mcp`, served by `mmr serve`. It is stateless and replies with JSON. Browser origins other than loopback and `MMR_CORS_ORIGINS` are refused, as a guard against DNS rebinding.
- **stdio:** `mmr mcp`. It finds `.env` and `data/` next to the binary's project folder (`bin/..`), so it works from any working directory. Set `MMR_ENV_FILE` to point it elsewhere.

There are 36 tools: Polymarket, Hyperliquid, tokenized stocks, cross-venue comparison, FRED macro, SEC filings/financials/search, news, social, web search, sentiment, Jev judgments, strategy create/backtest/sweep, the Miramarket CLI, and reports. One more, **`ask_miramarket_agent`**, delegates a whole question to the agent (that one needs `LLM_API_KEY`). Charts and tables come back as JSON text. The safety boundary below applies to MCP too: `miramarket_push` creates drafts only.

```bash
# Claude Code
claude mcp add --transport http miramarket http://127.0.0.1:7070/mcp   # while `mmr serve` runs
claude mcp add miramarket -- /path/to/miradesk/bin/mmr mcp            # or stdio, no server needed
```

```jsonc
// Claude Desktop (claude_desktop_config.json), Cursor (.cursor/mcp.json) and most other clients
{ "mcpServers": { "miramarket": { "command": "/path/to/miradesk/bin/mmr", "args": ["mcp"] } } }

// HTTP clients (FinceptTerminal, LibreChat, …): URL http://127.0.0.1:7070/mcp, transport "streamable-http";
// with MMR_API_KEYS set, add the header  "Authorization": "Bearer <key>"
```

Tested with the official MCP Python SDK (2.3) over both transports.

## Configuration

Everything is set through environment variables or `.env`; see `.env.example` for the full list.

| Area | Variables | Notes |
|---|---|---|
| LLM | `LLM_API_KEY`, `LLM_BASE_URL` (default `https://opencode.ai/zen/go/v1`), `LLM_MODEL` (default `kimi-k3`), `LLM_FAST_MODEL`, `LLM_MODELS` | Works with OpenCode Go and any OpenAI-compatible API. Models that OpenCode serves via `/messages` (Qwen, MiniMax, Claude) are detected automatically. It sends `x-opencode-session` and a distinct User-Agent, as OpenCode Go asks. |
| Jev | `TYPESAFE_API_KEY`, `TYPESAFE_MODEL` (`jev-latest`) | Enables Jev sentiment, market ranking, `polymarket_judge`, `market_drivers` and the strategy critic. |
| Web search | `TAVILY_API_KEY` / `EXA_API_KEY` / `BRAVE_API_KEY` | The first one configured wins. DuckDuckGo is the fallback. |
| News / social | `FINNHUB_API_KEY`, `CRYPTOPANIC_API_KEY`, `X_BEARER_TOKEN`, `REDDIT_CLIENT_ID`/`SECRET` | All optional. Free sources work without keys: Google News, CoinDesk, Cointelegraph, Decrypt, The Block, GDELT, Reddit RSS, Bluesky, HN, StockTwits, Polymarket comments. |
| Macro & filings | `FRED_API_KEY`, `SEC_USER_AGENT` | FRED series work without a key; a free key adds search across all FRED series. SEC EDGAR requires `SEC_USER_AGENT` set to your name and contact email (`"Jane Doe jane@example.com"`); the SEC tools and widgets explain this until it's set. |
| Miramarket | `MIRAMARKET_CLI` (default `miramarket-cli`), `MIRAMARKET_CONFIG_DIR`, `MIRAMARKET_API_URL`, `MIRAMARKET_WEB_URL` | Account and strategy operations shell out to the official CLI. By default it shares your CLI login (`~/.config/miramarket-cli`). Other `MIRAMARKET_*` variables pass through to the CLI unchanged. |
| Server | `MMR_ADDR` (default `127.0.0.1:7070`), `MMR_PUBLIC_URL`, `MMR_API_KEYS`, `MMR_CORS_ORIGINS`, `MMR_DATA_DIR`, `MMR_ENV_FILE`, `MMR_WATCH_INTERVAL_MINUTES` | Set `MMR_API_KEYS` before binding beyond loopback: the agent spends your LLM key and can post Miramarket drafts. Relative `MMR_DATA_DIR` resolves against the `.env` folder. |

## What the agent can do

**Market data**
- `polymarket_search` / `polymarket_top`
- `polymarket_market`: rules, books, depth, large trades, top holders
- `polymarket_history`
- `polymarket_comments`
- `hyperliquid_perps`: a screener for funding, OI, movers
- `hyperliquid_chart`: SMA, RSI, ATR, realized vol
- `hyperliquid_funding`: history plus predicted funding vs Binance/Bybit
- `hyperliquid_orderbook`
- `stocks_overview`: token vs Chainlink oracle vs underlying, premium, oracle age
- `stock_chart`: token or underlying, any Yahoo ticker
- `compare_assets`: cross-venue alignment, return correlations, lead/lag. For example, "does this Fed market lead BTC?"

**Research**
- `news_search`, `social_search`, `web_search`, `read_url`, `crypto_fear_greed`
- `sentiment_analysis`: gathers news and social posts (optionally Polymarket comments) and scores each item toward a *subject*, using Jev, then the LLM, then a lexicon as fallbacks. It weights by relevance and engagement, splits news vs social and by source, draws a timeline chart, and stores a snapshot.
- `sentiment_history` and `watchlist`: a background scanner builds sentiment history per subject.
- **Jev** `polymarket_judge`: estimates P(YES) with the **market price withheld** and evaluates the evidence's direction, strength, mood, hype and recency. Code then computes the edge vs the live ask and makes a trade/pass decision with floor-rule take-profit and stop levels. This is a port of Miramarket's `mira_jev` prototype.
- **Jev** `market_drivers`: Miramarket's relationship map. It rates related markets by influence, filters out same-question and bracket markets, then runs a scenario table. That gives the driver-implied probability, each driver's effect and the thesis-break risk, plus a suggested hedge leg and a thesis-break `exit_when`.

**Strategies**
- `strategy_create`: compiles a compact **spec** into a valid Miramarket `ConditionalActionStrategy`. Market ids are resolved for real: Gamma numeric ids and CLOB token ids, `hl:COIN`, B20 addresses. It's then validated by **`miramarket-cli validate`** (the authority) plus built-in runtime lint for footguns the CLI accepts, described in plain English, critic-checked by Jev against the user's words, and saved. Without the CLI, a built-in port of the validator is the fallback.
- `strategy_backtest`: replays the graph with Miramarket's execution semantics and shows metrics, equity vs buy & hold, and the trade log. The semantics are: sibling races, a BUY forwards $0, HOLD re-slices the position, immediate fire when a trigger is already true, Polymarket $1 / 5-share minimums, perp $10 notional, leverage, hourly funding and liquidation.
- `strategy_sweep`: threshold sweeps for robustness.
- `strategy_get`
- `miramarket_generate`: runs `miramarket-cli strategies generate` (the in-app text-to-strategy pipeline), including its market-question follow-up (`--choose/--selection`), and saves the result for backtesting.
- `miramarket_account`: `status` (auth and `account status` blockers), `connect` (CLI device login), `list`, `show`, and `pull` (download a posted strategy to backtest it).
- `miramarket_push`: `miramarket-cli post --no-start`, which posts a **draft** (see the safety section).

**Macro & filings** (free official sources)
- `fred_series`: up to 6 FRED series as levels, changes or year-over-year %, with latest, previous and year-ago values. Covers rates, inflation, jobs, growth, dollar, oil, VIX and Fed liquidity, which drive Fed, CPI and recession markets.
- `fred_search`: finds series ids. Without `FRED_API_KEY` it searches a curated list of about 40 market-moving series.
- `sec_filings`: recent 10-K/10-Q, 8-K events (with item numbers), Form 4 insider trades and offerings for a ticker, tokenized symbol (`TSLAc`), CIK or name.
- `sec_financials`: reported revenue, margins, EPS, cash flow, FCF, cash and debt per year or quarter from XBRL, with a chart.
- `sec_search`: EDGAR full-text search across all filings.

**Dashboards** (MiraDesk)
- Widgets you attach to the chat are fetched first.
- `dashboard_widget_read` pulls any widget on your dashboard, with parameter overrides, through the `get_widget_data` round trip. The turn is suspended and resumed.
- `dashboard_add_widget` pins a table, chart, note or HTML to the open tab; `create_dashboard_app` builds a whole dashboard from this backend's widgets.
- `report_save` / `report_get`: saved reports appear in the **Research Reports** widget.

### Agent protocol

MiraDesk talks to the agent over a small HTTP + SSE protocol (`internal/protocol`):

- `GET /v1/agent` gives the agent's name and the model picker (`LLM_MODELS`).
- `POST /v1/query` takes `{messages, widgets, dashboard, model, deep, timezone}` and streams `chunk`, `status` (reasoning steps), `artifact` (tables, charts, HTML, dashboard apps), `citations` and `suggestions` (follow-up chips) events.
- When the agent needs the client (reading a dashboard widget, pinning a widget), it emits `function_call` and ends the stream. MiraDesk runs it and re-POSTs with a `tool` message; the turn resumes where it stopped, keyed by `extra_state.mmr_resume`.

If you set `MMR_API_KEYS`, every API route needs `Authorization: Bearer <key>` (or `X-API-KEY`).

### Strategy spec (what the agent writes)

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
  // or "branches": [{ "when": {...}, "legs": [...] }, ...]   — either/or entries
}
```

Polymarket thresholds are probabilities from 0 to 1. Stocks and perps use USD prices. A Polymarket threshold of `0` means *auto*, using Miramarket's floor rule: take-profit at `(p+1)/2`, stop at `p/2`. `ROI_PCT` and `PNL_USD` are never emitted, because Miramarket's runtime doesn't evaluate them.

## Miramarket account & safety boundary

Everything that touches your Miramarket account runs through the **official `miramarket-cli`** as a subprocess, with `--json` envelopes and exit codes. There is no separate API client. That covers login, validation, text-to-strategy, posting, listing and pulling, so the integration follows whatever CLI version you install.

- **Login:** `mmr miramarket login` passes straight through to `miramarket-cli login`; any CLI command works the same way, e.g. `mmr miramarket account status`. You can also ask the agent to "connect my Miramarket account": it runs the CLI's device login in the background and shows you the approval link and code. Logins are shared with your normal CLI usage unless you set `MIRAMARKET_CONFIG_DIR`. Calls are serialized because the CLI rotates the Privy refresh token on every command.
- **Drafts only:** the agent posts with `miramarket-cli post --no-start`, only when you explicitly ask, and never starts a live run. You review and start drafts in the Miramarket app. A *demo* (paper) run can be started for strategies created with `demo: true`.
- **Readiness:** `miramarket_account action=status` relays the CLI's `account status` blockers (wallet delegation, policies, region, capital). Those need you, not the agent.

## Widgets

| Area | Widgets |
|---|---|
| Polymarket | Top Markets, Search, Probability Chart, Order Book, Comments (newsfeed) |
| Hyperliquid | Perps Screener, Candles (Plotly candlestick + volume + SMAs), Funding |
| Stocks | Tokenized Stocks Overview, Token vs Underlying chart, SEC Filings, SEC Financials |
| Macro | Key Indicators (FRED: rates, inflation, jobs, growth, markets, liquidity), FRED Chart (any series, level/change/YoY) |
| Research | News Feed, Social Feed, Sentiment History, Sentiment Watchlist, Crypto Fear & Greed |
| Strategies | Strategy Drafts, Strategy Detail (flow, warnings, backtests, JSON), Backtests, Backtest Equity, Research Reports |

## Development

```bash
make test        # unit + protocol tests (mock LLM, mock Jev, synthetic backtests)
make live        # smoke tests against the real public APIs (network)
go test -race ./...
```

Layout:

```
cmd/mmr/                 entrypoint: serve | ask | mcp | miramarket | scan | tools
internal/agent/          agent loop, system prompt, tools (market, research, jev, data, strategy, dashboard, misc)
internal/ui/             MiraDesk: embedded static UI and dashboards API
internal/mcp/            MCP server (Streamable HTTP + stdio)
internal/protocol/       agent wire protocol (query request, SSE events, client function calls)
internal/server/         HTTP routes, CORS/auth, history conversion, widget round trip
internal/widgets/        widgets.json / apps.json / widget endpoints (Plotly)
internal/scanner/        background watchlist sentiment scans
internal/strategy/       Miramarket strategy model, validator, spec compiler, describer
internal/backtest/       event-driven simulator with Miramarket semantics
internal/markets/        cross-venue resolver (+ Jev ranking) and backtest data loading
internal/research/       news, social, web search, fetch, sentiment (Jev / LLM / lexicon)
internal/fred/           FRED macro series (keyless CSV, optional API key for search)
internal/sec/            SEC EDGAR: company lookup, filings, XBRL financials, full-text search
internal/typesafe/       TypeSafe System One (Jev) client
internal/miramarket/     miramarket-cli wrapper (auth, validate, generate, post --no-start, list/show/pull, login)
internal/venues/         Polymarket, Hyperliquid, Base stocks clients
internal/llm/            streaming chat-completions + Anthropic messages with tool calls
internal/store/          SQLite (pure Go)
internal/httpx/          pooled HTTP client, TTL cache, singleflight, pacing, retries
```

## Notes & limitations

- Backtests are approximate. Fills use bar closes, or the trigger level on an intrabar touch, plus slippage. Polymarket history is close-only. Stock history uses the on-chain pool for windows of 40 days or less, otherwise the underlying from Yahoo as a proxy. `ABSOLUTE_TIME` triggers are replayed relative to the backtest start.
- Miramarket validates `conjuncts`, `stabilizers` and `risk_guards` but drops them at import. The validator warns about them.
- SEC financials come from XBRL "frames" (calendar-aligned periods), so fiscal years that don't end in December are labeled by the calendar year they mostly cover, and quarterly cash-flow items are often missing because 10-Qs report them year-to-date.
- GDELT is rate-limited (1 request per 5 s) and occasionally slow, so it is optional in `sentiment_analysis`. Reddit uses public RSS unless OAuth keys are set. X needs a paid API tier.
- MiraDesk loads its fonts from Google Fonts and falls back to system fonts offline. Plotly, marked and DOMPurify are vendored, pinned and embedded.
- Research output is not financial advice.
