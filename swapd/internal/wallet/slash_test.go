package wallet

import (
	"context"
	"math/big"
	"testing"

	"github.com/carlcrainellc/seshswap/swapd/internal/eth"
	"github.com/carlcrainellc/seshswap/swapd/internal/registry"
	"github.com/carlcrainellc/seshswap/swapd/internal/swap"
)

func TestSlashableMirrorsRegistry(t *testing.T) {
	const attestBy, grace = 10_000, 1800
	for _, c := range []struct {
		st   eth.State
		want bool
	}{
		{eth.State{Stage: eth.StatusPending}, true},
		{eth.State{Stage: eth.StatusClaiming, Deadline: 20_000}, true},
		{eth.State{Stage: eth.StatusReady}, false},
		{eth.State{Stage: eth.StatusClaimed}, false},
		{eth.State{Stage: eth.StatusRefunded}, false},
		{eth.State{Stage: eth.StatusCancelling, Deadline: attestBy - 1 + grace}, false}, // cancelled before attestBy
		{eth.State{Stage: eth.StatusCancelling, Deadline: attestBy + grace}, true},
	} {
		if got := slashable(&c.st, attestBy, grace); got != c.want {
			t.Fatalf("%+v: got %v", c.st, got)
		}
	}
}

// After t2 the engine may refund at once. The registry refuses a slash once
// the swap is refunded, so the refund hook must slash first, and must let a
// refund through when the maker acked.
func TestRefundHookSlashesBeforeRefundOnAnvil(t *testing.T) {
	c, _ := anvil(t)
	ctx := context.Background()
	dk, _ := eth.KeyFromHex(devKeys[0])
	tk, _ := eth.KeyFromHex(devKeys[1])
	mk, _ := eth.KeyFromHex(devKeys[2])
	rc, err := c.SendAndWait(ctx, dk, nil, nil, forgeArtifact(t, "XmrSwapV3.sol", "XmrSwapV3"))
	if err != nil {
		t.Fatal(err)
	}
	v3 := *rc.Contract
	p := registry.PlaceholderParams(v3, eth.Address{}, eth.Address{})
	p.USDCDecimals, p.MaxFeedAge = 0, 0
	rc, err = c.SendAndWait(ctx, dk, nil, nil, append(forgeArtifact(t, "SeshRegistry.sol", "SeshRegistry"), p.ConstructorArgs()...))
	if err != nil {
		t.Fatal(err)
	}
	reg := *rc.Contract
	cid, _ := c.ChainID(ctx)
	send := func(k *eth.Key, to eth.Address, v *big.Int, data []byte) {
		t.Helper()
		if _, err := c.SendAndWait(ctx, k, &to, v, data); err != nil {
			t.Fatal(err)
		}
	}
	tag, _ := registry.Tag("maker")
	send(mk, reg, new(big.Int).Mul(big.NewInt(2), big.NewInt(1e15)), registry.EncodeRegister("bog6mtasrhyriq5b35qidik4e3earg9om8d989hhza3jaeb5oqwo.sesh", tag, "test maker"))
	cl := &registry.Client{C: c, Addr: reg}
	val := big.NewInt(1e15)
	pen, err := cl.RequiredPenalty(ctx, eth.Address{}, val)
	if err != nil {
		t.Fatal(err)
	}
	k := &eth.Contract{C: c, Addr: v3, ChainID: cid}
	eng := &swap.Engine{Role: swap.Taker, K: k, EthKey: tk, Policy: swap.DefaultPolicy()}
	s := &Server{}

	lockAndCommit := func(salt byte) *swap.Record {
		claimer, _ := eth.NewKey()
		var sl eth.Hash
		sl[31] = salt
		ck, rk := big.NewInt(1000+int64(salt)), big.NewInt(2000+int64(salt))
		r, err := c.SendAndWait(ctx, tk, &v3, val, eth.EncodeLock(claimer.Address(), ck, rk, 3600, 3600, 1800, eth.Address{}, val, nil, sl))
		if err != nil {
			t.Fatal(err)
		}
		h, _ := c.BlockAt(ctx, r.Block())
		sw := &eth.Swap{Owner: tk.Address(), Claimer: claimer.Address(), ClaimKey: ck, RefundKey: rk, T1: h.Timestamp + 3600,
			T2: h.Timestamp + 7200, Grace: 1800, Value: val, Premium: new(big.Int), Salt: sl}
		head, _ := c.Head(ctx)
		sc := &registry.SignedCommitment{Registry: reg, Commitment: registry.Commitment{ListingID: 1, Taker: sw.Owner, Claimer: sw.Claimer,
			ClaimKey: sw.ClaimKey, Asset: sw.Asset, Value: sw.Value, XMRAtomic: 1_000_000, Penalty: pen,
			AttestWindow: 600, Expiry: head.Timestamp + 900}}
		sc.Sig = registry.SignCommitment(mk, cid, reg, &sc.Commitment)
		send(tk, reg, nil, registry.EncodeCommit(sw, sc))
		return &swap.Record{ID: "00112233445566778899aabbccddee" + string("0123456789abcdef"[salt%16]) + "0", Role: swap.Taker,
			Swap: sw, SwapID: sw.ID(), Registry: &swap.RegLink{Registry: reg, ListingID: 1, Committed: true}}
	}
	acked := lockAndCommit(1)
	send(dk, reg, nil, registry.EncodeAck(acked.SwapID, registry.SignAck(mk, cid, reg, acked.SwapID, 1)))
	noAck := lockAndCommit(2)

	var out any
	_ = c.Call(ctx, &out, "evm_increaseTime", 7300)
	_ = c.Call(ctx, &out, "evm_mine")
	head, _ := c.Head(ctx)

	if err := s.slashBeforeRefund(ctx, eng, noAck, head.Timestamp); err != nil {
		t.Fatal(err)
	}
	cs, _ := cl.Commit(ctx, noAck.SwapID)
	if cs.Stage != registry.CommitSlashed || !noAck.Registry.Slashed || noAck.Registry.SlashTx == (eth.Hash{}) {
		t.Fatalf("not slashed before the refund: stage %d link %+v", cs.Stage, noAck.Registry)
	}
	// Already slashed: no second transaction.
	n0, _ := c.Nonce(ctx, tk.Address())
	if err := s.slashBeforeRefund(ctx, eng, noAck, head.Timestamp); err != nil {
		t.Fatal(err)
	}
	if n1, _ := c.Nonce(ctx, tk.Address()); n1 != n0 {
		t.Fatal("slashed twice")
	}
	// Acked: nothing to slash, refund may go.
	if err := s.slashBeforeRefund(ctx, eng, acked, head.Timestamp); err != nil || !acked.Registry.Acked {
		t.Fatalf("acked: %v %+v", err, acked.Registry)
	}
	if n2, _ := c.Nonce(ctx, tk.Address()); n2 != n0 {
		t.Fatal("sent a transaction for an acked commitment")
	}
}
