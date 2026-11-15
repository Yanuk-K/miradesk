package agent

import (
	"strings"

	"github.com/Yanuk-K/miradesk/internal/account"
	"github.com/Yanuk-K/miradesk/internal/opps"
	"github.com/Yanuk-K/miradesk/internal/strategy"
)

// postExposure applies the desk's underlying cap at the point a post is
// prepared. It reads the open book when the account view is configured and
// checks every BUY leg against it and against the post's own earlier legs.
// A failure to read the book is a refusal, not a silent pass: posting a fifth
// BTC leg because the portfolio call timed out is the bug this rule exists to
// prevent.
func postExposure(c *Call, s *strategy.Strategy, labels map[string]string) account.PostDecision {
	legs := postLegs(c, s, labels)
	if len(legs) == 0 {
		return account.PostDecision{Allowed: true, Limit: account.MaxOpenPerUnderlying}
	}
	d := account.PostDecision{Allowed: true, Limit: account.MaxOpenPerUnderlying}
	var open []account.Position
	if c.A.d.Account == nil {
		d.Note = "open book unavailable (account view is not configured); the post's own legs were checked"
	} else if sn, err := c.A.d.Account.Snapshot(c.Ctx, false); err != nil {
		return account.PostDecision{Allowed: false, Reason: "exposure check unavailable: " + err.Error(), Limit: account.MaxOpenPerUnderlying}
	} else {
		open = sn.Positions
	}
	checked := account.CheckPost(open, legs)
	if d.Note != "" {
		if checked.Note != "" {
			checked.Note = d.Note + "; " + checked.Note
		} else {
			checked.Note = d.Note
		}
	}
	return checked
}

// postLegs turns a strategy's BUY actions into exposure legs, resolving the
// underlying and resolution date from the venue's own market data. A leg that
// cannot be resolved keeps an empty underlying and a note, so CheckPost
// refuses it with a reason instead of counting it as unique.
func postLegs(c *Call, s *strategy.Strategy, labels map[string]string) []account.PostLeg {
	var out []account.PostLeg
	seen := map[string]bool{}
	for _, n := range s.Nodes {
		if n.Action == nil || n.Action.ActionType != strategy.ActBuy || n.Action.Target.Market == nil {
			continue
		}
		t := n.Action.Target
		venue := strategy.NormalizeVenue(t.Venue)
		if venue == "" {
			venue = strategy.VenuePolymarket
		}
		id := strings.TrimSpace(t.Market.MarketID)
		if id == "" {
			continue
		}
		key := venue + "|" + id
		if seen[key] {
			continue
		}
		seen[key] = true
		leg := account.PostLeg{Market: id, Venue: venue}
		switch venue {
		case strategy.VenuePolymarket:
			if c.A.d.Markets != nil && c.A.d.Markets.PM != nil {
				if m, _, err := c.A.d.Markets.FindPolymarket(c.Ctx, id); err == nil && m != nil {
					leg.Market, leg.EndDate = m.Question, m.EndDate
					leg.Underlying, leg.UnderlyingNote = opps.UnderlyingOf(m.Question+" "+m.EventTitle, m.Tags, "polymarket", "", "")
				} else if err != nil {
					leg.UnderlyingNote = "market could not be resolved: " + err.Error()
				}
			}
		case strategy.VenueHyperliquid:
			if c.A.d.Markets != nil && c.A.d.Markets.HL != nil {
				if rm, err := c.A.d.Markets.ResolveMarket(c.Ctx, venue, id, t.Market.OutcomeToken); err == nil {
					leg.Market, leg.EndDate = rm.Label, rm.EndDate
					leg.Underlying, leg.UnderlyingNote = opps.UnderlyingOf(rm.Label, nil, venue, rm.Label, rm.Label)
				} else {
					leg.UnderlyingNote = "perp could not be resolved: " + err.Error()
				}
			}
			if leg.Underlying == "" {
				leg.Underlying, _ = opps.UnderlyingOf(id, nil, "hyperliquid", id, id)
			}
		case strategy.VenueBaseStocks:
			if c.A.d.Markets != nil {
				if rm, err := c.A.d.Markets.ResolveMarket(c.Ctx, venue, id, ""); err == nil {
					leg.Market, leg.EndDate = rm.Label, rm.EndDate
					leg.Underlying, leg.UnderlyingNote = opps.UnderlyingOf(rm.Label, nil, venue, rm.Label, rm.Label)
				}
			}
			if leg.Underlying == "" {
				leg.Underlying, _ = opps.UnderlyingOf(id, nil, "base_stocks", "", id)
			}
		}
		// The saved graph's label is the same resolution the compiler saw; it
		// is the fallback when the live lookup is unavailable.
		if label := labels[key]; label != "" {
			if leg.Market == id {
				leg.Market = label
			}
			if leg.Underlying == "" {
				if u, note := opps.UnderlyingOf(label, nil, venue, "", ""); u != "" {
					leg.Underlying, leg.UnderlyingNote = u, ""
				} else if leg.UnderlyingNote == "" {
					leg.UnderlyingNote = note
				}
			}
		}
		out = append(out, leg)
	}
	return out
}
