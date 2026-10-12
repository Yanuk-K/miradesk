package sec

import (
	"encoding/json"
	"math"
	"testing"
)

func TestMatchTokenizedAndPlainTickers(t *testing.T) {
	all := []Company{{CIK: 1, Ticker: "MU", Name: "MICRON TECHNOLOGY INC"}, {CIK: 2, Ticker: "MUC", Name: "BLACKROCK MUNIHOLDINGS CALIFORNIA"},
		{CIK: 3, Ticker: "TSLA", Name: "Tesla, Inc."}, {CIK: 4, Ticker: "BRK-B", Name: "BERKSHIRE HATHAWAY INC"}}
	for q, want := range map[string]int{"MUc": 1, "MUC": 2, "mu": 1, "TSLAc": 3, "tesla": 3, "BRK.B": 4} {
		got, err := match(append([]Company(nil), all...), q)
		if err != nil || got.CIK != want {
			t.Errorf("match(%q) = %+v, %v; want CIK %d", q, got, err, want)
		}
	}
	if _, err := match(all, "nonexistent corp"); err == nil {
		t.Error("expected no match")
	}
}

func TestPeriodsPickFramesAndDerive(t *testing.T) {
	raw := `{
	 "Revenues": {"units": {"USD": [
	   {"end":"2024-12-31","val":1000,"form":"10-K","frame":"CY2024"},
	   {"end":"2023-12-31","val":800,"form":"10-K","frame":"CY2023"},
	   {"end":"2024-09-30","val":260,"form":"10-Q","frame":"CY2024Q3"},
	   {"end":"2024-09-30","val":700,"form":"10-Q"}]}},
	 "NetIncomeLoss": {"units": {"USD": [{"end":"2024-12-31","val":100,"frame":"CY2024"}]}},
	 "NetCashProvidedByUsedInOperatingActivities": {"units": {"USD": [{"end":"2024-12-31","val":300,"frame":"CY2024"}]}},
	 "PaymentsToAcquirePropertyPlantAndEquipment": {"units": {"USD": [{"end":"2024-12-31","val":120,"frame":"CY2024"}]}},
	 "CashAndCashEquivalentsAtCarryingValue": {"units": {"USD": [{"end":"2024-12-31","val":50,"frame":"CY2024Q4I"},{"end":"2024-09-30","val":40,"frame":"CY2024Q3I"}]}},
	 "EarningsPerShareDiluted": {"units": {"USD/shares": [{"end":"2024-12-31","val":1.5,"frame":"CY2024"}]}}
	}`
	var gaap map[string]concept
	if err := json.Unmarshal([]byte(raw), &gaap); err != nil {
		t.Fatal(err)
	}
	annual := periods(gaap, false, 5)
	if len(annual) != 2 || annual[0].Period != "CY2024" {
		t.Fatalf("annual periods %+v", annual)
	}
	v := annual[0].Values
	for k, want := range map[string]float64{"revenue": 1000, "net_income": 100, "free_cash_flow": 180, "cash": 50, "eps_diluted": 1.5, "net_margin_pct": 10} {
		if math.Abs(v[k]-want) > 1e-9 {
			t.Errorf("%s = %v, want %v", k, v[k], want)
		}
	}
	q := periods(gaap, true, 5)
	if len(q) != 2 || q[0].Period != "CY2024Q4" || q[1].Values["revenue"] != 260 || q[1].Values["cash"] != 40 {
		t.Fatalf("quarterly periods %+v", q)
	}
}

func TestFormMatchesAmendments(t *testing.T) {
	if !formMatches("10-K/A", []string{"10-k"}) || formMatches("10-KT", []string{"10-K"}) || !formMatches("8-K", []string{" 8-K "}) {
		t.Fatal("form matching")
	}
}
