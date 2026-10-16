package widgets

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/calendar"
)

// The event calendar (see internal/calendar).

var calKinds = opts("Everything=", "Fed & macro=fomc,macro", "Earnings=earnings", "Polymarket resolutions=resolution", "My theses=thesis",
	"Everything + funding=fomc,macro,earnings,resolution,thesis,funding")

func (s *Server) calendarDefs() []*Def {
	params := []Param{{Name: "days", Value: 14, Label: "Days", Type: "number"}, {Name: "kinds", Value: "", Label: "Show", Type: "text", Options: calKinds}}
	return []*Def{
		{ID: "mm_calendar", Name: "Event Calendar", Description: "What's scheduled to move your markets: FOMC decisions, CPI / jobs / PCE / GDP / PPI releases, earnings of the stocks behind tokenized B20s, big Polymarket resolutions, and your theses' catalysts and deadlines. Click an event to ask what it means for you.",
			Category: "Miramarket", SubCategory: "Calendar", Type: "table", Endpoint: "widgets/calendar", GridData: grid(26, 18), Source: []string{"Federal Reserve", "FRED", "Nasdaq", "Polymarket"},
			Params: params,
			Data: cols(col("when", "When (UTC)", "text", "pinned", "left", "width", 120), col("in", "In", "text", "width", 70), col("kind", "Kind", "text"),
				col("importance", "", "text", "width", 50),
				col("title", "Event", "text", append([]any{"width", 300}, sendToAgent("What does **{title}** ({when} UTC) mean for my open theses, strategies and the markets I follow? Which Polymarket markets, perps and tokenized stocks are most exposed, and what looks priced in?")...)...),
				col("detail", "Detail", "text", "width", 320), col("ref", "Ref", "text", "hide", true)),
			Refetch: 600000, handler: s.calendarTable},
		{ID: "mm_calendar_week", Name: "This Week", Description: "The calendar grouped by day, most important first.",
			Category: "Miramarket", SubCategory: "Calendar", Type: "markdown", Endpoint: "widgets/calendar/week", GridData: grid(14, 18),
			Source:  []string{"Federal Reserve", "FRED", "Nasdaq", "Polymarket"},
			Params:  []Param{{Name: "days", Value: 7, Label: "Days", Type: "number"}, {Name: "kinds", Value: "", Label: "Show", Type: "text", Options: calKinds}},
			Refetch: 600000, handler: s.calendarWeek},
	}
}

func (s *Server) calEvents(ctx context.Context, q query) ([]calendar.Event, error) {
	if s.Calendar == nil {
		return nil, fmt.Errorf("the calendar is not configured")
	}
	var kinds []string
	for _, k := range strings.Split(q.s("kinds", ""), ",") {
		if k = strings.TrimSpace(k); k != "" {
			kinds = append(kinds, k)
		}
	}
	evs, errs := s.Calendar.Events(ctx, q.i("days", 14), kinds)
	if len(evs) == 0 && len(errs) > 0 {
		var parts []string
		for k, v := range errs {
			parts = append(parts, k+": "+v)
		}
		return nil, fmt.Errorf("calendar sources failed: %s", strings.Join(parts, "; "))
	}
	return evs, nil
}

func (s *Server) calendarTable(ctx context.Context, q query) (any, error) {
	evs, err := s.calEvents(ctx, q)
	if err != nil {
		return nil, err
	}
	return CalendarRows(evs, time.Now()), nil
}

var kindLabel = map[string]string{calendar.KindFOMC: "Fed", calendar.KindMacro: "Macro", calendar.KindEarnings: "Earnings",
	calendar.KindResolution: "Resolution", calendar.KindThesis: "Thesis", calendar.KindFunding: "Funding"}

// CalendarRows is the table view of calendar events.
func CalendarRows(evs []calendar.Event, now time.Time) []map[string]any {
	out := make([]map[string]any, 0, len(evs))
	for _, e := range evs {
		when := e.Time.UTC().Format("Mon 01-02 15:04")
		if e.AllDay {
			when = e.Time.UTC().Format("Mon 01-02") + " (day)"
		}
		out = append(out, map[string]any{"when": when, "in": until(e.Time, now), "kind": kindLabel[e.Kind], "importance": strings.Repeat("★", e.Importance),
			"title": e.Title, "detail": e.Detail, "ref": e.Ref, "url": e.URL})
	}
	return out
}

func until(t, now time.Time) string {
	d := t.Sub(now)
	if d < 0 {
		return "now"
	}
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh %02dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dd %dh", int(d.Hours())/24, int(d.Hours())%24)
}

func (s *Server) calendarWeek(ctx context.Context, q query) (any, error) {
	evs, err := s.calEvents(ctx, q)
	if err != nil {
		return nil, err
	}
	if len(evs) == 0 {
		return "Nothing scheduled in this window.", nil
	}
	var b strings.Builder
	day := ""
	for _, e := range evs {
		d := e.Time.UTC().Format("Monday, January 2")
		if d != day {
			day = d
			fmt.Fprintf(&b, "\n### %s\n", d)
		}
		at := e.Time.UTC().Format("15:04")
		if e.AllDay {
			at = "all day"
		}
		title := e.Title
		if e.URL != "" {
			title = fmt.Sprintf("[%s](%s)", e.Title, e.URL)
		}
		fmt.Fprintf(&b, "- **%s** %s · %s %s", at, strings.Repeat("★", e.Importance), kindLabel[e.Kind], title)
		if e.Detail != "" {
			b.WriteString(" — " + e.Detail)
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String()) + "\n\n_Times in UTC._", nil
}
