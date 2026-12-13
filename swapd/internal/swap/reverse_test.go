package swap

import (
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
