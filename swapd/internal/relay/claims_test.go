package relay

import (
	"bytes"
	"context"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/carlcrainellc/seshswap/swapd/internal/eth"
)

// A claim sent to a relayer is refused before any RPC call, so its secret
// never reaches a node (not even through a simulation).
func TestRelayRefusesClaimsWithoutRPC(t *testing.T) {
	var calls atomic.Int32
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer node.Close()
	key, _ := eth.NewKey()
	s := &Server{K: &eth.Contract{C: eth.NewClient(node.URL), Addr: eth.Address{1}, ChainID: big.NewInt(421614)}, Key: key}
	claimer, _ := eth.NewKey()
	sw := &eth.Swap{Owner: key.Address(), Claimer: claimer.Address(), ClaimKey: big.NewInt(5), RefundKey: big.NewInt(7),
		T1: 1_700_003_600, T2: 1_700_007_200, Grace: 3600, Value: big.NewInt(1e16), Premium: big.NewInt(0)}
	c := eth.SignClaim(claimer, s.K.ChainID, s.K.Addr, sw, big.NewInt(12345), key.Address(), eth.Address{}, big.NewInt(0))
	if _, err := s.Submit(context.Background(), c); !errors.Is(err, ErrClaimsNotRelayed) {
		t.Fatalf("got %v", err)
	}
	body := []byte(`{"swap":{"value":1,"claimKey":2,"refundKey":3},"secret":12345,"fee":0}`)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("POST", "/v1/relay", bytes.NewReader(body)))
	if w.Code != 422 {
		t.Fatalf("POST /v1/relay: %d", w.Code)
	}
	if calls.Load() != 0 {
		t.Fatalf("%d RPC call(s) made for a claim", calls.Load())
	}
}
