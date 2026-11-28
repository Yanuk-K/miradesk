package widgets

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
	"github.com/Yanuk-K/miradesk/internal/opps"
)

// Widgets over the opportunity scanner's inbox (see internal/opps).

func (s *Server) oppDefs() []*Def {
	kinds := []Option{{Label: "All", Value: ""}}
	for _, k := range opps.Kinds {
		kinds = append(kinds, Option{Label: opps.KindLabels[k], Value: k})
	}
	subjects := []Option{{Label: "All", Value: ""}}
	for _, sub := range opps.Subjects {
		subjects = append(subjects, Option{Label: strings.ToUpper(sub[:1]) + sub[1:], Value: sub})
	}
	return []*Def{
		{ID: "mm_opp_status", Name: "Scanner", Description: "Open opportunities by kind and the last scan.",
			Category: "Miramarket", SubCategory: "Opportunities", Type: "metric", Endpoint: "widgets/opps/status", GridData: grid(40, 5), Refetch: 60000, handler: s.oppStatus},
		{ID: "mm_opps", Name: "Opportunities", Description: "The scanner's inbox: arbitrage baskets, ladder mispricings, crypto price markets vs a volatility model, longshot NO yields, funding extremes, stock-vs-perp carry (the Base token against the same ticker's HIP-3 perp), news the price hasn't caught up with and markets that close just after a scheduled release without having moved for it. Click one to investigate it.",
			Category: "Miramarket", SubCategory: "Opportunities", Type: "table", Endpoint: "widgets/opps", GridData: grid(40, 14),
			Params: []Param{{Name: "kind", Value: "", Label: "Kind", Type: "text", Options: kinds},
				{Name: "subject", Value: "", Label: "Subject", Type: "text", Options: subjects},
				{Name: "status", Value: "new", Label: "Show", Type: "text", Options: opts("New=new", "All=all", "Forecast=forecast", "Dismissed=dismissed", "Expired=expired")},
				{Name: "min_score", Value: 0, Label: "Min score", Type: "number"}, groupParam("opp_id", "")},
			Data: cols(col("title", "Opportunity", "text", append([]any{"pinned", "left", "width", 420}, sendToAgent("Investigate opportunity {id} ({title}). Check it against live prices and the resolution rules; if it's a lead rather than an arbitrage, run thesis_forecast with opportunity_id={id}. Tell me whether it's worth acting on.")...)...),
				col("kind", "Kind", "text"), col("edge_class", "Edge Class", "text"), col("subject", "Subject", "text"), col("underlying", "Underlying", "text"), col("score", "Score", "number"), col("edge", "Edge", "number", "renderFn", "greenRed"),
				col("return_pct", "Return %", "number", "renderFn", "greenRed"), col("days_left", "Days", "number"), col("status", "Status", "text"),
				col("thesis", "Thesis", "text"), col("note", "Note", "text", "width", 220), col("updated", "Seen", "dateString"),
				col("id", "ID", "text", groupBy("opp_id", "id")...)),
			Refetch: 60000, handler: s.oppsTable},
		{ID: "mm_opp", Name: "Opportunity Detail", Description: "One scanner hit: why it fired, the numbers, the legs and the suggested basket.",
			Category: "Miramarket", SubCategory: "Opportunities", Type: "markdown", Endpoint: "widgets/opp", GridData: grid(20, 20),
			Params: []Param{{Name: "opp_id", Value: "", Label: "Opportunity", Type: "endpoint", OptionsEndpt: "widgets/options/opps"}}, Refetch: 60000, handler: s.oppDetail},
	}
}

func (s *Server) oppStatus(ctx context.Context, q query) (any, error) {
	if s.Opps == nil {
		return nil, fmt.Errorf("the opportunity scanner is not configured")
	}
	os, err := s.Opps.List(ctx, []string{opps.StatusNew}, nil, 1000)
	if err != nil {
		return nil, err
	}
	n := map[string]int{}
	for _, o := range os {
		n[o.Kind]++
	}
	out := []map[string]any{{"label": "Open", "value": fmt.Sprint(len(os))}}
	for _, k := range opps.Kinds {
		out = append(out, map[string]any{"label": opps.KindLabels[k], "value": fmt.Sprint(n[k])})
	}
	if s.OppScanner != nil {
		l := s.OppScanner.Last()
		switch {
		case l.Running:
			out = append(out, map[string]any{"label": "Scan", "value": "running…"})
		case l.At != "":
			out = append(out, map[string]any{"label": "Last scan (UTC)", "value": l.At[11:] + " · " + l.Duration},
				map[string]any{"label": "Fee per side", "value": fmt.Sprintf("%.2f%%", l.FeeRate*100)})
			for _, k := range opps.Kinds {
				if e := l.Errors[k]; e != "" {
					out = append(out, map[string]any{"label": opps.KindLabels[k] + " failed", "value": short(e, 120)})
				}
			}
		default:
			out = append(out, map[string]any{"label": "Last scan", "value": "pending"})
		}
	}
	return out, nil
}

func (s *Server) oppsTable(ctx context.Context, q query) (any, error) {
	if s.Opps == nil {
		return nil, fmt.Errorf("the opportunity scanner is not configured")
	}
	if s.OppScanner != nil { // the inbox is as fresh as the last scan
		if t, err := time.Parse("2006-01-02 15:04", s.OppScanner.Last().At); err == nil {
			httpx.Note(ctx, t)
		}
	}
	var statuses, kinds []string
	switch st := q.s("status", "new"); st {
	case "all":
	default:
		statuses = []string{st}
	}
	if k := q.s("kind", ""); k != "" {
		kinds = []string{k}
	}
	os, err := s.Opps.List(ctx, statuses, kinds, 300)
	if err != nil {
		return nil, err
	}
	min := q.f("min_score", 0)
	subject := strings.ToLower(strings.TrimSpace(q.s("subject", "")))
	var keep []opps.Opportunity
	for _, o := range os {
		if o.Score >= min && (subject == "" || strings.EqualFold(o.SubjectOrOther(), subject)) {
			keep = append(keep, o)
		}
	}
	// Match the tool's inbox: no kind and no subject takes more than its share
	// of the table. An explicit filter on a dimension is the owner asking for
	// that group, so show it whole (that is also how a row the cap hides stays
	// reachable).
	if q.s("kind", "") == "" {
		keep, _ = opps.CapByKind(keep, opps.MaxSharePerGroup, 0)
	}
	if subject == "" {
		keep, _ = opps.CapBySubject(keep, opps.MaxSharePerGroup, 0)
	}
	return opps.Rows(keep), nil
}

func (s *Server) oppDetail(ctx context.Context, q query) (any, error) {
	if s.Opps == nil {
		return nil, fmt.Errorf("the opportunity scanner is not configured")
	}
	var o *opps.Opportunity
	if id := q.s("opp_id", ""); id != "" {
		var err error
		if o, err = s.Opps.Get(ctx, id); err != nil {
			return nil, err
		}
	} else if os, err := s.Opps.List(ctx, []string{opps.StatusNew}, nil, 1); err == nil && len(os) > 0 {
		o = &os[0]
	}
	if o == nil {
		return "No opportunities yet. The scanner runs every few minutes, or ask the agent to scan now.", nil
	}
	return OppMarkdown(o), nil
}

// OppMarkdown renders one opportunity.
func OppMarkdown(o *opps.Opportunity) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## %s\n**%s** · score %.0f · %s · first seen %s UTC", o.Title, opps.KindLabels[o.Kind], o.Score, o.Status, o.FoundAt)
	if o.Underlying != "" {
		fmt.Fprintf(&b, " · underlying %s", o.Underlying)
	} else if o.UnderlyingNote != "" {
		fmt.Fprintf(&b, " · %s", o.UnderlyingNote)
	}
	if o.URL != "" {
		fmt.Fprintf(&b, " · [market](%s)", o.URL)
	}
	b.WriteString("\n\n" + o.Why + "\n\n**Next:** " + o.Action + "\n\n")
	if o.Note != "" {
		b.WriteString("> " + o.Note + "\n\n")
	}
	fmt.Fprintf(&b, "| Edge | Return | Days left | Liquidity |\n|---|---|---|---|\n| %+.4f | %.2f%% | %.1f | $%.0f |\n\n", o.Edge, o.ReturnPct, o.DaysLeft, o.Liquidity)
	if len(o.Legs) > 0 {
		b.WriteString("### Legs\n| Market | Buy | Price | Depth at price |\n|---|---|---|---|\n")
		for _, l := range o.Legs {
			depth := "—"
			if l.Shares > 0 {
				depth = fmt.Sprintf("%.0f shares", l.Shares)
			}
			fmt.Fprintf(&b, "| %s | %s | %.3f | %s |\n", cell(short(l.Question, 80)), l.Outcome, l.Price, depth)
		}
		if o.MinUSD > 0 {
			fmt.Fprintf(&b, "\nSmallest basket that meets the per-leg minimums: **$%.2f**", o.MinUSD)
			if o.MaxSets > 0 {
				fmt.Fprintf(&b, " · top of book fills %.0f sets", o.MaxSets)
			}
			b.WriteString("\n")
		}
	}
	if len(o.Details) > 0 {
		keys := make([]string, 0, len(o.Details))
		for k := range o.Details {
			if k != "headlines" {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		b.WriteString("\n### Numbers\n")
		for _, k := range keys {
			fmt.Fprintf(&b, "- %s: %v\n", strings.ReplaceAll(k, "_", " "), o.Details[k])
		}
		if hs, ok := o.Details["headlines"].([]any); ok {
			b.WriteString("\n### Headlines\n")
			for _, h := range hs {
				if m, ok := h.(map[string]any); ok {
					fmt.Fprintf(&b, "- [%v](%v) · %v %v\n", m["title"], m["url"], m["source"], m["time"])
				}
			}
		}
	}
	if o.Spec != nil {
		js, _ := json.MarshalIndent(o.Spec, "", "  ")
		b.WriteString("\n### Suggested basket spec\n```json\n" + string(js) + "\n```\n")
	}
	if o.ThesisID != "" {
		fmt.Fprintf(&b, "\n**Thesis:** `%s`\n", o.ThesisID)
	}
	return b.String()
}

func (s *Server) oppOptions(ctx context.Context) []Option {
	var out []Option
	if s.Opps == nil {
		return out
	}
	os, err := s.Opps.List(ctx, []string{opps.StatusNew, opps.StatusForecast}, nil, 200)
	if err != nil {
		return out
	}
	for _, o := range os {
		out = append(out, Option{Label: fmt.Sprintf("%.0f · %s", o.Score, short(o.Title, 70)), Value: o.ID})
	}
	return out
}
