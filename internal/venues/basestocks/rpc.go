package basestocks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Yanuk-K/miradesk/internal/httpx"
)

// DefaultBaseRPC is the public Base JSON-RPC endpoint used when no RPC is
// configured. It supports eth_call and JSON-RPC batching; a dedicated endpoint
// can be passed via BASE_RPC_URL.
const DefaultBaseRPC = "https://mainnet.base.org"

// RPCClient is a tiny JSON-RPC 2.0 client for eth_call on Base. It goes
// through the shared httpx client so retries and the lab user-agent apply.
type RPCClient struct {
	h   *httpx.Client
	url string
}

func NewRPC(h *httpx.Client, url string) *RPCClient {
	url = strings.TrimSpace(url)
	if url == "" {
		url = DefaultBaseRPC
	}
	if h == nil {
		h = httpx.New()
	}
	return &RPCClient{h: h, url: url}
}

func (c *RPCClient) URL() string { return c.url }

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    string `json:"data,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

func (c *RPCClient) doJSON(ctx context.Context, method string, payload any, out any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	raw, err := c.h.Do(ctx, httpx.Req{Method: "POST", URL: c.url, Body: body})
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("base rpc %s: decode: %w (body: %.160s)", method, err, raw)
	}
	return nil
}

// BlockNumber returns the latest block height. Every eth_call made for one
// quote pins this block so metadata and the quote describe the same state.
func (c *RPCClient) BlockNumber(ctx context.Context) (uint64, error) {
	var resp rpcResponse
	if err := c.doJSON(ctx, "eth_blockNumber",
		map[string]any{"jsonrpc": "2.0", "id": 1, "method": "eth_blockNumber", "params": []any{}}, &resp); err != nil {
		return 0, err
	}
	if resp.Error != nil {
		return 0, fmt.Errorf("base rpc eth_blockNumber: %s", resp.Error.Message)
	}
	var s string
	if err := json.Unmarshal(resp.Result, &s); err != nil {
		return 0, err
	}
	return parseHexUint64(s)
}

func parseHexUint64(s string) (uint64, error) {
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(s, "0x"), "0X"))
	if s == "" {
		return 0, errors.New("empty hex number")
	}
	return strconv.ParseUint(s, 16, 64)
}

// Call runs one eth_call against to/data at block ("latest" when empty).
func (c *RPCClient) Call(ctx context.Context, to, data, block string) (string, error) {
	out, err := c.BatchCall(ctx, []EthCall{{To: to, Data: data}}, block)
	if err != nil {
		return "", err
	}
	if out[0] == "" {
		return "", errors.New("base rpc eth_call: empty result")
	}
	return out[0], nil
}

// EthCall is one eth_call request inside a JSON-RPC batch.
type EthCall struct {
	To   string
	Data string
}

type batchReq struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int    `json:"id"`
	Method  string `json:"method"`
	Params  []any  `json:"params"`
}

// BatchCall sends several eth_call requests in one JSON-RPC batch and returns
// their results in request order. A call that reverted has an empty result in
// its slot (its RPC error is not fatal to the other calls); a transport or
// top-level error fails the whole batch.
func (c *RPCClient) BatchCall(ctx context.Context, calls []EthCall, block string) ([]string, error) {
	if len(calls) == 0 {
		return nil, nil
	}
	if strings.TrimSpace(block) == "" {
		block = "latest"
	}
	req := make([]batchReq, len(calls))
	for i, call := range calls {
		req[i] = batchReq{JSONRPC: "2.0", ID: i + 1, Method: "eth_call",
			Params: []any{map[string]any{"to": call.To, "data": call.Data}, block}}
	}
	raw, err := c.h.Do(ctx, httpx.Req{Method: "POST", URL: c.url, Body: req})
	if err != nil {
		return nil, err
	}
	var resps []rpcResponse
	if err := json.Unmarshal(raw, &resps); err != nil {
		// Some RPCs answer a batch with a single error object.
		var one rpcResponse
		if jerr := json.Unmarshal(raw, &one); jerr == nil && one.Error != nil {
			return nil, fmt.Errorf("base rpc batch: %s", one.Error.Message)
		}
		return nil, fmt.Errorf("base rpc batch decode: %w (body: %.200s)", err, raw)
	}
	out := make([]string, len(calls))
	for _, resp := range resps {
		var id int
		if json.Unmarshal(resp.ID, &id) != nil || id < 1 || id > len(calls) {
			continue
		}
		if resp.Error != nil {
			continue // reverted call: leave its slot empty
		}
		var s string
		if json.Unmarshal(resp.Result, &s) == nil {
			out[id-1] = s
		}
	}
	return out, nil
}

// WaitTimeout bounds a single quote call when the caller has no deadline.
const QuoteTimeout = 45 * time.Second
