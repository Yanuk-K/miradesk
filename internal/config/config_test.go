package config

import (
	"os"
	"path/filepath"
	"slices"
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

func TestForecastModelsDefaultDistinctAndOverride(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, k := range []string{"LLM_MODEL", "LLM_MODELS", "LLM_FORECAST_MODELS"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	c := Load()
	var distinct []string
	for _, m := range c.ForecastModels {
		if m != "" && !slices.Contains(distinct, m) {
			distinct = append(distinct, m)
		}
	}
	if len(distinct) < 2 {
		t.Fatalf("default ForecastModels must give thesis_forecast two distinct models: %v", c.ForecastModels)
	}

	t.Setenv("LLM_FORECAST_MODELS", "alpha,beta,alpha")
	c = Load()
	if len(c.ForecastModels) != 2 || c.ForecastModels[0] != "alpha" || c.ForecastModels[1] != "beta" {
		t.Fatalf("LLM_FORECAST_MODELS override = %v, want deduped [alpha beta]", c.ForecastModels)
	}
}
