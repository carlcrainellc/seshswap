package swap

import (
	"context"
	"math/big"
	"strings"
	"testing"

	"github.com/carlcrainellc/seshswap/swapd/internal/eth"
)

func TestReverseLockBy(t *testing.T) {
	r := &Record{Direction: DirXmr2Eth, D1: 5000, XmrLockBy: 1500, Swap: &eth.Swap{T1: 100_000, T2: 103_600}}
	if got := ReverseLockBy(r); got != 100_000-5000+1500 {
		t.Fatalf("lock-by %d", got)
	}
	r.XmrLockBy = 0
	if got := ReverseLockBy(r); got != 100_000-5000+DefaultXmrLockWindow {
		t.Fatalf("default lock-by %d", got)
	}
	if ReverseLockBy(&Record{D1: 10}) != 0 {
		t.Fatal("no swap yet: want 0")
	}
	// A maker that locked with a shorter d1 than agreed moves t1 earlier, so
	// the taker's estimate is never later than the maker's own deadline.
	short := &Record{D1: 5000, XmrLockBy: 1500, Swap: &eth.Swap{T1: 100_000 - 600}}
	if ReverseLockBy(short) >= ReverseLockBy(&Record{D1: 5000, XmrLockBy: 1500, Swap: &eth.Swap{T1: 100_000}}) {
		t.Fatal("estimate not conservative")
	}
}

func TestReverseLockByIsADeadline(t *testing.T) {
	r := &Record{Direction: DirXmr2Eth, Role: Taker, D1: 5000, XmrLockBy: 1500, Swap: &eth.Swap{T1: 100_000, T2: 103_600}}
	if got := nextDeadline(r, 90_000); got != 96_500 {
		t.Fatalf("next deadline %d, want the XMR lock deadline 96500", got)
	}
	r.Direction = DirEth2Xmr
	if got := nextDeadline(r, 90_000); got != 100_000 {
		t.Fatalf("eth2xmr next deadline %d, want t1", got)
	}
}

func TestTxKeyReverseTakerUsesClaimerKey(t *testing.T) {
	own, _ := eth.NewKey()
	ck, _ := eth.NewKey()
	e := &Engine{EthKey: own}
	r := &Record{Role: Maker, Direction: DirXmr2Eth, ClaimerKey: ck.Hex()}
	if k := e.txKey(r); k == nil || k.Address() != ck.Address() {
		t.Fatal("xmr2eth taker must send from its claimer key")
	}
	r.ClaimerKey = "" // wiped after the swap
	if e.txKey(r) != nil {
		t.Fatal("wiped claimer key: want nil")
	}
	for _, r := range []*Record{{Role: Maker}, {Role: Taker}, {Role: Taker, Direction: DirXmr2Eth}} {
		if e.txKey(r) != own {
			t.Fatalf("%s/%s must use the engine key", r.Role, r.Direction)
		}
	}
}

func TestReverseExposure(t *testing.T) {
	e := &Engine{Store: testStore(t)}
	usdc := eth.Address{1}
	add := func(id string, ph Phase, client string, v int64, seen, xmr uint64, asset eth.Address) {
		t.Helper()
		r := &Record{ID: strings.Repeat(id, 32), Role: Taker, Phase: ph, Direction: DirXmr2Eth, Client: client,
			Value: big.NewInt(v), XmrSeenAmt: seen, XMR: xmr, Asset: asset}
		if err := e.Add(r); err != nil {
			t.Fatal(err)
		}
	}
	add("a", TLocked, "c1", 10, 0, 5, eth.Address{})
	add("b", TReady, "c1", 20, 5, 5, eth.Address{})
	add("c", TNegotiated, "c2", 30, 0, 5, eth.Address{})
	add("d", TRefunded, "c1", 40, 0, 5, eth.Address{}) // finished
	add("e", TLocked, "c1", 50, 0, 5, usdc)            // other asset
	if err := e.Add(&Record{ID: strings.Repeat("f", 32), Role: Taker, Phase: TLocked, Value: big.NewInt(60)}); err != nil {
		t.Fatal(err) // eth2xmr: not counted
	}
	total, per, unfunded := e.ReverseExposure(eth.Address{})
	if total.Int64() != 60 || per["c1"].Int64() != 30 || per["c2"].Int64() != 30 || unfunded != 2 {
		t.Fatalf("total %s per %v unfunded %d", total, per, unfunded)
	}
	if n := e.CountWhere(func(r *Record) bool { return r.Reverse() }); n != 5 {
		t.Fatalf("CountWhere %d", n)
	}
}

func reverseOwnerRecord(t *testing.T, ceiling *big.Int) *Record {
	r := refundRecord(t)
	r.Role, r.Direction, r.Phase = Taker, DirXmr2Eth, TLocked
	r.Claimer = eth.Address{9}
	r.GasDrip = ceiling
	return r
}

// The taker's threshold is the claim reserve; the drip must cover it, at a flat
// fee and when fees have risen past the signed ceiling.
func TestDripCoversTheClaimReserve(t *testing.T) {
	f, c := newFakeRPC(t, 1000, 1_700_010_000)
	ctx := context.Background()
	e := &Engine{Role: Taker, Store: testStore(t), K: &eth.Contract{C: c, Addr: eth.Address{1}, ChainID: big.NewInt(421614)}}
	reserve, err := ClaimReserve(ctx, c, e.K.Addr)
	if err != nil || reserve.Sign() <= 0 {
		t.Fatalf("reserve %v %v", reserve, err)
	}
	r := reverseOwnerRecord(t, DripCeiling(reserve))
	amt, err := e.dripAmount(ctx, r)
	if err != nil || amt.Cmp(DripFor(reserve)) != 0 || amt.Cmp(reserve) < 0 {
		t.Fatalf("flat fee: drip %v for reserve %v (%v)", amt, reserve, err)
	}
	if amt.Cmp(r.GasDrip) > 0 {
		t.Fatal("the usual drip is above the signed ceiling")
	}
	// fees triple: the usual amount would pass the ceiling, but the claim still has to be payable
	f.mu.Lock()
	f.head["baseFeePerGas"] = "0x11e1a300"
	f.mu.Unlock()
	reserve2, _ := ClaimReserve(ctx, c, e.K.Addr)
	if reserve2.Cmp(reserve) <= 0 {
		t.Fatal("fee did not rise")
	}
	amt2, err := e.dripAmount(ctx, r)
	if err != nil || amt2.Cmp(reserve2) < 0 {
		t.Fatalf("fees up: drip %v below the reserve %v (%v)", amt2, reserve2, err)
	}
	// the taker's check uses the same reserve
	tk := &Engine{Role: Maker, Store: testStore(t), K: e.K}
	rr := &Record{Role: Maker, Direction: DirXmr2Eth, Claimer: eth.Address{9}, Swap: r.Swap}
	f.mu.Lock()
	f.balance = "0x" + new(big.Int).Sub(reserve2, big.NewInt(1)).Text(16)
	f.mu.Unlock()
	if ok, err := tk.revealGasReady(ctx, rr); ok || err != nil {
		t.Fatalf("one wei short of the reserve: ready=%v err=%v", ok, err)
	}
	f.mu.Lock()
	f.balance = "0x" + amt2.Text(16)
	f.mu.Unlock()
	if ok, err := tk.revealGasReady(ctx, rr); !ok || err != nil {
		t.Fatalf("holding the drip: ready=%v err=%v", ok, err)
	}
}

// A drip that could not be built (node error) is tried again on the next step.
func TestDripRetriedAfterFailedBuild(t *testing.T) {
	f, c := newFakeRPC(t, 1000, 1_700_010_000)
	ctx := context.Background()
	gas, _ := eth.NewKey()
	e := &Engine{Role: Taker, Store: testStore(t), K: &eth.Contract{C: c, Addr: eth.Address{1}, ChainID: big.NewInt(421614)}, EthKey: gas}
	reserve, _ := ClaimReserve(ctx, c, e.K.Addr)
	r := reverseOwnerRecord(t, DripCeiling(reserve))
	f.mu.Lock()
	f.failEstimate = true
	f.mu.Unlock()
	if err := e.drip(ctx, r); err == nil {
		t.Fatal("want the build error")
	}
	if r.DripSent || r.Pending != nil || f.sentCount() != 0 {
		t.Fatalf("a failed drip must leave nothing behind: sent=%v pending=%v", r.DripSent, r.Pending)
	}
	f.mu.Lock()
	f.failEstimate = false
	f.mu.Unlock()
	if err := e.drip(ctx, r); err != nil {
		t.Fatal(err)
	}
	if !r.DripSent || r.Pending == nil || r.Pending.Kind != "gas-drip" || f.sentCount() != 1 {
		t.Fatalf("retry: sent=%v pending=%+v txs=%d", r.DripSent, r.Pending, f.sentCount())
	}
}

// The default window must cover the Arbitrum safe-head lag (up to 20 minutes),
// the taker's margin, and a buffer.
func TestDefaultXmrLockWindowCoversSafeHeadLag(t *testing.T) {
	if DefaultXmrLockWindow < 20*60+ReverseLockMargin+5*60 {
		t.Fatalf("default lock window %d s is too short for a slow safe head", DefaultXmrLockWindow)
	}
	if DefaultXmrLockWindow < eth.LockIn+ReverseLockMargin {
		t.Fatal("default lock window is below the contract's lock-in plus the margin")
	}
}
