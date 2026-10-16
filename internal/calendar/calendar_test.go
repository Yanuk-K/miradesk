package calendar

import (
	"strings"
	"testing"
	"time"
)

const fredPage = `<table><tbody>
<tr class="odd"><td colspan="2"><span style="font-weight: bold;">Tuesday January 13, 2026</span> <span style="float: right">Updated</span></td></tr>
<tr><td nowrap>7:30 am</td><td><a href="/releases/10">Consumer Price Index</a></td></tr>
<tr class="odd"><td colspan="2"><span style="font-weight: bold;">Wednesday October 28, 2026</span></td></tr>
<tr><td nowrap>1:00 pm</td><td>FOMC Press Release</td></tr>
</tbody></table>`

func TestParseFRED(t *testing.T) {
	evs := ParseFRED(fredPage, Release{ID: 10, Name: "CPI", Kind: KindFOMC, Importance: 3})
	if len(evs) != 2 {
		t.Fatalf("events: %+v", evs)
	}
	// 7:30 CST on Jan 13 = 13:30 UTC; 1:00 pm CDT on Oct 28 = 18:00 UTC.
	if got := evs[0].Time.Format(time.RFC3339); got != "2026-01-13T13:30:00Z" {
		t.Fatalf("first %s", got)
	}
	if got := evs[1].Time.Format(time.RFC3339); got != "2026-10-28T18:00:00Z" {
		t.Fatalf("second %s", got)
	}
	if evs[0].Kind != KindFOMC || evs[0].Importance != 3 {
		t.Fatalf("kind %+v", evs[0])
	}
}

func TestParseEarnings(t *testing.T) {
	raw := []byte(`{"data":{"reportText":"Tesla, Inc. Common Stock is expected* to report earnings on  10/21/2026 after market close.  The report will be for the fiscal Quarter ending Sep 2026.  According to Zacks Investment Research, based on  10 analysts'  forecasts, the consensus EPS forecast for the quarter is $0.21.  The reported EPS for the same quarter last year was $0.37.","announcement":"Earnings announcement* for TSLA: Oct 21, 2026"}}`)
	e, ok := ParseEarnings("TSLA", raw)
	if !ok || e.Time.Format(time.RFC3339) != "2026-10-21T20:05:00Z" || !strings.HasPrefix(e.Detail, "after the close (expected date)") || !strings.Contains(e.Detail, "$0.21") {
		t.Fatalf("earnings: %+v", e)
	}
	if _, ok := ParseEarnings("X", []byte(`{"data":{"announcement":""}}`)); ok {
		t.Fatal("no date, no event")
	}
}

func TestFunding(t *testing.T) {
	now := time.Date(2026, 10, 15, 9, 30, 0, 0, time.UTC)
	evs := Funding(now, now.Add(14*24*time.Hour))
	if len(evs) != 4 || evs[0].Time.Hour() != 16 || evs[1].Time.Hour() != 0 {
		t.Fatalf("funding: %+v", evs)
	}
}

const fomcPage = `<h4><a id="1">2026 FOMC Meetings</a></h4>
<div class="row fomc-meeting"><div class="fomc-meeting__month col-xs-5"><strong>January</strong></div>
<div class="fomc-meeting__date col-xs-4">27-28</div></div>
<div class="row fomc-meeting"><div class="fomc-meeting__month col-xs-5"><strong>October</strong></div>
<div class="fomc-meeting__date col-xs-4">27-28*</div></div>
<h4><a id="2">2027 FOMC Meetings</a></h4>
<div class="row fomc-meeting"><div class="fomc-meeting__month col-xs-5"><strong>Apr/May</strong></div>
<div class="fomc-meeting__date col-xs-4">30-1</div></div>`

func TestParseFOMC(t *testing.T) {
	evs := ParseFOMC(fomcPage)
	if len(evs) != 3 {
		t.Fatalf("meetings: %+v", evs)
	}
	// 2:00 pm EST Jan 28 = 19:00 UTC; EDT Oct 28 = 18:00 UTC; May 1 2027 = 18:00 UTC.
	want := []string{"2026-01-28T19:00:00Z", "2026-10-28T18:00:00Z", "2027-05-01T18:00:00Z"}
	for i, w := range want {
		if got := evs[i].Time.Format(time.RFC3339); got != w {
			t.Errorf("meeting %d: %s, want %s", i, got, w)
		}
	}
	if !strings.Contains(evs[1].Detail, "dot plot") || strings.Contains(evs[0].Detail, "dot plot") {
		t.Fatalf("projections flag: %+v", evs)
	}
}
