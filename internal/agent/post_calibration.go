package agent

import (
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/account"
	"github.com/Yanuk-K/miradesk/internal/opps"
	"github.com/Yanuk-K/miradesk/internal/runs"
	"github.com/Yanuk-K/miradesk/internal/thesis"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// classCalibration measures the paused class at zero capital. It unions the
// resolved thesis forecasts (the theses table, scored by thesis.Monitor when
// the market settles) with the settled Polymarket legs in the cached run
// history, deduped by (market_id, outcome).
//
// A thesis carries both the market price and the blend's probability, so it
// can prove skill. A run leg records only the entry price, so it adds a
// resolved outcome but no model probability: Resolved can grow from runs,
// Skill can only grow from thesis forecasts. That is deliberate — twenty
// resolved run legs alone leave Skill at zero and the gate stays closed.
func classCalibration(c *Call) map[account.LegClass]account.ClassCalibration {
	if c == nil || c.A == nil {
		return nil
	}
	var samples []account.CalibrationSample
	store := c.A.d.Store

	repo := c.A.d.Theses
	if repo == nil && store != nil {
		repo = &thesis.Repo{Store: store}
	}
	if repo != nil && repo.Store != nil {
		if ts, err := repo.List(c.Ctx, []string{thesis.StatusResolved}, 10000); err == nil {
			for i := range ts {
				if s, ok := thesisSample(&ts[i]); ok {
					samples = append(samples, s)
				}
			}
		}
	}

	book := c.A.d.Runs
	if book == nil && store != nil {
		var pm *polymarket.Client
		if c.A.d.Markets != nil {
			pm = c.A.d.Markets.PM
		}
		book = &runs.Book{Store: store, PM: pm}
	}
	if book != nil {
		if legs, err := book.ResolvedPolymarketLegs(c.Ctx); err == nil {
			samples = append(samples, runSamples(legs)...)
		}
	}
	return account.BuildCalibration(samples)
}

// thesisSample classifies a resolved thesis by the side it would have bought,
// at the time it was forecast. Using time.Now here would put every resolved
// market in the past and classify none of them as short-dated.
func thesisSample(t *thesis.Thesis) (account.CalibrationSample, bool) {
	if t == nil || t.Scores == nil || strings.TrimSpace(t.MarketID) == "" {
		return account.CalibrationSample{}, false
	}
	at, ok := thesisTime(t)
	if !ok {
		return account.CalibrationSample{}, false
	}
	side := strings.ToUpper(strings.TrimSpace(t.Side))
	if side != "YES" && side != "NO" {
		side = "YES" // PASS is still a forecast of the question; measure it as YES
	}
	outcomes, tokens, prices := thesisBook(t)
	label := t.OutcomeLabel(side)
	leg := account.PostLeg{
		Market: t.Question, MarketID: t.MarketID, EventID: t.EventID, Venue: "polymarket",
		Outcome: label, TokenID: tokenForSide(tokens, side),
		Outcomes: outcomes, TokenIDs: tokens, Prices: prices,
		EndDate: t.EndDate,
		IsTouch: opps.IsTouchKind(t.BarrierKind) || opps.IsTouchKind(opps.BarrierKind(t.Question)),
	}
	return account.CalibrationSample{
		MarketID: t.MarketID, Outcome: label, Class: account.ClassifyLeg(leg, at),
		BrierMarket: t.Scores.BrierMarket, BrierBlend: t.Scores.BrierBlend, Scored: true,
	}, true
}

func thesisTime(t *thesis.Thesis) (time.Time, bool) {
	for _, raw := range []string{t.ForecastAt, t.CreatedAt} {
		if at, ok := parseAnyTime(raw); ok {
			return at, true
		}
	}
	if t.DaysLeft > 0 && strings.TrimSpace(t.EndDate) != "" {
		if end, ok := parseAnyTime(t.EndDate); ok {
			return end.Add(-time.Duration(t.DaysLeft * 24 * float64(time.Hour))), true
		}
	}
	return time.Time{}, false
}

// thesisBook builds the market's outcome arrays in Gamma's own order. The
// thesis's Side is YES/NO, so the price is index 0/1 regardless of whether the
// labels are "Yes"/"No", "Up"/"Down" or candidate names.
func thesisBook(t *thesis.Thesis) (outcomes, tokens []string, prices []float64) {
	outcomes = append(outcomes, t.Outcomes...)
	tokens = append(tokens, t.TokenIDs...)
	if len(outcomes) == 0 {
		outcomes = []string{"Yes", "No"}
	}
	prices = make([]float64, len(outcomes))
	if len(prices) > 0 {
		if t.AskYes > 0 {
			prices[0] = t.AskYes
		} else {
			prices[0] = t.PMarket
		}
	}
	if len(prices) > 1 {
		if t.AskNo > 0 {
			prices[1] = t.AskNo
		} else {
			prices[1] = 1 - t.PMarket
		}
	}
	return outcomes, tokens, prices
}

func tokenForSide(tokens []string, side string) string {
	i := 0
	if strings.EqualFold(side, "NO") {
		i = 1
	}
	if i < len(tokens) {
		return tokens[i]
	}
	return ""
}

// runSamples groups a run's settled legs by event and classifies them as one
// unit. A leg that settled at expiry is hold-to-resolution, so a multi-leg
// same-event run is treated as a basket rather than counted as several paused
// longshots. That is deliberately conservative: it can undercount the paused
// class (the gate stays closed longer), never overcount it and reopen on
// basket legs. A run that spreads across events is classified leg by leg.
func runSamples(legs []runs.ResolvedLeg) []account.CalibrationSample {
	if len(legs) == 0 {
		return nil
	}
	byRun := map[string][]runs.ResolvedLeg{}
	var order []string
	for _, l := range legs {
		if _, ok := byRun[l.RunID]; !ok {
			order = append(order, l.RunID)
		}
		byRun[l.RunID] = append(byRun[l.RunID], l)
	}
	var out []account.CalibrationSample
	for _, runID := range order {
		group := byRun[runID]
		at, ok := parseAnyTime(group[0].StartedAt)
		if !ok {
			// Without the run's start time a resolved market looks expired
			// and would silently drop out of the class count.
			continue
		}
		post := make([]account.PostLeg, 0, len(group))
		for _, l := range group {
			gid := ""
			if l.EventID != "" {
				gid = runID + "|" + l.EventID
			}
			post = append(post, account.PostLeg{
				Market: l.Question, MarketID: l.MarketID, EventID: l.EventID, Venue: "polymarket",
				Outcome: l.Outcome, TokenID: l.TokenID,
				Outcomes: []string{l.Outcome}, TokenIDs: []string{l.TokenID}, Prices: []float64{l.EntryPrice},
				EndDate: l.EndDate, IsTouch: opps.IsTouchKind(opps.BarrierKind(l.Question)),
				GroupID: gid, HoldToResolution: l.HoldToResolution,
			})
		}
		decisions := account.ClassifyLegs(post, at)
		for i, l := range group {
			out = append(out, account.CalibrationSample{
				MarketID: l.MarketID, Outcome: l.Outcome, Class: decisions[i].Class,
				BrierMarket: (l.EntryPrice - l.Resolved) * (l.EntryPrice - l.Resolved),
			})
		}
	}
	return out
}

func parseAnyTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05-07:00:00", "2006-01-02 15:04:05-07:00:00",
		"2006-01-02 15:04:05-07:00", "2006-01-02 15:04:05-07", "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}
