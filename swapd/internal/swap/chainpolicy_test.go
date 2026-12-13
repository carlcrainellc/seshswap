package swap

import (
	"context"
	"math/big"
	"strings"
	"testing"

	"github.com/carlcrainellc/seshswap/swapd/internal/eth"
)

func TestPolicyForChain(t *testing.T) {
	for _, id := range []int64{42161, 42170, 421614} {
		p := PolicyForChain(big.NewInt(id))
		if p.Margin != ArbitrumMargin || !p.SafeHead || p.XmrLockBudget < ArbitrumXmrLockBudget {
			t.Fatalf("chain %d: %+v", id, p)
		}
	}
	if p := PolicyForChain(big.NewInt(11155111)); p.Margin != DefaultPolicy().Margin || p.SafeHead {
		t.Fatalf("Sepolia should keep the default policy: %+v", p)
	}
	// A configured margin larger than the Arbitrum minimum is kept.
	p := Policy{Margin: 7200}.ForChain(big.NewInt(421614))
	if p.Margin != 7200 {
		t.Fatalf("margin lowered to %d", p.Margin)
	}
	// A configured margin below it is raised.
	if p := (Policy{Margin: 600}).ForChain(big.NewInt(421614)); p.Margin != ArbitrumMargin {
		t.Fatalf("margin %d", p.Margin)
	}
}

// On Arbitrum, finality follows the safe head, not two sequencer blocks.
func TestFinalTimeFollowsSafeHead(t *testing.T) {
	f, c := newFakeRPC(t, 1000, 1_700_010_000)
	f.blocks["safe"] = block(900, 1_700_009_000)
	e := &Engine{K: &eth.Contract{C: c, ChainID: big.NewInt(421614)}, Policy: PolicyForChain(big.NewInt(421614))}
	r := &Record{ID: "00112233445566778899aabbccddeeff"}
	head := &eth.Head{Number: 1000, Timestamp: 1_700_010_000}
	ft, err := e.finalTime(context.Background(), r, head)
	if err != nil || ft != 1_700_009_000 {
		t.Fatalf("final time %d, %v; want the safe head's", ft, err)
	}
	for n, want := range map[uint64]bool{900: true, 901: false, 998: false} {
		got, err := e.blockFinal(context.Background(), r, head, n)
		if err != nil || got != want {
			t.Fatalf("block %d final=%v (%v), want %v", n, got, err, want)
		}
	}
	// Without SafeHead the depth rule alone applies.
	e.Policy = DefaultPolicy()
	if got, _ := e.blockFinal(context.Background(), r, head, 998); !got {
		t.Fatal("2 confirmations should be final without SafeHead")
	}
}

// A reveal with less than the Arbitrum margin left is never signed.
func TestRevealRefusedInsideArbitrumSkewWindow(t *testing.T) {
	f, c := newFakeRPC(t, 1000, 1_700_010_000)
	gas, _ := eth.NewKey()
	e := &Engine{Store: testStore(t), K: &eth.Contract{C: c, Addr: eth.Address{1}, ChainID: big.NewInt(421614)}, EthKey: gas,
		Policy: PolicyForChain(big.NewInt(421614))}
	r := &Record{ID: "00112233445566778899aabbccddeeff", Phase: TLocked}
	now := uint64(1_700_010_000)
	err := e.sendReveal(context.Background(), r, "refund", gas, []byte{1, 2, 3}, TRefunding, now+ArbitrumMargin-60, now)
	if err == nil || !strings.Contains(err.Error(), "safety margin") || r.Pending != nil || f.sentCount() != 0 {
		t.Fatalf("reveal inside the skew window: err=%v pending=%v sent=%d", err, r.Pending, f.sentCount())
	}
	if err := e.sendReveal(context.Background(), r, "refund", gas, []byte{1, 2, 3}, TRefunding, now+ArbitrumMargin+60, now); err != nil {
		t.Fatal(err)
	}
	if r.Pending == nil || r.Pending.SafeUntil != now+60 {
		t.Fatalf("pending %+v", r.Pending)
	}
}
