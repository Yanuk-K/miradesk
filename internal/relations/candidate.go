package relations

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/Yanuk-K/miradesk/internal/venues/polymarket"
)

// Candidate-selection defaults. The point of the scan is to find markets with
// observable movement, not markets that happen to be old: UMA-pinned markets
// with heavy volume are excluded by the movement floor, and three-week-old
// markets with real repricing are welcomed.
const (
	// DefaultMinVolume24h is the least 24h volume a candidate may have. Below
	// it the venue's prints are too stale to support a measurement.
	DefaultMinVolume24h = 20_000.0
	// DefaultMinDistinctChanges is the least number of bucket-to-bucket price
	// changes a candidate must show in the observation window. A market pinned
	// at 0.97 can trade $50k and still tell you nothing.
	DefaultMinDistinctChanges = 20
	// DefaultCandidateWindow is the recent activity window used to rank
	// candidates. Measurement uses the market's own life instead.
	DefaultCandidateWindow = 30 * 24 * time.Hour
	// DefaultCandidateFidelityMinutes is the raw print resolution of the scan.
	// Five minutes is fine enough to see a fast market's repricing without
	// pulling a month of one-minute prints for every venue leader.
	DefaultCandidateFidelityMinutes = 5
	// DefaultCandidateScanLimit is how many markets are pulled from each of
	// the two venue rankings (24h volume and lifetime volume).
	DefaultCandidateScanLimit = 50
	// DefaultCandidateLimit bounds the ranked list returned to a caller.
	DefaultCandidateLimit = 25

	// CandidateRankingFormula states the composite used to order candidates.
	// It deliberately multiplies movement by volume: a busy market with no
	// movement scores low, and a quiet market with many tiny changes cannot
	// outrank a heavily traded one by print count alone.
	CandidateRankingFormula = "activity_score = distinct_price_changes × ln(1 + volume_24h_usd)"
)

// CandidateOptions controls the venue scan and the pure ranking. Zero values
// take the defaults above; an explicit Now makes a scan reproducible in tests.
type CandidateOptions struct {
	Category           string
	MinVolume24h       float64
	MinDistinctChanges int
	Window             time.Duration
	FidelityMinutes    int
	ScanLimit          int
	Limit              int
	Now                time.Time
}

// DefaultCandidateOptions returns the documented defaults.
func DefaultCandidateOptions() CandidateOptions {
	return CandidateOptions{
		MinVolume24h:       DefaultMinVolume24h,
		MinDistinctChanges: DefaultMinDistinctChanges,
		Window:             DefaultCandidateWindow,
		FidelityMinutes:    DefaultCandidateFidelityMinutes,
		ScanLimit:          DefaultCandidateScanLimit,
		Limit:              DefaultCandidateLimit,
	}
}

func (o CandidateOptions) normalized() CandidateOptions {
	if o.MinVolume24h <= 0 {
		o.MinVolume24h = DefaultMinVolume24h
	}
	if o.MinDistinctChanges <= 0 {
		o.MinDistinctChanges = DefaultMinDistinctChanges
	}
	if o.Window <= 0 {
		o.Window = DefaultCandidateWindow
	}
	if o.FidelityMinutes <= 0 {
		o.FidelityMinutes = DefaultCandidateFidelityMinutes
	}
	if o.FidelityMinutes > 60 {
		o.FidelityMinutes = 60
	}
	if o.ScanLimit <= 0 {
		o.ScanLimit = DefaultCandidateScanLimit
	}
	if o.ScanLimit > 200 {
		o.ScanLimit = 200
	}
	if o.Limit <= 0 {
		o.Limit = DefaultCandidateLimit
	}
	if o.Limit > 200 {
		o.Limit = 200
	}
	if o.Now.IsZero() {
		o.Now = time.Now().UTC()
	}
	return o
}

// CandidateMarket is the venue metadata part of a candidate pair. CreatedAt is
// carried for description only; it is never a filter.
type CandidateMarket struct {
	MarketID    string    `json:"market_id"`
	TokenID     string    `json:"signal_token_id"`
	Question    string    `json:"question"`
	EventID     string    `json:"event_id,omitempty"`
	URL         string    `json:"url,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	Volume24h   float64   `json:"volume_24h"`
	VolumeTotal float64   `json:"volume_total"`
}

// MovementStats is the legible evidence behind a candidate's rank.
type MovementStats struct {
	Bucket            string  `json:"bucket"`
	BucketReason      string  `json:"bucket_reason"`
	Buckets           int     `json:"buckets"`
	Points            int     `json:"points"`
	DistinctPrices    int     `json:"distinct_prices"`
	DistinctChanges   int     `json:"distinct_price_changes"`
	BucketReturnStdev float64 `json:"bucket_return_stdev"`
	LargestBucketMove float64 `json:"largest_bucket_move"`
	WindowFrom        int64   `json:"window_from"`
	WindowTo          int64   `json:"window_to"`
	WindowDays        float64 `json:"window_days"`
}

// Candidate is one market that passed the activity floor, with the statistics
// and the score that explain its position in the list.
type Candidate struct {
	CandidateMarket
	MovementStats
	ActivityScore float64 `json:"activity_score"`
	RankReason    string  `json:"rank_reason"`
}

// CandidateScan is the whole result: what was pulled, what was rejected and
// why, and the ranked candidates. MovementRejected is the key number: those
// markets had volume but no observable signal.
type CandidateScan struct {
	Candidates         []Candidate `json:"candidates"`
	Scanned            int         `json:"scanned"`
	VolumeRejected     int         `json:"volume_rejected"`
	MovementRejected   int         `json:"movement_rejected"`
	FetchRejected      int         `json:"history_unavailable"`
	MinVolume24h       float64     `json:"min_volume_24h"`
	MinDistinctChanges int         `json:"min_distinct_price_changes"`
	WindowDays         float64     `json:"window_days"`
	FidelityMinutes    int         `json:"fidelity_minutes"`
	Ranking            string      `json:"ranking"`
	Warnings           []string    `json:"warnings,omitempty"`
}

// MeasureMovement computes the statistics a candidate is judged on. The bucket
// comes from the signal's own median print gap, exactly as a measurement
// would; returns are probability-point changes from one bucket to the next and
// stdev is the sample standard deviation. Only adjacent buckets count, so a gap
// is not silently bridged.
func MeasureMovement(points []Point, span time.Duration) MovementStats {
	clean := validPoints(points)
	out := MovementStats{Points: len(clean)}
	if len(clean) == 0 {
		return out
	}
	out.DistinctPrices = distinctPriceCount(clean)
	out.WindowFrom, out.WindowTo = clean[0].T, clean[len(clean)-1].T
	observed := span
	if out.WindowTo > out.WindowFrom {
		out.WindowDays = math.Round(float64(out.WindowTo-out.WindowFrom)/float64((24*time.Hour).Milliseconds())*100) / 100
		// A young market has less history than the scan window. Choose the
		// bucket against the life actually observed, not the requested window,
		// so the candidate's movement stats and a measurement agree.
		if d := time.Duration(out.WindowTo-out.WindowFrom) * time.Millisecond; d < observed || observed <= 0 {
			observed = d
		}
	}
	out.Bucket, out.BucketReason = ChooseBucketReason(clean, observed)
	dur, _ := BucketDuration(out.Bucket)
	durMS := dur.Milliseconds()
	g := grid(clean, durMS)
	keys, vals := sortedValues(g)
	out.Buckets = len(keys)
	returns := make([]float64, 0, len(keys))
	for i := 1; i < len(keys); i++ {
		if keys[i]-keys[i-1] != durMS {
			continue
		}
		d := vals[i] - vals[i-1]
		if math.Abs(d) > 1e-12 {
			out.DistinctChanges++
		}
		if math.Abs(d) > out.LargestBucketMove {
			out.LargestBucketMove = math.Abs(d)
		}
		returns = append(returns, d)
	}
	if len(returns) > 1 {
		mean := 0.0
		for _, r := range returns {
			mean += r
		}
		mean /= float64(len(returns))
		variance := 0.0
		for _, r := range returns {
			variance += (r - mean) * (r - mean)
		}
		out.BucketReturnStdev = math.Sqrt(variance / float64(len(returns)-1))
	}
	return out
}

// ActivityScore is the stated composite: movement count times the log of
// volume. Log compresses the venue's long volume tail so a $10M market does not
// automatically beat a $100k one with ten times the repricing.
func ActivityScore(distinctChanges int, volume24h float64) float64 {
	if distinctChanges <= 0 {
		return 0
	}
	return float64(distinctChanges) * math.Log1p(math.Max(volume24h, 0))
}

// RankCandidates is the pure activity filter and ranking. It never looks at
// CreatedAt: a three-day-old market and a three-year-old one compete on the
// same volume and movement terms. It returns the kept list plus the rejection
// counts so a caller can explain why the list is short.
func RankCandidates(cands []Candidate, opts CandidateOptions) (kept []Candidate, volumeRejected, movementRejected int) {
	o := opts.normalized()
	out := make([]Candidate, 0, len(cands))
	for _, c := range cands {
		if c.Volume24h < o.MinVolume24h {
			volumeRejected++
			continue
		}
		if c.DistinctChanges < o.MinDistinctChanges {
			movementRejected++
			continue
		}
		c.ActivityScore = ActivityScore(c.DistinctChanges, c.Volume24h)
		c.RankReason = candidateReason(c)
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].ActivityScore != out[j].ActivityScore {
			return out[i].ActivityScore > out[j].ActivityScore
		}
		if out[i].DistinctChanges != out[j].DistinctChanges {
			return out[i].DistinctChanges > out[j].DistinctChanges
		}
		if out[i].Volume24h != out[j].Volume24h {
			return out[i].Volume24h > out[j].Volume24h
		}
		return out[i].MarketID < out[j].MarketID
	})
	if len(out) > o.Limit {
		out = out[:o.Limit]
	}
	return out, volumeRejected, movementRejected
}

func candidateReason(c Candidate) string {
	return fmt.Sprintf("%d distinct price changes × ln(1 + $%.0f 24h volume) = %.1f; %d distinct prices, bucket-return stdev %.4f, largest %s bucket move %.4f",
		c.DistinctChanges, c.Volume24h, c.ActivityScore, c.DistinctPrices,
		c.BucketReturnStdev, c.Bucket, c.LargestBucketMove)
}

// ScanCandidates pulls the venue's volume leaders, computes each market's
// recent movement, and ranks the survivors by activity. No market is excluded
// for being young or old.
func (f *Fetcher) ScanCandidates(ctx context.Context, opts CandidateOptions) (*CandidateScan, error) {
	if f == nil || f.PM == nil {
		return nil, fmt.Errorf("relations: venue clients are not configured")
	}
	o := opts.normalized()
	now := o.Now.UTC()
	from := now.Add(-o.Window)
	scan := &CandidateScan{
		MinVolume24h:       o.MinVolume24h,
		MinDistinctChanges: o.MinDistinctChanges,
		WindowDays:         math.Round(o.Window.Hours()/24*100) / 100,
		FidelityMinutes:    o.FidelityMinutes,
		Ranking:            CandidateRankingFormula,
	}

	// Two rankings catch different populations: recent leaders by 24h volume
	// and established leaders by lifetime volume. A market in either with
	// enough 24h activity is eligible.
	merge := make(map[string]polymarket.Market)
	for i, order := range []string{"volume24hr", "volume"} {
		ms, err := f.PM.Top(ctx, o.Category, order, o.ScanLimit)
		if err != nil {
			if i == 0 {
				return nil, fmt.Errorf("relations: top markets by %s: %w", order, err)
			}
			scan.Warnings = append(scan.Warnings, fmt.Sprintf("top markets by %s unavailable: %v", order, err))
			continue
		}
		for _, m := range ms {
			if m.ID == "" {
				continue
			}
			if prev, ok := merge[m.ID]; ok {
				prev.Volume24h = math.Max(prev.Volume24h, m.Volume24h)
				prev.Volume = math.Max(prev.Volume, m.Volume)
				merge[m.ID] = prev
				continue
			}
			merge[m.ID] = m
		}
	}

	markets := make([]CandidateMarket, 0, len(merge))
	for _, m := range merge {
		cm, ok := candidateMarketFrom(m)
		if !ok {
			continue
		}
		markets = append(markets, cm)
	}
	sort.SliceStable(markets, func(i, j int) bool {
		if markets[i].Volume24h != markets[j].Volume24h {
			return markets[i].Volume24h > markets[j].Volume24h
		}
		return markets[i].MarketID < markets[j].MarketID
	})
	scan.Scanned = len(markets)

	collected := make([]Candidate, 0, len(markets))
	for _, cm := range markets {
		if cm.Volume24h < o.MinVolume24h {
			scan.VolumeRejected++
			continue
		}
		pts, err := f.fetchSignal(ctx, cm.TokenID, from, now, o.FidelityMinutes)
		if err != nil {
			scan.FetchRejected++
			scan.Warnings = append(scan.Warnings, fmt.Sprintf("%s: %v", cm.MarketID, err))
			continue
		}
		if len(pts) == 0 {
			scan.FetchRejected++
			continue
		}
		collected = append(collected, Candidate{
			CandidateMarket: cm,
			MovementStats:   MeasureMovement(pts, now.Sub(from)),
		})
	}

	kept, volumeRejected, movementRejected := RankCandidates(collected, o)
	scan.Candidates = kept
	scan.VolumeRejected += volumeRejected
	scan.MovementRejected = movementRejected
	return scan, nil
}

// candidateMarketFrom maps a venue market to the pair fields. The YES outcome
// token is the first one Gamma lists; a market without one is skipped.
func candidateMarketFrom(m polymarket.Market) (CandidateMarket, bool) {
	token := ""
	for _, t := range m.TokenIDs {
		if t != "" {
			token = t
			break
		}
	}
	if token == "" || m.ID == "" {
		return CandidateMarket{}, false
	}
	created := time.Time{}
	if t, ok := polymarket.ParseTime(m.CreatedAt); ok {
		created = t.UTC()
	} else if t, ok := polymarket.ParseTime(m.StartDate); ok {
		created = t.UTC()
	}
	return CandidateMarket{
		MarketID: m.ID, TokenID: token, Question: m.Question, EventID: m.EventID,
		URL: m.URL, CreatedAt: created, Volume24h: m.Volume24h, VolumeTotal: m.Volume,
	}, true
}

// validPoints returns a sorted copy of the usable signal prints.
func validPoints(points []Point) []Point {
	out := make([]Point, 0, len(points))
	for _, p := range points {
		if p.T == 0 || math.IsNaN(p.P) || math.IsInf(p.P, 0) || p.P < 0 {
			continue
		}
		out = append(out, Point{T: ToMillis(p.T), P: p.P})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].T < out[j].T })
	return out
}

func distinctPriceCount(points []Point) int {
	seen := make(map[float64]struct{}, len(points))
	for _, p := range points {
		seen[math.Round(p.P*1e6)/1e6] = struct{}{}
	}
	return len(seen)
}

// signalMovementCounts is the measurement-side activity context: distinct raw
// prices and bucket-to-bucket changes on the chosen grid.
func signalMovementCounts(points []Point, durMS int64) (distinctPrices, distinctChanges int) {
	clean := validPoints(points)
	distinctPrices = distinctPriceCount(clean)
	g := grid(clean, durMS)
	keys, vals := sortedValues(g)
	for i := 1; i < len(keys); i++ {
		if keys[i]-keys[i-1] != durMS {
			continue
		}
		if math.Abs(vals[i]-vals[i-1]) > 1e-12 {
			distinctChanges++
		}
	}
	return distinctPrices, distinctChanges
}
