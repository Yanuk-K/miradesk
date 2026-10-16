package polymarket

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestResolutionNormalize(t *testing.T) {
	// Shapes from /v2/resolutions on 2026-10-15.
	cases := []struct {
		raw      string
		outcomes []string
		want     Resolution
	}{
		{`{"status":"proposed","was_disputed":false,"proposed_price":"0","reproposed_price":"69","price":"69","last_update_timestamp":"1792101666","expected_settlement_time":"2026-10-15T22:31:06Z","settlement_time_basis":"managed_proposal_expiration"}`,
			[]string{"Legacy", "FURIA"},
			Resolution{Status: "proposed", Proposed: "FURIA", ProposedIndex: 1, ExpectedSettle: "2026-10-15T22:31:06Z", SettleBasis: "managed_proposal_expiration", UpdatedAt: "2026-10-15T22:01:06Z"}},
		{`{"status":"challenged","proposed_price":"1000000000000000000","reproposed_price":"69"}`, []string{"Yes", "No"},
			Resolution{Status: "challenged", Proposed: "Yes", ProposedIndex: 0}},
		{`{"status":"proposed","proposed_price":"1000000000000000000","reproposed_price":"500000000000000000"}`, []string{"Yes", "No"},
			Resolution{Status: "proposed", Proposed: "50-50", ProposedIndex: -1}},
		{`{"status":"resolved","last_update_timestamp":"2026-10-15T22:27:11Z","payouts":[0,1000000],"resolved_at":"2026-10-15T22:27:11Z"}`, []string{"Yes", "No"},
			Resolution{Status: "resolved", ProposedIndex: -1, ResolvedAt: "2026-10-15T22:27:11Z", Winner: "No", UpdatedAt: "2026-10-15T22:27:11Z"}},
	}
	for i, c := range cases {
		var r rawResolution
		if err := json.Unmarshal([]byte(c.raw), &r); err != nil {
			t.Fatal(err)
		}
		if got := *r.normalize(c.outcomes); got != c.want {
			t.Errorf("case %d:\n got %+v\nwant %+v", i, got, c.want)
		}
	}
	if (&Resolution{Status: "challenged"}).Disputed() != true || (&Resolution{Status: "proposed"}).Disputed() {
		t.Error("Disputed")
	}
}

func TestParseTime(t *testing.T) {
	for _, s := range []string{"2026-10-15T22:42:52Z", "2026-10-15 22:42:52.10311+00", "2026-10-15 22:42:52.10311+00:00:00", "1792104172"} {
		ts, ok := ParseTime(s)
		if !ok || ts.UTC().Format("2006-01-02 15:04") != "2026-10-15 22:42" {
			t.Errorf("ParseTime(%q) = %v, %v", s, ts.UTC(), ok)
		}
	}
	if _, ok := ParseTime(""); ok {
		t.Error("empty parsed")
	}
}

func TestTakerFee(t *testing.T) {
	m := Market{FeeRate: 0.04, FeeExponent: 1}
	// At 0.19 a 4% politics market charges 0.04 × 0.81 = 3.24% of the spend.
	if got := m.TakerFee(0.19); math.Abs(got-0.0324) > 1e-9 {
		t.Errorf("TakerFee(0.19) = %v", got)
	}
	// Near 1 it nearly vanishes: 0.04 × 0.03 = 0.12%.
	if got := m.TakerFee(0.97); math.Abs(got-0.0012) > 1e-9 {
		t.Errorf("TakerFee(0.97) = %v", got)
	}
	if (Market{}).TakerFee(0.5) != 0 {
		t.Error("fee-free market charged")
	}
}

func TestReview(t *testing.T) {
	now, _ := ParseTime("2026-10-15T22:00:00Z")
	m := &Market{Outcomes: []string{"Yes", "No"}, Prices: []float64{0.97, 0.03}, UMAStatus: "proposed", UMAHistory: []string{"proposed", "disputed", "proposed"},
		UMABond: 500, EndDate: "2026-10-15T20:00:00Z", LivenessSec: 7200}
	v := review(m, &Resolution{Status: "proposed", Proposed: "Yes", ProposedIndex: 0, UpdatedAt: "2026-10-15T21:00:00Z"}, now)
	if v.State != "proposed" || v.Proposed != "Yes" || v.SettlesBy != "2026-10-15T23:00:00Z" || v.HoursLeft != 1 || v.Disputes != 1 || v.Early {
		t.Fatalf("proposed %+v", v)
	}
	m.EndDate = "2028-11-08T04:59:00Z"
	if v := review(m, &Resolution{Status: "proposed", Proposed: "No", ProposedIndex: 1}, now); !v.Early || !strings.Contains(v.Summary, "end date") {
		t.Fatalf("early %+v", v)
	}
	m.UMAStatus = "disputed"
	if v := review(m, &Resolution{Status: "challenged", Proposed: "Yes", ProposedIndex: 0}, now); v.State != "disputed" || v.SettlesBy != "" {
		t.Fatalf("disputed %+v", v)
	}
	closed := &Market{Closed: true, Outcomes: []string{"Yes", "No"}, Prices: []float64{0, 1}, ResolvedAt: "2026-10-15T22:27:11Z"}
	if v := review(closed, nil, now); v.State != "resolved" || v.Winner != "No" {
		t.Fatalf("resolved %+v", v)
	}
	if v := review(&Market{}, nil, now); v.State != "open" {
		t.Fatalf("open %+v", v)
	}
	// Gamma repeats states: two changes into "disputed" are two disputes.
	twice := &Market{UMAStatus: "disputed", UMAHistory: []string{"proposed", "proposed", "disputed", "proposed", "disputed", "disputed"}}
	if v := review(twice, nil, now); v.Disputes != 2 {
		t.Fatalf("disputes = %d", v.Disputes)
	}
	// A record whose expected settlement passed long ago is stale, not "in 0h".
	stale := &Market{UMAStatus: "proposed", EndDate: "2028-11-08T04:59:00Z"}
	v = review(stale, &Resolution{Status: "posed", ProposedIndex: -1, ExpectedSettle: "2025-07-11T20:47:18Z"}, now)
	if v.SettlesBy != "" || !strings.Contains(v.Summary, "stale") || !strings.Contains(v.Summary, "doesn't say which") {
		t.Fatalf("stale %+v", v)
	}
}
