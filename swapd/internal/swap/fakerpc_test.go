package swap

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/carlcrainellc/seshswap/swapd/internal/eth"
)

// fakeRPC is a minimal JSON-RPC node for engine tests. It records every
// request body so tests can check what a node was shown.
type fakeRPC struct {
	mu           sync.Mutex
	bodies       []string
	sent         []string
	head         map[string]any // block returned for "latest"
	blocks       map[string]map[string]any
	failEstimate bool   // eth_estimateGas returns an error
	balance      string // eth_getBalance result (default 0x0)
	sendErr      string // eth_sendRawTransaction error message, when set
	failSend     bool   // eth_sendRawTransaction returns an error
	knownTx      bool   // eth_getTransactionByHash finds every hash (unmined)
}

func newFakeRPC(t *testing.T, number, timestamp uint64) (*fakeRPC, *eth.Client) {
	f := &fakeRPC{head: block(number, timestamp), blocks: map[string]map[string]any{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
			Params []any  `json:"params"`
		}
		_ = json.Unmarshal(b, &req)
		f.mu.Lock()
		f.bodies = append(f.bodies, string(b))
		var res any
		switch req.Method {
		case "eth_chainId":
			res = "0x66eee"
		case "eth_getBlockByNumber":
			tag, _ := req.Params[0].(string)
			if blk, ok := f.blocks[tag]; ok {
				res = blk
			} else {
				res = f.head
			}
		case "eth_getTransactionCount":
			res = "0x0"
		case "eth_maxPriorityFeePerGas":
			res = "0x1"
		case "eth_estimateGas":
			if f.failEstimate {
				f.mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32000, "message": "node unavailable"}})
				return
			}
			res = "0x30000"
		case "eth_getBalance":
			res = "0x0"
			if f.balance != "" {
				res = f.balance
			}
		case "eth_call":
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32000, "message": "execution reverted"}})
			return
		case "eth_sendRawTransaction":
			if f.sendErr != "" {
				f.mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32000, "message": f.sendErr}})
				return
			}
			if f.failSend {
				f.mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32000, "message": "max fee per gas less than block base fee"}})
				return
			}
			f.sent = append(f.sent, string(b))
			res = fmt.Sprintf("0x%064x", len(f.sent))
		case "eth_getTransactionByHash":
			res = nil
			if f.knownTx {
				res = map[string]any{"hash": req.Params[0]}
			}
		case "eth_getTransactionReceipt":
			res = nil
		default:
			res = "0x0"
		}
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": res})
	}))
	t.Cleanup(srv.Close)
	return f, eth.NewClient(srv.URL)
}

func block(number, timestamp uint64) map[string]any {
	return map[string]any{"number": fmt.Sprintf("0x%x", number), "timestamp": fmt.Sprintf("0x%x", timestamp),
		"baseFeePerGas": "0x5f5e100", "hash": fmt.Sprintf("0x%064x", number)}
}

// shown reports whether any request other than a raw transaction contains s.
func (f *fakeRPC) shown(s string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, b := range f.bodies {
		if strings.Contains(b, "eth_sendRawTransaction") {
			continue
		}
		if strings.Contains(strings.ToLower(b), strings.ToLower(s)) {
			return true
		}
	}
	return false
}

func (f *fakeRPC) sentCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}
