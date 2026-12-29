package main

import (
	"strings"
	"testing"

	"github.com/Yanuk-K/miradesk/internal/agent"
	"github.com/Yanuk-K/miradesk/internal/carry"
	"github.com/Yanuk-K/miradesk/internal/strategy"
)

func TestPostCarryDemoRefusesNonDemoOrUnhedged(t *testing.T) {
	ag := agent.New(agent.Deps{})
	hedged := strategy.Shape{Legs: 2, Class: strategy.ShapeHedgedPair, Hedged: true}
	if _, err := postCarryDemo(t.Context(), ag, &carry.Compilation{Strategy: &strategy.Strategy{IsDemo: false}, Shape: hedged}, "x"); err == nil || !strings.Contains(err.Error(), "demo hedged_pair") {
		t.Fatalf("non-demo strategy must be refused, got %v", err)
	}
	if _, err := postCarryDemo(t.Context(), ag, &carry.Compilation{Strategy: &strategy.Strategy{IsDemo: true}, Shape: strategy.Shape{Legs: 1, Class: strategy.ShapeDirectionalBracket}}, "x"); err == nil || !strings.Contains(err.Error(), "demo hedged_pair") {
		t.Fatalf("non-hedged strategy must be refused, got %v", err)
	}
	if _, err := postCarryDemo(t.Context(), nil, &carry.Compilation{Strategy: &strategy.Strategy{IsDemo: true}, Shape: hedged}, "x"); err == nil {
		t.Fatal("nil agent must be refused")
	}
	if _, err := postCarryDemo(t.Context(), ag, nil, "x"); err == nil {
		t.Fatal("nil compilation must be refused")
	}
}

func TestParseTokenCostOverridesAndSymbols(t *testing.T) {
	m, err := parseTokenCostOverrides("NVDA=4.6,GOOGLc=5.2,MU=6")
	if err != nil {
		t.Fatal(err)
	}
	if m["NVDA"] != 4.6 || m["GOOGL"] != 5.2 || m["MU"] != 6 {
		t.Fatalf("overrides = %v", m)
	}
	if _, err := parseTokenCostOverrides("NVDA"); err == nil {
		t.Fatal("bad override accepted")
	}
	syms := parseSymbolList("nvda,GOOGLc,mu")
	if len(syms) != 3 || syms[0] != "NVDA" || syms[1] != "GOOGL" || syms[2] != "MU" {
		t.Fatalf("symbols = %v", syms)
	}
	all := parseSymbolList("all")
	if len(all) < 10 {
		t.Fatalf("all symbols = %v", all)
	}
}
