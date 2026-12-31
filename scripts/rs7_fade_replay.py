#!/usr/bin/env python3
"""Replay the "Alpha RSI7 Extreme Fade" rule on Polymarket 5m crypto Up/Down.

Rule under test (paper only, public data only):
  * Build Wilder RSI(7) on Binance USDⓈ-M perpetual 5m closes.
  * At the close of bar [t-5m, t] (i.e. at window start t), RSI(7) <= 30
    -> buy Up; RSI(7) >= 70 -> buy Down, in Polymarket's 5m Up/Down market
    whose resolution window is [t, t+5m].
  * Pay the live best ask (and sweep depth for larger clips), hold to the
    official Polymarket winner, charge the live taker fee
    C * feeRate * p * (1-p) (BTC 0.05, other crypto 0.01; maker fee 0).

The script separates three evidence streams so they cannot be conflated:
  1. Binance-only directional stats (reproducing the owner's 12-month numbers).
  2. Official Polymarket outcomes from Gamma for every RSI signal window
     (large sample; no entry price needed to test resolution edge).
  3. Entry-price / depth replay from (a) captured Polymarket books near the
     window start and (b) historical Data API trade prints in the first
     seconds after the window start.

Usage:
  python3 scripts/rs7_fade_replay.py \
    --klines-dir data/fade-rs7/klines \
    --gamma-dir data/fade-rs7/gamma \
    --trade-asks-dir data/fade-rs7/trade_asks \
    --capture-db data/pm-mm/capture.db --capture-db data/pm-mm-followup/capture.db \
    --out data/fade-rs7/report --write-md

Optional data refresh flags (public endpoints only):
  --fetch-gamma START END       fetch Gamma closed 5m events (YYYY-MM-DD)
  --sample-trades N             sample up to N extra signal markets/asset from
                                 Data API /v2/trades (paginated to window start)
  --fetch-live-klines END       fetch Binance perp 5m klines from live endpoint
                                 for dates not yet in data.binance.vision
"""

from __future__ import annotations

import argparse
import concurrent.futures
import csv
import datetime as dt
import gzip
import io
import json
import math
import os
import random
import sqlite3
import statistics
import threading
import time
import urllib.parse
import urllib.request
import zipfile
from collections import defaultdict

ASSETS = ["btc", "eth", "sol", "doge", "xrp", "bnb"]
SYMBOLS = {
    "btc": "BTCUSDT", "eth": "ETHUSDT", "sol": "SOLUSDT",
    "doge": "DOGEUSDT", "xrp": "XRPUSDT", "bnb": "BNBUSDT",
}
SERIES_IDS = {
    "btc": "10684", "eth": "10683", "sol": "10686",
    "doge": "11325", "xrp": "10685", "bnb": "11326",
}
FEE_RATE = {"btc": 0.05, "eth": 0.01, "sol": 0.01, "doge": 0.01, "xrp": 0.01, "bnb": 0.01}
TAKER_REBATE_TIERS = {"new": 0.0, "gold": 0.10}
# Polymarket resolution chronology for 5m crypto Up/Down (from market
# descriptions and docs changelog): Chainlink spot data stream until 2026-08-06,
# 30s Chainlink TWAP from 2026-08-07 00:00 UTC, 60s Chainlink TWAP from
# 2026-08-14 00:00 UTC.
TWAP30_START = 1786060800   # 2026-08-07 00:00:00 UTC
TWAP60_START = 1786665600   # 2026-08-14 00:00:00 UTC
GAMMA_URL = "https://gamma-api.polymarket.com"
DATA_API = "https://data-api.polymarket.com/v2"
BINANCE_LIVE_KLINES = "https://www.binance.com/fapi/v1/klines"
BINANCE_VISION = "https://data.binance.vision"


# --------------------------------------------------------------------------- #
# Small HTTP / stats helpers (stdlib only)
# --------------------------------------------------------------------------- #

def http_get_json(url, params=None, timeout=30, retries=4, sleep_base=1.0):
    if params:
        url += ("&" if "?" in url else "?") + urllib.parse.urlencode(params)
    last = None
    for attempt in range(retries):
        try:
            req = urllib.request.Request(url, headers={
                "User-Agent": "miradesk-rs7-research/1.0",
                "Accept-Encoding": "gzip",
            })
            with urllib.request.urlopen(req, timeout=timeout) as r:
                raw = r.read()
                if r.headers.get("Content-Encoding") == "gzip":
                    raw = gzip.decompress(raw)
                if r.status == 429:
                    time.sleep(2.0 * (attempt + 1))
                    continue
                return json.loads(raw.decode("utf-8"))
        except urllib.error.HTTPError as e:
            last = e
            if e.code == 429:
                time.sleep(2.0 * (attempt + 1))
                continue
            if e.code >= 500:
                time.sleep(sleep_base * (attempt + 1))
                continue
            raise
        except Exception as e:  # connection reset, timeout, truncated gzip
            last = e
            time.sleep(sleep_base * (attempt + 1))
    raise RuntimeError(f"GET failed: {url}: {last}")


def mean(xs):
    return sum(xs) / len(xs) if xs else 0.0


def median(xs):
    return statistics.median(xs) if xs else 0.0


def percentile(xs, p):
    if not xs:
        return 0.0
    s = sorted(xs)
    i = int(p * (len(s) - 1))
    return s[i]


def wilson_ci(k, n, z=1.96):
    if n == 0:
        return (0.0, 0.0)
    p = k / n
    d = 1 + z * z / n
    c = (p + z * z / (2 * n)) / d
    h = z * math.sqrt(p * (1 - p) / n + z * z / (4 * n * n)) / d
    return (c - h, c + h)


def bootstrap_mean_ci(xs, n_boot=4000, seed=11):
    if len(xs) < 2:
        return (0.0, 0.0)
    rng = random.Random(seed)
    n = len(xs)
    means = []
    for _ in range(n_boot):
        s = 0.0
        for _ in range(n):
            s += xs[rng.randrange(n)]
        means.append(s / n)
    means.sort()
    return (means[int(0.025 * (n_boot - 1))], means[int(0.975 * (n_boot - 1))])


def parse_status_time(s):
    if not s:
        return None
    s = s.strip()
    if s.endswith("Z"):
        s = s[:-1] + "+00:00"
    # Gamma sometimes emits "+00" (no colon) or ".123456+00"
    if len(s) >= 3 and s[-3] in "+-" and s[-2:].isdigit():
        s = s + ":00"
    try:
        return dt.datetime.fromisoformat(s)
    except Exception:
        return None


def utc_month(ts):
    return dt.datetime.fromtimestamp(ts, dt.timezone.utc).strftime("%Y-%m")


def resolution_regime(start_unix):
    if start_unix < TWAP30_START:
        return "pre_aug7_chainlink_spot"
    if start_unix < TWAP60_START:
        return "aug7_13_twap30s"
    return "aug14_plus_twap60s"


# --------------------------------------------------------------------------- #
# Binance klines + RSI
# --------------------------------------------------------------------------- #

def parse_binance_csv(raw_text):
    rows = {}
    reader = csv.reader(io.StringIO(raw_text))
    for r in reader:
        if not r or not r[0].strip().lstrip("-").isdigit():
            continue
        try:
            t = int(r[0])
            if t > 10**14:  # spot daily zips use microseconds
                t //= 1000
            rows[t] = (float(r[1]), float(r[4]))
        except Exception:
            continue
    return rows


def load_perp_klines(klines_dir, symbol):
    """Load cached Binance USDⓈ-M perp 5m bars from data.binance.vision zips
    and live-fetched JSON caches. Returns {open_time_ms: (open, close)}."""
    rows = {}
    if not os.path.isdir(klines_dir):
        return rows
    for fn in sorted(os.listdir(klines_dir)):
        if not fn.startswith(symbol + "-5m-") or not fn.endswith(".zip"):
            continue
        try:
            with zipfile.ZipFile(os.path.join(klines_dir, fn)) as z:
                raw = z.read(z.namelist()[0]).decode("utf-8")
                rows.update(parse_binance_csv(raw))
        except Exception:
            continue
    live = os.path.join(klines_dir, f"live-{symbol}-5m.json")
    if os.path.exists(live):
        try:
            for row in json.load(open(live)):
                rows[int(row[0])] = (float(row[1]), float(row[4]))
        except Exception:
            pass
    return rows


def rsi_wilder_map(klines, period=7):
    """Wilder RSI(period) on closes. RSI is seeded with the SMA of the first
    `period` gains/losses and then Wilder-smoothed. Returns {open_time_ms: rsi}
    where the value is known at that bar's close (no lookahead: a signal for a
    window starting at t uses the bar with open_time t-5m)."""
    ts = sorted(klines)
    if len(ts) <= period:
        return {}
    closes = [klines[t][1] for t in ts]
    diffs = [closes[i] - closes[i - 1] for i in range(1, len(closes))]
    gains = [max(d, 0.0) for d in diffs]
    losses = [max(-d, 0.0) for d in diffs]
    rsi = [None] * len(closes)
    ag = sum(gains[:period]) / period
    al = sum(losses[:period]) / period
    rsi[period] = 100.0 - 100.0 / (1.0 + ag / al) if al > 0 else 100.0
    for idx in range(period + 1, len(closes)):
        ag = (ag * (period - 1) + gains[idx - 1]) / period
        al = (al * (period - 1) + losses[idx - 1]) / period
        rsi[idx] = 100.0 - 100.0 / (1.0 + ag / al) if al > 0 else 100.0
    return {ts[i]: rsi[i] for i in range(period, len(ts))}


def signal_for_window_start(rsi_map, start_unix, low=30.0, high=70.0):
    """RSI(7) from the last closed 5m bar before the window start."""
    rv = rsi_map.get((int(start_unix) - 300) * 1000)
    if rv is None:
        return None, None
    if rv <= low:
        return "Up", rv
    if rv >= high:
        return "Down", rv
    return None, rv


def fetch_live_perp_klines(symbol, start_ms, end_ms, cache_path):
    rows = []
    cur = start_ms
    while cur < end_ms:
        data = http_get_json(BINANCE_LIVE_KLINES, {
            "symbol": symbol, "interval": "5m", "startTime": cur, "endTime": end_ms, "limit": 1500,
        })
        if not data:
            break
        rows.extend(data)
        nxt = int(data[-1][0]) + 300_000
        if nxt <= cur:
            break
        cur = nxt
        if len(data) < 1500:
            break
        time.sleep(0.1)
    if rows:
        os.makedirs(os.path.dirname(cache_path), exist_ok=True)
        json.dump(rows, open(cache_path, "w"))
    return len(rows)


def load_perp_klines_1m(klines_dir, symbol):
    """Load cached Binance perp 1m bars for the optional RSI-1m variant."""
    rows = {}
    if not os.path.isdir(klines_dir):
        return rows
    for fn in sorted(os.listdir(klines_dir)):
        if not fn.startswith(symbol + "-1m-") or not fn.endswith(".zip"):
            continue
        try:
            with zipfile.ZipFile(os.path.join(klines_dir, fn)) as z:
                raw = z.read(z.namelist()[0]).decode("utf-8")
                rows.update(parse_binance_csv(raw))
        except Exception:
            continue
    return rows


def rsi_wilder_map_1m_at_5m_boundary(klines_1m, period=7):
    """RSI(period) on 1m closes, evaluated at 5m boundaries (last closed 1m bar
    before a 5m window start) for the 1m-RSI sensitivity variant."""
    return rsi_wilder_map(klines_1m, period=period)


def signal_for_window_start_1m(rsi_1m_map, start_unix, low=30.0, high=70.0):
    """RSI from the last closed 1m bar before the 5m window start."""
    rv = rsi_1m_map.get((int(start_unix) - 60) * 1000)
    if rv is None:
        return None, None
    if rv <= low:
        return "Up", rv
    if rv >= high:
        return "Down", rv
    return None, rv


# --------------------------------------------------------------------------- #
# Gamma outcomes + historical trades
# --------------------------------------------------------------------------- #

def parse_gamma_event(ev):
    ms = ev.get("markets") or []
    if not ms:
        return None
    m = ms[0]

    def arr(v):
        if isinstance(v, str):
            try:
                return json.loads(v)
            except Exception:
                return []
        return v or []

    outcomes = arr(m.get("outcomes"))
    prices = arr(m.get("outcomePrices"))
    winner = ""
    try:
        fp = [float(x) for x in prices]
        if len(fp) >= 2:
            if fp[0] > 0.5:
                winner = outcomes[0]
            elif fp[1] > 0.5:
                winner = outcomes[1]
            else:
                winner = "split"
        elif fp:
            winner = outcomes[0] if fp[0] > 0.5 else (outcomes[1] if len(outcomes) > 1 else "")
    except Exception:
        winner = ""
    return {
        "slug": ev.get("slug"),
        "end": ev.get("endDate"),
        "winner": winner,
        "volume": float(m.get("volume") or 0),
        "condition_id": m.get("conditionId"),
        "tokens": m.get("clobTokenIds"),
    }


def fetch_gamma_outcomes(gamma_dir, assets, start_date, end_date, series_ids=None):
    """Fetch resolved 5m event winners from Gamma for each day in the range."""
    os.makedirs(gamma_dir, exist_ok=True)
    d0 = dt.date.fromisoformat(start_date)
    d1 = dt.date.fromisoformat(end_date)
    days = []
    d = d0
    while d <= d1:
        days.append(d.isoformat())
        d += dt.timedelta(days=1)

    def fetch_day(asset, day):
        sid = (series_ids or SERIES_IDS)[asset]
        out = []
        off = 0
        while True:
            evs = http_get_json(GAMMA_URL + "/events", {
                "series_id": sid, "closed": "true", "limit": 100, "offset": off,
                "end_date_min": f"{day}T00:00:00Z", "end_date_max": f"{day}T23:59:59Z",
                "order": "endDate", "ascending": "true",
            })
            if not evs:
                break
            for ev in evs:
                rec = parse_gamma_event(ev)
                if rec and rec["slug"]:
                    out.append(rec)
            off += len(evs)
            if len(evs) < 100:
                break
        return out

    for asset in assets:
        path = os.path.join(gamma_dir, asset + ".jsonl")
        have = set()
        if os.path.exists(path):
            for l in open(path):
                try:
                    have.add(json.loads(l)["slug"])
                except Exception:
                    pass
        results = {}
        with concurrent.futures.ThreadPoolExecutor(max_workers=4) as ex:
            futs = {ex.submit(fetch_day, asset, d): d for d in days}
            for fut in concurrent.futures.as_completed(futs):
                try:
                    for r in fut.result():
                        if r["slug"] not in have:
                            results[r["slug"]] = r
                except Exception as e:
                    print(f"gamma fetch error {asset}: {e}")
        with open(path, "a") as fh:
            for r in results.values():
                fh.write(json.dumps(r) + "\n")
                have.add(r["slug"])
        print(f"gamma outcomes {asset}: +{len(results)} total {len(have)}")


def load_gamma_outcomes(gamma_dir, asset):
    path = os.path.join(gamma_dir, asset + ".jsonl")
    out = {}
    if not os.path.exists(path):
        return out
    for l in open(path):
        try:
            r = json.loads(l)
            start = int(r["slug"].rsplit("-", 1)[1])
        except Exception:
            continue
        out[start] = r
    return out


def _fetch_market_trades_near(condition_id, start, cap_pages=15):
    cur = None
    near = []
    pages = 0
    total = 0
    while pages < cap_pages:
        params = {"condition": condition_id, "limit": 500}
        if cur:
            params["cursor"] = cur
        try:
            data = http_get_json(DATA_API + "/trades", params, timeout=30)
        except Exception:
            return near, pages, total, "err"
        d = data.get("data") or []
        if not d:
            break
        pages += 1
        total += len(d)
        for t in d:
            if int(t.get("timestamp") or 0) >= start:
                near.append(t)
        oldest = int(d[-1]["timestamp"])
        pg = data.get("pagination") or {}
        if not pg.get("has_more") or oldest < start:
            break
        cur = pg.get("next_cursor")
        if not cur:
            break
        time.sleep(0.03)
    return near, pages, total, "ok"


def _ask_obs(trades, start, side, window_sec):
    vals = []
    for t in trades:
        dt_s = int(t["timestamp"]) - start
        if dt_s < 0 or dt_s > window_sec:
            continue
        out, s = t.get("outcome"), t.get("side")
        p, sz = float(t.get("price") or 0), float(t.get("size") or 0)
        ask = None
        if side == "Up":
            if out == "Up" and s == "BUY":
                ask = p
            elif out == "Down" and s == "SELL":
                ask = 1.0 - p
        else:
            if out == "Down" and s == "BUY":
                ask = p
            elif out == "Up" and s == "SELL":
                ask = 1.0 - p
        if ask is not None and 0 < ask < 1:
            vals.append((dt_s, ask, sz, out, s))
    return vals


def summarize_trade_asks(sig, near):
    start, side = sig["start"], sig["side"]
    row = dict(sig)
    row["near_trade_count"] = len(near)
    for w in (5, 30, 60):
        obs = _ask_obs(near, start, side, w)
        asks = [x[1] for x in obs]
        ws = [x[2] for x in obs]
        row[f"n_ask_{w}s"] = len(obs)
        row[f"ask_med_{w}s"] = round(statistics.median(asks), 5) if asks else None
        row[f"ask_vwap_{w}s"] = round(sum(a * z for a, z in zip(asks, ws)) / sum(ws), 5) if ws and sum(ws) > 0 else None
        row[f"ask_min_{w}s"] = round(min(asks), 5) if asks else None
        row[f"ask_max_{w}s"] = round(max(asks), 5) if asks else None
        row[f"ask_first_{w}s"] = round(asks[0], 5) if asks else None
        row[f"ask_vol_{w}s"] = round(sum(ws), 3) if ws else 0.0
        direct = [x for x in obs if (side == "Up" and x[3] == "Up" and x[4] == "BUY") or
                  (side == "Down" and x[3] == "Down" and x[4] == "BUY")]
        row[f"direct_n_{w}s"] = len(direct)
        row[f"direct_first_{w}s"] = round(direct[0][1], 5) if direct else None
        row[f"direct_vwap_{w}s"] = round(sum(x[1] * x[2] for x in direct) / sum(x[2] for x in direct), 5) if direct and sum(x[2] for x in direct) > 0 else None
    return row


def sample_trade_asks(klines_dir, gamma_dir, asks_dir, assets, n_per_asset, seed=7, months=None):
    os.makedirs(asks_dir, exist_ok=True)
    for asset in assets:
        sym = SYMBOLS[asset]
        bars = load_perp_klines(klines_dir, sym)
        rsi = rsi_wilder_map(bars)
        outcomes = load_gamma_outcomes(gamma_dir, asset)
        signals = []
        for start, rec in sorted(outcomes.items()):
            if rec.get("winner") not in ("Up", "Down"):
                continue
            if months and utc_month(start) not in months:
                continue
            side, rv = signal_for_window_start(rsi, start)
            if not side:
                continue
            signals.append({
                "asset": asset, "start": start, "side": side, "rsi": round(rv, 2),
                "winner": rec["winner"], "condition_id": rec["condition_id"],
                "slug": rec["slug"], "volume": rec.get("volume", 0),
            })
        path = os.path.join(asks_dir, asset + ".jsonl")
        have = {}
        if os.path.exists(path):
            for l in open(path):
                try:
                    r = json.loads(l)
                    have[r["start"]] = r
                except Exception:
                    pass
        todo = [s for s in signals if s["start"] not in have]
        if len(todo) > n_per_asset:
            random.Random(seed).shuffle(todo)
            todo = todo[:n_per_asset]
        print(f"trade asks {asset}: signals={len(signals)} cached={len(have)} fetching={len(todo)}")
        if not todo:
            continue
        rows = []
        with concurrent.futures.ThreadPoolExecutor(max_workers=4) as ex:
            futs = {ex.submit(_fetch_market_trades_near, s["condition_id"], s["start"]): s for s in todo}
            for fut in concurrent.futures.as_completed(futs):
                s = futs[fut]
                try:
                    near, pages, total, status = fut.result()
                    row = summarize_trade_asks(s, near)
                    row.update({"pages": pages, "market_trades_total": total, "fetch_status": status})
                    rows.append(row)
                except Exception as e:
                    print(f"trade sample error {asset}/{s['start']}: {e}")
        with open(path, "a") as fh:
            for r in rows:
                fh.write(json.dumps(r) + "\n")
        print(f"trade asks {asset}: wrote {len(rows)}")


def load_trade_asks(asks_dir, asset):
    path = os.path.join(asks_dir, asset + ".jsonl")
    out = []
    if os.path.exists(path):
        for l in open(path):
            try:
                out.append(json.loads(l))
            except Exception:
                pass
    return out


# --------------------------------------------------------------------------- #
# Core replays
# --------------------------------------------------------------------------- #

def binance_direction(klines, start):
    row = klines.get(int(start) * 1000)
    if not row:
        return None
    o, c = row
    return "Up" if c >= o else "Down"


def replay_official(klines_dir, gamma_dir, assets, period_start=None, period_end=None):
    """RSI signal vs official Polymarket winner (large sample, no entry price)."""
    out = {}
    for asset in assets:
        bars = load_perp_klines(klines_dir, SYMBOLS[asset])
        rsi = rsi_wilder_map(bars)
        outcomes = load_gamma_outcomes(gamma_dir, asset)
        stats = {
            "asset": asset, "gamma_windows": len(outcomes), "signals": 0,
            "binance_dir_win": 0, "official_win": 0, "match": 0,
            "by_month": {}, "by_side": {}, "by_regime": {},
        }
        all_months = defaultdict(lambda: {"n": 0, "official_wins": 0, "binance_wins": 0, "match": 0})
        by_side = defaultdict(lambda: {"n": 0, "official_wins": 0})
        by_regime = defaultdict(lambda: {"n": 0, "official_wins": 0, "binance_wins": 0, "match": 0})
        by_regime_month = defaultdict(lambda: {"n": 0, "official_wins": 0})
        matches = 0
        both = 0
        for start, rec in sorted(outcomes.items()):
            if rec.get("winner") not in ("Up", "Down"):
                continue
            if period_start and start < int(period_start):
                continue
            if period_end and start >= int(period_end):
                continue
            side, rv = signal_for_window_start(rsi, start)
            if not side:
                continue
            bdir = binance_direction(bars, start)
            if bdir is None:
                continue
            stats["signals"] += 1
            ow = (rec["winner"] == side)
            bw = (bdir == side)
            stats["official_win"] += ow
            stats["binance_dir_win"] += bw
            stats["match"] += (bdir == rec["winner"])
            matches += (bdir == rec["winner"])
            both += 1
            reg = resolution_regime(start)
            br = by_regime[reg]
            br["n"] += 1
            br["official_wins"] += ow
            br["binance_wins"] += bw
            br["match"] += (bdir == rec["winner"])
            rm = by_regime_month[(reg, utc_month(start))]
            rm["n"] += 1
            rm["official_wins"] += ow
            m = utc_month(start)
            am = all_months[m]
            am["n"] += 1
            am["official_wins"] += ow
            am["binance_wins"] += bw
            am["match"] += (bdir == rec["winner"])
            bs = by_side[side]
            bs["n"] += 1
            bs["official_wins"] += ow
        n = stats["signals"]
        stats["binance_dir_win_rate"] = stats["binance_dir_win"] / n if n else 0
        stats["official_win_rate"] = stats["official_win"] / n if n else 0
        stats["binance_official_match_rate"] = matches / both if both else 0
        stats["official_ci_low"], stats["official_ci_high"] = wilson_ci(stats["official_win"], n)
        stats["by_month"] = {
            m: {
                "n": v["n"],
                "official_win_rate": v["official_wins"] / v["n"] if v["n"] else 0,
                "binance_dir_win_rate": v["binance_wins"] / v["n"] if v["n"] else 0,
                "binance_official_match_rate": v["match"] / v["n"] if v["n"] else 0,
            } for m, v in sorted(all_months.items())
        }
        stats["by_side"] = {
            k: {"n": v["n"], "official_win_rate": v["official_wins"] / v["n"] if v["n"] else 0}
            for k, v in by_side.items()
        }
        stats["by_regime"] = {}
        for k, v in sorted(by_regime.items()):
            n = v["n"]
            stats["by_regime"][k] = {
                "n": n,
                "official_win_rate": v["official_wins"] / n if n else 0,
                "official_ci_low": wilson_ci(v["official_wins"], n)[0],
                "official_ci_high": wilson_ci(v["official_wins"], n)[1],
                "binance_dir_win_rate": v["binance_wins"] / n if n else 0,
                "binance_official_match_rate": v["match"] / n if n else 0,
            }
        stats["by_regime_month"] = {
            f"{reg}|{month}": {
                "n": v["n"],
                "official_win_rate": v["official_wins"] / v["n"] if v["n"] else 0,
            } for (reg, month), v in sorted(by_regime_month.items())
        }
        out[asset] = stats
    return out


def replay_1m_variant(klines_1m_dir, klines_5m_dir, gamma_dir, assets):
    """Sensitivity: Wilder RSI(7) on 1m closes at the 5m boundary, same rule
    (RSI<=30 -> Up, RSI>=70 -> Down, hold to official Polymarket winner)."""
    out = {}
    for asset in assets:
        bars1 = load_perp_klines_1m(klines_1m_dir, SYMBOLS[asset])
        rsi1 = rsi_wilder_map_1m_at_5m_boundary(bars1)
        bars5 = load_perp_klines(klines_5m_dir, SYMBOLS[asset])
        outcomes = load_gamma_outcomes(gamma_dir, asset)
        by_reg = defaultdict(lambda: {"n": 0, "official_wins": 0, "binance_wins": 0, "match": 0})
        for start, rec in sorted(outcomes.items()):
            if rec.get("winner") not in ("Up", "Down"):
                continue
            side, rv = signal_for_window_start_1m(rsi1, start)
            if not side:
                continue
            bdir = binance_direction(bars5, start)
            if bdir is None:
                continue
            reg = resolution_regime(start)
            d = by_reg[reg]
            d["n"] += 1
            d["official_wins"] += (rec["winner"] == side)
            d["binance_wins"] += (bdir == side)
            d["match"] += (bdir == rec["winner"])
        out[asset] = {}
        for reg, v in sorted(by_reg.items()):
            n = v["n"]
            out[asset][reg] = {
                "n": n,
                "official_win_rate": v["official_wins"] / n if n else 0,
                "official_ci_low": wilson_ci(v["official_wins"], n)[0],
                "official_ci_high": wilson_ci(v["official_wins"], n)[1],
                "binance_dir_win_rate": v["binance_wins"] / n if n else 0,
                "binance_official_match_rate": v["match"] / n if n else 0,
            }
    return out


def load_gamma_outcomes_15m(gamma15m_dir, asset):
    path = os.path.join(gamma15m_dir, asset + ".jsonl")
    out = {}
    if not os.path.exists(path):
        return out
    for l in open(path):
        try:
            r = json.loads(l)
            start = int(r["slug"].rsplit("-", 1)[1])
            out[start] = r
        except Exception:
            continue
    return out


def replay_15m(klines_dir, gamma15m_dir, assets):
    """Supplementary 15m-market check (current regime): variant A applies the
    same 5m-close RSI(7) signal at 15m window starts; variant B uses RSI(7) on
    Binance 15m bars aggregated from perp 5m bars and enters the next 15m
    Polymarket market. Official winner always comes from Gamma."""
    out = {}
    for asset in assets:
        bars5 = load_perp_klines(klines_dir, SYMBOLS[asset])
        rsi5 = rsi_wilder_map(bars5)
        bars15 = {}
        for t in sorted(bars5):
            if t % 900_000 != 0:
                continue
            if (t + 300_000) in bars5 and (t + 600_000) in bars5:
                bars15[t] = (bars5[t][0], bars5[t + 600_000][1])
        rsi15 = rsi_wilder_map(bars15)
        outcomes = load_gamma_outcomes_15m(gamma15m_dir, asset)
        stats = {
            "5m_rsi_at_15m_boundary": {"n": 0, "official_wins": 0, "binance_wins": 0, "match": 0},
            "15m_rsi_next_15m": {"n": 0, "official_wins": 0, "binance_wins": 0, "match": 0},
        }
        for start, rec in sorted(outcomes.items()):
            if rec.get("winner") not in ("Up", "Down"):
                continue
            if start * 1000 not in bars5 or (start + 600) * 1000 not in bars5:
                continue
            o = bars5[start * 1000][0]
            c = bars5[(start + 600) * 1000][1]
            bdir = "Up" if c >= o else "Down"
            side_a, _ = signal_for_window_start(rsi5, start)
            if side_a:
                d = stats["5m_rsi_at_15m_boundary"]
                d["n"] += 1
                d["official_wins"] += (rec["winner"] == side_a)
                d["binance_wins"] += (bdir == side_a)
                d["match"] += (bdir == rec["winner"])
            rv_b = rsi15.get((start - 900) * 1000)
            if rv_b is not None:
                side_b = "Up" if rv_b <= 30 else ("Down" if rv_b >= 70 else None)
                if side_b:
                    d = stats["15m_rsi_next_15m"]
                    d["n"] += 1
                    d["official_wins"] += (rec["winner"] == side_b)
                    d["binance_wins"] += (bdir == side_b)
                    d["match"] += (bdir == rec["winner"])
        aout = {"windows": len(outcomes)}
        for k, v in stats.items():
            n = v["n"]
            aout[k] = {
                "n": n,
                "official_win_rate": v["official_wins"] / n if n else 0,
                "official_ci_low": wilson_ci(v["official_wins"], n)[0],
                "official_ci_high": wilson_ci(v["official_wins"], n)[1],
                "binance_dir_win_rate": v["binance_wins"] / n if n else 0,
                "binance_official_match_rate": v["match"] / n if n else 0,
            }
        out[asset] = aout
    return out


def binance_only_stats(klines_dir, assets, start_month="2025-12", end_month="2026-11"):
    """Reproduce the owner's Binance-only 12-month RSI(7) next-bar-direction
    figures (no Polymarket resolution involved)."""
    out = {}
    start_key = start_month
    end_key = end_month
    for asset in assets:
        bars = load_perp_klines(klines_dir, SYMBOLS[asset])
        rsi = rsi_wilder_map(bars)
        ts = sorted(bars)
        by_month = defaultdict(lambda: {"n": 0, "wins": 0})
        n = wins = 0
        for i in range(len(ts) - 1):
            rv = rsi.get(ts[i])
            if rv is None:
                continue
            side = "Up" if rv <= 30 else ("Down" if rv >= 70 else None)
            if not side:
                continue
            m = utc_month(ts[i + 1] // 1000)
            if not (start_key <= m <= end_key):
                continue
            o, c = bars[ts[i + 1]]
            win = (side == "Up" and c >= o) or (side == "Down" and c < o)
            n += 1
            wins += win
            by_month[m]["n"] += 1
            by_month[m]["wins"] += win
        out[asset] = {
            "period": f"{start_key}..{end_key}",
            "n": n, "wins": wins, "win_rate": wins / n if n else 0,
            "ci_low": wilson_ci(wins, n)[0], "ci_high": wilson_ci(wins, n)[1],
            "by_month": {m: {"n": v["n"], "win_rate": v["wins"] / v["n"] if v["n"] else 0}
                         for m, v in sorted(by_month.items())},
        }
    return out


def fee_per_share(asset, price):
    rate = FEE_RATE.get(asset, 0.01)
    return rate * price * (1.0 - price)


def trade_ask_analysis(klines_dir, gamma_dir, asks_dir, assets,
                       entry_fields=("ask_med_5s", "ask_vwap_5s", "direct_vwap_5s", "ask_med_30s")):
    """Net EV of RSI signals using historical trade-derived ask proxies."""
    res = {}
    for asset in assets:
        rows = load_trade_asks(asks_dir, asset)
        bars = load_perp_klines(klines_dir, SYMBOLS[asset])
        rsi = rsi_wilder_map(bars)
        # only rows whose signal still matches our RSI map (cache could be stale)
        valid = []
        for r in rows:
            side, rv = signal_for_window_start(rsi, r["start"])
            if side != r["side"] or resolution_regime(r["start"]) != "aug14_plus_twap60s":
                continue
            valid.append(r)
        aout = {"asset": asset, "sampled": len(rows), "valid": len(valid)}
        for field in entry_fields:
            vals = [r for r in valid if r.get(field) is not None]
            if not vals:
                continue
            ask = [r[field] for r in vals]
            aout[field + "_entry_dist"] = {
                "n": len(ask), "mean": mean(ask), "median": median(ask),
                "p10": percentile(ask, 0.10), "p25": percentile(ask, 0.25),
                "p75": percentile(ask, 0.75), "p90": percentile(ask, 0.90),
                "frac_le_50c": sum(1 for x in ask if x <= 0.50) / len(ask),
                "frac_le_52c": sum(1 for x in ask if x <= 0.52) / len(ask),
                "frac_le_55c": sum(1 for x in ask if x <= 0.55) / len(ask),
            }
            # calibration by ask bucket: is the fade side mispriced?
            edges = [(0.0, 0.45, "<=45c"), (0.45, 0.50, "45-50c"),
                     (0.50, 0.53, "50-53c"), (0.53, 0.56, "53-56c"),
                     (0.56, 0.60, "56-60c"), (0.60, 1.01, ">60c")]
            cal = {}
            for lo_e, hi_e, label in edges:
                sub = [r for r in vals if lo_e < r[field] <= hi_e]
                if not sub:
                    continue
                s_ask = mean([r[field] for r in sub])
                s_win = mean([1.0 if r["winner"] == r["side"] else 0.0 for r in sub])
                fee_new = mean([fee_per_share(asset, r[field]) for r in sub])
                cal[label] = {
                    "n": len(sub), "avg_ask": s_ask, "win_rate": s_win,
                    "gross_edge_win_minus_ask": s_win - s_ask,
                    "net_ev_new": s_win / (s_ask + fee_new) - 1.0 if s_ask + fee_new > 0 else 0.0,
                }
            aout[field + "_calibration"] = cal
            wins = [r["winner"] == r["side"] for r in vals]
            # per-trade return per $1 stake after taker fee, with 0% or Gold 10% rebate
            for rebate_name, rebate in TAKER_REBATE_TIERS.items():
                rets = []
                for r, w in zip(vals, wins):
                    p = r[field]
                    cost_ps = p + fee_per_share(asset, p) * (1.0 - rebate)
                    payout = 1.0 if w else 0.0
                    rets.append(payout / cost_ps - 1.0)
                n = len(vals)
                k = sum(wins)
                lo, hi = bootstrap_mean_ci(rets)
                aout[field + "_" + rebate_name] = {
                    "n": n, "wins": k,
                    "win_rate": k / n,
                    "win_ci_low": wilson_ci(k, n)[0],
                    "win_ci_high": wilson_ci(k, n)[1],
                    "avg_ask": mean(ask),
                    "median_ask": median(ask),
                    "ask_p10": percentile(ask, 0.10),
                    "ask_p90": percentile(ask, 0.90),
                    "avg_fee_per_share": mean([fee_per_share(asset, p) for p in ask]),
                    "ev_per_dollar_stake": mean(rets),
                    "ev_ci_low": lo,
                    "ev_ci_high": hi,
                    "gross_win_rate_edge_vs_avg_ask": k / n - mean(ask),
                    "dollar_ev_10": 10.0 * mean(rets),
                    "dollar_ev_50": 50.0 * mean(rets),
                    "dollar_ev_100": 100.0 * mean(rets),
                }
        # monthly realized EV using ask_med_5s
        mrows = [r for r in valid if r.get("ask_med_5s") is not None]
        by_month = {}
        for month in sorted(set(utc_month(r["start"]) for r in mrows)):
            sub = [r for r in mrows if utc_month(r["start"]) == month]
            s_ask = [r["ask_med_5s"] for r in sub]
            s_win = [r["winner"] == r["side"] for r in sub]
            rets = []
            for r, w in zip(sub, s_win):
                p = r["ask_med_5s"]
                cost = p + fee_per_share(asset, p)
                rets.append((1.0 if w else 0.0) / cost - 1.0 if cost > 0 else 0.0)
            if s_win:
                by_month[month] = {
                    "n": len(sub), "avg_ask": mean(s_ask),
                    "win_rate": mean([1.0 if w else 0.0 for w in s_win]),
                    "ev_per_dollar_stake_new": mean(rets),
                }
        aout["by_month"] = by_month
        res[asset] = aout
    return res


def pooled_trade_ask_analysis(klines_dir, gamma_dir, asks_dir, assets, field="ask_med_5s"):
    """Pooled historical trade-ask replay using asset-specific fee rates."""
    rows = []
    for asset in assets:
        bars = load_perp_klines(klines_dir, SYMBOLS[asset])
        rsi = rsi_wilder_map(bars)
        for r in load_trade_asks(asks_dir, asset):
            side, _ = signal_for_window_start(rsi, r["start"])
            if side != r["side"] or r.get(field) is None or resolution_regime(r["start"]) != "aug14_plus_twap60s":
                continue
            rr = dict(r)
            rr["fee_new_ps"] = fee_per_share(asset, r[field])
            rows.append(rr)
    if not rows:
        return {"n": 0}
    asks = [r[field] for r in rows]
    wins = [r["winner"] == r["side"] for r in rows]
    out = {
        "field": field, "n": len(rows), "wins": sum(wins),
        "win_rate": mean([1.0 if w else 0.0 for w in wins]),
        "avg_ask": mean(asks), "median_ask": median(asks),
        "p10": percentile(asks, 0.10), "p90": percentile(asks, 0.90),
        "frac_le_52c": sum(1 for a in asks if a <= 0.52) / len(asks),
    }
    for label, rebate in TAKER_REBATE_TIERS.items():
        rets = []
        for r, w in zip(rows, wins):
            a = r[field]
            cost = a + r["fee_new_ps"] * (1.0 - rebate)
            rets.append((1.0 if w else 0.0) / cost - 1.0 if cost > 0 else 0.0)
        lo, hi = bootstrap_mean_ci(rets)
        out[label] = {
            "ev_per_dollar_stake": mean(rets),
            "ev_ci_low": lo, "ev_ci_high": hi,
            "dollar_ev_10": 10.0 * mean(rets),
            "dollar_ev_50": 50.0 * mean(rets),
            "dollar_ev_100": 100.0 * mean(rets),
        }
    by_month = {}
    for month in sorted(set(utc_month(r["start"]) for r in rows)):
        sub = [r for r in rows if utc_month(r["start"]) == month]
        rets = []
        for r in sub:
            a = r[field]
            cost = a + r["fee_new_ps"]
            rets.append((1.0 if r["winner"] == r["side"] else 0.0) / cost - 1.0 if cost > 0 else 0.0)
        by_month[month] = {
            "n": len(sub), "avg_ask": mean([r[field] for r in sub]),
            "win_rate": mean([1.0 if r["winner"] == r["side"] else 0.0 for r in sub]),
            "ev_per_dollar_stake_new": mean(rets),
        }
    out["by_month"] = by_month
    return out


def trade_ask_analysis_15m(klines_dir, gamma15m_dir, asks15m_dir, assets, field="ask_med_5s"):
    """Variant-A 15m entry-ask/EV check using cached historical trade prints."""
    res = {}
    for asset in assets:
        bars5 = load_perp_klines(klines_dir, SYMBOLS[asset])
        rsi5 = rsi_wilder_map(bars5)
        path = os.path.join(asks15m_dir, asset + ".jsonl")
        if not os.path.exists(path):
            continue
        rows = []
        for l in open(path):
            try:
                r = json.loads(l)
            except Exception:
                continue
            side, _ = signal_for_window_start(rsi5, r["start"])
            if side != r["side"] or r.get(field) is None:
                continue
            rows.append(r)
        if not rows:
            continue
        asks = [r[field] for r in rows]
        wins = [r["winner"] == r["side"] for r in rows]
        aout = {
            "asset": asset, "n": len(rows), "wins": sum(wins),
            "win_rate": mean([1.0 if w else 0.0 for w in wins]),
            "avg_ask": mean(asks), "median_ask": median(asks),
            "p10": percentile(asks, 0.10), "p90": percentile(asks, 0.90),
            "frac_le_52c": sum(1 for a in asks if a <= 0.52) / len(asks),
        }
        for label, rebate in TAKER_REBATE_TIERS.items():
            rets = []
            for r, w in zip(rows, wins):
                a = r[field]
                cost = a + fee_per_share(asset, a) * (1.0 - rebate)
                rets.append((1.0 if w else 0.0) / cost - 1.0 if cost > 0 else 0.0)
            lo, hi = bootstrap_mean_ci(rets)
            aout[label] = {
                "ev_per_dollar_stake": mean(rets),
                "ev_ci_low": lo, "ev_ci_high": hi,
                "dollar_ev_10": 10.0 * mean(rets),
                "dollar_ev_50": 50.0 * mean(rets),
                "dollar_ev_100": 100.0 * mean(rets),
            }
        res[asset] = aout
    return res


def fixed_price_sensitivity(official, assets, prices=(0.50, 0.51, 0.52, 0.54)):
    """Break-even and expected EV per $1 stake at fixed entry prices using the
    full current-regime official win rates (independent of entry-ask sample)."""
    out = {}
    for asset in assets:
        reg = official[asset]["by_regime"].get("aug14_plus_twap60s")
        if not reg:
            continue
        p = reg["official_win_rate"]
        aout = {"official_win_rate": p, "n": reg["n"], "prices": {}}
        for price in prices:
            row = {}
            for label, rebate in TAKER_REBATE_TIERS.items():
                cost = price + fee_per_share(asset, price) * (1.0 - rebate)
                row[label] = {
                    "break_even_win_rate": cost,
                    "ev_per_dollar_stake": p / cost - 1.0 if cost > 0 else 0.0,
                    "dollar_ev_10": 10.0 * (p / cost - 1.0) if cost > 0 else 0.0,
                }
            aout["prices"][f"{price:.2f}"] = row
        out[asset] = aout
    return out


def write_markdown(result, path):
    """Write the main result tables as Markdown for the report."""
    assets = result.get("assets", [])
    L = []
    A = L.append
    A("# RSI(7) extreme fade replay — generated tables\n")
    A(f"Generated: {result.get('generated_at')}\n")
    if result.get("binance_only"):
        A("## Binance-only RSI(7) next-bar direction (reproducing owner facts)\n")
        A("| asset | period | n | win rate | 95% CI | months >50% |")
        A("|---|---|---:|---:|---|---:|")
        for a in assets:
            s = result["binance_only"][a]
            mpos = sum(1 for v in s["by_month"].values() if v["win_rate"] > 0.5)
            A(f"| {a.upper()} | {s['period']} | {s['n']} | {s['win_rate']*100:.2f}% | "
              f"[{s['ci_low']*100:.2f}, {s['ci_high']*100:.2f}] | {mpos}/{len(s['by_month'])} |")
        A("")
    if result.get("official_replay"):
        A("## Official Polymarket winner vs RSI(7) signal, by resolution regime\n")
        A("| asset | regime | n | official win | 95% CI | Binance dir win | Binance→official match |")
        A("|---|---|---:|---:|---|---:|---:|")
        for a in assets:
            for reg, s in result["official_replay"][a].get("by_regime", {}).items():
                A(f"| {a.upper()} | {reg} | {s['n']} | {s['official_win_rate']*100:.2f}% | "
                  f"[{s['official_ci_low']*100:.2f}, {s['official_ci_high']*100:.2f}] | "
                  f"{s['binance_dir_win_rate']*100:.2f}% | {s['binance_official_match_rate']*100:.1f}% |")
        A("")
        A("### Current 60s-TWAP regime monthly official win rate\n")
        A("| asset | month | n | official win |")
        A("|---|---|---:|---:|")
        for a in assets:
            for key, v in result["official_replay"][a].get("by_regime_month", {}).items():
                reg, mon = key.split("|")
                if reg == "aug14_plus_twap60s":
                    A(f"| {a.upper()} | {mon} | {v['n']} | {v['official_win_rate']*100:.2f}% |")
        A("")
    if result.get("trade_ask_analysis"):
        A("## Historical trade-tape entry ask and realized EV (ask_med_5s, first 5s)\n")
        A("| asset | n | avg ask | median | p10–p90 | win rate | EV/$1 (new 0%) | EV/$1 (Gold 10% rebate) |")
        A("|---|---:|---:|---:|---|---:|---:|---:|")
        for a in assets:
            t = result["trade_ask_analysis"][a].get("ask_med_5s_new")
            dist = result["trade_ask_analysis"][a].get("ask_med_5s_entry_dist")
            g = result["trade_ask_analysis"][a].get("ask_med_5s_gold")
            if t and dist and g:
                A(f"| {a.upper()} | {t['n']} | {t['avg_ask']:.3f} | {t['median_ask']:.3f} | "
                  f"{dist['p10']:.3f}-{dist['p90']:.3f} | {t['win_rate']*100:.2f}% | "
                  f"{t['ev_per_dollar_stake']*100:.2f}% [{t['ev_ci_low']*100:.1f},{t['ev_ci_high']*100:.1f}] | "
                  f"{g['ev_per_dollar_stake']*100:.2f}% |")
        p = result.get("trade_ask_pooled", {})
        if p.get("n"):
            A(f"| pooled | {p['n']} | {p['avg_ask']:.3f} | {p['median_ask']:.3f} | "
              f"{p['p10']:.3f}-{p['p90']:.3f} | {p['win_rate']*100:.2f}% | "
              f"{p['new']['ev_per_dollar_stake']*100:.2f}% [{p['new']['ev_ci_low']*100:.1f},{p['new']['ev_ci_high']*100:.1f}] | "
              f"{p['gold']['ev_per_dollar_stake']*100:.2f}% |")
        A("")
    if result.get("fixed_price_sensitivity"):
        A("## Fixed entry price sensitivity using full current-regime official win rate\n")
        A("| asset | entry | break-even win (new) | EV/$1 new | EV/$1 Gold | $10 EV new |")
        A("|---|---:|---:|---:|---:|---:|")
        for a in assets:
            for price, row in result["fixed_price_sensitivity"][a].get("prices", {}).items():
                A(f"| {a.upper()} | {price} | {row['new']['break_even_win_rate']*100:.2f}% | "
                  f"{row['new']['ev_per_dollar_stake']*100:.2f}% | {row['gold']['ev_per_dollar_stake']*100:.2f}% | "
                  f"${row['new']['dollar_ev_10']:.3f} |")
        A("")
    if result.get("rsi_1m_variant"):
        A("## 1m RSI(7) variant at 5m boundaries (current 60s-TWAP regime)\n")
        A("| asset | n | official win | 95% CI | Binance dir win | match |")
        A("|---|---:|---:|---|---:|---:|")
        for a in assets:
            s = result["rsi_1m_variant"][a].get("aug14_plus_twap60s")
            if s:
                A(f"| {a.upper()} | {s['n']} | {s['official_win_rate']*100:.2f}% | "
                  f"[{s['official_ci_low']*100:.2f}, {s['official_ci_high']*100:.2f}] | "
                  f"{s['binance_dir_win_rate']*100:.2f}% | {s['binance_official_match_rate']*100:.1f}% |")
        A("")
    if result.get("replay_15m"):
        A("## 15m-market supplementary check (current 60s-TWAP regime)\n")
        A("| asset | variant | n | official win | 95% CI | Binance 15m dir | match |")
        A("|---|---|---:|---:|---|---:|---:|")
        for a in assets:
            for var in ("5m_rsi_at_15m_boundary", "15m_rsi_next_15m"):
                s = result["replay_15m"][a].get(var)
                if s:
                    A(f"| {a.upper()} | {var} | {s['n']} | {s['official_win_rate']*100:.2f}% | "
                      f"[{s['official_ci_low']*100:.2f}, {s['official_ci_high']*100:.2f}] | "
                      f"{s['binance_dir_win_rate']*100:.2f}% | {s['binance_official_match_rate']*100:.1f}% |")
        A("")
    if result.get("trade_ask_analysis_15m"):
        A("### 15m trade-tape entry ask and realized EV (variant A, ask_med_5s)\n")
        A("| asset | n | avg ask | median | p10–p90 | win rate | EV/$1 new [95% CI] | EV/$1 Gold |")
        A("|---|---:|---:|---:|---|---:|---|---:|")
        for a in assets:
            t = result["trade_ask_analysis_15m"].get(a)
            if t:
                A(f"| {a.upper()} | {t['n']} | {t['avg_ask']:.3f} | {t['median_ask']:.3f} | "
                  f"{t['p10']:.3f}-{t['p90']:.3f} | {t['win_rate']*100:.2f}% | "
                  f"{t['new']['ev_per_dollar_stake']*100:.2f}% "
                  f"[{t['new']['ev_ci_low']*100:.1f},{t['new']['ev_ci_high']*100:.1f}] | "
                  f"{t['gold']['ev_per_dollar_stake']*100:.2f}% |")
        A("")
    if result.get("capture_replay"):
        A("## Captured-book replay by entry lag\n")
        A("| lag | n | win | avg best ask | median top size | clip $10 EV/$1 | clip $50 EV/$1 | clip $100 EV/$1 |")
        A("|---|---:|---:|---:|---:|---:|---:|---:|")
        for lag, s in result["capture_replay"]["summary"].items():
            r = s.get("all", {})
            if not r.get("n"):
                continue
            A(f"| {lag}s | {r['n']} | {r['win_rate']*100:.1f}% | {r['avg_best_ask']:.3f} | "
              f"{r['median_top_size']:.1f} | {r.get('clip_10',{}).get('ev_per_dollar_stake',0)*100:.2f}% | "
              f"{r.get('clip_50',{}).get('ev_per_dollar_stake',0)*100:.2f}% | "
              f"{r.get('clip_100',{}).get('ev_per_dollar_stake',0)*100:.2f}% |")
        A("")
    A("")
    open(path, "w").write("\n".join(L))


def read_capture_markets(db_path, dur_label="5m"):
    """Read captured markets of one duration from a pmstudy SQLite DB."""
    if not os.path.exists(db_path):
        return []
    con = sqlite3.connect(f"file:{db_path}?mode=ro", uri=True)
    con.row_factory = sqlite3.Row
    resolutions = {}
    try:
        for r in con.execute("SELECT slug,winner FROM resolutions"):
            if r["winner"]:
                resolutions[r["slug"]] = r["winner"]
    except Exception:
        pass
    markets = []
    for r in con.execute(
        "SELECT slug,asset,dur_label,start_unix,end_unix,up_token,down_token,fee_rate,tick_size,"
        "min_order,COALESCE(winner,'') AS market_winner FROM markets ORDER BY start_unix"
    ):
        if r["dur_label"] != dur_label:
            continue
        m = dict(r)
        m["winner"] = resolutions.get(m["slug"]) or m.get("market_winner") or ""
        m["db"] = db_path
        markets.append(m)
    con.close()
    return markets


def _book_sample_at(con, slug, start_ms, required_before_ms=None, max_wait_ms=20000):
    """Return the latest book sample at/after required_before_ms and within
    [start+? ...]; used for entry snapshots."""
    row = con.execute(
        "SELECT ts_ms,bid,bid_size,ask,ask_size,mid,spread,top_bids,top_asks,"
        "bid_depth_5c,ask_depth_5c,bid_usd_5c,ask_usd_5c,bid_levels,ask_levels "
        "FROM book_samples WHERE slug=? AND ts_ms>=? AND ts_ms<=? AND bid>0 AND ask>0 "
        "ORDER BY ts_ms LIMIT 1",
        (slug, required_before_ms, start_ms + max_wait_ms),
    ).fetchone()
    return row


def _clip_sweep(levels, clip_usd):
    """Sweep ask levels [[price,size],...] (ascending price) for a dollar clip.
    Returns (shares, avg_price, cost_no_fee, fee, levels_used, filled_usd_no_fee,
    exhausted)."""
    rem = float(clip_usd)
    shares = 0.0
    cost = 0.0
    fee = 0.0
    used = 0
    for price, size in levels:
        if rem <= 1e-9:
            break
        if price <= 0 or size <= 0:
            continue
        take_sh = min(size, rem / price)
        if take_sh <= 1e-12:
            break
        cost += take_sh * price
        shares += take_sh
        rem -= take_sh * price
        used += 1
    exhausted = rem > 1e-6
    return shares, (cost / shares if shares > 0 else 0.0), cost, fee, used, cost, exhausted


def _sweep_with_fee(asset, levels, clip_usd):
    rem = float(clip_usd)
    shares = 0.0
    cost = 0.0
    fee = 0.0
    used = 0
    for price, size in levels:
        if rem <= 1e-9:
            break
        if price <= 0 or size <= 0:
            continue
        take_sh = min(size, rem / price)
        if take_sh <= 1e-12:
            break
        cost += take_sh * price
        shares += take_sh
        fee += take_sh * fee_per_share(asset, price)
        rem -= take_sh * price
        used += 1
    return {
        "shares": shares, "avg_price": (cost / shares if shares > 0 else 0.0),
        "cost": cost, "fee": fee, "levels_used": used,
        "filled_usd": cost, "exhausted": rem > 1e-6,
    }


def capture_replay(db_paths, klines_dir, gamma_dir, lags=(0, 1, 2, 5), clips=(10, 50, 100),
                   dur_label="5m", gamma15m_dir=None):
    """Replay RSI signals on actual captured order books at the window start."""
    rsi_maps = {}
    for asset in ASSETS:
        rsi_maps[asset] = rsi_wilder_map(load_perp_klines(klines_dir, SYMBOLS[asset]))

    # index all captured markets by DB/asset
    records = []
    book_audit = []
    for db_path in db_paths:
        if not os.path.exists(db_path):
            continue
        con = sqlite3.connect(f"file:{db_path}?mode=ro", uri=True)
        con.row_factory = sqlite3.Row
        for m in read_capture_markets(db_path, dur_label=dur_label):
            asset = m["asset"]
            start = int(m["start_unix"])
            rv_map = rsi_maps.get(asset)
            if not rv_map:
                continue
            side, rv = signal_for_window_start(rv_map, start)
            winner = m["winner"]
            if not winner:
                # fall back to Gamma cache
                if dur_label == "15m" and gamma15m_dir:
                    rec = load_gamma_outcomes_15m(gamma15m_dir, asset).get(start)
                else:
                    rec = load_gamma_outcomes(gamma_dir, asset).get(start)
                if rec:
                    winner = rec.get("winner", "")
            # book audit: first snapshot at listing/pre-open vs near window start
            pre = con.execute(
                "SELECT ts_ms,ask,bid,ask_size,bid_size,top_asks,top_bids,ask_depth_5c,ask_usd_5c "
                "FROM book_samples WHERE slug=? AND bid>0 AND ask>0 ORDER BY ts_ms LIMIT 1",
                (m["slug"],),
            ).fetchone()
            if pre:
                asks_lv = json.loads(pre["top_asks"] or "[]")
                top_notional = asks_lv[0]["p"] * asks_lv[0]["s"] if asks_lv else pre["ask"] * pre["ask_size"]
                book_audit.append({
                    "asset": asset, "slug": m["slug"], "sample": "first",
                    "ask": pre["ask"], "top_notional": top_notional,
                    "depth_5c_usd": pre["ask_usd_5c"] or 0.0,
                })
            if not side or not winner:
                continue
            # entry snapshots at each lag
            for lag in lags:
                row = _book_sample_at(con, m["slug"], start * 1000, start * 1000 + lag * 1000)
                if not row:
                    continue
                top_bids = json.loads(row["top_bids"] or "[]")
                top_asks = json.loads(row["top_asks"] or "[]")
                if side == "Up":
                    levels = sorted([[float(x["p"]), float(x["s"])] for x in top_asks if x["p"] > 0 and x["s"] > 0])
                    best_ask = row["ask"]
                    top_size = row["ask_size"]
                    depth_5c = row["ask_depth_5c"]
                else:
                    # Down ask = 1 - Up bid; Up bids are descending, so Down asks ascending
                    levels = sorted([[1.0 - float(x["p"]), float(x["s"])] for x in top_bids if 0 < x["p"] < 1 and x["s"] > 0])
                    best_ask = 1.0 - row["bid"] if row["bid"] > 0 else None
                    top_size = row["bid_size"]
                    depth_5c = row["bid_depth_5c"]
                if best_ask is None or not levels:
                    continue
                rec = {
                    "db": db_path, "asset": asset, "slug": m["slug"], "start": start,
                    "side": side, "rsi": rv, "winner": winner, "win": winner == side,
                    "lag_sec": lag, "ts_offset_ms": row["ts_ms"] - start * 1000,
                    "best_ask": best_ask, "top_size": top_size,
                    "depth_5c_shares": depth_5c or 0.0,
                    "spread_frac": row["spread"] or 0.0,
                    "levels": levels,
                }
                for clip in clips:
                    sw = _sweep_with_fee(asset, levels, clip)
                    rec[f"clip_{clip}"] = sw
                records.append(rec)
        con.close()

    # summarize per asset/lag (plus pooled):
    summary = {}
    for lag in lags:
        rows = [r for r in records if r["lag_sec"] == lag]
        by_asset = {}
        for asset in sorted(set(r["asset"] for r in rows)):
            ar = [r for r in rows if r["asset"] == asset]
            by_asset[asset] = _summarize_capture_rows(ar, clips)
        summary[str(lag)] = {
            "all": _summarize_capture_rows(rows, clips),
            "by_asset": by_asset,
        }
    audit_summary = {}
    for asset in sorted(set(a["asset"] for a in book_audit)):
        ar = [a for a in book_audit if a["asset"] == asset]
        audit_summary[asset] = {
            "n": len(ar),
            "ask_median": median([a["ask"] for a in ar]),
            "ask_p10": percentile([a["ask"] for a in ar], 0.10),
            "ask_p90": percentile([a["ask"] for a in ar], 0.90),
            "top_notional_median": median([a["top_notional"] for a in ar]),
            "depth_5c_usd_median": median([a["depth_5c_usd"] for a in ar]),
        }
    return {"records": records, "summary": summary, "book_audit": audit_summary}


def _summarize_capture_rows(rows, clips):
    if not rows:
        return {"n": 0}
    n = len(rows)
    wins = sum(1 for r in rows if r["win"])
    wins_ci = wilson_ci(wins, n)
    out = {
        "n": n, "wins": wins, "win_rate": wins / n,
        "win_ci_low": wins_ci[0], "win_ci_high": wins_ci[1],
        "avg_best_ask": mean([r["best_ask"] for r in rows]),
        "median_best_ask": median([r["best_ask"] for r in rows]),
        "ask_p10": percentile([r["best_ask"] for r in rows], 0.10),
        "ask_p90": percentile([r["best_ask"] for r in rows], 0.90),
        "avg_top_size": mean([r["top_size"] for r in rows]),
        "median_top_size": median([r["top_size"] for r in rows]),
        "median_depth_5c_shares": median([r["depth_5c_shares"] for r in rows]),
        "frac_ask_le_52c": sum(1 for r in rows if r["best_ask"] <= 0.52) / n,
        "by_side": {},
        "by_asset_clips": {},
    }
    for side in ("Up", "Down"):
        sr = [r for r in rows if r["side"] == side]
        if sr:
            out["by_side"][side] = {
                "n": len(sr),
                "win_rate": sum(1 for r in sr if r["win"]) / len(sr),
                "avg_best_ask": mean([r["best_ask"] for r in sr]),
            }
    for clip in clips:
        # evaluate per-trade return per $1 actually deployed, net of taker fee at 0% rebate
        rets = []
        dollar_pnls = []
        dollar_pnls_gold = []
        partial = 0
        for r in rows:
            sw = r[f"clip_{clip}"]
            if sw["shares"] <= 0:
                continue
            if sw["exhausted"]:
                partial += 1
            cost = sw["cost"] + sw["fee"]
            payout = sw["shares"] if r["win"] else 0.0
            rets.append(payout / cost - 1.0 if cost > 0 else 0.0)
            dollar_pnls.append(payout - cost)
            cost_gold = sw["cost"] + sw["fee"] * 0.90
            dollar_pnls_gold.append(payout - cost_gold)
        lo, hi = bootstrap_mean_ci(rets)
        out[f"clip_{clip}"] = {
            "n": len(rets),
            "avg_entry_all_in": mean([(r[f"clip_{clip}"]["cost"] + r[f"clip_{clip}"]["fee"]) / r[f"clip_{clip}"]["shares"] for r in rows if r[f"clip_{clip}"]["shares"] > 0]),
            "avg_shares": mean([r[f"clip_{clip}"]["shares"] for r in rows]),
            "avg_cost_usd": mean([r[f"clip_{clip}"]["cost"] for r in rows if r[f"clip_{clip}"]["shares"] > 0]),
            "partial_top5_fraction": partial / len(rows),
            "ev_per_dollar_stake": mean(rets),
            "ev_ci_low": lo, "ev_ci_high": hi,
            "dollar_ev_per_trade": mean(dollar_pnls),
            "dollar_ev_per_trade_gold": mean(dollar_pnls_gold),
        }
        # Gold taker tier (10% fee rebate) equivalent
        rets_gold = []
        for r in rows:
            sw = r[f"clip_{clip}"]
            if sw["shares"] <= 0:
                continue
            cost = sw["cost"] + sw["fee"] * 0.90
            payout = sw["shares"] if r["win"] else 0.0
            rets_gold.append(payout / cost - 1.0 if cost > 0 else 0.0)
        out[f"clip_{clip}"]["ev_per_dollar_stake_gold"] = mean(rets_gold)
    return out


def available_capacity(records, lag=1, clips=(10, 50, 100)):
    rows = [r for r in records if r["lag_sec"] == lag]
    if not rows:
        return {}
    out = {"n": len(rows)}
    for clip in clips:
        ok = sum(1 for r in rows if not r[f"clip_{clip}"]["exhausted"])
        out[f"clip_{clip}_fillable_frac_top5"] = ok / len(rows)
    out["avg_fillable_top5_usd"] = mean([max(r[f"clip_100"]["filled_usd"], 0) for r in rows])
    return out


def capture_open_book_audit(db_paths, dur_label="5m", lag=1, clips=(10, 50, 100)):
    """Measure signal-time book depth/sweep over *all* captured markets of one
    duration (not only RSI signals): ask top notional, depth within 5c, and
    fill fraction/VWAP for $10/$50/$100 clips on Up asks and mirrored Down
    asks at start+lag."""
    rows = []
    for db_path in db_paths:
        if not os.path.exists(db_path):
            continue
        con = sqlite3.connect(f"file:{db_path}?mode=ro", uri=True)
        con.row_factory = sqlite3.Row
        for m in read_capture_markets(db_path, dur_label=dur_label):
            start = int(m["start_unix"])
            row = _book_sample_at(con, m["slug"], start * 1000, start * 1000 + lag * 1000)
            if not row:
                continue
            top_asks = json.loads(row["top_asks"] or "[]")
            top_bids = json.loads(row["top_bids"] or "[]")
            up_levels = sorted([[float(x["p"]), float(x["s"])] for x in top_asks if x["p"] > 0 and x["s"] > 0])
            dn_levels = sorted([[1.0 - float(x["p"]), float(x["s"])] for x in top_bids if 0 < x["p"] < 1 and x["s"] > 0])
            if not up_levels or row["bid"] <= 0:
                continue
            rec = {
                "db": db_path, "asset": m["asset"], "slug": m["slug"], "start": start,
                "lag_sec": lag,
                "up_best_ask": row["ask"], "up_top_size": row["ask_size"],
                "up_top_notional": up_levels[0][0] * up_levels[0][1],
                "up_depth_5c_shares": row["ask_depth_5c"] or 0,
                "up_depth_5c_usd": row["ask_usd_5c"] or 0,
                "down_best_ask": 1.0 - row["bid"], "down_top_size": row["bid_size"],
                "down_top_notional": dn_levels[0][0] * dn_levels[0][1] if dn_levels else 0,
                "down_depth_5c_shares": row["bid_depth_5c"] or 0,
                "down_depth_5c_usd": row["bid_usd_5c"] or 0,
            }
            for clip in clips:
                rec[f"up_clip_{clip}"] = _sweep_with_fee(m["asset"], up_levels, clip)
                rec[f"down_clip_{clip}"] = _sweep_with_fee(m["asset"], dn_levels, clip)
            rows.append(rec)
        con.close()
    if not rows:
        return {"n": 0}
    out = {"n": len(rows), "dur_label": dur_label, "lag_sec": lag}
    for side in ("up", "down"):
        asks = [r[f"{side}_best_ask"] for r in rows if r.get(f"{side}_best_ask") is not None]
        out[side] = {
            "n": len(asks),
            "best_ask_median": median(asks),
            "best_ask_p10": percentile(asks, 0.10),
            "best_ask_p90": percentile(asks, 0.90),
            "top_notional_median": median([r[f"{side}_top_notional"] for r in rows]),
            "depth_5c_usd_median": median([r[f"{side}_depth_5c_usd"] for r in rows]),
            "depth_5c_shares_median": median([r[f"{side}_depth_5c_shares"] for r in rows]),
            "clips": {},
        }
        for clip in clips:
            ok = [r[f"{side}_clip_{clip}"] for r in rows if not r[f"{side}_clip_{clip}"]["exhausted"]]
            allc = [r[f"{side}_clip_{clip}"] for r in rows]
            out[side]["clips"][str(clip)] = {
                "fillable_frac_top5": len(ok) / len(rows),
                "avg_entry_price_when_filled": mean([c["avg_price"] for c in ok]),
                "avg_fee_when_filled": mean([c["fee"] for c in ok]),
                "avg_shares_when_filled": mean([c["shares"] for c in ok]),
                "avg_filled_usd": mean([c["filled_usd"] for c in allc]),
            }
    return out


# --------------------------------------------------------------------------- #
# Reporting / CLI
# --------------------------------------------------------------------------- #

def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--assets", default="btc,eth,sol")
    ap.add_argument("--klines-dir", default="data/fade-rs7/klines")
    ap.add_argument("--klines1m-dir", default="data/fade-rs7/klines1m")
    ap.add_argument("--gamma-dir", default="data/fade-rs7/gamma")
    ap.add_argument("--gamma15m-dir", default="data/fade-rs7/gamma15m")
    ap.add_argument("--trade-asks-dir", default="data/fade-rs7/trade_asks")
    ap.add_argument("--trade-asks15m-dir", default="data/fade-rs7/trade_asks15m")
    ap.add_argument("--capture-db", action="append", default=[])
    ap.add_argument("--out", default="data/fade-rs7/report")
    ap.add_argument("--write-md", action="store_true")
    ap.add_argument("--fetch-gamma", nargs=3, metavar=("START", "END", "ASSETS"), default=None)
    ap.add_argument("--sample-trades", type=int, default=0)
    ap.add_argument("--sample-trades-months", default=None)
    ap.add_argument("--fetch-live-klines-end", default=None, help="YYY-MM-DD; fetch live perp 5m bars through now")
    args = ap.parse_args()
    assets = [a.strip() for a in args.assets.split(",") if a.strip()]
    os.makedirs(args.out, exist_ok=True)

    if args.fetch_gamma:
        start, end, mar = args.fetch_gamma
        fetch_gamma_outcomes(args.gamma_dir, [a.strip() for a in mar.split(",")], start, end)
    if args.sample_trades > 0:
        months = set(args.sample_trades_months.split(",")) if args.sample_trades_months else None
        sample_trade_asks(args.klines_dir, args.gamma_dir, args.trade_asks_dir, assets, args.sample_trades, months=months)
    if args.fetch_live_klines_end:
        end_d = dt.datetime.fromisoformat(args.fetch_live_klines_end).replace(tzinfo=dt.timezone.utc)
        now_ms = int(time.time() * 1000)
        start_ms = int((end_d - dt.timedelta(days=2)).timestamp() * 1000)
        # Fetch all six perp symbols so the capture replay (which covers every
        # asset in the capture DBs) has live RSI inputs too.
        for a in ASSETS:
            sym = SYMBOLS[a]
            n = fetch_live_perp_klines(sym, start_ms, now_ms, os.path.join(args.klines_dir, f"live-{sym}-5m.json"))
            print(f"live klines {sym}: {n} rows")

    official = replay_official(args.klines_dir, args.gamma_dir, assets)
    result = {
        "generated_at": dt.datetime.now(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "assets": assets,
        "binance_only": binance_only_stats(args.klines_dir, assets),
        "official_replay": official,
        "trade_ask_analysis": trade_ask_analysis(args.klines_dir, args.gamma_dir, args.trade_asks_dir, assets),
        "trade_ask_pooled": pooled_trade_ask_analysis(args.klines_dir, args.gamma_dir, args.trade_asks_dir, assets),
        "fixed_price_sensitivity": fixed_price_sensitivity(official, assets),
    }
    if os.path.isdir(args.klines1m_dir):
        result["rsi_1m_variant"] = replay_1m_variant(args.klines1m_dir, args.klines_dir, args.gamma_dir, assets)
    if os.path.isdir(args.gamma15m_dir):
        result["replay_15m"] = replay_15m(args.klines_dir, args.gamma15m_dir, assets)
    if os.path.isdir(args.trade_asks15m_dir):
        t15 = trade_ask_analysis_15m(args.klines_dir, args.gamma15m_dir, args.trade_asks15m_dir, assets)
        if t15:
            result["trade_ask_analysis_15m"] = t15
    if args.capture_db:
        cap = capture_replay(args.capture_db, args.klines_dir, args.gamma_dir)
        result["capture_replay"] = {"summary": cap["summary"], "book_audit": cap["book_audit"]}
        result["capture_capacity"] = available_capacity(cap["records"], lag=1)
        result["capture_open_books_5m"] = capture_open_book_audit(args.capture_db, dur_label="5m", lag=1)
        json.dump(cap["records"], open(os.path.join(args.out, "capture_records.json"), "w"), indent=1)
        if os.path.isdir(args.gamma15m_dir):
            cap15 = capture_replay(args.capture_db, args.klines_dir, args.gamma_dir,
                                   dur_label="15m", gamma15m_dir=args.gamma15m_dir)
            result["capture_replay_15m"] = {"summary": cap15["summary"], "book_audit": cap15["book_audit"]}
            result["capture_open_books_15m"] = capture_open_book_audit(args.capture_db, dur_label="15m", lag=1)
            json.dump(cap15["records"], open(os.path.join(args.out, "capture_records_15m.json"), "w"), indent=1)

    json.dump(result, open(os.path.join(args.out, "rs7_results.json"), "w"), indent=1)
    if args.write_md:
        write_markdown(result, os.path.join(args.out, "rs7_tables.md"))
    print(f"wrote {os.path.join(args.out, 'rs7_results.json')}")

    # concise console summary
    print("\n== Official Polymarket outcome replay (RSI7 fade) ==")
    for a in assets:
        s = result["official_replay"][a]
        print(f"{a}: n={s['signals']} official_win={s['official_win_rate']*100:.2f}% "
              f"[{s['official_ci_low']*100:.2f},{s['official_ci_high']*100:.2f}] "
              f"binance_dir_win={s['binance_dir_win_rate']*100:.2f}% "
              f"binance_official_match={s['binance_official_match_rate']*100:.1f}%")
    if any(result["trade_ask_analysis"][a].get("ask_med_5s_new") for a in assets):
        print("\n== Historical trade-derived entry asks (ask_med_5s, new tier) ==")
        for a in assets:
            t = result["trade_ask_analysis"][a].get("ask_med_5s_new")
            if t:
                print(f"{a}: n={t['n']} avg_ask={t['avg_ask']:.3f} win={t['win_rate']*100:.2f}% "
                      f"EV/$1={t['ev_per_dollar_stake']*100:.2f}% [{t['ev_ci_low']*100:.2f},{t['ev_ci_high']*100:.2f}]")
    if "capture_replay" in result:
        print("\n== Captured book replay ==")
        for lag, s in result["capture_replay"]["summary"].items():
            allr = s.get("all", {})
            if allr.get("n"):
                print(f"lag {lag}s: n={allr['n']} win={allr['win_rate']*100:.2f}% "
                      f"avg_ask={allr['avg_best_ask']:.3f} top_size={allr['avg_top_size']:.1f} "
                      f"clip10_ev={allr.get('clip_10',{}).get('dollar_ev_per_trade',0):.2f}")


if __name__ == "__main__":
    main()
