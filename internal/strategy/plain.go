package strategy

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Plain explains a strategy in everyday words as Markdown bullets: the
// budget, when it buys and for how much, when it sells and what happens if
// nothing fires, then plain risk notes read off the graph. Reports insert it
// verbatim, so the wording always matches what executes.
func Plain(s *Strategy, labels map[string]string) string {
	p := &plainer{s: s, nodes: s.NodeMap(), labels: labels, capital: map[string]float64{}, seen: map[string]bool{}}
	for _, f := range EstimateCapital(s) {
		p.capital[f.NodeID] = f.CapitalUSD
	}
	money := "real money"
	if s.IsDemo {
		money = "paper money (a demo: no real trades)"
	}
	p.line(0, "**Budget:** %s of %s.", USD(s.PrincipalUSD), money)
	roots := s.Roots()
	switch {
	case len(roots) == 0:
		p.line(0, "It has no starting step, so it never trades.")
	default:
		for i, key := range roots {
			root := p.nodes[key]
			label := "It starts"
			if len(roots) > 1 {
				label = fmt.Sprintf("It can start (%d of %d)", i+1, len(roots))
			}
			switch {
			case root == nil:
				p.line(0, "%s at a step this document does not contain (%s), so it never trades.", label, key)
			case root.Type == NodeGate:
				p.line(0, "%s when %s.", label, gateText(root.Gate, p.nodes, nil))
			case root.Type == "CONDITION":
				p.cond(root.NodeID, 0, true, true)
			default:
				p.cashAction(root.NodeID, 0, "Right away", true)
			}
		}
	}
	if notes := p.closingNotes(); len(notes) > 0 {
		p.b.WriteString("\n**Good to know**\n")
		for _, n := range notes {
			p.line(0, "%s", n)
		}
	}
	return p.b.String()
}

type plainer struct {
	s       *Strategy
	nodes   map[string]*Node
	labels  map[string]string
	capital map[string]float64 // dollars reaching each action if every step fires
	seen    map[string]bool
	b       strings.Builder
	// focus is the position whose exits are being described; conditions on
	// it say "**Yes**" or "the market" instead of repeating its name.
	focus *position

	// Facts for the closing notes.
	waits    bool // some step waits on a level, not just "start now"
	poly     bool
	leverage []string // "ETH at 3x" notes, in order
	noStop   []string // positions nothing sells on an adverse move
}

func (p *plainer) line(depth int, format string, args ...any) {
	fmt.Fprintf(&p.b, "%s- %s\n", strings.Repeat("  ", depth), fmt.Sprintf(format, args...))
}

// say joins a lead-in with a verb phrase: "" starts a list item ("Buys …"),
// "Then" continues a sequence, anything else is a time phrase.
func say(lead, verb string) string {
	switch lead {
	case "":
		return strings.ToUpper(verb[:1]) + verb[1:]
	case "Then":
		return "Then it " + verb
	}
	return lead + ", it " + verb
}

// startsAtOnce reports the compiler's "start immediately" gate: a cross
// above a level the market is always over.
func startsAtOnce(c *Condition) bool {
	if c == nil || c.Trigger != "CROSS_ABOVE" || len(c.Conjuncts) > 0 {
		return false
	}
	return (c.Signal == SigProbability && c.Threshold <= 0.001) || (c.Signal == SigPriceUSD && c.Threshold <= 0.000001)
}

// cond renders an entry condition (money not invested yet) and what it
// funds. immediate stays true while no earlier step has waited, so the
// prices recorded when the strategy was built still apply.
func (p *plainer) cond(id string, depth int, first, immediate bool) {
	n, g := p.nodes[id], p.s.GroupFor(id)
	if n == nil || n.Condition == nil || g == nil || p.seen[id] {
		return
	}
	p.seen[id] = true
	lead := "Right away"
	if !startsAtOnce(n.Condition) {
		p.waits, immediate = true, false
		verb := "Then it waits"
		if first {
			verb = "It waits"
		}
		p.line(depth, "%s until %s.", verb, p.when(n.Condition))
		lead = "Then"
	}
	acts := p.groupActions(g)
	if len(acts) == 1 {
		p.cashAction(acts[0], depth, lead, immediate)
		return
	}
	// An entry-ladder step: buy part now, hold the rest for the next level.
	if len(acts) == 2 && p.nodes[acts[0]].Action.ActionType == ActBuy && p.nodes[acts[1]].Action.ActionType == ActHold {
		p.cashAction(acts[0], depth, lead, immediate)
		p.cashAction(acts[1], depth, "", immediate)
		return
	}
	p.line(depth, "%s:", say(lead, "splits the money"))
	for _, a := range acts {
		p.cashAction(a, depth+1, "", immediate)
	}
}

func (p *plainer) groupActions(g *DecisionGroup) []string {
	var out []string
	for _, id := range g.ActionNodeIDs {
		if n := p.nodes[id]; n != nil && n.Action != nil {
			out = append(out, id)
		}
	}
	return out
}

// cashAction renders an action that receives money rather than a position.
func (p *plainer) cashAction(id string, depth int, lead string, immediate bool) {
	n := p.nodes[id]
	if n == nil || n.Action == nil || p.seen[id] {
		return
	}
	p.seen[id] = true
	amt := USD(p.capital[id])
	switch n.Action.ActionType {
	case ActBuy:
		p.buy(n, depth, lead, immediate)
	case ActHold:
		next := p.s.Next(id)
		switch {
		case len(next) == 0:
			p.line(depth, "%s.", say(lead, "keeps "+amt+" in cash"))
		case len(next) == 1 && lead == "":
			// One slice of a split held back for a later step (entry ladders).
			p.line(depth, "Keeps %s for the next step:", amt)
			p.cond(next[0], depth+1, true, immediate)
		case len(next) == 1:
			p.cond(next[0], depth, lead == "Right away", immediate)
		default:
			verb := "It waits"
			if lead == "Then" {
				verb = "Then it waits"
			}
			p.line(depth, "%s for whichever of these happens first (the others are then cancelled):", verb)
			for _, c := range next {
				p.branch(c, depth+1)
			}
		}
	default:
		p.line(depth, "%s.", say(lead, "moves "+amt+" back to the wallet"))
	}
}

// branch renders one option of an either/or entry.
func (p *plainer) branch(id string, depth int) {
	n, g := p.nodes[id], p.s.GroupFor(id)
	if n == nil || n.Condition == nil || g == nil || p.seen[id] {
		return
	}
	p.seen[id] = true
	p.waits = true
	p.line(depth, "If %s:", p.when(n.Condition))
	for _, a := range p.groupActions(g) {
		p.cashAction(a, depth+1, "", false)
	}
}

// position is what a BUY holds, for phrasing its exits.
type position struct {
	venue, market, outcome, name string
	short                        bool
}

func (p *plainer) buy(n *Node, depth int, lead string, immediate bool) {
	a := n.Action
	m := a.Target.Market
	if m == nil {
		p.line(depth, "%s.", say(lead, "buys something it can't name (the action has no market)"))
		return
	}
	amt := p.capital[n.NodeID]
	pos := position{venue: a.Target.Venue, market: m.MarketID, outcome: m.OutcomeToken, name: p.marketName(a.Target.Venue, m.MarketID)}
	var verb string
	switch pos.venue {
	case VenuePolymarket:
		p.poly = true
		verb = fmt.Sprintf("buys %s of %s on “%s”", USD(amt), outcomeName(m.OutcomeToken), pos.name)
		if immediate && m.CurrentPrice > 0 && amt > 0 {
			verb += fmt.Sprintf(" at about %s a share (the price when the strategy was built), so roughly %s shares", cents(m.CurrentPrice), strconv.Itoa(int(amt/m.CurrentPrice)))
		}
	case VenueHyperliquid:
		pos.short = strings.EqualFold(m.OutcomeToken, "SHORT")
		side, gains := "long", "up"
		if pos.short {
			side, gains = "short", "down"
		}
		verb = fmt.Sprintf("opens a %s **%s** on the %s perp (it gains when %s goes %s)", USD(amt), side, pos.name, pos.name, gains)
		if lev := a.Target.Leverage; lev > 1 {
			verb += fmt.Sprintf(" at %dx leverage, about %s of exposure", lev, USD(amt*float64(lev)))
			move := 100 / float64(lev)
			p.leverage = append(p.leverage, fmt.Sprintf("**%s at %dx leverage:** a 1%% move against the position changes its value by about %d%%, and a move of about %s%% wipes it out. Hyperliquid liquidates a little before that.", pos.name, lev, lev, num(move, 1)))
		}
	default:
		verb = fmt.Sprintf("buys %s of %s", USD(amt), pos.name)
		if t, ok := stockByAddress(m.MarketID); ok && t.Name != "" {
			verb += fmt.Sprintf(" (tokenized %s stock on Base)", t.Name)
		}
	}
	p.line(depth, "%s.", say(lead, verb))
	p.exits(n.NodeID, pos, depth+1)
}

type exitStep struct {
	share float64 // % of the original position sold; 0 = the rest
	level string  // "60¢", "$3,200"
}

// exits renders how a position is sold: the take-profit ladder, the other
// exits racing it, and what happens if none fires.
func (p *plainer) exits(buyID string, pos position, depth int) {
	prev := p.focus
	p.focus = &pos
	defer func() { p.focus = prev }()
	var (
		tps            []exitStep
		tpWhen         string
		others         []string
		otherKeys      = map[string]bool{}
		generic        []string
		hasStop        bool
		remaining      = 100.0
		rides          float64 // % left open after the last take-profit
		partialSoFar   bool
		holder         = buyID
		genericActions [][]string
	)
	for guard := 0; holder != "" && guard < 32; guard++ {
		next := ""
		for _, cid := range p.s.Next(holder) {
			cn, g := p.nodes[cid], p.s.GroupFor(cid)
			if cn == nil || cn.Condition == nil || g == nil {
				continue
			}
			p.seen[cid] = true
			closePct, hold, ok := p.exitShape(g)
			if !ok {
				generic = append(generic, cid)
				genericActions = append(genericActions, p.groupActions(g))
				continue
			}
			kind := p.exitKind(cn.Condition, pos)
			if kind == "take profit" {
				if len(tps) == 0 {
					if cn.Condition.Signal == SigROI {
						// ROI is a percent of the position's own cost, so
						// there is no price to name.
						tpWhen = "the position is up"
					} else {
						tpWhen = p.subject(cn.Condition) + " " + direction(cn.Condition)
					}
				}
				step := exitStep{level: p.level(cn.Condition)}
				if closePct < 100 {
					step.share = remaining * closePct / 100
					remaining -= step.share
					partialSoFar = true
				}
				tps = append(tps, step)
				if hold != "" {
					if len(p.s.Next(hold)) == 0 {
						rides = remaining
					}
					next = hold
				}
				continue
			}
			what := "everything"
			if partialSoFar {
				what = "whatever is left"
			}
			if closePct < 100 {
				what = num(closePct, 1) + "% of what's left"
				if hold != "" {
					next = hold
				}
			}
			var text string
			switch kind {
			case "stop loss":
				hasStop = true
				text = fmt.Sprintf("**Stop loss:** sells %s if %s.", what, p.when(cn.Condition))
			case "time limit":
				text = fmt.Sprintf("**Time limit:** sells %s when %s.", what, p.when(cn.Condition))
			case "at resolution":
				text = fmt.Sprintf("**At resolution:** sells %s when %s.", what, p.when(cn.Condition))
			default:
				text = fmt.Sprintf("**Exit signal:** sells %s if %s.", what, p.when(cn.Condition))
			}
			key := kind + "|" + p.when(cn.Condition)
			if !otherKeys[key] {
				otherKeys[key] = true
				others = append(others, text)
			}
			if hold != "" && next == "" {
				next = hold
			}
		}
		if next != "" {
			p.seen[next] = true
		}
		holder = next
	}

	count := len(others) + len(generic)
	if len(tps) > 0 {
		count++
	}
	end := p.endOf(pos)
	if count == 0 {
		p.line(depth, "Nothing sells it automatically: it holds until %s.", end)
	} else {
		if count == 1 {
			p.line(depth, "It sells on one condition:")
		} else {
			p.line(depth, "It sells when the first of these happens (the others are then cancelled):")
		}
		if len(tps) > 0 {
			p.line(depth+1, "**Take profit:** %s.", ladderText(tps, tpWhen))
		}
		for _, o := range others {
			p.line(depth+1, "%s", o)
		}
		for i, cid := range generic {
			p.line(depth+1, "When %s:", p.when(p.nodes[cid].Condition))
			for _, aid := range genericActions[i] {
				if an := p.nodes[aid]; an.Action.ActionType == ActBuy {
					p.seen[aid] = true
					p.buy(an, depth+2, "", false)
				} else {
					p.seen[aid] = true
					p.line(depth+2, "%s.", say("", positionActionText(an.Action)))
				}
			}
		}
		switch {
		case rides > 0:
			p.line(depth, "The last %s%% stays open until %s.", num(rides, 1), end)
		case count == 1:
			p.line(depth, "If that doesn't happen, it holds until %s.", end)
		default:
			p.line(depth, "If none of these happen, it holds until %s.", end)
		}
	}
	if !hasStop {
		against := "a falling price"
		if pos.short {
			against = "a rising price"
		}
		p.noStop = append(p.noStop, fmt.Sprintf("**No stop-loss** on %s: %s never triggers a sale on its own.", p.posName(pos), against))
	}
}

// exitShape recognizes the compiler's exit groups: a full close, or a
// partial close plus a HOLD carrying the rest to the next stage.
func (p *plainer) exitShape(g *DecisionGroup) (closePct float64, hold string, ok bool) {
	acts := p.groupActions(g)
	isExit := func(t string) bool { return t == ActToWallet || t == ActSell }
	switch len(acts) {
	case 1:
		a := p.nodes[acts[0]].Action
		if isExit(a.ActionType) {
			pct := a.Alloc()
			if a.AllocationPct == nil || pct <= 0 {
				pct = 100
			}
			return math.Min(pct, 100), "", true
		}
	case 2:
		a, b := p.nodes[acts[0]].Action, p.nodes[acts[1]].Action
		if isExit(b.ActionType) && a.ActionType == ActHold {
			a, b = b, a
			acts[0], acts[1] = acts[1], acts[0]
		}
		if isExit(a.ActionType) && b.ActionType == ActHold {
			return a.Alloc(), acts[1], true
		}
	}
	return 0, "", false
}

func (p *plainer) exitKind(c *Condition, pos position) string {
	switch c.Signal {
	case SigTime:
		return "time limit"
	case SigResolution:
		return "at resolution"
	case SigProbability, SigPriceUSD:
		own := c.Watch.Venue == pos.venue && c.Watch.MarketID == pos.market &&
			(pos.venue != VenuePolymarket || strings.EqualFold(c.Watch.OutcomeToken, pos.outcome))
		if !own || len(c.Conjuncts) > 0 {
			return "exit signal"
		}
		if (c.Trigger == "CROSS_ABOVE") != pos.short {
			return "take profit"
		}
		return "stop loss"
	case SigROI:
		// Signed percent of the position's cost: positive takes profit,
		// negative stops out, whatever the side is.
		if c.Trigger == "CROSS_ABOVE" && c.Threshold > 0 {
			return "take profit"
		}
		return "stop loss"
	}
	return "exit signal"
}

func ladderText(steps []exitStep, when string) string {
	var parts []string
	for i, st := range steps {
		var what string
		switch {
		case st.share == 0 && i == 0:
			what = "sells everything"
		case st.share == 0:
			what = "the rest"
		case i == 0:
			what = "sells " + num(st.share, 1) + "%"
		default:
			what = "another " + num(st.share, 1) + "%"
		}
		if i == 0 {
			parts = append(parts, fmt.Sprintf("%s when %s %s", what, when, st.level))
		} else {
			parts = append(parts, fmt.Sprintf("%s at %s", what, st.level))
		}
	}
	if len(parts) > 2 {
		return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
	}
	return strings.Join(parts, ", then ")
}

func positionActionText(a *Action) string {
	pct := a.Alloc()
	switch a.ActionType {
	case ActSell, ActToWallet:
		if pct <= 0 || pct >= 100 {
			return "sells the position"
		}
		return "sells " + num(pct, 1) + "% of the position"
	case ActHold:
		return "keeps the rest of the position"
	}
	return strings.ToLower(strings.ReplaceAll(a.ActionType, "_", " "))
}

func (p *plainer) endOf(pos position) string {
	switch pos.venue {
	case VenuePolymarket:
		return fmt.Sprintf("the market resolves (each share then pays $1 if %s happens, $0 if not)", outcomeName(pos.outcome))
	case VenueHyperliquid:
		return "you stop the strategy (perps have no end date; funding is paid or received every hour)"
	}
	return "you stop the strategy"
}

func (p *plainer) closingNotes() []string {
	var out []string
	if p.waits {
		out = append(out, "**Waiting steps can fire at once:** each one is checked as soon as it starts, so if its condition is already true (say the price is already past the level), it acts immediately.")
	}
	if p.poly {
		out = append(out, "**Polymarket prices are the crowd's odds:** 60¢ means about a 60% chance. A share pays $1 if its outcome happens and $0 if it doesn't.")
	}
	out = append(out, p.leverage...)
	out = append(out, p.noStop...)
	return out
}

// ---- wording for markets and levels ----

func (p *plainer) marketName(venue, marketID string) string {
	name := p.labels[venue+"|"+marketID]
	if name == "" {
		name = marketID
	}
	switch venue {
	case VenueHyperliquid:
		name = strings.TrimSuffix(strings.TrimPrefix(name, "hl:"), "-PERP")
		if i := strings.LastIndex(name, ":"); i >= 0 {
			name = name[i+1:]
		}
	case VenueBaseStocks:
		if t, ok := stockByAddress(name); ok {
			name = t.Symbol
		}
	}
	if len(name) > 90 {
		name = name[:87] + "…"
	}
	return name
}

func (p *plainer) posName(pos position) string {
	switch pos.venue {
	case VenuePolymarket:
		return fmt.Sprintf("%s on “%s”", outcomeName(pos.outcome), pos.name)
	case VenueHyperliquid:
		side := "long"
		if pos.short {
			side = "short"
		}
		return fmt.Sprintf("the %s %s", pos.name, side)
	}
	return pos.name
}

func outcomeName(o string) string {
	switch strings.ToUpper(o) {
	case "YES":
		return "**Yes**"
	case "NO":
		return "**No**"
	case "":
		return "the outcome"
	}
	return "**" + o + "**"
}

// subject names what a condition watches: "**Yes** on “X”", "ETH".
func (p *plainer) subject(c *Condition) string {
	name := p.marketName(c.Watch.Venue, c.Watch.MarketID)
	if p.focused(c) && c.Watch.Venue == VenuePolymarket {
		return outcomeName(c.Watch.OutcomeToken)
	}
	if c.Watch.Venue == VenuePolymarket {
		return fmt.Sprintf("%s on “%s”", outcomeName(c.Watch.OutcomeToken), name)
	}
	return name
}

// focused reports whether c watches the market of the position in focus.
func (p *plainer) focused(c *Condition) bool {
	f := p.focus
	return f != nil && c.Watch.Venue == f.venue && c.Watch.MarketID == f.market &&
		(f.venue != VenuePolymarket || strings.EqualFold(c.Watch.OutcomeToken, f.outcome))
}

// marketRef names the market a time or resolution condition is about.
func (p *plainer) marketRef(c *Condition) string {
	if f := p.focus; f != nil && c.Watch.Venue == f.venue && c.Watch.MarketID == f.market {
		return "the market"
	}
	return "“" + p.marketName(c.Watch.Venue, c.Watch.MarketID) + "”"
}

func direction(c *Condition) string {
	if c.Trigger == "CROSS_BELOW" {
		return "falls to"
	}
	return "rises to"
}

func (p *plainer) level(c *Condition) string {
	switch c.Signal {
	case SigProbability:
		return cents(c.Threshold)
	case SigROI:
		return num(math.Abs(c.Threshold), 1) + "%"
	}
	return price(c.Threshold)
}

// when phrases a condition as a clause: "ETH falls below $3,000".
func (p *plainer) when(c *Condition) string {
	if c == nil {
		return "an unreadable condition"
	}
	var s string
	switch c.Signal {
	case SigProbability, SigPriceUSD:
		verb := "rises above"
		if c.Trigger == "CROSS_BELOW" {
			verb = "falls below"
		}
		s = fmt.Sprintf("%s %s %s", p.subject(c), verb, p.level(c))
	case SigTime:
		switch {
		case c.Timing != nil && c.Timing.Mode == "BEFORE_CLOSE":
			s = fmt.Sprintf("it's %s before %s closes", plainDur(c.Timing.SecondsBeforeClose), p.marketRef(c))
		case c.Timing != nil && c.Timing.AbsoluteTimeISO != "":
			s = "it's " + plainTime(c.Timing.AbsoluteTimeISO)
		default:
			s = "a set time passes"
		}
	case SigResolution:
		s = p.marketRef(c) + " resolves"
	case SigROI:
		if c.Trigger == "CROSS_BELOW" || c.Threshold < 0 {
			s = fmt.Sprintf("the position is down %s%%", num(math.Abs(c.Threshold), 1))
		} else {
			s = fmt.Sprintf("the position is up %s%%", num(c.Threshold, 1))
		}
	default:
		s = fmt.Sprintf("%s's %s crosses %s", p.subject(c), strings.ToLower(c.Signal), trimFloat(c.Threshold))
	}
	for i := range c.Conjuncts {
		s += " and " + p.when(&c.Conjuncts[i])
	}
	return s
}

func plainTime(iso string) string {
	t, err := time.Parse(time.RFC3339, iso)
	if err != nil {
		return iso
	}
	return t.UTC().Format("Mon 2 Jan 2006, 15:04 UTC")
}

func plainDur(sec int64) string {
	unit := func(n int64, u string) string {
		if n == 1 {
			return "1 " + u
		}
		return fmt.Sprintf("%d %ss", n, u)
	}
	switch {
	case sec >= 86400 && sec%86400 == 0:
		return unit(sec/86400, "day")
	case sec >= 3600 && sec%3600 == 0:
		return unit(sec/3600, "hour")
	case sec >= 60 && sec%60 == 0:
		return unit(sec/60, "minute")
	}
	return unit(sec, "second")
}

// ---- numbers ----

// num rounds to at most `dp` decimals and drops trailing zeros.
func num(f float64, dp int) string {
	return strconv.FormatFloat(math.Round(f*math.Pow10(dp))/math.Pow10(dp), 'f', -1, 64)
}

func cents(prob float64) string { return num(prob*100, 1) + "¢" }

// USD formats dollars for people: "$50", "$1,234.50".
func USD(f float64) string {
	if math.Abs(f-math.Round(f)) < 0.005 {
		return "$" + commas(strconv.FormatFloat(math.Round(f), 'f', 0, 64))
	}
	return "$" + commas(strconv.FormatFloat(f, 'f', 2, 64))
}

// price formats a USD level, keeping the precision small prices need.
func price(f float64) string {
	if f >= 1000 || f == math.Trunc(f) {
		return USD(f)
	}
	return "$" + commas(num(f, 6))
}

func commas(s string) string {
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	whole, frac, hasFrac := strings.Cut(s, ".")
	var b strings.Builder
	for i, r := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	out := b.String()
	if hasFrac {
		out += "." + frac
	}
	if neg {
		out = "-" + out
	}
	return out
}
