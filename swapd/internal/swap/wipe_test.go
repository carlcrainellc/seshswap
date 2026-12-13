package swap

import (
	"context"
	"math/big"
	"testing"

	"github.com/carlcrainellc/seshswap/swapd/internal/eth"
	"github.com/carlcrainellc/seshswap/swapd/internal/keys"
)

// A finished swap's keys leave the record (memory and its store entry) and
// are kept only in the encrypted "keys-<id>" entry.
func TestFinishedSwapSecretsAreWiped(t *testing.T) {
	st := testStore(t)
	e := &Engine{Store: st}
	r := &Record{ID: "00112233445566778899aabbccddeeff", Role: Maker, Phase: MClaiming,
		MySpend: "aa", MyView: "bb", ClaimerKey: "cc", TheirSecret: "dd",
		Pending: &PendingTx{Kind: "claim", Raw: "ee", Reveal: true}}
	if err := e.Add(r); err != nil {
		t.Fatal(err)
	}
	if err := e.Update(r.ID, func(x *Record) error { x.Phase = MClaimed; return nil }); err != nil {
		t.Fatal(err)
	}
	snap, _ := e.Snapshot(r.ID)
	if snap.MySpend != "" || snap.MyView != "" || snap.ClaimerKey != "" || snap.TheirSecret != "" || snap.Pending.Raw != "" || !snap.SecretsWiped {
		t.Fatalf("secrets still in memory: %+v", snap)
	}
	var disk Record
	if err := st.Get(r.name(), &disk); err != nil || disk.MySpend != "" || disk.ClaimerKey != "" {
		t.Fatalf("secrets still in the swap entry: %v", err)
	}
	var arch SwapSecrets
	if err := st.Get("keys-"+r.ID, &arch); err != nil || arch != (SwapSecrets{MySpend: "aa", MyView: "bb", ClaimerKey: "cc", TheirSecret: "dd"}) {
		t.Fatalf("archive %+v %v", arch, err)
	}

	// A record finished by an older version is wiped when loaded.
	old := &Record{ID: "ffeeddccbbaa99887766554433221100", Role: Taker, Phase: PDone, MySpend: "11", TheirSecret: "22"}
	if err := st.Put(old.name(), old); err != nil {
		t.Fatal(err)
	}
	e2 := &Engine{Store: st}
	if err := e2.Load(); err != nil {
		t.Fatal(err)
	}
	if s, _ := e2.Snapshot(old.ID); s.MySpend != "" || s.TheirSecret != "" {
		t.Fatal("loaded finished record kept its secrets")
	}
	// Unfinished swaps keep theirs.
	if s, _ := e2.Snapshot(r.ID); !s.SecretsWiped {
		t.Fatal("reload lost the wiped flag")
	}
}

func TestScalarAndKeyZero(t *testing.T) {
	s, _ := keys.RandomScalar()
	s.Zero()
	if s.Int().Sign() != 0 {
		t.Fatal("scalar not zeroed")
	}
	k, _ := eth.NewKey()
	k.Zero()
	if k.Hex() != "0000000000000000000000000000000000000000000000000000000000000000" {
		t.Fatal("key not zeroed")
	}
}

// The reveal's calldata is zeroed once its signed copy is stored.
func TestRevealCalldataZeroed(t *testing.T) {
	_, c := newFakeRPC(t, 1000, 1_700_010_000)
	gas, _ := eth.NewKey()
	e := &Engine{Store: testStore(t), K: &eth.Contract{C: c, Addr: eth.Address{1}, ChainID: big.NewInt(1)}, EthKey: gas, Policy: DefaultPolicy()}
	r := &Record{ID: "00112233445566778899aabbccddeeff", Phase: TLocked}
	data := []byte{9, 9, 9, 9}
	if err := e.sendReveal(context.Background(), r, "refund", gas, data, TRefunding, 0, 1_700_010_000); err != nil {
		t.Fatal(err)
	}
	if data[0] != 0 || r.Pending == nil || r.Pending.Raw == "" {
		t.Fatalf("calldata %v pending %+v", data, r.Pending)
	}
}
