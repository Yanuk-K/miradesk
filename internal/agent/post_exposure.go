package agent

import (
	"strings"
	"time"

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
//
// It returns the legs it checked so the class gate can run on exactly the same
// resolution, without a second round of market lookups.
func postExposure(c *Call, s *strategy.Strategy, labels map[string]string) (account.PostDecision, []account.PostLeg) {
	legs := postLegs(c, s, labels)
	if len(legs) == 0 {
		return account.PostDecision{Allowed: true, Limit: account.MaxOpenPerUnderlying}, legs
	}
	d := account.PostDecision{Allowed: true, Limit: account.MaxOpenPerUnderlying}
	var open []account.Position
	if c.A.d.Account == nil {
		d.Note = "open book unavailable (account view is not configured); the post's own legs were checked"
	} else if sn, err := c.A.d.Account.Snapshot(c.Ctx, false); err != nil {
		return account.PostDecision{Allowed: false, Reason: "exposure check unavailable: " + err.Error(), Limit: account.MaxOpenPerUnderlying}, legs
	} else {
		open = sn.Positions
	}
	checked := account.CheckPost(open, exposureLegs(legs))
	if d.Note != "" {
		if checked.Note != "" {
			checked.Note = d.Note + "; " + checked.Note
		} else {
			checked.Note = d.Note
		}
	}
	return checked, legs
}

// postPolicy runs the class-calibration gate on the legs the exposure rule
// already resolved.
func postPolicy(c *Call, legs []account.PostLeg) account.PolicyDecision {
	return account.CheckPolicy(legs, classCalibration(c), time.Now())
}

// postLegs turns a strategy's BUY actions into exposure legs, resolving the
// underlying and resolution date from the venue's own market data. A leg that
// cannot be resolved keeps an empty underlying and a note, so CheckPost
// refuses it with a reason instead of counting it as unique. The same lookup
// fills the Polymarket metadata the class policy needs; when it fails, MetaErr
// carries the failure so the class check refuses rather than silently passing.
func postLegs(c *Call, s *strategy.Strategy, labels map[string]string) []account.PostLeg {
	var out []account.PostLeg
	seen := map[string]bool{}
	groups := splitBasketGroups(s)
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
		tokenID := strings.TrimSpace(t.Market.TokenID)
		if id == "" && venue == strategy.VenuePolymarket {
			// A raw graph may identify the market only by its CLOB token;
			// Resolve accepts a token id, so use it rather than dropping the
			// leg before the class check can see it.
			id = tokenID
		}
		if id == "" {
			if venue == strategy.VenuePolymarket {
				out = append(out, account.PostLeg{Market: tokenID, Venue: venue, TokenID: tokenID,
					MetaErr: "missing Polymarket market and token id"})
			}
			continue
		}
		key := venue + "|" + id
		// Collapse duplicate entry nodes on the same token, but keep opposite
		// sides: YES and NO on one market are two legs for the class gate.
		legKey := key + "|" + strings.ToUpper(strings.TrimSpace(t.Market.OutcomeToken)) + "|" + tokenID
		if seen[legKey] {
			continue
		}
		seen[legKey] = true
		leg := account.PostLeg{Market: id, Venue: venue, MarketID: id, UMAProposedIndex: -1}
		switch venue {
		case strategy.VenuePolymarket:
			switch {
			case c.A.d.Markets == nil || c.A.d.Markets.PM == nil:
				leg.MetaErr = "Polymarket market data is not configured"
			default:
				m, _, err := c.A.d.Markets.FindPolymarket(c.Ctx, id)
				switch {
				case err != nil:
					leg.MetaErr = "market could not be resolved: " + err.Error()
					leg.UnderlyingNote = "market could not be resolved: " + err.Error()
				case m == nil:
					leg.MetaErr = "market lookup returned no market"
					leg.UnderlyingNote = "market lookup returned no market"
				default:
					leg.Market, leg.MarketID, leg.EventID = m.Question, m.ID, m.EventID
					leg.EndDate = m.EndDate
					leg.Outcomes, leg.TokenIDs, leg.Prices = m.Outcomes, m.TokenIDs, m.Prices
					leg.NegRisk = m.NegRisk
					leg.Outcome = strings.TrimSpace(t.Market.OutcomeToken)
					leg.TokenID = tokenID
					leg.IsTouch = opps.IsTouchKind(opps.BarrierKind(m.Question + " " + m.GroupItem + " " + m.EventTitle))
					leg.GroupID = groups[n.NodeID]
					// A SPLIT_100 group is only a basket when its legs are
					// actually carried: a downstream exit means these are
					// directional legs that happen to share a group.
					leg.HoldToResolution = leg.GroupID != "" && len(s.Next(n.NodeID)) == 0
					leg.Underlying, leg.UnderlyingNote = opps.UnderlyingOf(m.Question+" "+m.EventTitle, m.Tags, "polymarket", "", "")
					// The settlement-carry exemption needs the proposed side,
					// not just "a proposal exists". Review is only a network
					// call when Gamma already reports a resolution state.
					if m.UMAStatus != "" && !m.Closed {
						if v, rerr := c.A.d.Markets.PM.Review(c.Ctx, m, time.Now()); rerr != nil {
							leg.MetaErr = "UMA resolution state unavailable: " + rerr.Error()
						} else if v != nil {
							leg.UMAStatus, leg.UMAProposedIndex = v.State, v.ProposedIndex
						}
					}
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
	markExposureUnits(out, s)
	return out
}

// markExposureUnits tags the legs of a verified complete-set basket or hedged
// pair so the exposure cap counts the whole position once per event instead of
// once per leg. A plain directional multi-rung (take-profits on each rung) is
// deliberately left untouched and still trips the cap.
func markExposureUnits(legs []account.PostLeg, s *strategy.Strategy) {
	if len(legs) < 2 {
		return
	}
	sh := strategy.ClassifyStrategy(s)
	if sh.Class != strategy.ShapeArbBasket && sh.Class != strategy.ShapeHedgedPair {
		return
	}
	shared := func(get func(account.PostLeg) string) string {
		v := strings.TrimSpace(get(legs[0]))
		if v == "" {
			return ""
		}
		for _, l := range legs[1:] {
			if !strings.EqualFold(strings.TrimSpace(get(l)), v) {
				return ""
			}
		}
		return v
	}
	unitFor := func(l account.PostLeg) string {
		if sh.Class == strategy.ShapeArbBasket {
			if ev := strings.TrimSpace(l.EventID); ev != "" {
				return "polymarket|event:" + ev
			}
			if g := strings.TrimSpace(l.GroupID); g != "" {
				return "basket|group:" + g
			}
		}
		if u := strings.TrimSpace(l.Underlying); u != "" {
			return "pair|underlying:" + strings.ToLower(u)
		}
		if ev := strings.TrimSpace(l.EventID); ev != "" {
			return "polymarket|event:" + ev
		}
		if g := strings.TrimSpace(l.GroupID); g != "" {
			return "basket|group:" + g
		}
		if id := strings.TrimSpace(l.MarketID); id != "" {
			return "pair|market:" + id
		}
		return ""
	}
	if sh.Class == strategy.ShapeHedgedPair {
		if u := shared(func(l account.PostLeg) string { return l.Underlying }); u != "" {
			for i := range legs {
				legs[i].ExposureUnit = "pair|underlying:" + strings.ToLower(u)
			}
			return
		}
		if ev := shared(func(l account.PostLeg) string { return l.EventID }); ev != "" {
			for i := range legs {
				legs[i].ExposureUnit = "polymarket|event:" + ev
			}
			return
		}
		if m := shared(func(l account.PostLeg) string { return l.MarketID }); m != "" {
			for i := range legs {
				legs[i].ExposureUnit = "pair|market:" + m
			}
			return
		}
	}
	// A macro ladder's question ("Will US CPI YoY be 3.0%?") may name no
	// crypto, commodity or equity ticker. A verified complete-set basket is
	// still one unit per event, so give its legs a deterministic event/group
	// underlying rather than refusing them as unclassifiable.
	if sh.Class == strategy.ShapeArbBasket {
		for i := range legs {
			if strings.TrimSpace(legs[i].Underlying) != "" {
				continue
			}
			switch {
			case strings.TrimSpace(legs[i].EventID) != "":
				legs[i].Underlying = "EVENT:" + strings.TrimSpace(legs[i].EventID)
			case strings.TrimSpace(legs[i].GroupID) != "":
				legs[i].Underlying = "BASKET:" + strings.TrimSpace(legs[i].GroupID)
			case strings.TrimSpace(legs[i].MarketID) != "":
				legs[i].Underlying = "BASKET:" + strings.TrimSpace(legs[i].MarketID)
			}
		}
	} else if sh.Class == strategy.ShapeHedgedPair {
		var sharedFallback string
		switch {
		case shared(func(l account.PostLeg) string { return l.EventID }) != "":
			sharedFallback = "EVENT:" + shared(func(l account.PostLeg) string { return l.EventID })
		case shared(func(l account.PostLeg) string { return l.GroupID }) != "":
			sharedFallback = "BASKET:" + shared(func(l account.PostLeg) string { return l.GroupID })
		}
		if sharedFallback != "" {
			for i := range legs {
				if strings.TrimSpace(legs[i].Underlying) == "" {
					legs[i].Underlying = sharedFallback
				}
			}
		}
	}
	for i := range legs {
		if u := unitFor(legs[i]); u != "" {
			legs[i].ExposureUnit = u
		}
	}
}

// exposureLegs collapses legs that are one exposure unit for the cap: repeated
// BUY nodes on one market (YES and NO on a binary market are one underlying
// exposure), and every leg of a verified complete-set basket or hedged pair
// per event. The class gate still sees every leg, because a cheap NO that
// raced an expensive YES on the same market must not disappear before it is
// classified.
func exposureLegs(legs []account.PostLeg) []account.PostLeg {
	keys := account.ExposureUnits(legs)
	seen := map[string]bool{}
	out := make([]account.PostLeg, 0, len(legs))
	for i, l := range legs {
		key := keys[i]
		if key != "" {
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		out = append(out, l)
	}
	return out
}

// splitBasketGroups maps BUY action node ids to the SPLIT_100 decision group
// that holds them, but only when every action in the group is a Polymarket
// BUY. A group with a HOLD or an exit is a ladder, not a basket.
func splitBasketGroups(s *strategy.Strategy) map[string]string {
	out := map[string]string{}
	if s == nil {
		return out
	}
	nodes := s.NodeMap()
	for _, g := range s.DecisionGroups {
		if g.Mode != "SPLIT_100" || len(g.ActionNodeIDs) < 2 {
			continue
		}
		allBuys := true
		for _, id := range g.ActionNodeIDs {
			n := nodes[id]
			if n == nil || n.Action == nil || n.Action.ActionType != strategy.ActBuy || strategy.NormalizeVenue(n.Action.Target.Venue) != strategy.VenuePolymarket {
				allBuys = false
				break
			}
		}
		if allBuys {
			for _, id := range g.ActionNodeIDs {
				out[id] = g.GroupID
			}
		}
	}
	return out
}
