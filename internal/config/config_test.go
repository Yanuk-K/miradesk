package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDotEnvAndDataDirResolveAgainstHome(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("MMR_TEST_FROM_ENV=yes\nMMR_DATA_DIR=./store\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv("MMR_DATA_DIR", "")
	os.Unsetenv("MMR_DATA_DIR")
	t.Cleanup(func() { os.Unsetenv("MMR_TEST_FROM_ENV") })
	c := Load()
	if os.Getenv("MMR_TEST_FROM_ENV") != "yes" {
		t.Fatal(".env in the working directory was not loaded")
	}
	if c.DataDir != "store" {
		t.Fatalf("DataDir = %q, want store", c.DataDir)
	}
	if got := under("/srv/miradesk", "/abs/data"); got != "/abs/data" {
		t.Fatalf("absolute path rewritten: %q", got)
	}
	if got := under("/srv/miradesk", "./data"); got != "/srv/miradesk/data" {
		t.Fatalf("relative path not anchored: %q", got)
	}
}
