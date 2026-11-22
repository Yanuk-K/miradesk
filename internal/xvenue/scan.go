package xvenue

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/links"
	"github.com/Yanuk-K/miradesk/internal/markets"
	"github.com/Yanuk-K/miradesk/internal/opps"
	"github.com/Yanuk-K/miradesk/internal/store"
	"github.com/Yanuk-K/miradesk/internal/venues/kalshi"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// Scanner pulls the existing Kalshi comparison for each market and hands the
// labelled pairs to Evaluate. It does not re-implement candidate matching or
// LLM labelling; both stay in opps/links.
type Scanner struct {
	Markets *markets.Hub
	Kalshi  *kalshi.Client
	Links   *links.Labeler
	Store   *store.Store
	Now     func() time.Time
}

// Request is one xvenue scan.
type Request struct {
	// Markets is explicit Polymarket ids/slugs/URLs; when set it wins over
	// Subjects.
	Markets []string
	// Subjects are searches (normally watchlist subjects) whose best
	// PerSubject markets are scanned.
	Subjects   []string
	PerSubject int
	// LabelBudget caps NEW model-labelled pairs across the whole scan. The
	// default is 30; 0 means cached labels only.
	LabelBudget      int
	Fees             Fees
	Tolerance        float64
	MinConfidence    float64
	HoldToSettlement bool
	MinNetCents      float64
}

// MarketScan is the per-Polymarket-market part of the report.
type MarketScan struct {
	Market     string      `json:"market"`
	Question   string      `json:"question"`
	Matches    int         `json:"matches"`
	Violations int         `json:"violations"`
	Labels     links.Stats `json:"labels"`
}

// Report is the CLI/tool payload.
type Report struct {
	At             time.Time    `json:"at"`
	Source         string       `json:"source"`
	MarketsScanned int          `json:"markets_scanned"`
	Labels         links.Stats  `json:"labels"`
	FeeModel       FeeModel     `json:"fee_model"`
	Counts         Counts       `json:"counts"`
	Rows           []Row        `json:"rows"`
	Markets        []MarketScan `json:"markets"`
	ExecutionNote  string       `json:"execution_note"`
	Errors         []string     `json:"errors,omitempty"`
	Warnings       []string     `json:"warnings,omitempty"`
}

const executionNote = "Kalshi is read-only from Miramarket. Every row is an arithmetic bound_violation under an LLM-labelled relation; both rulebooks must agree before the bound is real. These are checks on the relation, not executable cross-venue trades."

func (s *Scanner) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Scan resolves the requested markets, runs the existing compare path for
// each, and evaluates the labelled relations.
func (s *Scanner) Scan(ctx context.Context, req Request) (*Report, error) {
	if s == nil || s.Markets == nil || s.Markets.PM == nil {
		return nil, fmt.Errorf("xvenue: Polymarket client is not configured")
	}
	if s.Kalshi == nil {
		return nil, fmt.Errorf("xvenue: Kalshi client is not configured")
	}
	start := s.now()
	if req.LabelBudget < 0 {
		req.LabelBudget = 0
	}
	if req.PerSubject <= 0 {
		req.PerSubject = 1
	}
	if req.Fees.Name == "" {
		req.Fees = LiveFees()
	}
	if req.Tolerance <= 0 {
		req.Tolerance = DefaultTolerance
	}
	if req.MinConfidence <= 0 {
		req.MinConfidence = DefaultMinConfidence
	}
	opts := Options{Tolerance: req.Tolerance, MinConfidence: req.MinConfidence,
		HoldToSettlement: req.HoldToSettlement, MinNetCents: req.MinNetCents,
		Fees: req.Fees, Now: start}
	rep := &Report{At: start, FeeModel: req.Fees.Model(!req.HoldToSettlement),
		Rows: []Row{}, Markets: []MarketScan{}, ExecutionNote: executionNote,
		Errors: []string{}, Warnings: []string{}}

	ms, source, err := s.resolve(ctx, req, rep)
	if err != nil {
		return nil, err
	}
	if len(ms) == 0 {
		return nil, fmt.Errorf("xvenue: no markets to scan; pass a market id/subject or add a watchlist entry")
	}
	rep.Source = source
	rep.MarketsScanned = len(ms)
	budget := req.LabelBudget
	var inputs []Input
	for _, m := range ms {
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		ev := &polymarket.Event{ID: m.EventID, Title: m.EventTitle, URL: m.URL, Tags: m.Tags}
		matches, stats, err := opps.KalshiMatchesStats(ctx, s.Kalshi, s.Links, s.Markets.PM, m, ev, polymarket.BuilderFeeRate, budget, start)
		budget = chargeBudget(budget, stats)
		rep.Labels.Add(stats)
		scan := MarketScan{Market: m.ID, Question: m.Question, Matches: len(matches), Labels: stats}
		if err != nil {
			rep.Errors = append(rep.Errors, fmt.Sprintf("%s: %v", m.ID, err))
			rep.Markets = append(rep.Markets, scan)
			continue
		}
		in := Input{PM: marketFromPM(m, req.Fees)}
		if len(matches) > 0 {
			in.PM.YesBid, in.PM.YesAsk = matches[0].PMBid, matches[0].PMAsk
			if in.PM.YesBid > 0 && in.PM.YesAsk > 0 && in.PM.YesAsk >= in.PM.YesBid {
				in.PM.Mid = (in.PM.YesBid + in.PM.YesAsk) / 2
			}
		}
		for _, mt := range matches {
			p := Pair{B: marketFromKalshi(mt.Kalshi, req.Fees)}
			if mt.Label != nil {
				p.Relation, p.Confidence, p.Reason, p.LabelAt = mt.Label.Relation, mt.Label.Confidence, mt.Label.Reason, mt.Label.At
			}
			in.Pairs = append(in.Pairs, p)
		}
		inputs = append(inputs, in)
		rep.Markets = append(rep.Markets, scan)
	}
	rows, counts := Evaluate(inputs, opts)
	if rows == nil {
		rows = []Row{}
	}
	rep.Rows = rows
	rep.Counts = counts
	for i := range rep.Markets {
		for _, row := range rows {
			if row.Polymarket.Market == rep.Markets[i].Market {
				rep.Markets[i].Violations++
			}
		}
	}
	return rep, nil
}

func (s *Scanner) resolve(ctx context.Context, req Request, rep *Report) ([]*polymarket.Market, string, error) {
	var out []*polymarket.Market
	seen := map[string]bool{}
	add := func(m *polymarket.Market) {
		if m == nil || m.ID == "" || seen[m.ID] {
			return
		}
		seen[m.ID] = true
		out = append(out, m)
	}
	switch {
	case len(req.Markets) > 0:
		for _, ref := range req.Markets {
			ref = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ref), "pm:"))
			if ref == "" {
				continue
			}
			m, _, err := s.Markets.FindPolymarket(ctx, ref)
			if err != nil {
				rep.Errors = append(rep.Errors, fmt.Sprintf("%s: %v", ref, err))
				continue
			}
			add(m)
		}
		return out, "markets", nil
	case len(req.Subjects) > 0:
		for _, sub := range req.Subjects {
			sub = strings.TrimSpace(sub)
			if sub == "" {
				continue
			}
			ms, err := s.Markets.PM.Search(ctx, sub, req.PerSubject, false)
			if err != nil {
				rep.Errors = append(rep.Errors, fmt.Sprintf("%s: %v", sub, err))
				continue
			}
			if len(ms) == 0 {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("%q matched no open Polymarket market", sub))
				continue
			}
			for i := range ms {
				add(&ms[i])
			}
		}
		return out, "subjects", nil
	default:
		if s.Store == nil {
			return nil, "", fmt.Errorf("xvenue: no market/subject given and no store for the watchlist")
		}
		ws, err := s.Store.Watchlist(ctx)
		if err != nil {
			return nil, "", err
		}
		if len(ws) == 0 {
			return nil, "", fmt.Errorf("xvenue: watchlist is empty; add one or pass a market id/subject")
		}
		for _, w := range ws {
			ms, err := s.Markets.PM.Search(ctx, w.Subject, req.PerSubject, false)
			if err != nil {
				rep.Errors = append(rep.Errors, fmt.Sprintf("%s: %v", w.Subject, err))
				continue
			}
			if len(ms) == 0 {
				rep.Warnings = append(rep.Warnings, fmt.Sprintf("watchlist %q matched no open Polymarket market", w.Subject))
				continue
			}
			for i := range ms {
				add(&ms[i])
			}
		}
		return out, "watchlist", nil
	}
}

// chargeBudget removes every attempted label, not only the successful ones:
// a failed or omitted pair still spent a model call. Cached-only scans have
// Attempted == 0 and leave the budget untouched.
func chargeBudget(budget int, stats links.Stats) int {
	budget -= stats.Attempted
	if budget < 0 {
		return 0
	}
	return budget
}

func marketFromPM(m *polymarket.Market, fees Fees) Market {
	return Market{Venue: "polymarket", Ref: m.ID, Title: m.Question, YesBid: m.BestBid, YesAsk: m.BestAsk,
		Mid: pmMid(m), URL: m.URL, Fee: fees.PM(m), Event: m.EventID}
}

func marketFromKalshi(k kalshi.Market, fees Fees) Market {
	return Market{Venue: "kalshi", Ref: k.Ticker, Title: k.Title, YesLabel: k.YesLabel, YesBid: k.YesBid, YesAsk: k.YesAsk,
		Mid: k.Mid(), URL: k.URL(), Fee: fees.Kalshi(), Event: k.EventTicker, Exclusive: k.Exclusive}
}

func pmMid(m *polymarket.Market) float64 {
	if m.BestBid > 0 && m.BestAsk > 0 && m.BestAsk >= m.BestBid {
		return (m.BestBid + m.BestAsk) / 2
	}
	if m.YesPrice > 0 {
		return m.YesPrice
	}
	return 0
}
