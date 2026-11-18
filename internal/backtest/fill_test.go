package backtest

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Yanuk-K/miradesk/internal/strategy"
)

func maker() MakerFillModel {
	return MakerFillModel{FeedLatency: DefaultFeedLatency, OrderLatency: DefaultOrderLatency}
}

// A print that only covers the queue ahead fills nothing; the excess fills us.
func TestMakerQueueConsumption(t *testing.T) {
	m := maker()
	o := Order{Side: SideBuy, Price: 0.50, Qty: 1000, QueueAhead: 1000}
	f := m.Match(o, []Print{{T: 2000, Price: 0.50, Size: 600}})
	if f.Qty != 0 {
		t.Fatalf("600 shares behind 1000 ahead filled %v, want 0", f.Qty)
	}
	if f.QueueAhead != 400 {
		t.Fatalf("queue remaining = %v, want 400", f.QueueAhead)
	}
	f = m.Match(o, []Print{{T: 2000, Price: 0.50, Size: 1500}})
	if f.Qty != 500 {
		t.Fatalf("1500 shares behind 1000 ahead filled %v, want 500", f.Qty)
	}
	if !f.Partial || math.Abs(f.Remaining-500) > 1e-9 {
		t.Fatalf("fill partial=%v remaining=%v, want partial with 500 left", f.Partial, f.Remaining)
	}
}

// No tape before feed+order latency can fill the order, however large it is.
func TestMakerOrderLatency(t *testing.T) {
	m := maker()
	o := Order{Side: SideBuy, Price: 0.50, Qty: 1000}
	live := m.LiveAt(o.CreatedAt)
	if live != 1750 {
		t.Fatalf("live at %dms, want 1750ms (250 feed + 1500 order)", live)
	}
	if f := m.Match(o, []Print{{T: live - 1, Price: 0.50, Size: 1e9}}); f.Qty != 0 {
		t.Fatalf("filled %v before the order was live", f.Qty)
	}
	if f := m.Match(o, []Print{{T: live, Price: 0.50, Size: 1e9}}); f.Qty != 1000 || f.Partial {
		t.Fatalf("at live time filled %v partial=%v, want the full 1000", f.Qty, f.Partial)
	}
}

func TestTakerFillsAtTouchImmediately(t *testing.T) {
	f := (TakerFillModel{}).Match(Order{Side: SideBuy, Price: 0.42, Qty: 100, QueueAhead: 999, CreatedAt: 7}, nil)
	if f.Qty != 100 || f.Price != 0.42 || f.Partial || f.Remaining != 0 {
		t.Fatalf("taker fill = %+v, want all 100 at 0.42 with no remainder", f)
	}
}

// A partial fill leaves the remainder resting; a later print can complete it.
func TestMakerPartialRemainderStaysResting(t *testing.T) {
	m := maker()
	o := Order{Side: SideBuy, Price: 0.50, Qty: 1000, QueueAhead: 100}
	f := m.Match(o, []Print{{T: 2000, Price: 0.50, Size: 650}})
	if f.Qty != 550 || !f.Partial || f.Remaining != 450 {
		t.Fatalf("first print = %+v, want 550 filled, partial, 450 left", f)
	}
	o.Filled, o.QueueAhead = f.Qty, f.QueueAhead
	f = m.Match(o, []Print{{T: 3000, Price: 0.50, Size: 200}})
	if f.Qty != 200 || !f.Partial || f.Remaining != 250 {
		t.Fatalf("second print = %+v, want 200 filled, partial, 250 left", f)
	}
	o.Filled, o.QueueAhead = 750, f.QueueAhead
	f = m.Match(o, []Print{{T: 4000, Price: 0.50, Size: 300}})
	if f.Qty != 250 || f.Partial || f.Remaining != 0 {
		t.Fatalf("completing print = %+v, want 250 filled and no remainder", f)
	}
}

// A taker buy lifting the offer cannot consume our resting bid.
func TestMakerUsesAggressorSide(t *testing.T) {
	m := maker()
	o := Order{Side: SideBuy, Price: 0.50, Qty: 100}
	if f := m.Match(o, []Print{{T: 2000, Price: 0.50, Size: 1000, Side: SideBuy}}); f.Qty != 0 {
		t.Fatalf("an aggressive buy filled our bid: %v", f.Qty)
	}
	if f := m.Match(o, []Print{{T: 2000, Price: 0.50, Size: 1000, Side: SideSell}}); f.Qty != 100 {
		t.Fatalf("an aggressive sell did not fill our bid: %v", f.Qty)
	}
}

// The engine integration: a partial maker fill creates the position and is
// reported as partial with the remainder still working.
func TestMakerBacktestPartialAndModelLabel(t *testing.T) {
	s := compile(t, strategy.Spec{Name: "maker", PrincipalUSD: 100, Legs: []strategy.LegSpec{{
		Venue: "polymarket", Market: "q", Outcome: "YES",
	}}})
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	se := series("yes", "POLYMARKET", start, time.Hour, 0.40, 0.40, 0.40)
	se.Prints = []Print{{T: (start.Unix() + 2) * 1000, Price: 0.40, Size: 150, Side: SideSell}}
	d := Data{Series: map[string]*Series{"yes": se}}
	p := noCost(start, start.Add(3*time.Hour))
	p.AsOf = start.Add(3 * time.Hour)
	p.FillModel = maker()
	p.MakerQueueAhead = 100
	r, err := Run(s, d, p)
	if err != nil {
		t.Fatal(err)
	}
	// $100 at 0.40 wants 250 shares. The 150 print consumes 100 ahead and
	// fills 50; 200 remain resting.
	if len(r.Trades) != 1 {
		t.Fatalf("trades = %+v, want one partial maker fill", r.Trades)
	}
	tr := r.Trades[0]
	if tr.Qty != 50 || !tr.Partial || tr.RemainingQty != 200 || tr.Fee != 0 {
		t.Fatalf("maker fill = %+v, want qty 50, partial, 200 remaining, no fee", tr)
	}
	if !strings.Contains(r.Fills, "maker (queue-aware, feed 250ms, order 1500ms)") {
		t.Fatalf("result fills = %q, want the maker assumptions", r.Fills)
	}
	if r.Metrics.Fills != r.Fills || r.Metrics.AsOf != r.AsOf || r.AsOf == "" {
		t.Fatalf("result/metrics do not carry fills/as_of: %q %q %q", r.Fills, r.Metrics.Fills, r.AsOf)
	}
	if math.Abs(r.Metrics.FinalEquity-100) > 0.01 {
		t.Fatalf("final equity = %v, want 100 (50 shares at 0.40 + $80 cash)", r.Metrics.FinalEquity)
	}
}

// The remainder is still resting and can complete on a later print.
func TestMakerBacktestRemainderCompletes(t *testing.T) {
	s := compile(t, strategy.Spec{Name: "maker", PrincipalUSD: 100, Legs: []strategy.LegSpec{{
		Venue: "polymarket", Market: "q", Outcome: "YES",
	}}})
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	se := series("yes", "POLYMARKET", start, time.Hour, 0.40, 0.40, 0.40)
	t0 := start.Unix()
	se.Prints = []Print{
		{T: (t0 + 2) * 1000, Price: 0.40, Size: 150, Side: SideSell},
		{T: (t0 + 3602) * 1000, Price: 0.40, Size: 300, Side: SideSell},
	}
	d := Data{Series: map[string]*Series{"yes": se}}
	p := noCost(start, start.Add(3*time.Hour))
	p.AsOf = start.Add(3 * time.Hour)
	p.FillModel = maker()
	p.MakerQueueAhead = 100
	r, err := Run(s, d, p)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Trades) != 2 || r.Trades[0].Qty != 50 || r.Trades[1].Qty != 200 || r.Trades[1].Partial {
		t.Fatalf("trades = %+v, want 50 partial then 200 completing", r.Trades)
	}
	if math.Abs(r.Metrics.FinalEquity-100) > 0.01 {
		t.Fatalf("final equity = %v, want 100", r.Metrics.FinalEquity)
	}
}

// The default path must still be the old touch fill, with no maker label.
func TestDefaultTakerBacktestUnchanged(t *testing.T) {
	s := compile(t, strategy.Spec{Name: "taker", PrincipalUSD: 100, Legs: []strategy.LegSpec{{
		Venue: "polymarket", Market: "q", Outcome: "YES",
	}}})
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := Data{Series: map[string]*Series{"yes": series("yes", "POLYMARKET", start, time.Hour, 0.40, 0.40, 0.40)}}
	r, err := Run(s, d, noCost(start, start.Add(3*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Trades) != 1 || r.Trades[0].Qty != 250 || r.Trades[0].Partial {
		t.Fatalf("taker trades = %+v, want the immediate 250-share fill", r.Trades)
	}
	if !strings.Contains(r.Fills, "taker") {
		t.Fatalf("fills = %q, want taker", r.Fills)
	}
	if math.Abs(r.Metrics.FinalEquity-100) > 0.01 {
		t.Fatalf("final equity = %v, want 100", r.Metrics.FinalEquity)
	}
}

// A HOLD under a partially filled maker entry moves the position into a
// child; the unfilled remainder must keep filling that held slice, not get
// cancelled with the closed parent.
func TestMakerRemainderSurvivesHold(t *testing.T) {
	alloc := 100.0
	s := &strategy.Strategy{Version: strategy.Version, PrincipalUSD: 100, RootNodeID: "buyA",
		Nodes: []strategy.Node{
			{NodeID: "buyA", Type: "ACTION", Action: &strategy.Action{ActionType: strategy.ActBuy, AllocationPct: &alloc,
				Target: strategy.Target{Venue: strategy.VenuePolymarket, Market: &strategy.MarketRef{MarketID: "1", OutcomeToken: "YES", TokenID: "yes"}}}},
			{NodeID: "cond", Type: "CONDITION", Level: 1, Condition: &strategy.Condition{Watch: strategy.Watch{Venue: strategy.VenuePolymarket, MarketID: "1", OutcomeToken: "YES", TokenID: "yes"},
				Signal: strategy.SigProbability, Trigger: "CROSS_ABOVE", Threshold: 0.01}},
			{NodeID: "hold", Type: "ACTION", Level: 1, Action: &strategy.Action{ActionType: strategy.ActHold, AllocationPct: &alloc}},
		},
		Edges:          []strategy.Edge{{EdgeID: "e0", FromNodeID: "buyA", ToNodeID: "cond"}},
		DecisionGroups: []strategy.DecisionGroup{{GroupID: "g", ConditionNodeID: "cond", ActionNodeIDs: []string{"hold"}, Level: 1, Mode: "SINGLE"}},
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	se := series("yes", "POLYMARKET", start, time.Hour, 0.40, 0.40, 0.40)
	t0 := start.Unix()
	se.Prints = []Print{
		{T: (t0 + 2) * 1000, Price: 0.40, Size: 150, Side: SideSell},
		{T: (t0 + 3602) * 1000, Price: 0.40, Size: 300, Side: SideSell},
	}
	d := Data{Series: map[string]*Series{"yes": se}}
	p := noCost(start, start.Add(3*time.Hour))
	p.AsOf = start.Add(3 * time.Hour)
	p.FillModel = maker()
	p.MakerQueueAhead = 100
	r, err := Run(s, d, p)
	if err != nil {
		t.Fatal(err)
	}
	var qty float64
	for _, tr := range r.Trades {
		if strings.HasPrefix(tr.Side, "BUY") {
			qty += tr.Qty
		}
	}
	if qty != 250 {
		t.Fatalf("filled %v shares across the HOLD, want 250 (trades %+v)", qty, r.Trades)
	}
	if math.Abs(r.Metrics.FinalEquity-100) > 0.01 {
		t.Fatalf("final equity = %v, want 100", r.Metrics.FinalEquity)
	}
}
