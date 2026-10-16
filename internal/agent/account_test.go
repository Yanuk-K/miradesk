package agent

import (
	"strings"
	"testing"

	"github.com/Yanuk-K/miradesk/internal/miramarket"
)

func ptr[T any](v T) *T { return &v }

func TestAccountReadinessNamesEveryBlockedVenue(t *testing.T) {
	st := &miramarket.AccountStatus{
		Blockers: []miramarket.Blocker{{Code: "REGION_RESTRICTED", Message: "Polymarket geoblocks the United States"}},
		Region:   "US-CA",
		Venues: []miramarket.VenueAccess{
			{Venue: "base_stocks", Reason: "Not offered to U.S. persons"},
			{Venue: "hyperliquid", Reason: "Not available to persons in the United States"},
			{Venue: "limitless", Available: true},
			{Venue: "polymarket", Reason: "Polymarket geoblocks the United States"},
		},
		WalletDelegated: ptr(true), PoliciesAccepted: ptr(true), CashUSD: ptr(4.392649), LockedUSD: ptr(0.0),
	}
	out := accountReadiness(st)
	sum := out["summary"].(string)
	for _, want := range []string{"Not ready to trade live", "blocked on every venue MiraDesk supports", "Polymarket (", "Hyperliquid (", "Base tokenized stocks (",
		"not supported by MiraDesk: limitless", "Wallet delegated", "Policies accepted", "Cash $4.39"} {
		if !strings.Contains(sum, want) {
			t.Errorf("summary missing %q:\n%s", want, sum)
		}
	}
	if out["ready_to_trade"] != false || len(out["tradable_venues"].([]string)) != 0 {
		t.Fatalf("readiness: %v", out)
	}
	// The per-venue sentence replaces the CLI's Polymarket-only region blocker.
	if b := out["blockers"].([]miramarket.Blocker); len(b) != 0 {
		t.Fatalf("region blocker should be folded into venues: %+v", b)
	}
}

func TestAccountReadinessPartialAndOtherBlockers(t *testing.T) {
	st := &miramarket.AccountStatus{
		Ready:  true,
		Region: "DE",
		Venues: []miramarket.VenueAccess{{Venue: "polymarket", Available: true}, {Venue: "hyperliquid", Reason: "Not available"}},
	}
	out := accountReadiness(st)
	if out["ready_to_trade"] != true || strings.Join(out["tradable_venues"].([]string), ",") != "polymarket" {
		t.Fatalf("readiness: %v", out)
	}
	if sum := out["summary"].(string); !strings.Contains(sum, "available on Polymarket but blocked on Hyperliquid (Not available)") {
		t.Fatalf("summary: %s", sum)
	}

	st.Blockers = []miramarket.Blocker{{Code: "POLICIES_NOT_ACCEPTED", Message: "Terms not accepted.", RequiredAction: "Run `miramarket-cli account accept-policies`."}}
	out = accountReadiness(st)
	sum := out["summary"].(string)
	if out["ready_to_trade"] != false || !strings.HasPrefix(sum, "Not ready to trade live.") ||
		!strings.Contains(sum, "Blocker POLICIES_NOT_ACCEPTED: Terms not accepted (fix: Run `miramarket-cli account accept-policies`).") {
		t.Fatalf("blocked: %v", out)
	}
}

func TestAccountReadinessUnknownGeo(t *testing.T) {
	out := accountReadiness(&miramarket.AccountStatus{Ready: false, CheckErrors: map[string]string{"geo": "timeout"}})
	if sum := out["summary"].(string); !strings.Contains(sum, "Venue availability is unknown: the region check failed (timeout)") {
		t.Fatalf("summary: %s", sum)
	}
}
