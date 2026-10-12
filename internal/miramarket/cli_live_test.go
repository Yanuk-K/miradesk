//go:build live

package miramarket

import (
	"context"
	"errors"
	"os"
	"testing"
)

// Runs the real miramarket-cli (on PATH or MIRAMARKET_CLI) with an empty,
// throwaway config dir: never touches your login.
func TestLiveCLI(t *testing.T) {
	cmd := os.Getenv("MIRAMARKET_CLI")
	c := New(Config{Command: cmd, ConfigDir: t.TempDir(), WorkDir: t.TempDir()})
	if err := c.Available(); err != nil {
		t.Skip(err)
	}
	ctx := context.Background()
	a, err := c.Auth(ctx)
	if err != nil || a.Authenticated {
		t.Fatalf("auth with empty config dir: %+v %v", a, err)
	}
	valid := []byte(`{"version":"1.1.0","strategy_id":"eth-short-3x","initial_principal_usd":100,"root_node_id":"a",
 "nodes":[{"node_id":"a","type":"ACTION","level":0,"action":{"action_type":"BUY_MARKET_OUTCOME","allocation_pct":100,
   "target":{"venue":"HYPERLIQUID","market":{"market_id":"hl:ETH","outcome_token":"SHORT","token_id":"hl:ETH"},"leverage":3}}}],
 "edges":[],"decision_groups":[]}`)
	v, err := c.Validate(ctx, valid, "eth")
	if err != nil || !v.Valid {
		t.Fatalf("valid strategy rejected: %+v %v", v, err)
	}
	bad := []byte(`{"version":"1.1.0","strategy_id":"x","initial_principal_usd":100,"root_node_id":"a","nodes":[{"node_id":"a","type":"ACTION","level":0,"action":{"action_type":"BUY_MARKET_OUTCOME","allocation_pct":100,"target":{"venue":"HYPERLIQUID","market":{"market_id":"hl:ETH","outcome_token":"SHORT","token_id":"hl:ETH"},"leverage":80}}}],"edges":[],"decision_groups":[]}`)
	v, err = c.Validate(ctx, bad, "bad")
	if err != nil || v.Valid || len(v.Errors) == 0 {
		t.Fatalf("invalid strategy accepted: %+v %v", v, err)
	}
	t.Logf("cli errors: %v", v.Errors)
	if _, _, err := c.Post(ctx, valid, "eth", false, false); !errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("post without login should be NOT_AUTHENTICATED, got %v", err)
	}
}
