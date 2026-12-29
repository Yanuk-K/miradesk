// Package config loads runtime configuration from the environment (and an
// optional .env file) so the binary stays a single, dependency-free artifact.
package config

import (
	"bufio"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Addr          string
	PublicURL     string // externally reachable base URL, used in widgets.json / agents.json links
	DataDir       string
	AllowedOrigin []string
	APIKeys       []string // optional bearer/X-API-KEY tokens required on /v1/* and widget routes

	// LLM (OpenAI-compatible; defaults target OpenCode Go)
	LLMBaseURL   string
	LLMAPIKey    string
	LLMModel     string // main agent model
	LLMFastModel string // cheap model for sentiment scoring / summarization
	LLMModels    []string
	// ForecastModels are the distinct models thesis_forecast samples (two
	// models x two views minimum). Empty/one model falls back to LLMModels.
	ForecastModels []string
	LLMUserAgent   string
	LLMMaxTokens   int
	LLMTimeout     time.Duration
	AgentMaxSteps  int

	// Optional research providers
	TavilyKey      string
	ExaKey         string
	BraveKey       string
	DeepSeekWebKey string // DeepSeek Search API (/v1/tools/search)
	FinnhubKey     string
	CryptoPanicKey string
	XBearerToken   string // X API v2 recent search
	RedditClientID string
	RedditSecret   string

	// Miramarket. Account/strategy operations run through the official CLI;
	// MIRAMARKET_API_URL / _CONVEX_URL / _WEB_URL / _PRIVY_APP_ID set in the
	// environment (or .env) are inherited by the CLI process unchanged.
	MiramarketCLI       string // command, e.g. "miramarket-cli" or "node …/bin/run.js"
	MiramarketConfigDir string // optional MIRAMARKET_CONFIG_DIR for the CLI
	MiramarketAPIURL    string // public market-data API (base-stocks quotes)
	MiramarketAppURL    string // web app, for deep links
	// A self-hosted Miramarket service (MIRAMARKET_SELFHOST_URL and _TOKEN):
	// when set, account and strategy operations go to its API instead of
	// the CLI.
	MiramarketSelfHostURL   string
	MiramarketSelfHostToken string

	// BaseRPCURL is the Base JSON-RPC endpoint used for size-aware Aerodrome
	// token quotes in the carry desk (public endpoint by default).
	BaseRPCURL string

	// TypeSafe System One (Jev) for typed intent/argument judgments
	TypesafeKey   string
	TypesafeModel string

	FREDAPIKey   string // optional: full FRED search + series metadata
	SECUserAgent string // SEC EDGAR requires "Name email@example.com"

	// BankrollUSD is the book position sizing works from when neither the
	// caller nor a connected Miramarket account supplies one. Conservative by
	// default: sizing a demo-size desk as if it had a large book would post
	// orders the desk cannot fund.
	BankrollUSD float64

	WatchInterval time.Duration
	OppsInterval  time.Duration // opportunity scanner; 0 disables
	LogLevel      string
}

func Load() Config {
	home := homeDir()
	if f := os.Getenv("MMR_ENV_FILE"); f != "" {
		home = filepath.Dir(f)
	}
	loadDotEnv(filepath.Join(home, filepath.Base(env("MMR_ENV_FILE", ".env"))))
	c := Config{
		Addr:          env("MMR_ADDR", "127.0.0.1:7070"),
		PublicURL:     strings.TrimRight(env("MMR_PUBLIC_URL", "http://localhost:7070"), "/"),
		DataDir:       under(home, env("MMR_DATA_DIR", "data")),
		AllowedOrigin: list(env("MMR_CORS_ORIGINS", "")),
		APIKeys:       list(env("MMR_API_KEYS", "")),

		LLMBaseURL:     strings.TrimRight(env("LLM_BASE_URL", "https://opencode.ai/zen/go/v1"), "/"),
		LLMAPIKey:      env("LLM_API_KEY", env("OPENCODE_API_KEY", "")),
		LLMModel:       env("LLM_MODEL", "deepseek-v4.1-flash"),
		LLMFastModel:   env("LLM_FAST_MODEL", "deepseek-v4.1-flash"),
		LLMModels:      list(env("LLM_MODELS", "deepseek-v4.1-flash,kimi-k3,glm-5.3,deepseek-v4-pro,mimo-v2.6-pro")),
		ForecastModels: list(env("LLM_FORECAST_MODELS", "")),
		LLMUserAgent:   env("LLM_USER_AGENT", "miramarket-research/0.1"),
		LLMMaxTokens:   envInt("LLM_MAX_TOKENS", 8192),
		LLMTimeout:     time.Duration(envInt("LLM_TIMEOUT_SECONDS", 180)) * time.Second,
		AgentMaxSteps:  envInt("AGENT_MAX_STEPS", 16),

		TavilyKey:      env("TAVILY_API_KEY", ""),
		ExaKey:         env("EXA_API_KEY", ""),
		BraveKey:       env("BRAVE_API_KEY", ""),
		DeepSeekWebKey: env("DEEPSEEK_WEB_API_KEY", ""),
		FinnhubKey:     env("FINNHUB_API_KEY", ""),
		CryptoPanicKey: env("CRYPTOPANIC_API_KEY", ""),
		XBearerToken:   env("X_BEARER_TOKEN", ""),
		RedditClientID: env("REDDIT_CLIENT_ID", ""),
		RedditSecret:   env("REDDIT_CLIENT_SECRET", ""),

		MiramarketCLI:       env("MIRAMARKET_CLI", "miramarket-cli"),
		MiramarketConfigDir: env("MIRAMARKET_CONFIG_DIR", ""),
		MiramarketAPIURL:    strings.TrimRight(env("MIRAMARKET_API_URL", "https://api.miramarket.org"), "/"),
		MiramarketAppURL:    strings.TrimRight(env("MIRAMARKET_WEB_URL", "https://app.miramarket.org"), "/"),

		MiramarketSelfHostURL:   strings.TrimRight(env("MIRAMARKET_SELFHOST_URL", ""), "/"),
		MiramarketSelfHostToken: env("MIRAMARKET_SELFHOST_TOKEN", ""),

		BaseRPCURL: env("BASE_RPC_URL", "https://mainnet.base.org"),

		BankrollUSD: envFloat("MMR_BANKROLL_USD", 250),

		TypesafeKey:   env("TYPESAFE_API_KEY", ""),
		TypesafeModel: env("TYPESAFE_MODEL", "jev-latest"),

		FREDAPIKey:   env("FRED_API_KEY", ""),
		SECUserAgent: env("SEC_USER_AGENT", ""),

		WatchInterval: time.Duration(envInt("MMR_WATCH_INTERVAL_MINUTES", 60)) * time.Minute,
		OppsInterval:  time.Duration(envInt("MMR_OPPS_INTERVAL_MINUTES", 15)) * time.Minute,
		LogLevel:      env("MMR_LOG_LEVEL", "info"),
	}
	if !slices.Contains(c.LLMModels, c.LLMModel) {
		c.LLMModels = append([]string{c.LLMModel}, c.LLMModels...)
	}
	if len(c.ForecastModels) == 0 {
		c.ForecastModels = append([]string{}, c.LLMModels...)
	}
	c.ForecastModels = dedupeList(c.ForecastModels)
	return c
}

func dedupeList(xs []string) []string {
	var out []string
	for _, x := range xs {
		if x != "" && !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

func env(k, def string) string {
	if v, ok := os.LookupEnv(k); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func envInt(k string, def int) int {
	if n, err := strconv.Atoi(env(k, "")); err == nil {
		return n
	}
	return def
}

func envFloat(k string, def float64) float64 {
	if f, err := strconv.ParseFloat(env(k, ""), 64); err == nil {
		return f
	}
	return def
}

func list(s string) []string {
	var out []string
	for p := range strings.SplitSeq(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// loadDotEnv sets variables from a KEY=VALUE file without overriding the real
// environment. Missing file is fine.
// homeDir is where .env and data/ live: the working directory when it has a
// .env, else the project the binary was built into (bin/miradesk -> ..), so MCP
// clients that launch "miradesk mcp" from elsewhere still find the configuration.
func homeDir() string {
	if _, err := os.Stat(".env"); err == nil {
		return "."
	}
	if exe, err := os.Executable(); err == nil {
		if exe, err = filepath.EvalSymlinks(exe); err == nil {
			for _, dir := range []string{filepath.Dir(exe), filepath.Dir(filepath.Dir(exe))} {
				if _, err := os.Stat(filepath.Join(dir, ".env")); err == nil {
					return dir
				}
			}
		}
	}
	return "."
}

// under resolves a relative path from .env against the directory holding it.
func under(home, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(home, p)
}

func loadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		v = strings.Trim(v, `"'`)
		if _, exists := os.LookupEnv(k); !exists {
			os.Setenv(k, v)
		}
	}
}
