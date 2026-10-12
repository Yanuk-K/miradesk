//go:build live

package strategy

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/miramarket"
)

// Every spec shape the compiler emits must pass the official
// miramarket-cli validator (go test -tags live ./internal/strategy/).
func TestCompiledShapesPassMiramarketCLI(t *testing.T) {
	cli := miramarket.New(miramarket.Config{Command: os.Getenv("MIRAMARKET_CLI"), ConfigDir: t.TempDir(), WorkDir: t.TempDir()})
	if err := cli.Available(); err != nil {
		t.Skip(err)
	}
	future := time.Now().Add(72 * time.Hour).UTC().Format(time.RFC3339)
	specs := map[string]Spec{
		"tp-sl": {Name: "tp sl", PrincipalUSD: 50, Legs: []LegSpec{{Venue: "polymarket", Market: "x", Outcome: "YES",
			TakeProfits: []ExitSpec{{Threshold: 0.6}}, StopLoss: &ExitSpec{Threshold: 0.35}}}},
		"gate-perp-ladder": {Name: "gate", PrincipalUSD: 200,
			EntryConditions: []CondSpec{{Venue: "polymarket", Market: "x", Outcome: "YES", Signal: "probability", Op: "above", Threshold: 0.7}},
			Legs: []LegSpec{{Venue: "hl", Market: "ETH", Outcome: "SHORT", Leverage: 5,
				TakeProfits: []ExitSpec{{Threshold: 2800, ClosePct: 50}, {Threshold: 2600}}, StopLoss: &ExitSpec{Threshold: 3200}}}},
		"basket-thirds": {Name: "thirds", PrincipalUSD: 90, Legs: []LegSpec{
			{Venue: "polymarket", Market: "x", Outcome: "NO", AllocationPct: 33.3333},
			{Venue: "hl", Market: "ETH", Outcome: "LONG", AllocationPct: 33.3333, Leverage: 2},
			{Venue: "stocks", Market: "TSLA", Outcome: "LONG", AllocationPct: 33.3333, StopLoss: &ExitSpec{Threshold: 300}}}},
		"entry-ladder": {Name: "dip", PrincipalUSD: 300, Legs: []LegSpec{{Venue: "hl", Market: "ETH", Outcome: "LONG", Leverage: 2,
			EntryTiers: []EntryTier{{Op: "below", Threshold: 2900, Pct: 50}, {Op: "below", Threshold: 2700, Pct: 30}, {Op: "below", Threshold: 2500, Pct: 20}},
			StopLoss:   &ExitSpec{Threshold: 2300}}}},
		"either-or": {Name: "either", PrincipalUSD: 100, Branches: []Branch{
			{When: CondSpec{Venue: "polymarket", Market: "x", Outcome: "YES", Signal: "probability", Op: "above", Threshold: 0.6}, Legs: []LegSpec{{Venue: "polymarket", Market: "x", Outcome: "YES"}}},
			{When: CondSpec{Venue: "polymarket", Market: "x", Outcome: "YES", Signal: "probability", Op: "below", Threshold: 0.3}, Legs: []LegSpec{{Venue: "hl", Market: "ETH", Outcome: "SHORT", Leverage: 2}}}}},
		"thesis-exit-time": {Name: "thesis", PrincipalUSD: 50, Legs: []LegSpec{{Venue: "polymarket", Market: "x", Outcome: "YES",
			TakeProfits: []ExitSpec{{Threshold: 0}},
			ExitWhen:    []CondSpec{{Venue: "hl", Market: "ETH", Signal: "price", Op: "below", Threshold: 2000}},
			TimeExit:    &CondSpec{Signal: "at_time", At: future}}}},
	}
	for name, spec := range specs {
		s, _, err := Compile(context.Background(), spec, fakeResolver{})
		if err != nil {
			t.Fatalf("%s: compile: %v", name, err)
		}
		raw, _ := json.Marshal(s)
		v, err := cli.Validate(context.Background(), raw, name)
		if err != nil {
			t.Fatalf("%s: cli: %v", name, err)
		}
		if !v.Valid {
			t.Errorf("%s rejected by miramarket-cli: %v", name, v.Errors)
		} else if len(v.Warnings) > 0 {
			t.Logf("%s warnings: %v", name, v.Warnings)
		}
	}
}
