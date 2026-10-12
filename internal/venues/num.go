// Package venues holds shared helpers for the venue data clients.
package venues

import (
	"encoding/json"
	"strconv"
	"strings"
)

// Num decodes JSON numbers that upstreams send either as numbers or strings.
type Num float64

func (n *Num) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*n = 0
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		*n = 0
		return nil
	}
	*n = Num(f)
	return nil
}

func (n Num) F() float64 { return float64(n) }

// StrList decodes either a JSON array of strings or a JSON string containing
// a JSON array (Polymarket's outcomes / outcomePrices / clobTokenIds).
type StrList []string

func (l *StrList) UnmarshalJSON(b []byte) error {
	var arr []string
	if err := json.Unmarshal(b, &arr); err == nil {
		*l = arr
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		*l = nil
		return nil
	}
	if err := json.Unmarshal([]byte(s), &arr); err != nil {
		*l = nil
		return nil
	}
	*l = arr
	return nil
}

func ParseF(s string) float64 {
	f, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return f
}

func Round(f float64, places int) float64 {
	p := 1.0
	for range places {
		p *= 10
	}
	if f < 0 {
		return float64(int64(f*p-0.5)) / p
	}
	return float64(int64(f*p+0.5)) / p
}
