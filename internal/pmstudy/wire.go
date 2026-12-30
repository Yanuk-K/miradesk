package pmstudy

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// Prices are kept as integer micro-dollars (1e-6 USD) so map keys are exact.
const priceScale = 1_000_000.0

func priceMicro(p float64) int64 { return int64(math.Round(p * priceScale)) }
func microPrice(m int64) float64 { return float64(m) / priceScale }

type Level struct {
	Price float64 `json:"price"`
	Size  float64 `json:"size"`
}

type PriceChange struct {
	AssetID string
	Price   float64
	Size    float64
	Side    string
	BestBid float64
	BestAsk float64
	Epoch   string
	Seq     int64
	HasSeq  bool
}

// Message is one decoded Polymarket market-channel event.
type Message struct {
	Type          string
	Market        string
	AssetID       string
	ExchangeTS    int64 // milliseconds from the venue
	Epoch         string
	Seq           int64
	HasSeq        bool
	Bids          []Level
	Asks          []Level
	Changes       []PriceChange
	Price         float64
	Size          float64
	Side          string
	TxHash        string
	TickOld       float64
	TickNew       float64
	BestBid       float64
	BestAsk       float64
	Spread        float64
	WinnerAssetID string
	WinnerOutcome string
}

type rawLevel struct {
	Price json.RawMessage `json:"price"`
	Size  json.RawMessage `json:"size"`
}

type rawChange struct {
	AssetID string          `json:"asset_id"`
	Price   json.RawMessage `json:"price"`
	Size    json.RawMessage `json:"size"`
	Side    string          `json:"side"`
	BestBid json.RawMessage `json:"best_bid"`
	BestAsk json.RawMessage `json:"best_ask"`
	Epoch   string          `json:"epoch"`
	Seq     *int64          `json:"seq"`
}

type rawMessage struct {
	EventType       string          `json:"event_type"`
	Market          string          `json:"market"`
	AssetID         string          `json:"asset_id"`
	Timestamp       json.RawMessage `json:"timestamp"`
	Epoch           string          `json:"epoch"`
	Seq             *int64          `json:"seq"`
	Bids            []rawLevel      `json:"bids"`
	Asks            []rawLevel      `json:"asks"`
	Buys            []rawLevel      `json:"buys"`
	Sells           []rawLevel      `json:"sells"`
	PriceChanges    []rawChange     `json:"price_changes"`
	Changes         []rawChange     `json:"changes"`
	Price           json.RawMessage `json:"price"`
	Size            json.RawMessage `json:"size"`
	Side            string          `json:"side"`
	FeeRateBps      string          `json:"fee_rate_bps"`
	TransactionHash string          `json:"transaction_hash"`
	OldTickSize     json.RawMessage `json:"old_tick_size"`
	NewTickSize     json.RawMessage `json:"new_tick_size"`
	BestBid         json.RawMessage `json:"best_bid"`
	BestAsk         json.RawMessage `json:"best_ask"`
	Spread          json.RawMessage `json:"spread"`
	WinningAssetID  string          `json:"winning_asset_id"`
	WinningOutcome  string          `json:"winning_outcome"`
}

func parseMilliTS(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	s := strings.Trim(string(raw), `"`)
	if s == "" || s == "null" {
		return 0
	}
	n, _ := strconv.ParseInt(s, 10, 64)
	if n > 0 && n < 1e12 { // seconds -> ms
		n *= 1000
	}
	return n
}

func parseLevels(in []rawLevel) []Level {
	out := make([]Level, 0, len(in))
	for _, l := range in {
		out = append(out, Level{Price: flexFloat(l.Price), Size: flexFloat(l.Size)})
	}
	return out
}

func parseChanges(in []rawChange, asset string) []PriceChange {
	out := make([]PriceChange, 0, len(in))
	for _, c := range in {
		pc := PriceChange{AssetID: c.AssetID, Price: flexFloat(c.Price), Size: flexFloat(c.Size), Side: strings.ToUpper(c.Side),
			BestBid: flexFloat(c.BestBid), BestAsk: flexFloat(c.BestAsk), Epoch: c.Epoch}
		if pc.AssetID == "" {
			pc.AssetID = asset
		}
		if c.Seq != nil {
			pc.Seq, pc.HasSeq = *c.Seq, true
		}
		out = append(out, pc)
	}
	return out
}

// ParseFrame decodes one WebSocket text frame. Frames may be a single JSON
// object, an array of objects, PONG, or empty. Non-JSON heartbeats are ignored.
func ParseFrame(raw []byte) ([]Message, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "PONG" || s == "PING" {
		return nil, nil
	}
	var objs []json.RawMessage
	if s[0] == '[' {
		if err := json.Unmarshal([]byte(s), &objs); err != nil {
			return nil, err
		}
	} else {
		objs = []json.RawMessage{json.RawMessage(s)}
	}
	out := make([]Message, 0, len(objs))
	for _, o := range objs {
		var rm rawMessage
		if err := json.Unmarshal(o, &rm); err != nil {
			return out, fmt.Errorf("decode frame: %w", err)
		}
		msg := Message{
			Type: rm.EventType, Market: rm.Market, AssetID: rm.AssetID,
			ExchangeTS: parseMilliTS(rm.Timestamp), Epoch: rm.Epoch,
			Price: flexFloat(rm.Price), Size: flexFloat(rm.Size), Side: strings.ToUpper(rm.Side),
			TxHash: rm.TransactionHash, TickOld: flexFloat(rm.OldTickSize), TickNew: flexFloat(rm.NewTickSize),
			BestBid: flexFloat(rm.BestBid), BestAsk: flexFloat(rm.BestAsk), Spread: flexFloat(rm.Spread),
			WinnerAssetID: rm.WinningAssetID, WinnerOutcome: rm.WinningOutcome,
		}
		if rm.Seq != nil {
			msg.Seq, msg.HasSeq = *rm.Seq, true
		}
		if len(rm.PriceChanges) > 0 {
			msg.Changes = parseChanges(rm.PriceChanges, rm.AssetID)
		} else if len(rm.Changes) > 0 {
			msg.Changes = parseChanges(rm.Changes, rm.AssetID)
		}
		if rm.EventType == "book" {
			bids, asks := rm.Bids, rm.Asks
			if len(bids) == 0 && len(asks) == 0 {
				bids, asks = rm.Buys, rm.Sells
			}
			msg.Bids, msg.Asks = parseLevels(bids), parseLevels(asks)
		}
		if rm.EventType == "last_trade_price" && msg.AssetID == "" {
			msg.AssetID = rm.AssetID
		}
		out = append(out, msg)
	}
	return out, nil
}

// Book is one outcome token's local order book reconstructed from the market
// channel. It is a plain level map; BBO and depth queries sort on demand.
type Book struct {
	Bids  map[int64]float64 // price micro -> size (shares)
	Asks  map[int64]float64
	Epoch string
	Seq   int64
}

func NewBook() *Book {
	return &Book{Bids: map[int64]float64{}, Asks: map[int64]float64{}}
}

// ApplySnapshot replaces the book with a full "book" event.
func (b *Book) ApplySnapshot(bids, asks []Level) {
	b.Bids = make(map[int64]float64, len(bids))
	b.Asks = make(map[int64]float64, len(asks))
	for _, l := range bids {
		if l.Price > 0 && l.Size > 0 {
			b.Bids[priceMicro(l.Price)] = l.Size
		}
	}
	for _, l := range asks {
		if l.Price > 0 && l.Size > 0 {
			b.Asks[priceMicro(l.Price)] = l.Size
		}
	}
}

// ApplyChange applies one price_change entry: Side BUY mutates bids, SELL
// mutates asks; size 0 removes the level. Sequence numbers are checked
// separately by the replay caller (epoch changes reset sequence).
func (b *Book) ApplyChange(pc PriceChange) {
	if pc.Price <= 0 {
		return
	}
	key := priceMicro(pc.Price)
	side := b.Bids
	if strings.EqualFold(pc.Side, "SELL") {
		side = b.Asks
	}
	if pc.Size <= 0 {
		delete(side, key)
	} else {
		side[key] = pc.Size
	}
	if pc.Epoch != "" {
		b.Epoch = pc.Epoch
	}
	if pc.HasSeq {
		b.Seq = pc.Seq
	}
}

// BestBid returns the highest bid price and its size.
func (b *Book) BestBid() (float64, float64, bool) {
	var best int64
	var sz float64
	ok := false
	for p, s := range b.Bids {
		if s <= 0 {
			continue
		}
		if !ok || p > best {
			best, sz, ok = p, s, true
		}
	}
	return microPrice(best), sz, ok
}

// BestAsk returns the lowest ask price and its size.
func (b *Book) BestAsk() (float64, float64, bool) {
	var best int64
	var sz float64
	ok := false
	for p, s := range b.Asks {
		if s <= 0 {
			continue
		}
		if !ok || p < best {
			best, sz, ok = p, s, true
		}
	}
	return microPrice(best), sz, ok
}

// SortedLevels returns bids descending or asks ascending.
func (b *Book) SortedLevels(bidSide bool) []Level {
	src := b.Asks
	if bidSide {
		src = b.Bids
	}
	out := make([]Level, 0, len(src))
	for p, s := range src {
		if s > 0 {
			out = append(out, Level{Price: microPrice(p), Size: s})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if bidSide {
			return out[i].Price > out[j].Price
		}
		return out[i].Price < out[j].Price
	})
	return out
}

// DepthWithin sums shares and notional on one side within maxDist dollars of
// the best price (inclusive). maxDist 0 means only the touch level.
func (b *Book) DepthWithin(bidSide bool, maxDist float64) (shares, notional float64) {
	levels := b.SortedLevels(bidSide)
	if len(levels) == 0 {
		return 0, 0
	}
	best := levels[0].Price
	for _, l := range levels {
		if maxDist > 0 && math.Abs(l.Price-best) > maxDist+1e-9 {
			break
		}
		if maxDist == 0 && l.Price != best {
			break
		}
		shares += l.Size
		notional += l.Price * l.Size
	}
	return shares, notional
}

// SizeAt returns resting size at an exact price (0 if absent).
func (b *Book) SizeAt(bidSide bool, price float64) float64 {
	if bidSide {
		return b.Bids[priceMicro(price)]
	}
	return b.Asks[priceMicro(price)]
}
