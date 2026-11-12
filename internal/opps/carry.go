package opps

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// Settlement carry: an outcome has been proposed to UMA, the liveness window
// is running out, and the proposed side still trades under 0.99. Unless
// someone disputes, it pays $1 at settlement. Polymarket's fee is
// rate × p(1−p) per share, so near 1 it is a fraction of a percent; the
// risk is a dispute, which delays settlement by days and can flip it.

const (
	carryMaxPrice = 0.99
	carryMinEdge  = 0.002 // per $ spent, after fees
	carryMinLiq   = 200.0
	carryChecks   = 40 // markets whose resolution and book are fetched per scan
)

// carryCandidates keeps proposed two-outcome markets whose leading side is
// priced between 0.5 and 0.99 (a proposal on the trailing side is a dispute
// signal, not carry), busiest first.
func carryCandidates(ms []polymarket.Market, n int) []polymarket.Market {
	var out []polymarket.Market
	for _, m := range ms {
		if m.Closed || len(m.Outcomes) != 2 || len(m.TokenIDs) != 2 || len(m.Prices) != 2 || m.Liquidity < carryMinLiq {
			continue
		}
		top := math.Max(m.Prices[0], m.Prices[1])
		if top < 0.5 || top >= carryMaxPrice {
			continue
		}
		out = append(out, m)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Volume24h+out[i].Liquidity > out[j].Volume24h+out[j].Liquidity })
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// Carry prices one proposed market from the proposed side's asks. It
// returns nil when there is nothing to collect after fees.
func Carry(m polymarket.Market, v *polymarket.Review, book *polymarket.Book, now time.Time) *Opportunity {
	if v == nil || v.State != "proposed" || v.ProposedIndex < 0 || v.ProposedIndex >= len(m.TokenIDs) || book == nil {
		return nil
	}
	// An early proposal that the event won't happen is the classic bad
	// proposal; skip it rather than call it carry.
	if v.Early && !strings.EqualFold(v.Proposed, "Yes") {
		return nil
	}
	cost := func(p float64) float64 { return p * (1 + m.TakerFee(p) + polymarket.BuilderFeeRate) }
	var shares, spend float64
	for _, l := range book.Asks { // ascending
		if l.Price >= carryMaxPrice {
			break
		}
		if c := cost(l.Price); (1-c)/c < carryMinEdge {
			break
		}
		shares += l.Size
		spend += l.Size * cost(l.Price)
	}
	if shares <= 0 {
		return nil
	}
	best := book.Asks[0].Price
	edge := 1 - cost(best)
	ret := edge / cost(best)
	hours := v.HoursLeft
	outcome := m.Outcomes[v.ProposedIndex]
	o := &Opportunity{ID: oppID(KindCarry, m.ID+"/"+outcome), Kind: KindCarry, Venue: "polymarket", MarketID: m.ID, EventID: m.EventID,
		EventTitle: m.EventTitle, URL: m.URL, Subject: subjectOf(m.Question+" "+m.EventTitle, m.Tags, ""),
		Liquidity: m.Liquidity, Edge: round(edge, 4), ReturnPct: round(ret*100, 2),
		DaysLeft: round(hours/24, 2),
		Legs:     []Leg{{MarketID: m.ID, Question: m.Question, Outcome: outcome, Price: best, Shares: round(book.Asks[0].Size, 2), TokenID: m.TokenIDs[v.ProposedIndex]}}}
	when := "any moment now"
	if v.SettlesBy != "" && hours > 0 {
		when = fmt.Sprintf("in about %.1fh (%s)", hours, v.SettlesBy)
	}
	o.Title = fmt.Sprintf("%s settles %s: %s at %.3f, %+.2f%% after fees", short(m.Question, 70), when, outcome, best, o.ReturnPct)
	o.Why = fmt.Sprintf("%s was proposed as the outcome. Unless someone disputes it, the market settles at $1 per %s share %s. The best ask is %.3f; after Polymarket's fee (%.2f%% at this price) and Miramarket's 0.1%%, each $1 returns %.2f%%. About %s can be bought below 0.99 at that edge or better.",
		outcome, outcome, when, best, m.TakerFee(best)*100, ret*100, usd(spend))
	if v.Disputes > 0 {
		o.Why += fmt.Sprintf(" An earlier proposal was disputed (%d so far), so a second dispute would send it to UMA's vote and hold the money for days.", v.Disputes)
	}
	o.Action = "Read the rules and the resolution source: if the proposal matches them, buy the proposed side and hold to resolution. A dispute delays the payout 2 to 4 days and can overturn it."
	minUSD := math.Max(1, 5*best*(1+m.TakerFee(best)+polymarket.BuilderFeeRate))
	o.MinUSD = round(minUSD, 2)
	o.Details = map[string]any{"proposed_outcome": outcome, "expected_settlement": v.SettlesBy, "hours_to_settlement": hours,
		"uma_bond_usd": v.BondUSD, "disputes_so_far": v.Disputes, "early_proposal": v.Early,
		"fee_per_usd": round(m.TakerFee(best)+polymarket.BuilderFeeRate, 5), "fillable_usd_below_0.99": round(spend, 2), "shares_below_0.99": round(shares, 2)}
	if hours >= 1 {
		o.Details["annualized_pct"] = round(annualize(ret, hours/24), 0)
	}
	// Return, weighted by how much it absorbs; prior disputes halve it.
	score := clamp(800*ret*sizeW(spend), 0, 100)
	if v.Disputes > 0 || v.Early {
		score /= 2
	}
	o.Score = round(score, 1)
	o.Spec = basketSpec("Carry: "+m.Question, o.Legs, math.Max(o.MinUSD, 5))
	return o
}

func (s *Scanner) carry(ctx context.Context, now time.Time) ([]Opportunity, error) {
	ms, err := s.Markets.PM.UnderReview(ctx, "proposed", 1000)
	if err != nil {
		return nil, err
	}
	cands := carryCandidates(ms, carryChecks)
	var out []Opportunity
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, m := range cands {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			v, err := s.Markets.PM.Review(ctx, &m, now)
			if err != nil || v.State != "proposed" || v.ProposedIndex < 0 {
				return
			}
			b, err := s.Markets.PM.Book(ctx, m.TokenIDs[v.ProposedIndex])
			if err != nil {
				return
			}
			if o := Carry(m, v, b, now); o != nil {
				mu.Lock()
				out = append(out, *o)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return out, nil
}
