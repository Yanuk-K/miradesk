package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/Yanuk-K/miradesk/internal/pmstudy"
)

func runNormalize(args []string) error {
	fs := flag.NewFlagSet("normalize", flag.ExitOnError)
	out := fs.String("out", "data/pm-mm", "capture root")
	db := fs.String("db", "data/pm-mm/capture.db", "SQLite output path")
	fs.Parse(args)
	start := time.Now()
	logger := log.New(os.Stderr, "", log.LstdFlags)
	err := pmstudy.Normalize(*out, *db, logger.Printf)
	logger.Printf("normalize finished in %s", time.Since(start).Round(time.Millisecond))
	return err
}

func runEnrich(args []string) error {
	fs := flag.NewFlagSet("enrich", flag.ExitOnError)
	db := fs.String("db", "data/pm-mm/capture.db", "SQLite path")
	wallet := fs.String("wallet", "0x5916ce250c0b3e32eed3303ffb2938cab0b42a0b", "wallet whose public activity to record")
	maxPages := fs.Int("max-pages", 60, "max cursor pages per market")
	fs.Parse(args)
	logger := log.New(os.Stderr, "", log.LstdFlags)
	ctx, cancel := signalContext()
	defer cancel()
	return pmstudy.Enrich(ctx, pmstudy.NewHTTPClient(), pmstudy.EnrichOptions{
		DBPath: *db, Wallet: *wallet, MaxPage: *maxPages, Logf: logger.Printf,
	})
}

func runAnalyze(args []string) error {
	fs := flag.NewFlagSet("analyze", flag.ExitOnError)
	db := fs.String("db", "data/pm-mm/capture.db", "SQLite path")
	out := fs.String("out", "data/pm-mm/reports", "report output directory")
	wallet := fs.String("wallet", "0x5916ce250c0b3e32eed3303ffb2938cab0b42a0b", "wallet for cross-check")
	fs.Parse(args)
	logger := log.New(os.Stderr, "", log.LstdFlags)
	rep, err := pmstudy.Analyze(pmstudy.AnalyzeOptions{DBPath: *db, Wallet: *wallet, Logf: logger.Printf})
	if err != nil {
		return err
	}
	if err := writeJSON(*out+"/analysis.json", rep); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(struct {
		Overall *pmstudy.GroupStats  `json:"overall"`
		Groups  []pmstudy.GroupStats `json:"groups"`
	}{rep.Overall, rep.Coverage}, "", "  ")
	fmt.Println(string(b))
	logger.Printf("analyze: wrote %s/analysis.json", *out)
	return nil
}
