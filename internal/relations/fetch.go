package relations

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/venues/hyperliquid"
	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// Fetcher is the thin bridge between the venue clients and the pure maths.
// It only reads history; it never caches, stores or proxies prices.
type Fetcher struct {
	PM *polymarket.Client
	HL *hyperliquid.Client
}

// autoFidelityMinutes is the raw signal resolution auto uses to decide the
// grid. It matches the candidate scan's default, so an activity-ranked market
// is measured on the same movement it was ranked on.
const autoFidelityMinutes = 5

// Series is the two aligned-by-time feeds handed to Measure.
type Series struct {
	Signal           []Point
	Instrument       []Point
	InstrumentVenue  string
	InstrumentSymbol string
	Bucket           string
	BucketReason     string
}

// MarketMeta is the venue metadata a measurement carries so its verdict can be
// read against real activity: when the market began and how much it trades.
// CreatedAt bounds the window; it is never used to exclude a market.
type MarketMeta struct {
	MarketID    string    `json:"market_id,omitempty"`
	TokenID     string    `json:"signal_token_id,omitempty"`
	Question    string    `json:"question,omitempty"`
	EventID     string    `json:"event_id,omitempty"`
	CreatedAt   time.Time `json:"created_at,omitempty"`
	Volume24h   float64   `json:"volume_24h"`
	VolumeTotal float64   `json:"volume_total"`
}

// MarketMeta resolves the signal market by token (preferred) or market id.
// It is best effort: an id that Gamma cannot resolve is reported, not guessed.
func (f *Fetcher) MarketMeta(ctx context.Context, marketID, tokenID string) (*MarketMeta, error) {
	if f == nil || f.PM == nil {
		return nil, fmt.Errorf("relations: venue clients are not configured")
	}
	var found []polymarket.Market
	var tokenErr error
	if strings.TrimSpace(tokenID) != "" {
		ms, err := f.PM.MarketsByToken(ctx, []string{tokenID})
		if err != nil {
			tokenErr = err
		} else {
			found = ms
		}
	}
	if len(found) == 0 && strings.TrimSpace(marketID) != "" {
		ms, err := f.PM.MarketsByIDAny(ctx, []string{marketID})
		if err != nil {
			return nil, err
		}
		found = ms
	}
	if len(found) == 0 {
		if tokenErr != nil {
			return nil, tokenErr
		}
		return nil, fmt.Errorf("relations: Polymarket did not resolve market %q / token %q", marketID, tokenID)
	}
	m := found[0]
	for _, x := range found {
		for _, t := range x.TokenIDs {
			if t == tokenID {
				m = x
				break
			}
		}
	}
	created := time.Time{}
	if t, ok := polymarket.ParseTime(m.CreatedAt); ok {
		created = t.UTC()
	} else if t, ok := polymarket.ParseTime(m.StartDate); ok {
		created = t.UTC()
	}
	return &MarketMeta{
		MarketID: m.ID, TokenID: tokenID, Question: m.Question, EventID: m.EventID,
		CreatedAt: created, Volume24h: m.Volume24h, VolumeTotal: m.Volume,
	}, nil
}

// Fetch is the small, stable entry point: hourly history for both feeds.
// Callers that want daily bars use FetchBucket; the maths can bucket hourly
// data itself, but a year of hourly bars exceeds Hyperliquid's response cap.
func (f *Fetcher) Fetch(ctx context.Context, signalTokenID, venue, symbol string, from, to time.Time) (*Series, error) {
	return f.FetchBucket(ctx, signalTokenID, venue, symbol, from, to, "1h")
}

// FetchBucketAsOf is FetchBucket with an explicit causal cutoff. A window
// ending after asOf is rejected; the returned points are checked too.
func (f *Fetcher) FetchBucketAsOf(ctx context.Context, signalTokenID, venue, symbol string, from, to time.Time, bucket string, asOf time.Time) (*Series, error) {
	return f.fetchBucketAsOf(ctx, signalTokenID, venue, symbol, from, to, bucket, asOf)
}

// FetchBucket fetches one raw interval per venue (5m, 15m, 30m, 1h, 4h or 1d)
// in [from, to]. When from is zero it uses the maximum sane lookback rather
// than a fixed 30 days; callers that know the market's creation pass it.
func (f *Fetcher) FetchBucket(ctx context.Context, signalTokenID, venue, symbol string, from, to time.Time, bucket string) (*Series, error) {
	return f.fetchBucketAsOf(ctx, signalTokenID, venue, symbol, from, to, bucket, to)
}

func (f *Fetcher) fetchBucketAsOf(ctx context.Context, signalTokenID, venue, symbol string, from, to time.Time, bucket string, asOf time.Time) (*Series, error) {
	if f == nil || f.PM == nil || f.HL == nil {
		return nil, fmt.Errorf("relations: venue clients are not configured")
	}
	bucket, err := NormalizeBucket(bucket)
	if err != nil {
		return nil, err
	}
	if signalTokenID == "" {
		return nil, fmt.Errorf("relations: signal token id is required")
	}
	if strings.TrimSpace(symbol) == "" {
		return nil, fmt.Errorf("relations: instrument symbol is required")
	}
	if to.IsZero() {
		to = time.Now()
	}
	if asOf.IsZero() {
		asOf = to
	}
	if to.After(asOf) {
		return nil, LookAheadError("window_to", to, asOf)
	}
	if from.IsZero() {
		from = to.Add(-MaxLookback)
	}
	from, to = from.UTC(), to.UTC()
	if !from.Before(to) {
		return nil, fmt.Errorf("relations: from (%s) must be before to (%s)", from.Format(time.RFC3339), to.Format(time.RFC3339))
	}

	interval, fidelity, err := bucketInterval(bucket)
	if err != nil {
		return nil, err
	}
	sig, err := f.fetchSignal(ctx, signalTokenID, from, to, fidelity)
	if err != nil {
		return nil, err
	}
	ins, coin, err := f.fetchInstrument(ctx, venue, symbol, from, to, interval)
	if err != nil {
		return nil, err
	}
	if len(sig) == 0 {
		return nil, fmt.Errorf("relations: Polymarket returned no probability history for token %s in %s..%s", signalTokenID,
			from.Format(time.RFC3339), to.Format(time.RFC3339))
	}
	if len(ins) == 0 {
		return nil, fmt.Errorf("relations: %s returned no candles for %s in %s..%s", venue, coin,
			from.Format(time.RFC3339), to.Format(time.RFC3339))
	}
	if err := validatePointsAsOf("signal", sig, asOf); err != nil {
		return nil, err
	}
	if err := validatePointsAsOf("instrument", ins, asOf); err != nil {
		return nil, err
	}
	return &Series{Signal: sig, Instrument: ins, InstrumentVenue: strings.ToLower(venue), InstrumentSymbol: coin,
		Bucket: bucket, BucketReason: "explicit " + bucket + " override"}, nil
}

// FetchAuto resolves the signal first, chooses the bucket from its own print
// density, and then fetches the instrument at the matching interval. The signal
// is pulled at 5-minute fidelity so the minute rungs are actually reachable:
// an hourly fetch would force every fast young market onto 1h regardless of
// what its prints support. Grid keeps the last print per bucket, so a coarser
// choice costs nothing extra. When from is zero the maximum lookback is used;
// Service normally passes the market's creation.
func (f *Fetcher) FetchAuto(ctx context.Context, signalTokenID, venue, symbol string, from, to time.Time) (*Series, error) {
	return f.FetchAutoAsOf(ctx, signalTokenID, venue, symbol, from, to, to)
}

// FetchAutoAsOf is FetchAuto with an explicit causal cutoff.
func (f *Fetcher) FetchAutoAsOf(ctx context.Context, signalTokenID, venue, symbol string, from, to, asOf time.Time) (*Series, error) {
	if f == nil || f.PM == nil || f.HL == nil {
		return nil, fmt.Errorf("relations: venue clients are not configured")
	}
	if signalTokenID == "" {
		return nil, fmt.Errorf("relations: signal token id is required")
	}
	if strings.TrimSpace(symbol) == "" {
		return nil, fmt.Errorf("relations: instrument symbol is required")
	}
	if to.IsZero() {
		to = time.Now()
	}
	if asOf.IsZero() {
		asOf = to
	}
	if to.After(asOf) {
		return nil, LookAheadError("window_to", to, asOf)
	}
	if from.IsZero() {
		from = to.Add(-MaxLookback)
	}
	from, to = from.UTC(), to.UTC()
	if !from.Before(to) {
		return nil, fmt.Errorf("relations: from (%s) must be before to (%s)", from.Format(time.RFC3339), to.Format(time.RFC3339))
	}

	sig, err := f.fetchSignal(ctx, signalTokenID, from, to, autoFidelityMinutes)
	if err != nil {
		return nil, err
	}
	if len(sig) == 0 {
		return nil, fmt.Errorf("relations: Polymarket returned no probability history for token %s in %s..%s", signalTokenID,
			from.Format(time.RFC3339), to.Format(time.RFC3339))
	}
	chosen, why := ChooseBucketReason(sig, to.Sub(from))
	ins, coin, err := f.fetchInstrument(ctx, venue, symbol, from, to, chosen)
	if err != nil {
		return nil, err
	}
	if len(ins) == 0 {
		return nil, fmt.Errorf("relations: %s returned no candles for %s in %s..%s", venue, coin,
			from.Format(time.RFC3339), to.Format(time.RFC3339))
	}
	if err := validatePointsAsOf("signal", sig, asOf); err != nil {
		return nil, err
	}
	if err := validatePointsAsOf("instrument", ins, asOf); err != nil {
		return nil, err
	}
	return &Series{Signal: sig, Instrument: ins, InstrumentVenue: strings.ToLower(venue), InstrumentSymbol: coin,
		Bucket: chosen, BucketReason: why}, nil
}

// bucketInterval maps a measurement bucket to the venue's raw interval and
// Polymarket's fidelity in minutes.
func bucketInterval(bucket string) (string, int, error) {
	switch bucket {
	case "5m":
		return "5m", 5, nil
	case "15m":
		return "15m", 15, nil
	case "30m":
		return "30m", 30, nil
	case "1h":
		return "1h", 60, nil
	case "4h":
		return "4h", 240, nil
	case "1d":
		return "1d", 1440, nil
	}
	return "", 0, fmt.Errorf("relations: invalid bucket %q", bucket)
}

func (f *Fetcher) fetchSignal(ctx context.Context, tokenID string, from, to time.Time, fidelity int) ([]Point, error) {
	// HistoryRange takes unix seconds and already pages the CLOB's 14-day cap.
	raw, err := f.PM.HistoryRange(ctx, tokenID, from.Unix(), to.Unix(), fidelity)
	if err != nil {
		return nil, fmt.Errorf("polymarket history: %w", err)
	}
	out := make([]Point, 0, len(raw))
	for _, p := range raw {
		ms := InMillis(p.T, Seconds)
		if ms < from.UnixMilli() || ms > to.UnixMilli() || p.P < 0 || p.P > 1 {
			continue
		}
		out = append(out, Point{T: ms, P: p.P})
	}
	sortPoints(out)
	return out, nil
}

func (f *Fetcher) fetchInstrument(ctx context.Context, venue, symbol string, from, to time.Time, interval string) ([]Point, string, error) {
	switch strings.ToLower(strings.TrimSpace(venue)) {
	case "hyperliquid":
		coin, _, err := f.HL.NormalizeCoin(ctx, symbol)
		if err != nil {
			return nil, symbol, err
		}
		raw, err := f.hlCandles(ctx, coin, interval, from, to)
		if err != nil {
			return nil, coin, fmt.Errorf("hyperliquid candles: %w", err)
		}
		out := make([]Point, 0, len(raw))
		for _, c := range raw {
			ms := InMillis(c.T, Milliseconds)
			if ms < from.UnixMilli() || ms > to.UnixMilli() || c.Close <= 0 {
				continue
			}
			out = append(out, Point{T: ms, P: c.Close})
		}
		sortPoints(out)
		return out, coin, nil
	case "base_stocks", "basestocks":
		// Deliberately not a stub: the desk has token history, but no live
		// execution fee schedule to price cost_of_expression against. A lead
		// with an invented fee would be worse than saying it is unsupported.
		return nil, symbol, fmt.Errorf("relations: base_stocks has no live execution fee schedule; measure hyperliquid instruments instead")
	default:
		return nil, symbol, fmt.Errorf("relations: unsupported instrument venue %q (want hyperliquid)", venue)
	}
}

// hlCandles pages Hyperliquid's 5000-bar response cap for long hourly ranges.
func (f *Fetcher) hlCandles(ctx context.Context, coin, interval string, from, to time.Time) ([]hyperliquid.Candle, error) {
	dur, err := intervalDuration(interval)
	if err != nil {
		return nil, err
	}
	step := 4000 * dur
	var out []hyperliquid.Candle
	seen := map[int64]bool{}
	for start := from; start.Before(to); start = start.Add(step) {
		end := start.Add(step)
		if end.After(to) {
			end = to
		}
		cs, err := f.HL.Candles(ctx, coin, interval, start, end)
		if err != nil {
			return nil, err
		}
		for _, c := range cs {
			if !seen[c.T] {
				seen[c.T] = true
				out = append(out, c)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].T < out[j].T })
	return out, nil
}

func intervalDuration(interval string) (time.Duration, error) {
	switch interval {
	case "5m":
		return 5 * time.Minute, nil
	case "15m":
		return 15 * time.Minute, nil
	case "30m":
		return 30 * time.Minute, nil
	case "1h":
		return time.Hour, nil
	case "4h":
		return 4 * time.Hour, nil
	case "1d":
		return 24 * time.Hour, nil
	}
	return 0, fmt.Errorf("relations: invalid interval %q", interval)
}

func sortPoints(ps []Point) {
	sort.SliceStable(ps, func(i, j int) bool { return ps[i].T < ps[j].T })
}

func validatePointsAsOf(what string, pts []Point, asOf time.Time) error {
	if asOf.IsZero() {
		return nil
	}
	ms := asOf.UTC().UnixMilli()
	for _, p := range pts {
		if t := ToMillis(p.T); t > ms {
			return LookAheadError(what, time.UnixMilli(t), asOf)
		}
	}
	return nil
}
