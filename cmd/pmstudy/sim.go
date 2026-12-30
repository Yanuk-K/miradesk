package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/pmstudy"
)

type PortSummary struct {
	Groups             int     `json:"groups"`
	PortfolioDailyPnL  float64 `json:"portfolio_daily_pnl_usd"`
	PortfolioCashUSD   float64 `json:"portfolio_cash_required_usd"`
	PortfolioAPR       float64 `json:"portfolio_net_apr_on_cash"`
	AvgWindowAPR       float64 `json:"avg_per_window_apr_on_sleeve_cash"`
	WindowsPerDayTotal float64 `json:"windows_per_day_total"`
}

type SimOutput struct {
	GeneratedAt                  string                            `json:"generated_at"`
	Markets                      int                               `json:"markets"`
	MarketCounts                 map[string]int                    `json:"market_counts_by_group"`
	TimeSpan                     [2]string                         `json:"time_span"`
	HoldoutFrac                  float64                           `json:"holdout_fraction"`
	InSampleCut                  string                            `json:"in_sample_last_start_utc"`
	BaseConfig                   pmstudy.SimConfig                 `json:"base_config"`
	BestInSample                 pmstudy.GridPoint                 `json:"best_in_sample"`
	BestHoldout                  pmstudy.GridPoint                 `json:"best_holdout"`
	BestAll                      pmstudy.GridPoint                 `json:"best_all_markets"`
	Top5InSample                 []pmstudy.GridPoint               `json:"top5_in_sample"`
	DefaultResult                pmstudy.AggregateSim              `json:"default_config_all"`
	BestPortfolio                PortSummary                       `json:"best_config_portfolio_apr"`
	DefaultPortfolio             PortSummary                       `json:"default_config_portfolio_apr"`
	BestAllPortfolio             PortSummary                       `json:"best_all_markets_portfolio_apr"`
	BestHoldoutPortfolio         PortSummary                       `json:"best_holdout_config_portfolio_apr"`
	BestInSampleHoldoutPortfolio PortSummary                       `json:"best_in_sample_on_holdout_portfolio_apr"`
	Sensitivity                  map[string][]pmstudy.AggregateSim `json:"sensitivity"`
	SensitivityLabels            map[string][]string               `json:"sensitivity_labels"`
	BestMarkets                  []pmstudy.MarketSimResult         `json:"best_config_markets"`
	Notes                        []string                          `json:"notes"`
}

func runSim(args []string) error {
	fs := flag.NewFlagSet("sim", flag.ExitOnError)
	db := fs.String("db", "data/pm-mm/capture.db", "normalized SQLite path")
	out := fs.String("out", "data/pm-mm/reports", "output directory")
	holdout := fs.Float64("holdout", 0.35, "fraction of markets by start time reserved as holdout")
	fs.Parse(args)
	logger := log.New(os.Stderr, "", log.LstdFlags)
	markets, err := pmstudy.LoadReplayMarkets(*db)
	if err != nil {
		return err
	}
	if len(markets) == 0 {
		return fmt.Errorf("no complete resolved replay markets found in %s", *db)
	}
	counts := map[string]int{}
	var minStart, maxStart int64
	for _, m := range markets {
		k := m.Asset + "-" + m.DurLabel
		counts[k]++
		if minStart == 0 || m.StartUnix < minStart {
			minStart = m.StartUnix
		}
		if m.StartUnix > maxStart {
			maxStart = m.StartUnix
		}
	}
	logger.Printf("sim: %d complete resolved markets from %d to %d UTC, %d groups", len(markets), minStart, maxStart, len(counts))
	base := pmstudy.DefaultSimConfig()
	// Build Hummingbot-PMM-style grid on realistic tick-rounded parameters.
	spreads := [][2]float64{{0.5, 0.5}, {1.0, 1.0}, {1.5, 1.5}, {2.0, 2.0}, {3.0, 3.0}, {5.0, 5.0}, {8.0, 8.0}, {10.0, 10.0}, {0.5, 1.0}, {1.0, 0.5}}
	refreshes := []float64{1, 2, 5, 15, 30}
	levels := []int{1, 2}
	skews := []float64{0, 0.5, 1.0}
	var configs []pmstudy.SimConfig
	for _, sp := range spreads {
		for _, r := range refreshes {
			for _, lv := range levels {
				for _, sk := range skews {
					c := base
					c.BidSpreadCents, c.AskSpreadCents = sp[0], sp[1]
					c.RefreshSec = r
					c.OrderLevels = lv
					c.InventorySkewCents = sk
					configs = append(configs, c)
				}
			}
		}
	}
	logger.Printf("sim: evaluating %d grid configs on %d markets (holdout %.0f%%)", len(configs), len(markets), *holdout*100)
	grid := pmstudy.RunGrid(markets, configs, *holdout)
	// Best by in-sample average net PnL, best by holdout, best by all markets.
	rank := func(pick func(pmstudy.GridPoint) float64) []pmstudy.GridPoint {
		cp := append([]pmstudy.GridPoint(nil), grid...)
		sort.SliceStable(cp, func(i, j int) bool { return pick(cp[i]) > pick(cp[j]) })
		return cp
	}
	byIn := rank(func(p pmstudy.GridPoint) float64 { return p.InSample.AvgNetPnL })
	byOut := rank(func(p pmstudy.GridPoint) float64 { return p.Holdout.AvgNetPnL })
	byAll := rank(func(p pmstudy.GridPoint) float64 { return p.All.AvgNetPnL })
	bestIn := byIn[0]
	top5 := byIn
	if len(top5) > 5 {
		top5 = top5[:5]
	}
	// Run best config over markets once to keep per-market rows.
	var bestResults []pmstudy.MarketSimResult
	for _, m := range markets {
		bestResults = append(bestResults, pmstudy.SimulateMarket(m, bestIn.Config))
	}
	defResults := make([]pmstudy.MarketSimResult, 0, len(markets))
	for _, m := range markets {
		defResults = append(defResults, pmstudy.SimulateMarket(m, base))
	}
	defaultAgg := pmstudy.AggregateMarketResults(base, defResults)

	// Sensitivity sweeps around the best in-sample config.
	sens := map[string][]pmstudy.AggregateSim{}
	labels := map[string][]string{}
	addSensAt := func(name string, baseCfg pmstudy.SimConfig, mods []struct {
		label string
		fn    func(*pmstudy.SimConfig)
	}) {
		for _, mod := range mods {
			c := baseCfg
			mod.fn(&c)
			var rs []pmstudy.MarketSimResult
			for _, m := range markets {
				rs = append(rs, pmstudy.SimulateMarket(m, c))
			}
			sens[name] = append(sens[name], pmstudy.AggregateMarketResults(c, rs))
			labels[name] = append(labels[name], mod.label)
		}
	}
	type mod = struct {
		label string
		fn    func(*pmstudy.SimConfig)
	}
	addSens := func(name string, mods []mod) { addSensAt(name, bestIn.Config, mods) }
	addSens("latency", []mod{
		{"0ms", func(c *pmstudy.SimConfig) { c.OrderLatencyMs, c.CancelLatencyMs = 0, 0 }},
		{"10ms (London/PrivateLink target)", func(c *pmstudy.SimConfig) { c.OrderLatencyMs, c.CancelLatencyMs = 10, 10 }},
		{"20ms", func(c *pmstudy.SimConfig) { c.OrderLatencyMs, c.CancelLatencyMs = 20, 20 }},
		{"50ms", func(c *pmstudy.SimConfig) { c.OrderLatencyMs, c.CancelLatencyMs = 50, 50 }},
		{"150ms (current SF box order path)", func(c *pmstudy.SimConfig) { c.OrderLatencyMs, c.CancelLatencyMs = 150, 150 }},
		{"300ms", func(c *pmstudy.SimConfig) { c.OrderLatencyMs, c.CancelLatencyMs = 300, 300 }},
		{"600ms", func(c *pmstudy.SimConfig) { c.OrderLatencyMs, c.CancelLatencyMs = 600, 600 }},
	})
	addSensAt("latency_default", base, []mod{
		{"0ms", func(c *pmstudy.SimConfig) { c.OrderLatencyMs, c.CancelLatencyMs = 0, 0 }},
		{"10ms (London/PrivateLink target)", func(c *pmstudy.SimConfig) { c.OrderLatencyMs, c.CancelLatencyMs = 10, 10 }},
		{"50ms", func(c *pmstudy.SimConfig) { c.OrderLatencyMs, c.CancelLatencyMs = 50, 50 }},
		{"150ms (current SF box order path)", func(c *pmstudy.SimConfig) { c.OrderLatencyMs, c.CancelLatencyMs = 150, 150 }},
		{"300ms", func(c *pmstudy.SimConfig) { c.OrderLatencyMs, c.CancelLatencyMs = 300, 300 }},
	})
	addSens("maker_tier", []mod{
		{"0% (under $200k/30d)", func(c *pmstudy.SimConfig) { c.MakerTierRate = 0 }},
		{"3% (Tier 1)", func(c *pmstudy.SimConfig) { c.MakerTierRate = 0.03 }},
		{"7% (Tier 2)", func(c *pmstudy.SimConfig) { c.MakerTierRate = 0.07 }},
		{"10% (Tier 3)", func(c *pmstudy.SimConfig) { c.MakerTierRate = 0.10 }},
		{"15% (Tier 4)", func(c *pmstudy.SimConfig) { c.MakerTierRate = 0.15 }},
	})
	addSens("stop_before_end", []mod{
		{"0s", func(c *pmstudy.SimConfig) { c.StopBeforeEndSec = 0 }},
		{"3s", func(c *pmstudy.SimConfig) { c.StopBeforeEndSec = 3 }},
		{"5s", func(c *pmstudy.SimConfig) { c.StopBeforeEndSec = 5 }},
		{"10s", func(c *pmstudy.SimConfig) { c.StopBeforeEndSec = 10 }},
		{"15s", func(c *pmstudy.SimConfig) { c.StopBeforeEndSec = 15 }},
	})
	addSens("order_size", []mod{
		{"5 shares", func(c *pmstudy.SimConfig) { c.OrderSizeShares = 5 }},
		{"10 shares", func(c *pmstudy.SimConfig) { c.OrderSizeShares = 10 }},
		{"25 shares", func(c *pmstudy.SimConfig) { c.OrderSizeShares = 25 }},
		{"50 shares", func(c *pmstudy.SimConfig) { c.OrderSizeShares = 50 }},
		{"100 shares", func(c *pmstudy.SimConfig) { c.OrderSizeShares = 100 }},
	})
	addSens("inventory_cap", []mod{
		{"25 shares", func(c *pmstudy.SimConfig) { c.MaxInventoryShares = 25 }},
		{"50 shares", func(c *pmstudy.SimConfig) { c.MaxInventoryShares = 50 }},
		{"100 shares", func(c *pmstudy.SimConfig) { c.MaxInventoryShares = 100 }},
		{"200 shares", func(c *pmstudy.SimConfig) { c.MaxInventoryShares = 200 }},
		{"500 shares", func(c *pmstudy.SimConfig) { c.MaxInventoryShares = 500 }},
	})
	addSens("settlement_lag", []mod{
		{"30s", func(c *pmstudy.SimConfig) { c.SettlementLagSec = 30 }},
		{"60s", func(c *pmstudy.SimConfig) { c.SettlementLagSec = 60 }},
		{"120s", func(c *pmstudy.SimConfig) { c.SettlementLagSec = 120 }},
		{"300s", func(c *pmstudy.SimConfig) { c.SettlementLagSec = 300 }},
	})
	bestAgg := pmstudy.AggregateMarketResults(bestIn.Config, bestResults)
	outObj := SimOutput{
		GeneratedAt: timeNowUTC(), Markets: len(markets), MarketCounts: counts,
		TimeSpan:    [2]string{timeUnixUTC(minStart), timeUnixUTC(maxStart + 300)},
		HoldoutFrac: *holdout, InSampleCut: inSampleCutString(markets, *holdout),
		BaseConfig: base, BestInSample: bestIn, BestHoldout: byOut[0], BestAll: byAll[0],
		Top5InSample: top5, DefaultResult: defaultAgg,
		BestPortfolio: portfolioSummary(bestAgg), DefaultPortfolio: portfolioSummary(defaultAgg),
		BestAllPortfolio:             portfolioSummary(byAll[0].All),
		BestHoldoutPortfolio:         portfolioSummary(byOut[0].All),
		BestInSampleHoldoutPortfolio: portfolioSummary(bestIn.Holdout),
		Sensitivity:                  sens, SensitivityLabels: labels, BestMarkets: bestResults,
		Notes: []string{
			"In-sample is the earliest (1-holdout) share of market start times; holdout is the later share. Grid selection uses in-sample only.",
			"Per-market sleeve cash = $200 (covers up to 100 complete-set splits plus bid cash); APR on sleeve cash = net PnL / $200 * 365d / (window + settlement lag).",
			"Portfolio APR assumes one sleeve per market window with capital reused after window+settlement lag; sleeve capital scales as C*(D+lag)/D per series.",
			"Queue model: initial queue ahead = observed resting size at our price at quote activation; fills require observed taker prints at/through our price to clear that queue. No fills occur merely on a touch or mid move.",
			"Order/cancel latency is applied after the recorded observation time; replay clock uses recorded local receive timestamps (SF box, ~77ms one-way from venue).",
			"All fees/rebates follow live Gamma feeSchedule; maker fee is 0 and maker rebate is tierRate * taker fee equivalent on filled shares.",
		},
	}
	if err := writeJSON(*out+"/sim_grid.json", grid); err != nil {
		return err
	}
	if err := writeJSON(*out+"/sim_summary.json", outObj); err != nil {
		return err
	}
	// Compact CSV of grid for convenience.
	var sb strings.Builder
	sb.WriteString("label,in_avg_pnl,in_apr,out_avg_pnl,out_apr,all_avg_pnl,all_apr,in_fills,out_fills,in_winrate,out_winrate\n")
	for _, p := range grid {
		fmt.Fprintf(&sb, "%q,%.4f,%.4f,%.4f,%.4f,%.4f,%.4f,%d,%d,%.3f,%.3f\n",
			p.Label, p.InSample.AvgNetPnL, p.InSample.AvgAPRSleeve, p.Holdout.AvgNetPnL, p.Holdout.AvgAPRSleeve,
			p.All.AvgNetPnL, p.All.AvgAPRSleeve, p.InSample.TotalFills, p.Holdout.TotalFills, p.InSample.WinRate, p.Holdout.WinRate)
	}
	_ = os.WriteFile(*out+"/sim_grid.csv", []byte(sb.String()), 0o644)
	// print concise summary
	b, _ := json.MarshalIndent(struct {
		Markets          int                  `json:"markets"`
		BestInSample     pmstudy.GridPoint    `json:"best_in_sample"`
		BestHoldout      pmstudy.GridPoint    `json:"best_holdout"`
		BestAll          pmstudy.GridPoint    `json:"best_all"`
		Default          pmstudy.AggregateSim `json:"default"`
		BestPortfolio    PortSummary          `json:"best_portfolio"`
		DefaultPortfolio PortSummary          `json:"default_portfolio"`
	}{len(markets), bestIn, byOut[0], byAll[0], defaultAgg, outObj.BestPortfolio, outObj.DefaultPortfolio}, "", "  ")
	fmt.Println(string(b))
	logger.Printf("sim: wrote %s/sim_grid.json, sim_summary.json, sim_grid.csv", *out)
	return nil
}

func portfolioSummary(a pmstudy.AggregateSim) PortSummary {
	ps := PortSummary{Groups: len(a.ByGroup)}
	durOf := func(durLabel string) float64 {
		if durLabel == "15m" {
			return 900
		}
		return 300
	}
	for key, g := range a.ByGroup {
		parts := strings.Split(key, "-")
		if len(parts) < 2 {
			continue
		}
		d := durOf(parts[len(parts)-1])
		lock := d + a.Config.SettlementLagSec
		windowsPerDay := 86400.0 / d
		daily := g.AvgNetPnL * windowsPerDay
		capital := a.Config.CapitalUSD * lock / d
		if g.Markets > 0 {
			ps.PortfolioDailyPnL += daily
			ps.PortfolioCashUSD += capital
			ps.WindowsPerDayTotal += windowsPerDay
		}
	}
	if ps.PortfolioCashUSD > 0 {
		ps.PortfolioAPR = ps.PortfolioDailyPnL * 365 / ps.PortfolioCashUSD
	}
	ps.AvgWindowAPR = a.AvgAPRSleeve
	return ps
}

func timeNowUTC() string { return timeNow().UTC().Format("2006-01-02T15:04:05Z") }

func timeNow() time.Time { return time.Now() }

func timeUnixUTC(sec int64) string { return time.Unix(sec, 0).UTC().Format(time.RFC3339) }

func inSampleCutString(markets []*pmstudy.ReplayMarket, holdout float64) string {
	cp := append([]*pmstudy.ReplayMarket(nil), markets...)
	sort.Slice(cp, func(i, j int) bool { return cp[i].StartUnix < cp[j].StartUnix })
	cut := int(float64(len(cp)) * (1 - holdout))
	if cut < 0 {
		cut = 0
	}
	if cut >= len(cp) {
		cut = len(cp) - 1
	}
	if cut < 0 {
		return ""
	}
	return time.Unix(cp[cut].StartUnix, 0).UTC().Format(time.RFC3339)
}
