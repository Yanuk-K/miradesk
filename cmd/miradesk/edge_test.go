package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEdgePostingAllowed(t *testing.T) {
	dir := t.TempDir()
	write := func(kill, mode string) {
		t.Helper()
		p := filepath.Join(dir, "STATE.md")
		if err := os.WriteFile(p, []byte("kill_switch: "+kill+"   # c\ndemo_post_mode: "+mode+"  # c\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("MIRALAB_STATE", p)
	}
	write("true", "autonomous")
	if got := edgePostingAllowed(); got == "" {
		t.Fatal("kill_switch true must refuse posting")
	}
	write("false", "supervised")
	if got := edgePostingAllowed(); got == "" {
		t.Fatal("supervised must refuse posting")
	}
	write("false", "autonomous")
	if got := edgePostingAllowed(); got != "" {
		t.Fatalf("kill_switch false + autonomous must allow posting, got %q", got)
	}
	t.Setenv("MIRALAB_STATE", filepath.Join(dir, "missing.md"))
	if got := edgePostingAllowed(); got == "" {
		t.Fatal("missing STATE.md must refuse posting")
	}
}
