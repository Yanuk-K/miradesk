package polymarket

import (
	"context"
	"fmt"
	"math"
	"math/big"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
)

// Polymarket markets settle through UMA's optimistic oracle: after the event
// someone proposes an outcome and posts a bond; if nobody disputes it within
// the liveness window (2 hours unless the market sets its own) the market
// settles to it. A dispute resets the question, and a second dispute sends it
// to UMA's token-holder vote, which takes days. Gamma reports the state
// (umaResolutionStatus); the data API's /v2/resolutions adds the proposed
// outcome and when it is expected to settle.

// BuilderFeeRate is Miramarket's builder fee on every Polymarket fill (10 bps
// of notional), charged on top of Polymarket's own taker fee.
const BuilderFeeRate = 0.001

// TakerFeePerShare is Polymarket's own taker fee per share at price p:
// rate × (p(1−p))^exponent. It is largest mid-book and vanishes near 0 and 1;
// zero on fee-free markets.
func (m Market) TakerFeePerShare(p float64) float64 {
	if m.FeeRate <= 0 || p <= 0 || p >= 1 {
		return 0
	}
	exp := m.FeeExponent
	if exp <= 0 {
		exp = 1
	}
	return m.FeeRate * math.Pow(p*(1-p), exp)
}

// TakerFee is Polymarket's own taker fee per $1 spent at price p, i.e. the
// per-share fee divided by the price.
func (m Market) TakerFee(p float64) float64 {
	if p <= 0 {
		return 0
	}
	return m.TakerFeePerShare(p) / p
}

// ParseTime reads the timestamp spellings Gamma and the data API use:
// RFC 3339, "2026-10-15 22:42:52.10311+00" and "…+00:00:00".
func ParseTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05-07:00:00", "2006-01-02 15:04:05-07:00", "2006-01-02 15:04:05-07", "2006-01-02T15:04:05-07:00:00", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 1e9 { // unix seconds
		return time.Unix(n, 0), true
	}
	return time.Time{}, false
}

// Resolution is a market's oracle state from the data API.
type Resolution struct {
	Status         string `json:"status"`                     // proposed | challenged | resolved | …
	Proposed       string `json:"proposed_outcome,omitempty"` // an outcome name, "50-50" or "too early"
	ProposedIndex  int    `json:"proposed_index"`             // index into Outcomes; -1 for none / 50-50
	WasDisputed    bool   `json:"was_disputed"`
	ExtendedReview bool   `json:"extended_review,omitempty"`
	ExpectedSettle string `json:"expected_settlement,omitempty"` // RFC 3339
	SettleBasis    string `json:"settlement_basis,omitempty"`
	ResolvedAt     string `json:"resolved_at,omitempty"`
	Winner         string `json:"winner,omitempty"` // from the payouts once resolved
	UpdatedAt      string `json:"updated_at,omitempty"`
}

// Disputed reports whether the proposal is being challenged now.
func (r *Resolution) Disputed() bool {
	return r != nil && (r.Status == "challenged" || r.Status == "disputed")
}

// Resolution reads a market's oracle state. It returns nil, nil when the
// data API has no record yet (nobody has proposed).
func (c *Client) Resolution(ctx context.Context, m *Market) (*Resolution, error) {
	if m == nil || m.ConditionID == "" {
		return nil, fmt.Errorf("polymarket: market has no condition id")
	}
	var raw struct {
		Data []rawResolution `json:"data"`
	}
	q := url.Values{"condition": {m.ConditionID}}
	if err := c.h.JSON(ctx, httpx.Req{URL: DataURL + "/v2/resolutions", Query: q, TTL: time.Minute}, &raw); err != nil {
		return nil, err
	}
	if len(raw.Data) == 0 {
		return nil, nil
	}
	return raw.Data[0].normalize(m.Outcomes), nil
}

type rawResolution struct {
	Status          string    `json:"status"`
	ExtendedReview  bool      `json:"extended_review"`
	WasDisputed     bool      `json:"was_disputed"`
	ProposedPrice   string    `json:"proposed_price"`
	ReproposedPrice string    `json:"reproposed_price"`
	ExpectedSettle  string    `json:"expected_settlement_time"`
	SettleBasis     string    `json:"settlement_time_basis"`
	LastUpdate      string    `json:"last_update_timestamp"`
	ResolvedAt      string    `json:"resolved_at"`
	Payouts         []float64 `json:"payouts"`
}

func (r rawResolution) normalize(outcomes []string) *Resolution {
	out := &Resolution{Status: strings.ToLower(r.Status), WasDisputed: r.WasDisputed, ExtendedReview: r.ExtendedReview,
		SettleBasis: r.SettleBasis, ProposedIndex: -1}
	// A re-proposal after a dispute replaces the first proposal.
	idx, label := proposedOutcome(r.ProposedPrice, outcomes)
	if i, l := proposedOutcome(r.ReproposedPrice, outcomes); l != "" {
		idx, label = i, l
	}
	out.ProposedIndex, out.Proposed = idx, label
	if t, ok := ParseTime(r.ExpectedSettle); ok {
		out.ExpectedSettle = t.UTC().Format(time.RFC3339)
	}
	if t, ok := ParseTime(r.LastUpdate); ok {
		out.UpdatedAt = t.UTC().Format(time.RFC3339)
	}
	if t, ok := ParseTime(r.ResolvedAt); ok {
		out.ResolvedAt = t.UTC().Format(time.RFC3339)
	}
	if len(r.Payouts) == len(outcomes) {
		best, bi := 0.0, -1
		for i, p := range r.Payouts {
			if p > best {
				best, bi = p, i
			} else if p == best {
				bi = -1 // a split payout
			}
		}
		if bi >= 0 {
			out.Winner = outcomes[bi]
		} else if best > 0 {
			out.Winner = "50-50"
		}
	}
	return out
}

var (
	wad     = new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil) // 1e18: the first outcome
	halfWad = new(big.Int).Div(wad, big.NewInt(2))                  // 0.5e18: a 50-50 split
)

// proposedOutcome decodes a UMA price for a two-outcome market (the UMA CTF
// adapter's encoding): 1e18 → the first outcome, 0 → the second, 0.5e18 →
// 50-50, a negative price → "too early". Anything else (the data API puts 69
// in unset fields) is no proposal.
func proposedOutcome(price string, outcomes []string) (int, string) {
	v, ok := new(big.Int).SetString(strings.TrimSpace(price), 10)
	if !ok || len(outcomes) != 2 {
		return -1, ""
	}
	switch {
	case v.Cmp(wad) == 0:
		return 0, outcomes[0]
	case v.Sign() == 0:
		return 1, outcomes[1]
	case v.Cmp(halfWad) == 0:
		return -1, "50-50"
	case v.Sign() < 0:
		return -1, "too early"
	}
	return -1, ""
}

// Review is a market's resolution state in one place, for tools, widgets,
// pre-flight and the carry scanner.
type Review struct {
	State         string  `json:"state"` // open | proposed | disputed | resolved
	Proposed      string  `json:"proposed_outcome,omitempty"`
	ProposedIndex int     `json:"-"`
	SettlesBy     string  `json:"expected_settlement,omitempty"`
	HoursLeft     float64 `json:"hours_to_settlement,omitempty"`
	Disputes      int     `json:"disputes,omitempty"`
	BondUSD       float64 `json:"bond_usd,omitempty"`
	Early         bool    `json:"early_proposal,omitempty"` // proposed more than a day before the end date
	ResolvedAt    string  `json:"resolved_at,omitempty"`
	Winner        string  `json:"winner,omitempty"`
	Summary       string  `json:"summary"`
}

// Review reads a market's resolution state. Open markets nobody has
// proposed on cost no request.
func (c *Client) Review(ctx context.Context, m *Market, now time.Time) (*Review, error) {
	if m == nil {
		return nil, fmt.Errorf("polymarket: no market")
	}
	var r *Resolution
	if m.UMAStatus != "" && !m.Closed {
		var err error
		if r, err = c.Resolution(ctx, m); err != nil {
			return nil, err
		}
	}
	return review(m, r, now), nil
}

// review is Review without the network. Pure, for tests.
func review(m *Market, r *Resolution, now time.Time) *Review {
	v := &Review{State: "open", ProposedIndex: -1, BondUSD: m.UMABond, ResolvedAt: m.ResolvedAt}
	// Gamma's history repeats states ("proposed, proposed, disputed,
	// disputed"); a dispute is a change into "disputed".
	prev := ""
	for _, s := range m.UMAHistory {
		s = strings.ToLower(s)
		if s == "disputed" && prev != "disputed" {
			v.Disputes++
		}
		prev = s
	}
	switch {
	case m.Closed:
		v.State = "resolved"
		for i, p := range m.Prices {
			if p >= 0.99 && i < len(m.Outcomes) {
				v.Winner = m.Outcomes[i]
			}
		}
	case m.UMAStatus == "disputed" || r.Disputed():
		v.State = "disputed"
	case m.UMAStatus == "proposed" || (r != nil && r.Status == "proposed"):
		v.State = "proposed"
	case m.UMAStatus == "resolved":
		v.State = "resolved"
	}
	var stale time.Time // an expected settlement that passed long ago
	if r != nil {
		v.Proposed, v.ProposedIndex = r.Proposed, r.ProposedIndex
		if r.Winner != "" {
			v.Winner = r.Winner
		}
		settle := r.ExpectedSettle
		if settle == "" && v.State == "proposed" && r.UpdatedAt != "" {
			if t, ok := ParseTime(r.UpdatedAt); ok {
				live := m.LivenessSec
				if live <= 0 {
					live = 7200
				}
				settle = t.Add(time.Duration(live) * time.Second).UTC().Format(time.RFC3339)
			}
		}
		if t, ok := ParseTime(settle); ok && (v.State == "proposed" || v.State == "disputed") {
			if t.After(now.Add(-time.Hour)) {
				v.SettlesBy = settle
				v.HoursLeft = math.Round(math.Max(t.Sub(now).Hours(), 0)*100) / 100
			} else {
				stale = t
			}
		}
	}
	if end, ok := ParseTime(m.EndDate); ok && v.State != "open" && v.State != "resolved" && end.Sub(now) > 24*time.Hour {
		v.Early = true
	}
	switch v.State {
	case "open":
		v.Summary = "No outcome proposed yet."
	case "proposed":
		v.Summary = fmt.Sprintf("Outcome proposed: %s.", v.Proposed)
		if v.Proposed == "" {
			v.Summary = "An outcome has been proposed (the oracle record doesn't say which)."
		}
		if v.SettlesBy != "" {
			v.Summary += fmt.Sprintf(" It settles around %s (in %.1fh) unless someone disputes it", v.SettlesBy, v.HoursLeft)
			if v.BondUSD > 0 {
				v.Summary += fmt.Sprintf(" by posting a $%.0f bond", v.BondUSD)
			}
			v.Summary += "."
		}
		switch {
		case v.Disputes == 1:
			v.Summary += " An earlier proposal was disputed; a second dispute sends it to UMA's vote."
		case v.Disputes > 1:
			v.Summary += fmt.Sprintf(" Earlier proposals were disputed %d times.", v.Disputes)
		}
		if v.Early {
			v.Summary += " The proposal came before the market's end date: fine if the event already happened, likely to be disputed if it says the event won't happen in time."
		}
	case "disputed":
		v.Summary = "The proposed outcome is disputed. Settlement waits for a new proposal or UMA's token-holder vote, which usually takes 2 to 4 days; the price can swing until then."
		if v.Proposed != "" {
			v.Summary = fmt.Sprintf("The proposal (%s) is disputed. Settlement waits for a new proposal or UMA's token-holder vote, which usually takes 2 to 4 days; the price can swing until then.", v.Proposed)
		}
		if v.SettlesBy != "" {
			v.Summary += fmt.Sprintf(" The oracle expects to settle it around %s (in %.1fh).", v.SettlesBy, v.HoursLeft)
		}
		if v.Disputes > 1 {
			v.Summary += fmt.Sprintf(" Gamma records %d disputes.", v.Disputes)
		}
	}
	if !stale.IsZero() && v.State != "resolved" {
		v.Summary += fmt.Sprintf(" The oracle's expected settlement (%s) passed without settling, so its record may be stale; check the market page.", stale.UTC().Format("2006-01-02"))
	}
	switch v.State {
	case "resolved":
		v.Summary = "Resolved"
		if v.Winner != "" {
			v.Summary += ": " + v.Winner
		}
		if v.ResolvedAt != "" {
			v.Summary += " at " + v.ResolvedAt
		}
		v.Summary += "."
	}
	return v
}

// UnderReview lists open markets in a resolution state ("proposed" or
// "disputed"), busiest first, up to limit (paged 100 at a time).
func (c *Client) UnderReview(ctx context.Context, state string, limit int) ([]Market, error) {
	if limit <= 0 {
		limit = 100
	}
	var out []Market
	for off := 0; off < limit; off += 100 {
		n := min(100, limit-off)
		q := url.Values{"closed": {"false"}, "uma_resolution_status": {state}, "order": {"volume24hr"}, "ascending": {"false"},
			"limit": {strconv.Itoa(n)}, "offset": {strconv.Itoa(off)}}
		var ms []gammaMarket
		if err := c.gamma(ctx, "/markets", q, 2*time.Minute, &ms); err != nil {
			if len(out) > 0 {
				return out, nil
			}
			return nil, err
		}
		for _, m := range ms {
			out = append(out, normalize(m, nil))
		}
		if len(ms) < n {
			break
		}
	}
	return out, nil
}
