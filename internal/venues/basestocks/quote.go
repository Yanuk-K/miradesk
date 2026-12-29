package basestocks

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
)

// Aerodrome Slipstream (concentrated-liquidity) quoting constants.
//
// The stock/USDC pools Miramarket lists are Aero Slipstream CL pools created
// by the CLFactory 0x9CB220581b91b0C83223012FE69688b92aD07a76 (docs:
// https://app.aero.xyz/docs/security). Their Metaquoter exposes
// quoteExactInputSingleV3(pool, tokenIn, amountIn, sqrtPriceLimitX96), which
// runs the pool's real swap math for a specific pool without sending a
// transaction. A classic Aerodrome stable/volatile pool has no slot0() /
// liquidity() and is refused rather than approximated with a guessed fee.
const (
	MetaquoterAddress  = "0x1dDfeC5058180C207F55BB77D95AcDd0d8227868"
	AeroCLFactory      = "0x9CB220581b91b0C83223012FE69688b92aD07a76"
	PoolTypeSlipstream = "aerodrome_slipstream_cl"

	quoteExactInputSingleV3Selector = "0x0a674142"
	selSlot0                        = "0x3850c7bd"
	selLiquidity                    = "0x1a686502"
	selFee                          = "0xddca3f43"
	selToken0                       = "0x0dfe1681"
	selToken1                       = "0xd21220a7"
	selTickSpacing                  = "0xd0c93a7c"
	selFactory                      = "0xc45a0155"
	selDecimals                     = "0x313ce567"
)

// QuoteOptions configures one size-aware round-trip quote.
type QuoteOptions struct {
	NotionalUSD   float64 // USDC notional bought and then sold (default 500)
	DepthCapBps   float64 // max round-trip cost defining depth (default 100)
	DepthMaxUSD   float64 // upper bound of the depth search (default 1,000,000)
	DepthSteps    int     // binary search iterations (default 8)
	Block         string  // optional pinned block ("latest" when empty)
	SkipDepth     bool
	QuoterAddress string // optional override (tests)
}

func (o QuoteOptions) withDefaults() QuoteOptions {
	if o.NotionalUSD <= 0 {
		o.NotionalUSD = 500
	}
	if o.DepthCapBps <= 0 {
		o.DepthCapBps = 100
	}
	if o.DepthMaxUSD <= 0 {
		o.DepthMaxUSD = 1_000_000
	}
	if o.DepthMaxUSD < o.NotionalUSD {
		o.DepthMaxUSD = o.NotionalUSD
	}
	if o.DepthSteps <= 0 {
		o.DepthSteps = 8
	}
	if strings.TrimSpace(o.QuoterAddress) == "" {
		o.QuoterAddress = MetaquoterAddress
	}
	return o
}

// TokenRoundTrip is the measured token-side round trip for one notional:
// buy the token with USDC in the pool, then sell the exact tokens received
// back into USDC. Every number comes from on-chain reads and the Metaquoter
// at one block; unavailable pieces are left zero with an error instead of
// being estimated.
type TokenRoundTrip struct {
	Symbol           string   `json:"symbol"`
	TokenAddress     string   `json:"token_address"`
	Pool             string   `json:"pool"`
	PoolType         string   `json:"pool_type"`
	Factory          string   `json:"factory,omitempty"`
	PoolFeeBps       float64  `json:"pool_fee_bps"`
	TickSpacing      int      `json:"tick_spacing"`
	Liquidity        string   `json:"pool_liquidity,omitempty"`
	MidPriceUSD      float64  `json:"mid_price_usd"`
	NotionalUSD      float64  `json:"notional_usd"`
	EntryUSD         float64  `json:"entry_usd"`        // USDC spent on the buy leg
	TokensOut        float64  `json:"tokens_out"`       // stock tokens received on the buy leg
	ExitUSD          float64  `json:"exit_usd"`         // USDC received selling those exact tokens
	EntryPriceUSD    float64  `json:"entry_price_usd"`  // price paid per token
	ExitPriceUSD     float64  `json:"exit_price_usd"`   // price received per token
	EntryImpactBps   float64  `json:"entry_impact_bps"` // buy cost vs mid, net of the pool fee
	ExitImpactBps    float64  `json:"exit_impact_bps"`  // sell cost vs mid, net of the pool fee
	PriceImpactBps   float64  `json:"price_impact_bps"` // entry+exit impact, net of both fees
	RoundTripBps     float64  `json:"round_trip_bps"`
	RoundTripCostUSD float64  `json:"round_trip_cost_usd"`
	DepthCapBps      float64  `json:"depth_cap_bps"`
	DepthUSD         *float64 `json:"depth_usd"`
	DepthCapped      bool     `json:"depth_capped,omitempty"`
	Block            uint64   `json:"block,omitempty"`
	Source           string   `json:"source"`
	QuotedAt         int64    `json:"quoted_at"`
}

// ErrUnsupportedPoolType is returned for a non-Slipstream Aerodrome pool.
var ErrUnsupportedPoolType = errors.New("unsupported pool type: not an Aerodrome Slipstream CL pool (classic stable/volatile pools are not quoted)")

// Quoter reads Slipstream pool state and the Aero Metaquoter over Base RPC.
type Quoter struct {
	RPC *RPCClient
}

func NewQuoter(h *httpx.Client, rpcURL string) *Quoter {
	return &Quoter{RPC: NewRPC(h, rpcURL)}
}

type poolMeta struct {
	token0, token1 string
	dec0, dec1     int
	feeBps         float64
	tickSpacing    int
	liquidity      string
	factory        string
	sqrtPriceX96   *big.Int
	midPriceUSD    float64
	block          uint64
}

func (q *Quoter) blockNumber(ctx context.Context) (uint64, string) {
	n, err := q.RPC.BlockNumber(ctx)
	if err != nil || n == 0 {
		return 0, "latest"
	}
	return n, fmt.Sprintf("0x%x", n)
}

func (q *Quoter) readMeta(ctx context.Context, token Token, block string) (*poolMeta, error) {
	if strings.TrimSpace(token.Pool) == "" {
		return nil, fmt.Errorf("%s has no Aerodrome pool", token.Symbol)
	}
	if strings.TrimSpace(token.Address) == "" {
		return nil, fmt.Errorf("%s has no token address", token.Symbol)
	}
	calls := []EthCall{
		{token.Pool, selToken0}, {token.Pool, selToken1}, {token.Pool, selFee},
		{token.Pool, selTickSpacing}, {token.Pool, selLiquidity}, {token.Pool, selSlot0},
		{token.Pool, selFactory}, {token.Address, selDecimals}, {USDC, selDecimals},
	}
	res, err := q.RPC.BatchCall(ctx, calls, block)
	if err != nil {
		return nil, err
	}
	// If even token0/token1 are empty the RPC batch failed (rate limit or a
	// stale pinned block), not a classic pool.
	if res[0] == "" || res[1] == "" {
		return nil, errors.New("base rpc returned no pool metadata (batch failed or was rate-limited)")
	}
	// slot0() is the Slipstream marker; classic pools answer getReserves() only.
	if res[5] == "" {
		return nil, ErrUnsupportedPoolType
	}
	m := &poolMeta{}
	if m.token0, err = decodeAddress(res[0]); err != nil {
		return nil, fmt.Errorf("token0: %w", err)
	}
	if m.token1, err = decodeAddress(res[1]); err != nil {
		return nil, fmt.Errorf("token1: %w", err)
	}
	if res[2] != "" {
		fee, err := decodeUint(res[2])
		if err != nil {
			return nil, fmt.Errorf("fee: %w", err)
		}
		// Slipstream's fee() is in pips (1e-6 of notional); 100 pips = 1 bp.
		m.feeBps = float64(fee) / 100
	} else {
		return nil, errors.New("pool fee() unavailable")
	}
	if res[3] != "" {
		ts, err := decodeInt24(res[3])
		if err != nil {
			return nil, fmt.Errorf("tickSpacing: %w", err)
		}
		m.tickSpacing = int(ts)
	}
	if res[4] != "" {
		liq, err := decodeBig(res[4])
		if err != nil {
			return nil, fmt.Errorf("liquidity: %w", err)
		}
		m.liquidity = liq.String()
	}
	if res[6] != "" {
		if f, err := decodeAddress(res[6]); err == nil {
			m.factory = f
		}
	}
	if res[7] == "" || res[8] == "" {
		return nil, errors.New("token decimals() unavailable")
	}
	tokDec, err := decodeUint(res[7])
	if err != nil {
		return nil, fmt.Errorf("decimals(token): %w", err)
	}
	usdcDec, err := decodeUint(res[8])
	if err != nil {
		return nil, fmt.Errorf("decimals(USDC): %w", err)
	}
	switch {
	case strings.EqualFold(m.token0, token.Address):
		m.dec0, m.dec1 = int(tokDec), int(usdcDec)
	case strings.EqualFold(m.token1, token.Address):
		m.dec0, m.dec1 = int(usdcDec), int(tokDec)
	default:
		return nil, fmt.Errorf("pool tokens %s/%s do not include %s", m.token0, m.token1, token.Address)
	}
	// slot0 returns (sqrtPriceX96, tick, ...). Decode the first two words.
	b, err := hexBytes(res[5])
	if err != nil || len(b) < 64 {
		return nil, fmt.Errorf("slot0: malformed result")
	}
	m.sqrtPriceX96 = new(big.Int).SetBytes(b[:32])
	m.midPriceUSD, err = midpointUSD(m, token.Address)
	if err != nil {
		return nil, err
	}
	return m, nil
}

func midpointUSD(m *poolMeta, stockAddr string) (float64, error) {
	stock0 := strings.EqualFold(m.token0, stockAddr)
	stock1 := strings.EqualFold(m.token1, stockAddr)
	if !stock0 && !stock1 {
		return 0, fmt.Errorf("pool tokens %s/%s do not include %s", m.token0, m.token1, stockAddr)
	}
	usdc0 := strings.EqualFold(m.token0, USDC)
	usdc1 := strings.EqualFold(m.token1, USDC)
	if !usdc0 && !usdc1 {
		return 0, fmt.Errorf("pool tokens %s/%s are not paired with USDC", m.token0, m.token1)
	}
	sqrtP, err := sqrtPriceFloat(m.sqrtPriceX96)
	if err != nil {
		return 0, err
	}
	raw := sqrtP * sqrtP // raw token1 per raw token0
	if raw <= 0 || math.IsNaN(raw) || math.IsInf(raw, 0) {
		return 0, fmt.Errorf("invalid pool sqrt price")
	}
	// human token1 per human token0 = raw * 10^(dec0-dec1)
	human := raw * math.Pow10(m.dec0-m.dec1)
	if human <= 0 || math.IsNaN(human) || math.IsInf(human, 0) {
		return 0, fmt.Errorf("invalid pool price")
	}
	if usdc0 { // token0 USDC, token1 stock: human = stock per USDC
		return 1 / human, nil
	}
	// token0 stock, token1 USDC: human = USDC per stock
	return human, nil
}

func sqrtPriceFloat(sqrtX96 *big.Int) (float64, error) {
	if sqrtX96 == nil || sqrtX96.Sign() <= 0 {
		return 0, errors.New("empty sqrtPriceX96")
	}
	f := new(big.Float).SetPrec(256).SetInt(sqrtX96)
	q := new(big.Float).SetPrec(256).Quo(f, new(big.Float).SetPrec(256).SetInt(new(big.Int).Lsh(big.NewInt(1), 96)))
	v, _ := q.Float64()
	if v <= 0 || math.IsInf(v, 0) || math.IsNaN(v) {
		return 0, errors.New("invalid sqrtPriceX96")
	}
	return v, nil
}

func (q *Quoter) exactInput(ctx context.Context, pool, coin string, amountIn *big.Int, quoter, block string) (*big.Int, error) {
	if amountIn == nil || amountIn.Sign() <= 0 {
		return nil, errors.New("quote amountIn must be > 0")
	}
	var data string
	if strings.EqualFold(quoter, MetaquoterAddress) {
		data = quoteExactInputSingleV3Selector + encodeAddress(pool) + encodeAddress(coin) +
			encodeBig(amountIn) + encodeBig(big.NewInt(0))
	} else {
		return nil, fmt.Errorf("unsupported quoter %s", quoter)
	}
	res, err := q.RPC.Call(ctx, quoter, data, block)
	if err != nil {
		return nil, err
	}
	b, err := hexBytes(res)
	if err != nil || len(b) < 32 {
		return nil, errors.New("quote returned malformed data")
	}
	return new(big.Int).SetBytes(b[:32]), nil
}

func usdcRaw(usd float64) (*big.Int, error) {
	if usd <= 0 || math.IsNaN(usd) || math.IsInf(usd, 0) {
		return nil, fmt.Errorf("notional must be > 0")
	}
	rat := new(big.Rat).SetFloat64(usd)
	rat.Mul(rat, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(6), nil)))
	return ratToRoundInt(rat)
}

func ratToRoundInt(r *big.Rat) (*big.Int, error) {
	if r == nil {
		return nil, errors.New("empty rational")
	}
	num := new(big.Int).Set(r.Num())
	den := new(big.Int).Set(r.Denom())
	// round half up: (2*num + den) / (2*den)
	num.Mul(num, big.NewInt(2))
	num.Add(num, den)
	den.Mul(den, big.NewInt(2))
	return num.Quo(num, den), nil
}

func rawToFloat(v *big.Int, decimals int) float64 {
	if v == nil {
		return 0
	}
	f := new(big.Float).SetPrec(256).SetInt(v)
	div := new(big.Float).SetPrec(256).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil))
	out, _ := new(big.Float).SetPrec(256).Quo(f, div).Float64()
	return out
}

func (q *Quoter) roundTripAt(ctx context.Context, m *poolMeta, stock Token, notional float64, quoter, block, usdcAddr string) (tokensOutRaw, usdcOutRaw *big.Int, err error) {
	inRaw, err := usdcRaw(notional)
	if err != nil {
		return nil, nil, err
	}
	tokensOutRaw, err = q.exactInput(ctx, stock.Pool, usdcAddr, inRaw, quoter, block)
	if err != nil {
		return nil, nil, fmt.Errorf("buy quote: %w", err)
	}
	if tokensOutRaw == nil || tokensOutRaw.Sign() <= 0 {
		return nil, nil, errors.New("buy quote returned zero tokens")
	}
	usdcOutRaw, err = q.exactInput(ctx, stock.Pool, stock.Address, tokensOutRaw, quoter, block)
	if err != nil {
		return nil, nil, fmt.Errorf("sell quote: %w", err)
	}
	if usdcOutRaw == nil || usdcOutRaw.Sign() <= 0 {
		return nil, nil, errors.New("sell quote returned zero USDC")
	}
	return tokensOutRaw, usdcOutRaw, nil
}

func (q *Quoter) roundTripBps(ctx context.Context, m *poolMeta, stock Token, notional float64, quoter, block, usdcAddr string) (float64, error) {
	_, outRaw, err := q.roundTripAt(ctx, m, stock, notional, quoter, block, usdcAddr)
	if err != nil {
		return 0, err
	}
	outUSD := rawToFloat(outRaw, 6)
	return (notional - outUSD) / notional * 1e4, nil
}

// Quote performs the measured round trip and (unless skipped) the depth
// search for one tokenized stock at opts.NotionalUSD.
func (q *Quoter) Quote(ctx context.Context, token Token, opts QuoteOptions) (*TokenRoundTrip, error) {
	if q == nil || q.RPC == nil {
		return nil, errors.New("base stock quoter is not configured")
	}
	if q.RPC.url == "" {
		return nil, errors.New("base stock quoter has no RPC URL")
	}
	opts = opts.withDefaults()
	if ctx == nil {
		ctx = context.Background()
	}
	var cancel context.CancelFunc
	if _, ok := ctx.Deadline(); !ok {
		ctx, cancel = context.WithTimeout(ctx, QuoteTimeout)
		defer cancel()
	}
	blockNum, blockTag := q.blockNumber(ctx)
	if b := strings.TrimSpace(opts.Block); b != "" && b != "latest" {
		blockTag = b
		blockNum = 0
	}
	m, err := q.readMeta(ctx, token, blockTag)
	if err != nil && !errors.Is(err, ErrUnsupportedPoolType) && blockTag != "latest" {
		// A pinned latest block can race a load-balanced RPC backend; retry
		// once at latest instead of reporting a false "unsupported pool".
		blockTag, blockNum = "latest", 0
		m, err = q.readMeta(ctx, token, blockTag)
	}
	if err != nil {
		return nil, err
	}
	// Determine which pool token is USDC and the two decimals in the right order.
	usdcAddr := USDC
	stockDec := m.dec1
	if strings.EqualFold(m.token0, token.Address) {
		stockDec = m.dec0
	}
	notional := opts.NotionalUSD
	tokensOutRaw, usdcOutRaw, err := q.roundTripAt(ctx, m, token, notional, opts.QuoterAddress, blockTag, usdcAddr)
	if err != nil {
		return nil, err
	}
	tokensOut := rawToFloat(tokensOutRaw, stockDec)
	exitUSD := rawToFloat(usdcOutRaw, 6)
	if tokensOut <= 0 || exitUSD <= 0 || m.midPriceUSD <= 0 {
		return nil, errors.New("quote produced no usable prices")
	}
	entryPrice := notional / tokensOut
	exitPrice := exitUSD / tokensOut
	entryCostBps := (entryPrice/m.midPriceUSD - 1) * 1e4
	exitCostBps := (1 - exitPrice/m.midPriceUSD) * 1e4
	rtBps := (notional - exitUSD) / notional * 1e4
	impactBps := rtBps - 2*m.feeBps
	out := &TokenRoundTrip{
		Symbol: token.Symbol, TokenAddress: token.Address, Pool: token.Pool, PoolType: PoolTypeSlipstream,
		Factory: m.factory, PoolFeeBps: round4(m.feeBps), TickSpacing: m.tickSpacing, Liquidity: m.liquidity,
		MidPriceUSD: round6(m.midPriceUSD), NotionalUSD: notional, EntryUSD: round6(notional),
		TokensOut: round8(tokensOut), ExitUSD: round6(exitUSD), EntryPriceUSD: round6(entryPrice),
		ExitPriceUSD: round6(exitPrice), EntryImpactBps: round4(entryCostBps - m.feeBps),
		ExitImpactBps: round4(exitCostBps - m.feeBps), PriceImpactBps: round4(impactBps),
		RoundTripBps: round4(rtBps), RoundTripCostUSD: round6(notional - exitUSD),
		DepthCapBps: opts.DepthCapBps, Block: blockNum,
		Source:   "base_rpc:eth_call " + shortHost(q.RPC.url) + " Metaquoter.quoteExactInputSingleV3",
		QuotedAt: time.Now().Unix(),
	}
	if !opts.SkipDepth {
		out.DepthUSD, out.DepthCapped = q.measureDepth(ctx, m, token, opts, opts.QuoterAddress, blockTag, usdcAddr)
	}
	return out, nil
}

// measureDepth binary-searches the largest USDC notional whose round trip
// stays at or below opts.DepthCapBps, bounded by opts.DepthMaxUSD. It returns
// nil when no probe produced a quote (so missing depth is never a made-up 0).
func (q *Quoter) measureDepth(ctx context.Context, m *poolMeta, token Token, opts QuoteOptions, quoter, block, usdcAddr string) (*float64, bool) {
	anyOK := false
	maxCost, err := q.roundTripBps(ctx, m, token, opts.DepthMaxUSD, quoter, block, usdcAddr)
	if err == nil {
		anyOK = true
		if maxCost <= opts.DepthCapBps {
			v := round2(opts.DepthMaxUSD)
			return &v, true
		}
	}
	lo, hi := 0.0, opts.DepthMaxUSD
	for i := 0; i < opts.DepthSteps; i++ {
		mid := (lo + hi) / 2
		if mid <= 0 {
			break
		}
		cost, err := q.roundTripBps(ctx, m, token, mid, quoter, block, usdcAddr)
		if err != nil {
			hi = mid
			continue
		}
		anyOK = true
		if cost <= opts.DepthCapBps {
			lo = mid
		} else {
			hi = mid
		}
	}
	if !anyOK {
		return nil, false
	}
	v := round2(lo)
	return &v, false
}

func shortHost(raw string) string {
	s := raw
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	return s
}

// ---- ABI/RPC helpers ----

func hexBytes(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "0x"), "0X")
	if s == "" {
		return nil, errors.New("empty hex")
	}
	if len(s)%2 == 1 {
		s = "0" + s
	}
	return hex.DecodeString(s)
}

func decodeBig(s string) (*big.Int, error) {
	b, err := hexBytes(s)
	if err != nil {
		return nil, err
	}
	if len(b) == 0 {
		return nil, errors.New("empty word")
	}
	return new(big.Int).SetBytes(b), nil
}

func decodeUint(s string) (uint64, error) {
	v, err := decodeBig(s)
	if err != nil {
		return 0, err
	}
	if !v.IsUint64() {
		return 0, fmt.Errorf("uint256 overflow")
	}
	return v.Uint64(), nil
}

func decodeInt24(s string) (int64, error) {
	v, err := decodeBig(s)
	if err != nil {
		return 0, err
	}
	// Two's complement over 256 bits.
	if v.Bit(255) == 1 {
		v.Sub(v, new(big.Int).Lsh(big.NewInt(1), 256))
	}
	if !v.IsInt64() {
		return 0, errors.New("int24 overflow")
	}
	return v.Int64(), nil
}

func decodeAddress(s string) (string, error) {
	b, err := hexBytes(s)
	if err != nil {
		return "", err
	}
	if len(b) < 20 {
		return "", errors.New("short address word")
	}
	return "0x" + hex.EncodeToString(b[len(b)-20:]), nil
}

func encodeAddress(a string) string {
	a = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(a), "0x"))
	return strings.Repeat("0", 64-len(a)) + a
}

func encodeBig(v *big.Int) string {
	if v == nil {
		return strings.Repeat("0", 64)
	}
	s := v.Text(16)
	if len(s) >= 64 {
		return s[len(s)-64:]
	}
	return strings.Repeat("0", 64-len(s)) + s
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
func round4(v float64) float64 { return math.Round(v*1e4) / 1e4 }
func round6(v float64) float64 { return math.Round(v*1e6) / 1e6 }
func round8(v float64) float64 { return math.Round(v*1e8) / 1e8 }
