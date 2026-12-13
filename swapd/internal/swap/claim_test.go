package swap

import (
	"context"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/carlcrainellc/seshswap/swapd/internal/eth"
	"github.com/carlcrainellc/seshswap/swapd/internal/keys"
	"github.com/carlcrainellc/seshswap/swapd/internal/store"
)

func testStore(t *testing.T) *store.Store {
	st, err := store.Open(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// makerClaimRecord is a maker record ready to reveal its key share.
func makerClaimRecord(t *testing.T) (*Record, keys.Scalar) {
	my, err := keys.RandomScalar()
	if err != nil {
		t.Fatal(err)
	}
	ck, _ := eth.NewKey()
	owner, _ := eth.NewKey()
	payout, _ := eth.NewKey()
	sw := &eth.Swap{Owner: owner.Address(), Claimer: ck.Address(), ClaimKey: my.Public().Int(), RefundKey: big.NewInt(7),
		T1: 1_700_003_600, T2: 1_700_090_000, Grace: 21600, Value: big.NewInt(1e16), Premium: big.NewInt(0)}
	return &Record{ID: "00112233445566778899aabbccddeeff", Role: Maker, Phase: MIntent, Swap: sw, SwapID: sw.ID(),
		ClaimerKey: ck.Hex(), MySpend: my.Hex(), PayoutTo: payout.Address()}, my
}

// The maker's claim reveals its key share, so it must never go to a
// relayer, even when relayers are configured: it is sent with the gas key.
func TestMakerClaimIsNeverRelayed(t *testing.T) {
	var hits atomic.Int32
	rel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"txHash":"0x` + fmt.Sprintf("%064x", 1) + `"}`))
	}))
	defer rel.Close()
	f, c := newFakeRPC(t, 100, 1_700_010_000)
	gas, _ := eth.NewKey()
	e := &Engine{Role: Maker, Store: testStore(t), K: &eth.Contract{C: c, Addr: eth.Address{1}, ChainID: big.NewInt(421614)},
		EthKey: gas, Relayers: []string{rel.URL, rel.URL}, Policy: DefaultPolicy()}
	r, my := makerClaimRecord(t)
	if err := e.claim(context.Background(), r, 1_700_010_000, 1_700_040_000); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 0 {
		t.Fatalf("claim was posted to a relayer %d time(s)", hits.Load())
	}
	if f.sentCount() != 1 || r.Pending == nil || r.Pending.Kind != "claim" || r.Phase != MClaiming {
		t.Fatalf("want one self-sent claim, got sent=%d pending=%+v phase=%s", f.sentCount(), r.Pending, r.Phase)
	}
	if f.shown(fmt.Sprintf("%064x", my.Int())) {
		t.Fatal("the secret was shown to the node outside the signed transaction")
	}
}

func TestMakerClaimNeedsGasKey(t *testing.T) {
	var hits atomic.Int32
	rel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer rel.Close()
	_, c := newFakeRPC(t, 100, 1_700_010_000)
	e := &Engine{Role: Maker, Store: testStore(t), K: &eth.Contract{C: c, Addr: eth.Address{1}, ChainID: big.NewInt(421614)},
		Relayers: []string{rel.URL}, Policy: DefaultPolicy()}
	r, _ := makerClaimRecord(t)
	if err := e.claim(context.Background(), r, 1_700_010_000, 1_700_040_000); err == nil {
		t.Fatal("claim without a gas key must fail")
	}
	if hits.Load() != 0 || r.Pending != nil {
		t.Fatal("nothing may be sent without a gas key")
	}
}
