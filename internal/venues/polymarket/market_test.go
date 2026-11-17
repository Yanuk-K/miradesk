package polymarket

import "testing"

func TestNormalizeFeeScheduleAndKnownFlag(t *testing.T) {
	yes, no := true, false

	m := normalize(gammaMarket{FeesEnabled: &no}, nil)
	if !m.FeeKnown || m.FeeRate != 0 {
		t.Fatalf("explicit feesEnabled=false: known=%v rate=%v, want known fee-free", m.FeeKnown, m.FeeRate)
	}

	m = normalize(gammaMarket{FeesEnabled: &yes}, nil)
	if m.FeeKnown {
		t.Fatal("feesEnabled=true without a schedule must stay unknown, not fee-free")
	}

	m = normalize(gammaMarket{FeesEnabled: &yes, FeeSchedule: &struct {
		Rate        float64 `json:"rate"`
		Exponent    float64 `json:"exponent"`
		TakerOnly   *bool   `json:"takerOnly"`
		RebateRate  float64 `json:"rebateRate"`
		MakerRebate float64 `json:"makerRebate"`
	}{Rate: 0.04, Exponent: 1, TakerOnly: &yes, RebateRate: 0.25}}, nil)
	if !m.FeeKnown || m.FeeRate != 0.04 || m.FeeExponent != 1 {
		t.Fatalf("schedule: %+v", m)
	}
	if !m.TakerOnlyKnown || !m.TakerOnly {
		t.Fatalf("takerOnly not carried: %+v", m)
	}
	if !m.RebateKnown || m.MakerRebate != 0.25 {
		t.Fatalf("rebate not carried: %+v", m)
	}
	if got := m.TakerFeePerShare(0.11); got <= 0 {
		t.Fatalf("TakerFeePerShare(0.11) = %v", got)
	}
}
