package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Yanuk-K/miradesk/internal/backtest"
	"github.com/Yanuk-K/miradesk/internal/llm"
	"github.com/Yanuk-K/miradesk/internal/protocol"
	"github.com/Yanuk-K/miradesk/internal/store"
)

func saveReport(t *testing.T, a *Agent, args map[string]any) map[string]any {
	t.Helper()
	run := &Run{Ctx: t.Context(), A: a, Out: &recorder{}, In: &Input{}, data: &dataSession{charts: map[string]protocol.Artifact{}}}
	raw, _ := json.Marshal(args)
	var out map[string]any
	if err := json.Unmarshal([]byte(a.callTool(run, llm.ToolCall{ID: "t", Name: "report_save", Arguments: string(raw)})), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestReportSaveDescribesStrategies(t *testing.T) {
	a, st, _ := pushAgent(t, "")
	perp := &store.StrategyRow{Name: "ETH long", Graph: json.RawMessage(perpBuy), Labels: json.RawMessage(`{"HYPERLIQUID|hl:ETH":"ETH"}`)}
	cash := &store.StrategyRow{Name: "Cash out", Graph: json.RawMessage(cashOnly), MiramarketID: "k1", MiramarketStatus: "draft"}
	for _, r := range []*store.StrategyRow{perp, cash} {
		if err := st.SaveStrategy(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}
	m := backtest.Metrics{Principal: 20, FinalEquity: 22.5, TotalReturnPct: 12.5, MaxDrawdownPct: -6.25, Trades: 2, ClosedTrades: 1, WinRatePct: 100,
		FeesUSD: 0.04, FundingUSD: 0.11, BenchmarkPct: 8, BenchmarkLabel: "ETH-PERP", StartTime: "2026-09-17 00:00", EndTime: "2026-10-17 00:00"}
	if _, err := st.SaveBacktest(t.Context(), perp.ID, nil, m, nil); err != nil {
		t.Fatal(err)
	}

	md := "## In short\n- Long ETH.\n\n## The strategy in plain English\n{{strategy:" + perp.ID + "}}\n\n## Sources\n- [Hyperliquid](https://hyperliquid.xyz)\n"
	out := saveReport(t, a, map[string]any{"title": "ETH", "markdown": md, "strategy_ids": perp.ID + ", " + cash.ID})
	if out["error"] != nil {
		t.Fatalf("save failed: %v", out)
	}
	rep, err := st.GetReport(t.Context(), out["report_id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	got := rep.Markdown
	for _, want := range []string{
		"### ETH long", "opens a $20 **long** on the ETH perp", "at 2x leverage, about $40 of exposure",
		"**Result:** $20 became $22.50 (+12.5%), after $0.04 in fees and $0.11 of funding paid.",
		"**Just buying and holding instead:** +8.0% (ETH-PERP).", "**Trades:** 2; 1 closed and 1 of those made money.", "**Worst drop along the way:** 6.2% below its high point.",
		"**Period:** 2026-09-17 00:00 to 2026-10-17 00:00 UTC (30 days).", "**On Miramarket:** not posted yet.",
		"### Cash out", "_Not backtested yet._", "**On Miramarket:** a draft, not started",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("report missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "{{strategy") {
		t.Errorf("placeholder left in the report:\n%s", got)
	}
	// The unplaced strategy lands in its own section before Sources.
	if i, j := strings.Index(got, "### Cash out"), strings.Index(got, "## Sources"); i < 0 || j < i || strings.Count(got, "## The strategy in plain English") != 2 {
		t.Errorf("unplaced strategy should get a section before Sources:\n%s", got)
	}
	if ids, _ := out["strategies_described"].([]any); len(ids) != 2 {
		t.Errorf("strategies_described = %v", out["strategies_described"])
	}

	// An unknown id fails the save instead of storing a broken report.
	out = saveReport(t, a, map[string]any{"title": "bad", "markdown": "{{strategy:stg_missing}}"})
	if e, _ := out["error"].(string); !strings.Contains(e, "stg_missing") {
		t.Fatalf("want an error naming the id, got %v", out)
	}
	if rs, _ := st.ListReports(t.Context(), 10); len(rs) != 1 {
		t.Fatalf("a failed save must not store a report, have %d", len(rs))
	}
}
