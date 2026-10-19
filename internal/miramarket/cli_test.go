package miramarket

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeCLI writes a shell script standing in for miramarket-cli.
func fakeCLI(t *testing.T, body string) *CLI {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "fake-miramarket-cli")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return New(Config{Command: path, WorkDir: filepath.Join(dir, "work")})
}

func TestEnvelopeAndErrorMapping(t *testing.T) {
	c := fakeCLI(t, `case "$1 $2" in
"auth status") echo '{"ok":true,"command":"auth status","authenticated":false,"postingAllowed":false}';;
post*) echo '{"ok":false,"command":"post","error":"Not logged in","code":"NOT_AUTHENTICATED"}'; exit 3;;
validate*) echo '{"ok":false,"command":"validate","valid":false,"errors":[{"message":"bad leverage","code":"PERP_TARGET_INVALID"}],"warnings":[]}'; exit 2;;
*) echo "boom" >&2; exit 1;;
esac`)
	ctx := context.Background()
	if c.Connected(ctx) {
		t.Fatal("should not be connected")
	}
	v, err := c.Validate(ctx, []byte(`{}`), "x")
	if err != nil || v.Valid || len(v.Errors) != 1 || v.Errors[0] != "bad leverage [PERP_TARGET_INVALID]" {
		t.Fatalf("validate: %+v %v", v, err)
	}
	if _, _, err := c.Post(ctx, []byte(`{}`), "x", false, false); !errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("post should map NOT_AUTHENTICATED, got %v", err)
	}
	if _, err := c.ListStrategies(ctx); err == nil {
		t.Fatal("expected error when the CLI prints no envelope")
	}
}

func TestPostStartFlags(t *testing.T) {
	// The fake echoes its arguments back so we can assert the flags.
	c := fakeCLI(t, `printf '{"ok":true,"command":"post","posted":true,"started":false,"strategyId":"k1","name":"n","demo":false,"args":"%s"}\n' "$*"`)
	ctx := context.Background()
	for _, tc := range []struct {
		demo, start       bool
		noStart, demoFlag bool
	}{
		{false, false, true, false}, // live draft
		{false, true, false, false}, // live run
		{true, false, true, true},   // demo draft
		{true, true, false, true},   // paper run
	} {
		_, env, err := c.Post(ctx, []byte(`{}`), "n", tc.demo, tc.start)
		if err != nil {
			t.Fatal(err)
		}
		if args := env.Str("args"); contains(args, "--no-start") != tc.noStart || contains(args, "--demo") != tc.demoFlag {
			t.Fatalf("demo=%v start=%v: args %s", tc.demo, tc.start, args)
		}
	}
}

func TestPostDraftStartedIsAnError(t *testing.T) {
	c := fakeCLI(t, `echo '{"ok":true,"command":"post","posted":true,"started":true,"strategyId":"k1","runId":"r1","name":"n","demo":false}'`)
	if _, _, err := c.Post(context.Background(), []byte(`{}`), "n", false, false); err == nil {
		t.Fatal("a run started despite --no-start must be an error")
	}
}

func TestPostSavedButNotStarted(t *testing.T) {
	c := fakeCLI(t, `echo '{"ok":false,"command":"post","error":"Strategy saved (id=k7abc) but run failed to start: Insufficient USDC","code":"SERVER_ERROR"}'; exit 4`)
	r, _, err := c.Post(context.Background(), []byte(`{}`), "n", false, true)
	if err == nil || r == nil || r.StrategyID != "k7abc" || r.Started {
		t.Fatalf("want the saved draft id with the error, got %+v %v", r, err)
	}
}

func TestLoginParsesVerificationURL(t *testing.T) {
	c := fakeCLI(t, `echo '--- Open this URL in your browser to log in ---' >&2
echo 'https://app.miramarket.org/authorize?user_code=ABCD-1234  (code: ABCD-1234)' >&2
sleep 1
echo '[OK] login'`)
	dl, err := c.StartLogin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if dl.VerificationURL != "https://app.miramarket.org/authorize?user_code=ABCD-1234" || dl.UserCode != "ABCD-1234" || dl.Status != "pending" {
		t.Fatalf("login = %+v", dl)
	}
	deadline := time.Now().Add(5 * time.Second)
	for c.LoginStatus().Status == "pending" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if st := c.LoginStatus(); st.Status != "approved" {
		t.Fatalf("status = %+v", st)
	}
}

func TestMissingCLI(t *testing.T) {
	c := New(Config{Command: "definitely-not-installed-mm-cli", WorkDir: t.TempDir()})
	if err := c.Available(); err == nil {
		t.Fatal("expected not found")
	}
	if c.Connected(context.Background()) {
		t.Fatal("missing CLI cannot be connected")
	}
}

func contains(s, sub string) bool { return len(s) >= len(sub) && (s == sub || indexOf(s, sub) >= 0) }

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestAccountStatusReadsPerVenueGeo(t *testing.T) {
	// Shape of `account status --json` from @miramarket/cli 1.3.0: the CLI's
	// blocker only names Polymarket; the other venues are only in checks.geo.
	c := fakeCLI(t, `echo '{"ok":true,"command":"account status","ready":false,
"blockers":[{"code":"REGION_RESTRICTED","message":"Polymarket geoblocks the United States","requiredAction":"Trading is blocked for this region; no client-side remedy.","humanRequired":true}],
"checks":{"auth":{"ok":true},"api":{"ok":true},
"geo":{"ok":true,"country":"US","subdivision":"CA","providers":{"polymarket":{"available":false,"reason":"Polymarket geoblocks the United States"},"hyperliquid":{"available":false,"reason":"Hyperliquid is not available to persons in the United States"},"limitless":{"available":true},"base_stocks":{"available":false,"reason":"Not offered to U.S. persons"}}},
"policies":{"ok":true,"accepted":true},"wallet":{"ok":true,"delegated":true,"depositWalletAddress":"0xabc"},
"capital":{"ok":false,"error":"bridge down"}}}'`)
	st, err := c.AccountStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Ready || st.Region != "US-CA" || len(st.Blockers) != 1 || st.Blockers[0].RequiredAction == "" {
		t.Fatalf("status: %+v", st)
	}
	want := []VenueAccess{{"base_stocks", false, "Not offered to U.S. persons"}, {"hyperliquid", false, "Hyperliquid is not available to persons in the United States"},
		{"limitless", true, ""}, {"polymarket", false, "Polymarket geoblocks the United States"}}
	if len(st.Venues) != len(want) {
		t.Fatalf("venues: %+v", st.Venues)
	}
	for i := range want {
		if st.Venues[i] != want[i] {
			t.Fatalf("venue %d: got %+v want %+v", i, st.Venues[i], want[i])
		}
	}
	if st.WalletDelegated == nil || !*st.WalletDelegated || st.PoliciesAccepted == nil || !*st.PoliciesAccepted || st.DepositWallet != "0xabc" {
		t.Fatalf("wallet/policies: %+v", st)
	}
	if st.CashUSD != nil || st.CheckErrors["capital"] != "bridge down" {
		t.Fatalf("capital: %+v", st)
	}
}

func TestAccountStatusCapitalIsUSDC(t *testing.T) {
	st, err := parseAccountStatus([]byte(`{"ready":true,"blockers":[],"checks":{"geo":{"ok":false,"error":"timeout"},
"capital":{"ok":true,"cashAtomic":4392649,"lockedLiquidAtomic":0,"pendingWithdrawalAtomic":1500000}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if st.CashUSD == nil || *st.CashUSD != 4.392649 || *st.PendingWithdrawalUSD != 1.5 {
		t.Fatalf("capital: %+v", st)
	}
	if st.Venues != nil || st.CheckErrors["geo"] != "timeout" {
		t.Fatalf("failed geo check should leave venues unknown: %+v", st)
	}
}
