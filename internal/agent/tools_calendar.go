package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

func calendarTools() []*Tool {
	return []*Tool{{
		Name: "calendar", Label: "Checking the event calendar",
		Description: "Scheduled events that move Miramarket's venues, in UTC: FOMC decisions (with which meetings bring projections), US macro releases (CPI, jobs, PCE, GDP, PPI, retail sales, JOLTS), earnings of the stocks behind tokenized B20s (date, before/after the bell, consensus EPS), large Polymarket resolutions, the user's open theses' catalysts, deadlines and resolution dates, and optionally funding times. Use it to time entries and exits (avoid entering a perp or stock leg right before CPI or FOMC unless that's the bet) and to find catalysts for theses.",
		Schema: schema(nil, map[string]string{
			"days":  "integer|Window in days from now (default 14)",
			"kinds": "string|Comma-separated: fomc, macro, earnings, resolution, thesis, funding (default all but funding)",
		}),
		Handler: calendarTool, Timeout: 60 * time.Second, MaxChars: 14000,
	}}
}

func calendarTool(c *Call, args json.RawMessage) (any, error) {
	a, err := decode[struct {
		Days  int    `json:"days"`
		Kinds string `json:"kinds"`
	}](args)
	if err != nil {
		return nil, err
	}
	if c.A.d.Calendar == nil {
		return nil, fmt.Errorf("the calendar is not configured")
	}
	var kinds []string
	for _, k := range strings.Split(a.Kinds, ",") {
		if k = strings.TrimSpace(k); k != "" {
			kinds = append(kinds, k)
		}
	}
	evs, errs := c.A.d.Calendar.Events(c.Ctx, a.Days, kinds)
	rows := make([]map[string]any, 0, len(evs))
	for _, e := range evs {
		rows = append(rows, map[string]any{"time_utc": e.Time.UTC().Format("Mon 2006-01-02 15:04"), "kind": e.Kind, "event": e.Title, "detail": e.Detail,
			"importance": e.Importance, "ref": e.Ref})
	}
	if len(rows) > 0 {
		_ = c.Out.Table(c.Name("Event calendar"), "Scheduled events (UTC)", rows)
	}
	if len(rows) > 60 {
		rows = rows[:60]
	}
	out := map[string]any{"shown_to_user": len(rows) > 0, "now_utc": time.Now().UTC().Format("Mon 2006-01-02 15:04"), "events": rows}
	if len(errs) > 0 {
		out["source_errors"] = errs
	}
	return out, nil
}
