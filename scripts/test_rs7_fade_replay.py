#!/usr/bin/env python3
"""Unit tests for scripts/rs7_fade_replay.py (stdlib unittest)."""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rs7_fade_replay as m


class TestRSI(unittest.TestCase):
    def test_wilder_rsi_no_lookahead_and_bounds(self):
        # 20 rising then falling bars, each 5m apart starting at 1000000 ms
        bars = {}
        t0 = 1_000_000_000_000
        closes = [100 + i for i in range(12)] + [111 - i for i in range(1, 10)]
        for i, c in enumerate(closes):
            bars[t0 + i * 300_000] = (float(c - 1), float(c))
        rsi = m.rsi_wilder_map(bars, period=7)
        first_t = t0 + 7 * 300_000
        self.assertIn(first_t, rsi)
        # monotonic rise -> RSI 100
        self.assertAlmostEqual(rsi[first_t], 100.0, places=6)
        # last value in a downturn must be < 50
        self.assertLess(rsi[t0 + (len(closes) - 1) * 300_000], 50.0)
        # signal for window starting at bar open+5m must use the previous bar
        start = (first_t // 1000) + 300
        side, rv = m.signal_for_window_start(rsi, start)
        self.assertEqual(side, "Down")  # RSI == 100 >= 70
        self.assertAlmostEqual(rv, 100.0, places=6)
        # a window before any RSI exists returns no signal
        side2, rv2 = m.signal_for_window_start(rsi, 1_000_000_000)
        self.assertIsNone(side2)
        self.assertIsNone(rv2)

    def test_signal_thresholds(self):
        rsi = {(2000 - 300) * 1000: 30.0, (3000 - 300) * 1000: 70.0, (4000 - 300) * 1000: 50.0}
        self.assertEqual(m.signal_for_window_start(rsi, 2000)[0], "Up")
        self.assertEqual(m.signal_for_window_start(rsi, 3000)[0], "Down")
        self.assertIsNone(m.signal_for_window_start(rsi, 4000)[0])


class TestFeeAndSweep(unittest.TestCase):
    def test_fee_formula(self):
        self.assertAlmostEqual(m.fee_per_share("btc", 0.5), 0.0125, places=9)
        self.assertAlmostEqual(m.fee_per_share("eth", 0.5), 0.0025, places=9)
        self.assertAlmostEqual(m.fee_per_share("sol", 0.1), 0.0009, places=9)

    def test_sweep_levels(self):
        levels = [[0.50, 10.0], [0.51, 20.0]]
        sw = m._sweep_with_fee("btc", levels, 10.0)
        # $5 fills the first 10 shares at 0.50; the remaining $5 takes
        # 5/0.51 shares at 0.51.
        self.assertAlmostEqual(sw["shares"], 10.0 + 5.0 / 0.51, places=9)
        self.assertAlmostEqual(sw["cost"], 10.0, places=9)
        self.assertAlmostEqual(sw["avg_price"], 10.0 / (10.0 + 5.0 / 0.51), places=9)
        self.assertFalse(sw["exhausted"])
        sw2 = m._sweep_with_fee("eth", levels, 100.0)
        self.assertTrue(sw2["exhausted"])
        self.assertAlmostEqual(sw2["shares"], 30.0, places=9)

    def test_wilson_ci(self):
        lo, hi = m.wilson_ci(512, 1000)
        self.assertLess(lo, 0.512)
        self.assertGreater(hi, 0.512)
        self.assertEqual(m.wilson_ci(0, 0), (0.0, 0.0))


class TestParsing(unittest.TestCase):
    def test_parse_binance_csv_header_and_microseconds(self):
        text = "open_time,open,high,low,close\n1798588800000000,48074.97,48178.64,48074.97,48176.36\n"
        rows = m.parse_binance_csv(text)
        self.assertIn(1798588800000, rows)
        self.assertAlmostEqual(rows[1798588800000][1], 48176.36)

    def test_parse_gamma_event_winner(self):
        ev = {
            "slug": "btc-updown-5m-1793490900",
            "endDate": "2026-11-01T00:00:00Z",
            "markets": [{
                "conditionId": "0xabc",
                "outcomes": '["Up", "Down"]',
                "outcomePrices": '["0", "1"]',
                "volume": "25524.1",
                "clobTokenIds": '["1","2"]',
            }],
        }
        r = m.parse_gamma_event(ev)
        self.assertEqual(r["winner"], "Down")
        self.assertEqual(r["condition_id"], "0xabc")
        self.assertEqual(r["volume"], 25524.1)

    def test_resolution_regime_boundaries(self):
        self.assertEqual(m.resolution_regime(m.TWAP30_START - 1), "pre_aug7_chainlink_spot")
        self.assertEqual(m.resolution_regime(m.TWAP30_START), "aug7_13_twap30s")
        self.assertEqual(m.resolution_regime(m.TWAP60_START - 1), "aug7_13_twap30s")
        self.assertEqual(m.resolution_regime(m.TWAP60_START), "aug14_plus_twap60s")

    def test_ask_observation_complement(self):
        # Buying Down at 0.44 == selling Up at 0.56, both reveal Down ask 0.44.
        trades = [
            {"timestamp": 1000, "outcome": "Down", "side": "BUY", "price": 0.44, "size": 10},
            {"timestamp": 1001, "outcome": "Up", "side": "SELL", "price": 0.56, "size": 5},
            {"timestamp": 1002, "outcome": "Up", "side": "BUY", "price": 0.57, "size": 7},
        ]
        obs = m._ask_obs(trades, 1000, "Down", 5)
        self.assertEqual([round(x[1], 2) for x in obs], [0.44, 0.44])
        obs_up = m._ask_obs(trades, 1000, "Up", 5)
        # Up SELL at 0.56 hits the Up bid and reveals the Down ask, not Up ask.
        self.assertEqual([round(x[1], 2) for x in obs_up], [0.57])

    def test_signal_1m_uses_last_closed_1m_bar(self):
        rsi1 = {(1000000 - 60) * 1000: 28.0, (2000000 - 60) * 1000: 72.0}
        self.assertEqual(m.signal_for_window_start_1m(rsi1, 1000000)[0], "Up")
        self.assertEqual(m.signal_for_window_start_1m(rsi1, 2000000)[0], "Down")
        self.assertIsNone(m.signal_for_window_start_1m(rsi1, 3000000)[0])

    def test_fixed_price_sensitivity(self):
        official = {"btc": {"by_regime": {"aug14_plus_twap60s": {"official_win_rate": 0.51, "n": 1000}}}}
        out = m.fixed_price_sensitivity(official, ["btc"], prices=(0.50,))
        row = out["btc"]["prices"]["0.50"]["new"]
        # break-even at 50c for BTC is 0.50 + 0.05*0.5*0.5 = 0.5125
        self.assertAlmostEqual(row["break_even_win_rate"], 0.5125, places=9)
        self.assertLess(row["ev_per_dollar_stake"], 0)


if __name__ == "__main__":
    unittest.main()
