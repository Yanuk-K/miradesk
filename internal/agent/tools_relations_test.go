package agent

import (
	"strings"
	"testing"

	"github.com/Yanuk-K/miradesk/internal/relations"
)

func fl(v float64) *float64 { return &v }

func TestRelationInterpretationRefusesInconclusiveAsFinding(t *testing.T) {
	hit, base, z, lag := 0.673, 0.494, 2.50, -19.0
	p, p95 := 0.357, 3.172
	rel := relations.Relation{
		LeadLagHours: &lag, HitRate: &hit, Baseline: &base, Z: &z,
		PScan: &p, NullMaxZP95: &p95, NullPermutations: 1000, SampleSize: 49,
	}
	got := relationInterpretation(rel)
	if !strings.Contains(got, "Inconclusive — the best lag is within what shuffling produces") {
		t.Fatalf("interpretation = %q, want the inconclusive refusal", got)
	}
	if strings.Contains(got, "leads the instrument") || strings.Contains(got, "lags the instrument") {
		t.Fatalf("inconclusive result was rendered as a finding: %q", got)
	}
}

func TestRelationInterpretationSignificantNamesPScan(t *testing.T) {
	hit, base, z, lag := 0.98, 0.50, 12.0, 4.0
	p, p95 := 0.0, 3.2
	rel := relations.Relation{
		LeadLagHours: &lag, HitRate: &hit, Baseline: &base, Z: &z,
		PScan: &p, NullMaxZP95: &p95, NullPermutations: 1000, Significant: true, SampleSize: 220,
	}
	got := relationInterpretation(rel)
	if !strings.Contains(got, "p_scan 0.000") || !strings.Contains(got, "significant=true") {
		t.Fatalf("interpretation = %q, want p_scan and significance", got)
	}
}

func TestRelationInterpretationLegacyIsUnverified(t *testing.T) {
	hit, base, z, lag := 0.58, 0.51, 2.1, 4.0
	rel := relations.Relation{LeadLagHours: &lag, HitRate: &hit, Baseline: &base, Z: &z, SampleSize: 120}
	if got := relationInterpretation(rel); !strings.Contains(got, "before the scan-wide permutation test") {
		t.Fatalf("legacy interpretation = %q, want unverified", got)
	}
}
