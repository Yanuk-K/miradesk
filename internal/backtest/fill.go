package backtest

import (
	"fmt"
	"math"
	"time"
)

// Print is one executed trade from the venue's tape. T is unix milliseconds
// (the rest of a Series is in seconds because bars are second-granularity,
// but latency and queue consumption need sub-second time). Size is in the
// instrument's own units (shares for Polymarket, coin for a perp).
type Print struct {
	T     int64   `json:"t"`
	Price float64 `json:"price"`
	Size  float64 `json:"size"`
	// Side is the aggressor's side when the venue exposes it. Empty means
	// unknown, in which case the print is eligible for either side (the
	// conservative choice for a queue model that cannot infer direction).
	Side Side `json:"side,omitempty"`
}

// Side is the side of our own resting order.
type Side string

const (
	SideBuy  Side = "BUY"
	SideSell Side = "SELL"
)

// Default latencies for the maker model. The desk's live decision-to-order
// path measured 1.8s end-to-end, so 250ms feed + 1500ms order is deliberately
// pessimistic rather than a zero-latency assumption.
const (
	DefaultFeedLatency  = 250 * time.Millisecond
	DefaultOrderLatency = 1500 * time.Millisecond
)

const (
	FillModeTaker = "taker"
	FillModeMaker = "maker"
)

// Order is one limit order to be matched against a tick tape. Qty is the
// original order size; Filled is what already executed; QueueAhead is the
// size still resting in front of us (it is reduced by prints that trade at or
// through our price). CreatedAt is when the decision was made, unix ms.
type Order struct {
	Side       Side    `json:"side"`
	Price      float64 `json:"price"`
	Qty        float64 `json:"qty"`
	Filled     float64 `json:"filled"`
	QueueAhead float64 `json:"queue_ahead"`
	CreatedAt  int64   `json:"created_at"`
}

// Fill is the incremental result of matching one batch of prints. Partial
// means the order still has an unfilled remainder after this match.
type Fill struct {
	Qty        float64 `json:"qty"`
	Price      float64 `json:"price"`
	At         int64   `json:"at"` // unix ms of the last print that filled us
	Partial    bool    `json:"partial"`
	Remaining  float64 `json:"remaining"`
	QueueAhead float64 `json:"queue_ahead"`
}

// FillModel is how a backtest turns a decision into an executed fill.
// TakerFillModel reproduces the historical touch fill; MakerFillModel rests
// the order behind the queue and only fills when prints consume what is ahead.
type FillModel interface {
	Mode() string
	Summary() string
	Match(Order, []Print) Fill
}

// TakerFillModel is the existing behaviour: the whole order fills at the
// touch immediately, with no queue and no latency.
type TakerFillModel struct{}

func (TakerFillModel) Mode() string { return FillModeTaker }

func (TakerFillModel) Summary() string {
	return "taker (at the touch, no queue or latency)"
}

func (TakerFillModel) Match(o Order, _ []Print) Fill {
	qty := math.Max(o.Qty-o.Filled, 0)
	return Fill{Qty: qty, Price: o.Price, At: o.CreatedAt, Remaining: 0, QueueAhead: 0}
}

// MakerFillModel is queue- and latency-aware. A decision at CreatedAt is
// observed after FeedLatency and the order reaches the book after
// OrderLatency, so it only becomes live at CreatedAt+feed+order. Prints before
// that cannot fill it, and prints only fill us with the volume that exceeds
// the queue still ahead at our price. A zero latency means the documented
// default (250ms / 1500ms), never an accidental zero-latency assumption.
type MakerFillModel struct {
	FeedLatency  time.Duration
	OrderLatency time.Duration
}

func (m MakerFillModel) Mode() string { return FillModeMaker }

func (m MakerFillModel) latencies() (time.Duration, time.Duration) {
	feed, order := m.FeedLatency, m.OrderLatency
	if feed <= 0 {
		feed = DefaultFeedLatency
	}
	if order <= 0 {
		order = DefaultOrderLatency
	}
	return feed, order
}

func (m MakerFillModel) Summary() string {
	feed, order := m.latencies()
	return fmt.Sprintf("maker (queue-aware, feed %s, order %s)", durText(feed), durText(order))
}

// LiveAt is when the order can trade: decision + feed latency + order latency.
func (m MakerFillModel) LiveAt(createdAt int64) int64 {
	feed, order := m.latencies()
	return createdAt + feed.Milliseconds() + order.Milliseconds()
}

func (m MakerFillModel) Match(o Order, tape []Print) Fill {
	liveAt := m.LiveAt(o.CreatedAt)
	queue := math.Max(o.QueueAhead, 0)
	remaining := math.Max(o.Qty-o.Filled, 0)
	filled, at := 0.0, int64(0)
	const eps = 1e-9
	for _, pr := range tape {
		if pr.T < liveAt || pr.Size <= 0 || pr.Price <= 0 {
			continue
		}
		through := (o.Side == SideBuy && pr.Price <= o.Price+eps) ||
			(o.Side == SideSell && pr.Price >= o.Price-eps)
		if !through {
			continue
		}
		if pr.Side != "" && ((o.Side == SideBuy && pr.Side != SideSell) || (o.Side == SideSell && pr.Side != SideBuy)) {
			// An aggressive buy lifts asks; it cannot consume our resting bid.
			continue
		}
		volume := pr.Size
		if queue > 0 {
			if volume <= queue {
				queue -= volume
				continue
			}
			volume -= queue
			queue = 0
		}
		take := math.Min(volume, remaining-filled)
		if take <= 0 {
			continue
		}
		filled += take
		at = pr.T
		if remaining-filled <= eps {
			break
		}
	}
	remain := math.Max(remaining-filled, 0)
	return Fill{
		Qty: filled, Price: o.Price, At: at,
		Partial: filled > 0 && remain > eps, Remaining: remain, QueueAhead: queue,
	}
}

func durText(d time.Duration) string {
	return fmt.Sprintf("%dms", d.Milliseconds())
}
