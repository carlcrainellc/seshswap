package eth

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeNodeInterface answers eth_call to the NodeInterface with a fixed L1 gas figure and
// records the calldata it was sent.
func fakeNodeInterface(t *testing.T, l1 uint64, fail bool, seen *[]byte) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string
			Params []json.RawMessage
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if fail {
			rpcErrWrite(w, 200, -32000, "execution reverted")
			return
		}
		var m map[string]string
		_ = json.Unmarshal(req.Params[0], &m)
		if !strings.EqualFold(m["to"], "0x00000000000000000000000000000000000000c8") {
			t.Errorf("call went to %s, not the NodeInterface", m["to"])
		}
		*seen, _ = hex.DecodeString(strings.TrimPrefix(m["data"], "0x"))
		rpcOK(w, fmt.Sprintf("0x%064x%064x%064x", l1, 20000000, 1000000000))
	}))
}

func TestRevealGasLimitCoversL1Charge(t *testing.T) {
	var seen []byte
	srv := fakeNodeInterface(t, 350_000, false, &seen)
	defer srv.Close()
	c := NewClient(srv.URL)
	to := Address{1}
	g := c.RevealGasLimit(context.Background(), to, 485, 250_000, 400_000)
	// 2 Dec 2026: 350k of L1 gas inside a 400k limit left nothing for the contract.
	if want := uint64(250_000 + 700_000 + 20_000); g != want {
		t.Fatalf("limit %d, want %d", g, want)
	}
	// selector + to + false + offset 0x60 + length + padded data
	if len(seen) != 4+32*3+32+512 || binaryLen(seen) != 485 {
		t.Fatalf("calldata shape wrong: %d bytes, length word %d", len(seen), binaryLen(seen))
	}
}

func binaryLen(b []byte) int { return int(b[4+32*3+31]) | int(b[4+32*3+30])<<8 }

func TestRevealGasLimitKeepsFloorWhenQuiet(t *testing.T) {
	var seen []byte
	srv := fakeNodeInterface(t, 40_000, false, &seen)
	defer srv.Close()
	if g := NewClient(srv.URL).RevealGasLimit(context.Background(), Address{1}, 485, 250_000, 400_000); g != 400_000 {
		t.Fatalf("limit %d, want the 400000 floor", g)
	}
}

func TestRevealGasLimitFallsBackOffArbitrum(t *testing.T) {
	var seen []byte
	srv := fakeNodeInterface(t, 0, true, &seen)
	defer srv.Close()
	c := NewClient(srv.URL)
	c.Retries = 1
	if g := c.RevealGasLimit(context.Background(), Address{1}, 485, 250_000, 300_000); g != 300_000 {
		t.Fatalf("limit %d, want the floor when there is no NodeInterface", g)
	}
}

func TestRevealGasLimitCapped(t *testing.T) {
	var seen []byte
	srv := fakeNodeInterface(t, 9_000_000, false, &seen)
	defer srv.Close()
	if g := NewClient(srv.URL).RevealGasLimit(context.Background(), Address{1}, 485, 250_000, 400_000); g != MaxRevealGas {
		t.Fatalf("limit %d, want cap %d", g, MaxRevealGas)
	}
}

// The real calldata never goes to the node: only random bytes of its length.
func TestL1GasComponentSendsDummyData(t *testing.T) {
	var a, b []byte
	srv := fakeNodeInterface(t, 1, false, &a)
	defer srv.Close()
	c := NewClient(srv.URL)
	_, _ = c.L1GasComponent(context.Background(), Address{1}, 64)
	first := append([]byte{}, a...)
	_, _ = c.L1GasComponent(context.Background(), Address{1}, 64)
	b = a
	if string(first) == string(b) {
		t.Fatal("two calls sent identical data; expected fresh random bytes")
	}
}
