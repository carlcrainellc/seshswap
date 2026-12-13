package swap

import (
	"context"
	"errors"
	"math/big"
	"testing"

	"github.com/carlcrainellc/seshswap/swapd/internal/eth"
	"github.com/carlcrainellc/seshswap/swapd/internal/keys"
)

func refundRecord(t *testing.T) *Record {
	my, _ := keys.RandomScalar()
	owner, _ := eth.NewKey()
	sw := &eth.Swap{Owner: owner.Address(), ClaimKey: big.NewInt(5), RefundKey: my.Public().Int(),
		T1: 1_700_003_600, T2: 1_700_007_200, Grace: 21600, Value: big.NewInt(1e16), Premium: big.NewInt(0)}
	return &Record{ID: "00112233445566778899aabbccddeeff", Role: Taker, Phase: TLocked, Swap: sw, SwapID: sw.ID(), MySpend: my.Hex()}
}

// The refund is not signed while BeforeRefund (the registry slash) says wait.
func TestRefundWaitsForBeforeRefund(t *testing.T) {
	f, c := newFakeRPC(t, 1000, 1_700_010_000)
	gas, _ := eth.NewKey()
	wait := errors.New("slash not sent yet")
	hookErr := wait
	calls := 0
	e := &Engine{Role: Taker, Store: testStore(t), K: &eth.Contract{C: c, Addr: eth.Address{1}, ChainID: big.NewInt(1)}, EthKey: gas,
		Policy: DefaultPolicy(), BeforeRefund: func(context.Context, *Record, uint64) error { calls++; return hookErr }}
	r := refundRecord(t)
	now := uint64(1_700_010_000)
	if err := e.refund(context.Background(), r, now, 0); !errors.Is(err, wait) {
		t.Fatalf("got %v", err)
	}
	if r.Pending != nil || f.sentCount() != 0 || calls != 1 {
		t.Fatal("refund signed before the hook allowed it")
	}
	hookErr = nil
	if err := e.refund(context.Background(), r, now, 0); err != nil || r.Pending == nil || r.Pending.Kind != "refund" {
		t.Fatalf("refund after the hook allowed it: %v %+v", err, r.Pending)
	}
}

// A cancel refund near its deadline goes out even if the hook still says
// wait: the swap's funds come before the penalty.
func TestRefundNearCancelDeadlineSkipsHook(t *testing.T) {
	_, c := newFakeRPC(t, 1000, 1_700_010_000)
	gas, _ := eth.NewKey()
	e := &Engine{Role: Taker, Store: testStore(t), K: &eth.Contract{C: c, Addr: eth.Address{1}, ChainID: big.NewInt(1)}, EthKey: gas,
		Policy: DefaultPolicy(), BeforeRefund: func(context.Context, *Record, uint64) error { return errors.New("rpc down") }}
	now := uint64(1_700_010_000)
	r := refundRecord(t)
	if err := e.refund(context.Background(), r, now, now+3*e.Policy.Margin); err == nil {
		t.Fatal("with time left the refund should wait")
	}
	if err := e.refund(context.Background(), r, now, now+2*e.Policy.Margin-1); err != nil || r.Pending == nil {
		t.Fatalf("near the deadline the refund should go out: %v", err)
	}
}
