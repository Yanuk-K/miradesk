// Command pmstudy is the Phase 1 Polymarket short-duration crypto Up/Down
// market-making feasibility tool. It is paper-only: capture, latency probes,
// normalization, analytics and replay simulation; it never signs or submits an
// order and needs no API keys.
//
//	pmstudy capture  --out data/pm-mm --series all --lead 15m
//	pmstudy latency  --out data/pm-mm/reports/latency.json
//	pmstudy normalize --out data/pm-mm --db data/pm-mm/capture.db
//	pmstudy analyze  --db data/pm-mm/capture.db --out data/pm-mm/reports
//	pmstudy sim      --db data/pm-mm/capture.db --out data/pm-mm/reports
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Yanuk-K/miradesk/internal/pmstudy"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: pmstudy <capture|latency|normalize|analyze|sim> [flags]")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "capture":
		err = runCapture(os.Args[2:])
	case "latency":
		err = runLatency(os.Args[2:])
	case "normalize":
		err = runNormalize(os.Args[2:])
	case "enrich":
		err = runEnrich(os.Args[2:])
	case "analyze":
		err = runAnalyze(os.Args[2:])
	case "sim":
		err = runSim(os.Args[2:])
	default:
		err = fmt.Errorf("unknown subcommand %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "pmstudy:", err)
		os.Exit(1)
	}
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if path == "" {
		fmt.Println(string(b))
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
}

func runCapture(args []string) error {
	fs := flag.NewFlagSet("capture", flag.ExitOnError)
	out := fs.String("out", "data/pm-mm", "output root")
	seriesArg := fs.String("series", "all", "comma list of asset-dur (btc-5m,eth-15m) or all")
	lead := fs.Duration("lead", 15*time.Minute, "start capturing a window this long before its start")
	grace := fs.Duration("grace", 20*time.Second, "keep a window connection this long after its end")
	tick := fs.Duration("tick", 2*time.Second, "discovery cadence")
	fs.Parse(args)
	var series []pmstudy.Series
	if *seriesArg == "all" || *seriesArg == "" {
		series = pmstudy.DefaultSeries
	} else {
		for _, key := range strings.Split(*seriesArg, ",") {
			key = strings.TrimSpace(key)
			s, ok := pmstudy.SeriesByKey(key)
			if !ok {
				return fmt.Errorf("unknown series %q", key)
			}
			series = append(series, s)
		}
	}
	ctx, cancel := signalContext()
	defer cancel()
	c := pmstudy.NewCapturer(pmstudy.CaptureConfig{
		OutDir: *out, Series: series, Lead: *lead, Grace: *grace, Tick: *tick,
		Logger: log.New(os.Stderr, "", log.LstdFlags|log.Lmicroseconds),
	})
	return c.Run(ctx)
}

func runLatency(args []string) error {
	fs := flag.NewFlagSet("latency", flag.ExitOnError)
	out := fs.String("out", "data/pm-mm/reports/latency.json", "output JSON path")
	fs.Parse(args)
	ctx, cancel := signalContext()
	defer cancel()
	rep, err := pmstudy.RunLatencyProbes(ctx, pmstudy.NewHTTPClient())
	if err != nil {
		return err
	}
	if err := writeJSON(*out, rep); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(b))
	return nil
}
