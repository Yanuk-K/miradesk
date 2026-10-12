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

func TestPostAlwaysDraftForLiveStrategies(t *testing.T) {
	// The fake echoes its arguments back so we can assert the flags.
	c := fakeCLI(t, `printf '{"ok":true,"command":"post","posted":true,"started":false,"strategyId":"k1","name":"n","demo":false,"args":"%s"}\n' "$*"`)
	_, env, err := c.Post(context.Background(), []byte(`{}`), "n", false, true)
	if err != nil {
		t.Fatal(err)
	}
	args := env.Str("args")
	if !contains(args, "--no-start") || contains(args, "--demo") {
		t.Fatalf("live post must be --no-start without --demo: %s", args)
	}
	_, env, _ = c.Post(context.Background(), []byte(`{}`), "n", true, true)
	if args := env.Str("args"); contains(args, "--no-start") || !contains(args, "--demo") {
		t.Fatalf("demo run should start with --demo: %s", args)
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
