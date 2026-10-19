package agent

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/backtest"
	"github.com/Yanuk-K/miradesk/internal/strategy"
)

// Reports describe strategies from the saved graph, not from the model's
// prose: report_save swaps each {{strategy:<id>}} placeholder for a card
// written by strategy.Plain plus the latest backtest in plain words, so the
// description always matches what will run.

var (
	strategyPlaceholder = regexp.MustCompile(`\{\{\s*strategy\s*:\s*([A-Za-z0-9_-]+)\s*\}\}`)
	sourcesHeading      = regexp.MustCompile(`(?mi)^#{1,3}\s*(sources|references)\b`)
)

// idList takes a JSON array of ids or one comma-separated string; models
// send either.
type idList []string

func (l *idList) UnmarshalJSON(b []byte) error {
	var arr []string
	if err := json.Unmarshal(b, &arr); err == nil {
		*l = arr
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("want a list of strategy ids: %w", err)
	}
	for _, id := range strings.Split(s, ",") {
		if id = strings.TrimSpace(id); id != "" {
			*l = append(*l, id)
		}
	}
	return nil
}

// withStrategyCards fills the report's strategy placeholders, then adds
// cards for requested strategies the text doesn't place, before Sources.
// It returns the ids it described.
func withStrategyCards(c *Call, md string, ids []string) (string, []string, error) {
	cards := map[string]string{}
	var described []string
	card := func(id string) (string, error) {
		if s, ok := cards[id]; ok {
			return s, nil
		}
		s, err := strategyCard(c, id)
		if err != nil {
			return "", err
		}
		cards[id] = s
		described = append(described, id)
		return s, nil
	}
	var firstErr error
	md = strategyPlaceholder.ReplaceAllStringFunc(md, func(m string) string {
		s, err := card(strategyPlaceholder.FindStringSubmatch(m)[1])
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return m
		}
		return s
	})
	if firstErr != nil {
		return "", nil, firstErr
	}
	var extra []string
	for _, id := range ids {
		if _, ok := cards[id]; ok {
			continue
		}
		s, err := card(id)
		if err != nil {
			return "", nil, err
		}
		extra = append(extra, s)
	}
	if len(extra) > 0 {
		section := "## The strategy in plain English\n\n" + strings.Join(extra, "\n")
		if loc := sourcesHeading.FindStringIndex(md); loc != nil {
			md = md[:loc[0]] + section + "\n" + md[loc[0]:]
		} else {
			md = strings.TrimRight(md, "\n") + "\n\n" + section
		}
	}
	return md, described, nil
}

// strategyCard is one strategy's report section.
func strategyCard(c *Call, id string) (string, error) {
	ss, err := loadStrategy(c, id)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n### %s\n\n%s", ss.row.Name, strategy.Plain(ss.s, ss.labels))
	bts, err := c.A.d.Store.ListBacktests(c.Ctx, id, 1)
	var m backtest.Metrics
	switch {
	case err == nil && len(bts) == 0:
		b.WriteString("\n_Not backtested yet._\n")
	case err == nil && json.Unmarshal(bts[0].Metrics, &m) == nil && m.Principal > 0:
		b.WriteString("\n**How it did in the backtest**\n")
		for _, l := range backtestPlain(m) {
			b.WriteString("- " + l + "\n")
		}
	}
	if mm := c.A.d.Miramarket; ss.row.MiramarketID != "" && mm != nil {
		fmt.Fprintf(&b, "\n**On Miramarket:** %s ([open in the app](%s)).\n", statusPlain(ss.row.MiramarketStatus), mm.StrategyURL(ss.row.MiramarketID))
	} else {
		b.WriteString("\n**On Miramarket:** not posted yet.\n")
	}
	fmt.Fprintf(&b, "\n_Written from the saved strategy (`%s`), so it describes exactly what will run._\n", id)
	return b.String(), nil
}

func statusPlain(s string) string {
	switch s {
	case "live_running":
		return "running with real money"
	case "demo_running":
		return "running as a paper-money demo"
	case "draft", "":
		return "a draft, not started"
	}
	return strings.ReplaceAll(s, "_", " ")
}

// backtestPlain turns backtest metrics into short sentences.
func backtestPlain(m backtest.Metrics) []string {
	period := fmt.Sprintf("**Period:** %s to %s UTC", m.StartTime, m.EndTime)
	t0, err0 := time.Parse("2006-01-02 15:04", m.StartTime)
	t1, err1 := time.Parse("2006-01-02 15:04", m.EndTime)
	if err0 == nil && err1 == nil {
		if d := int(math.Round(t1.Sub(t0).Hours() / 24)); d >= 1 {
			period += fmt.Sprintf(" (%d day%s)", d, map[bool]string{true: "s"}[d != 1])
		}
	}
	out := []string{period + "."}
	if m.Trades == 0 {
		return append(out, "**No trades:** its buy conditions never fired in this period, so it neither made nor lost money.",
			"_A backtest replays the past with the strategy's rules. It's approximate, and the past doesn't promise the future._")
	}
	costs := "after " + strategy.USD(m.FeesUSD) + " in fees"
	switch {
	case m.FundingUSD > 0:
		costs += " and " + strategy.USD(m.FundingUSD) + " of funding paid"
	case m.FundingUSD < 0:
		costs += ", with " + strategy.USD(-m.FundingUSD) + " of funding received"
	}
	out = append(out, fmt.Sprintf("**Result:** %s became %s (%s), %s.", strategy.USD(m.Principal), strategy.USD(m.FinalEquity), signedPct(m.TotalReturnPct), costs))
	if m.BenchmarkLabel != "" {
		hold := "**Just buying and holding instead:** " + signedPct(m.BenchmarkPct)
		if len(m.BenchmarkLabel) <= 32 { // a ticker, not a Polymarket question
			hold += " (" + m.BenchmarkLabel + ")"
		}
		out = append(out, hold+".")
	}
	out = append(out, fmt.Sprintf("**Worst drop along the way:** %.1f%% below its high point.", math.Abs(m.MaxDrawdownPct)))
	out = append(out, tradesPlain(m))
	if m.Liquidations > 0 {
		out = append(out, fmt.Sprintf("**Liquidated:** %d time%s.", m.Liquidations, map[bool]string{true: "s"}[m.Liquidations != 1]))
	}
	if m.OpenAtEnd > 0 {
		out = append(out, fmt.Sprintf("**Still open at the end:** %d position%s, valued at the last price.", m.OpenAtEnd, map[bool]string{true: "s"}[m.OpenAtEnd != 1]))
	}
	if m.SkippedBuys > 0 {
		out = append(out, fmt.Sprintf("**Skipped buys:** %d (no price, too little money, or under the venue's minimum order).", m.SkippedBuys))
	}
	return append(out, "_A backtest replays the past with the strategy's rules. It's approximate, and the past doesn't promise the future._")
}

func tradesPlain(m backtest.Metrics) string {
	wins := int(math.Round(m.WinRatePct * float64(m.ClosedTrades) / 100))
	switch {
	case m.ClosedTrades == 0:
		return fmt.Sprintf("**Trades:** %d, none closed by the end.", m.Trades)
	case m.Trades == 1 && wins == 1:
		return "**Trades:** 1, which made money."
	case m.Trades == 1:
		return "**Trades:** 1, which lost money."
	}
	return fmt.Sprintf("**Trades:** %d; %d closed and %d of those made money.", m.Trades, m.ClosedTrades, wins)
}

func signedPct(f float64) string {
	if math.Abs(f) < 0.05 {
		return "0%"
	}
	return fmt.Sprintf("%+.1f%%", f)
}
