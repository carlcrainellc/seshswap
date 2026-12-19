package swap

import (
	"context"
	"math/big"
	"testing"

	"github.com/carlcrainellc/seshswap/swapd/internal/eth"
	"github.com/carlcrainellc/seshswap/swapd/internal/keys"
)

const (
	dripNow    = 1_700_011_000 // before the XMR lock deadline
	dripLate   = 1_700_013_000 // after it (t1 - d1 + xmrLockBy = 1_700_012_700)
	dripLockIn = 1_700_000_000
)

func dripSetup(t *testing.T) (*fakeRPC, *Engine, *Record) {
	f, c := newFakeRPC(t, 1000, dripNow)
	gas, _ := eth.NewKey()
	e := &Engine{Role: Taker, Store: testStore(t), K: &eth.Contract{C: c, Addr: eth.Address{1}, ChainID: big.NewInt(421614)},
		EthKey: gas, Policy: DefaultPolicy()}
	reserve, err := ClaimReserve(context.Background(), c, e.K.Addr)
	if err != nil {
		t.Fatal(err)
	}
	r := reverseOwnerRecord(t, DripCeiling(reserve))
	r.Swap.T1, r.Swap.T2 = 1_700_020_000, 1_700_030_000
	r.D1, r.XmrLockBy, r.XMR, r.MinConfs = 10_000, 2700, 1_000_000, 10
	return f, e, r
}

func pendingAfterLockIn() *eth.State {
	return &eth.State{Stage: eth.StatusPending, Deadline: dripLockIn}
}

// fundsAt makes the shared address hold amt piconero, all confirmed.
func fundsAt(e *Engine, amt uint64) {
	e.testSharedFunds = func(r *Record, confs uint64) (uint64, bool, error) {
		r.XmrSeenAmt, r.XmrMinedAmt = amt, amt
		return amt, amt > 0, nil
	}
}

// The node refuses the drip: nothing stays pending, DripSent is clear, and a
// later step can still cancel.
func TestDripRefusedByTheNodeIsDropped(t *testing.T) {
	f, e, r := dripSetup(t)
	ctx := context.Background()
	f.mu.Lock()
	f.failSend = true
	f.mu.Unlock()
	if err := e.drip(ctx, r); err == nil {
		t.Fatal("want an error for a drip the node refused")
	}
	if r.DripSent || r.Pending != nil || r.DripSends != 1 {
		t.Fatalf("refused drip: sent=%v pending=%+v sends=%d", r.DripSent, r.Pending, r.DripSends)
	}
	// the XMR is gone (reorg) and the lock deadline passed: the cancel goes out
	f.mu.Lock()
	f.failSend = false
	f.mu.Unlock()
	fundsAt(e, 0)
	if err := e.stepReverseOwner(ctx, r, pendingAfterLockIn(), dripLate); err != nil {
		t.Fatal(err)
	}
	if r.Pending == nil || r.Pending.Kind != "cancel-intent" {
		t.Fatalf("want a cancel intent, pending=%+v", r.Pending)
	}
}

// Confirmed XMR reaches setReady even when the drip can't be sent: the taker
// waits for gas at its claimer address and can top it up.
func TestReadyWhenTheDripCannotBeSent(t *testing.T) {
	f, e, r := dripSetup(t)
	ctx := context.Background()
	f.mu.Lock()
	f.failSend = true
	f.mu.Unlock()
	fundsAt(e, r.XMR)
	if err := e.stepReverseOwner(ctx, r, pendingAfterLockIn(), dripNow); err != nil {
		t.Fatal(err)
	}
	if r.DripSent || r.Pending == nil || r.Pending.Kind != "setReady" {
		t.Fatalf("want setReady after a refused drip: sent=%v pending=%+v", r.DripSent, r.Pending)
	}
}

// A drip the node holds but has not mined stays (no second drip) until the
// cancel is due; then it is replaced at its nonce, dropped, and the cancel
// lands.
func TestPendingDripGivesWayToTheCancel(t *testing.T) {
	f, e, r := dripSetup(t)
	ctx := context.Background()
	fundsAt(e, r.XMR)
	if err := e.stepReverseOwner(ctx, r, pendingAfterLockIn(), dripNow); err != nil {
		t.Fatal(err)
	}
	if r.Pending == nil || r.Pending.Kind != "gas-drip" || !r.DripSent {
		t.Fatalf("want a pending drip, got %+v", r.Pending)
	}
	nonce := r.Pending.Nonce
	f.mu.Lock()
	f.knownTx = true
	f.mu.Unlock()
	sent := f.sentCount()
	if done, err := e.settlePending(ctx, r, &eth.Head{Number: 1000, Timestamp: dripNow}); done || err != nil {
		t.Fatalf("drip not due yet: done=%v err=%v", done, err)
	}
	if r.Pending == nil || !r.DripSent || f.sentCount() != sent { // no second drip
		t.Fatalf("known drip must stay: pending=%+v sends=%d txs=%d", r.Pending, r.DripSends, f.sentCount()-sent)
	}
	// the XMR is gone (reorg) and the lock deadline passed
	fundsAt(e, 0)
	r.XmrSeenAmt = 0
	sent = f.sentCount()
	done, err := e.settlePending(ctx, r, &eth.Head{Number: 1001, Timestamp: dripLate})
	if !done || err != nil || r.Pending != nil || r.DripSent {
		t.Fatalf("due drip must be dropped: done=%v err=%v pending=%+v", done, err, r.Pending)
	}
	if f.sentCount() != sent+1 {
		t.Fatal("want a same-nonce replacement")
	}
	if err := e.stepReverseOwner(ctx, r, pendingAfterLockIn(), dripLate); err != nil {
		t.Fatal(err)
	}
	if r.Pending == nil || r.Pending.Kind != "cancel-intent" || r.Pending.Nonce == nonce {
		t.Fatalf("want a cancel intent at a new nonce, pending=%+v (drip nonce %d)", r.Pending, nonce)
	}
}

// A drip the node does not know (and won't take again) is dropped and its
// nonce given back.
func TestUnknownDripIsDropped(t *testing.T) {
	f, e, r := dripSetup(t)
	ctx := context.Background()
	fundsAt(e, r.XMR)
	if err := e.stepReverseOwner(ctx, r, pendingAfterLockIn(), dripNow); err != nil || r.Pending == nil {
		t.Fatalf("want a pending drip: %v", err)
	}
	f.mu.Lock()
	f.failSend = true
	f.mu.Unlock()
	done, err := e.settlePending(ctx, r, &eth.Head{Number: 1000, Timestamp: dripNow})
	if !done || err != nil || r.Pending != nil || r.DripSent {
		t.Fatalf("unknown drip: done=%v err=%v pending=%+v sent=%v", done, err, r.Pending, r.DripSent)
	}
}

// The drip not yet sent counts as ETH held, at its signed ceiling.
func TestTakerHeldCountsTheUnsentDrip(t *testing.T) {
	_, e, r := dripSetup(t)
	r.Phase = TLocked
	e.records = map[string]*Record{r.ID: r}
	held, _, _ := e.TakerHeld()
	if held.Cmp(r.GasDrip) != 0 {
		t.Fatalf("held %s, want the drip ceiling %s", held, r.GasDrip)
	}
	r.DripSent = true
	if held, _, _ := e.TakerHeld(); held.Sign() != 0 {
		t.Fatalf("drip sent: held %s", held)
	}
}

// A lock to our claimer address from someone else is skipped, and the
// counterparty's lock behind it is still found. A lock from the counterparty
// is returned even with bad terms (the caller rejects it).
func TestPickLockSkipsForeignLocks(t *testing.T) {
	_, c := newFakeRPC(t, 1000, dripNow)
	e := &Engine{Role: Maker, Store: testStore(t), K: &eth.Contract{C: c, Addr: eth.Address{1}, ChainID: big.NewInt(421614)}, Policy: DefaultPolicy()}
	my, _ := keys.RandomScalar()
	their, _ := keys.RandomScalar()
	owner, _ := eth.NewKey()
	r := &Record{ID: "aabbccddeeff00112233445566778899", Role: Maker, Phase: MNegotiated, MySpend: my.Hex(), TheirSpend: their.Public().Hex(),
		Claimer: eth.Address{7}, Owner: owner.Address(), Value: big.NewInt(1e16), D1: 10_000, D2: 3600, Grace: 21600, MinConfs: 10, XMR: 1_000_000}
	good := &eth.Swap{Owner: owner.Address(), Claimer: r.Claimer, ClaimKey: my.Public().Int(), RefundKey: their.Public().Int(),
		T1: dripNow + 9_000, T2: dripNow + 9_000 + 3600, Grace: 21600, Value: big.NewInt(1e16), Premium: big.NewInt(0)}
	junk := *good
	junk.Owner = eth.Address{8}
	junk.Value = big.NewInt(1)
	evs := []eth.Event{{Kind: "Locked", ID: junk.ID(), Swap: &junk}, {Kind: "Locked", ID: good.ID(), Swap: good}}
	if err := e.validateLock(r, good, good.ID(), dripNow); err != nil {
		t.Fatalf("test lock should be valid: %v", err)
	}
	ev := e.pickLock(r, evs, dripNow)
	if ev == nil || ev.ID != good.ID() {
		t.Fatalf("want the agreed lock, got %+v", ev)
	}
	if len(r.SkippedLocks) != 1 || r.SkippedLocks[0] != junk.ID() || r.Phase != MNegotiated {
		t.Fatalf("junk lock: skipped=%v phase=%s", r.SkippedLocks, r.Phase)
	}
	if e.pickLock(r, evs[:1], dripNow) != nil || len(r.SkippedLocks) != 1 {
		t.Fatal("junk alone: want no lock, logged once")
	}
	under := *good
	under.Value = big.NewInt(1)
	if ev := e.pickLock(r, []eth.Event{{Kind: "Locked", ID: under.ID(), Swap: &under}}, dripNow); ev == nil || e.validateLock(r, ev.Swap, ev.ID, dripNow) == nil {
		t.Fatal("the counterparty's underpaid lock must be returned and then fail the terms check")
	}
}

// The claim is not signed when a self-sent intent left the claimer short.
func TestReverseClaimWaitsForGas(t *testing.T) {
	f, c := newFakeRPC(t, 1000, dripNow)
	ctx := context.Background()
	e := &Engine{Role: Maker, Store: testStore(t), K: &eth.Contract{C: c, Addr: eth.Address{1}, ChainID: big.NewInt(421614)}, Policy: DefaultPolicy()}
	my, _ := keys.RandomScalar()
	ck, _ := eth.NewKey()
	sw := &eth.Swap{Owner: eth.Address{3}, Claimer: ck.Address(), ClaimKey: my.Public().Int(), RefundKey: big.NewInt(5),
		T1: dripNow - 10, T2: dripNow + 3600, Grace: 21600, Value: big.NewInt(1e16), Premium: big.NewInt(0)}
	r := &Record{ID: "00112233445566778899aabbccddeef0", Role: Maker, Direction: DirXmr2Eth, Phase: MIntent, Swap: sw, SwapID: sw.ID(),
		MySpend: my.Hex(), ClaimerKey: ck.Hex(), Claimer: ck.Address(), PayoutTo: eth.Address{4}}
	if err := e.claim(ctx, r, dripNow, dripNow+3000); err != nil {
		t.Fatal(err)
	}
	if r.Pending != nil || !r.GasWaiting {
		t.Fatalf("short claimer: pending=%+v waiting=%v", r.Pending, r.GasWaiting)
	}
	reserve, _ := ClaimReserve(ctx, c, e.K.Addr)
	f.mu.Lock()
	f.balance = "0x" + reserve.Text(16)
	f.mu.Unlock()
	if err := e.claim(ctx, r, dripNow, dripNow+3000); err != nil {
		t.Fatal(err)
	}
	if r.Pending == nil || r.Pending.Kind != "claim" || r.GasWaiting {
		t.Fatalf("funded claimer: pending=%+v waiting=%v", r.Pending, r.GasWaiting)
	}
}

// While the XMR is confirmed, a known drip is not preempted just because the
// cancel point is near; it gives way after the drip timeout, or when the XMR
// falls below the agreed amount.
func TestKnownDripStaysNearT1WhileXmrIsConfirmed(t *testing.T) {
	f, e, r := dripSetup(t)
	ctx := context.Background()
	e.Policy.Margin = 5000 // now+2*margin is past t1
	fundsAt(e, r.XMR)
	if err := e.stepReverseOwner(ctx, r, pendingAfterLockIn(), dripNow); err != nil || r.Pending == nil {
		t.Fatalf("want a pending drip: %v", err)
	}
	f.mu.Lock()
	f.knownTx = true
	f.mu.Unlock()
	if dripNow+2*e.Policy.Margin < r.Swap.T1 {
		t.Fatal("test setup: the cancel point must be within two margins")
	}
	sent := f.sentCount()
	head := &eth.Head{Number: 1000, Timestamp: dripNow}
	if done, err := e.settlePending(ctx, r, head); done || err != nil || r.Pending == nil || !r.DripSent || f.sentCount() != sent {
		t.Fatalf("drip must stay: done=%v err=%v pending=%v sends=%d", done, err, r.Pending != nil, f.sentCount()-sent)
	}
	// the drip timeout is the bound when only setReady waits
	r.Pending.SentAt -= dripTimeout + 1
	if done, err := e.settlePending(ctx, r, head); !done || err != nil || r.Pending != nil || r.DripSent || f.sentCount() != sent+1 {
		t.Fatalf("stale drip must be replaced: done=%v err=%v pending=%v", done, err, r.Pending != nil)
	}
	// a fresh drip is replaced at once when the XMR falls below the agreed amount
	if err := e.stepReverseOwner(ctx, r, pendingAfterLockIn(), dripNow); err != nil || r.Pending == nil {
		t.Fatalf("want a second drip: %v", err)
	}
	r.XmrSeenAmt = r.XMR - 1
	if done, err := e.settlePending(ctx, r, head); !done || err != nil || r.Pending != nil {
		t.Fatalf("drip must give way when the XMR is short: done=%v err=%v", done, err)
	}
}

// If the replacement is refused and the original is still known, the drip
// stays pending (and holds its nonce).
func TestRefusedReplacementKeepsTheDrip(t *testing.T) {
	f, e, r := dripSetup(t)
	ctx := context.Background()
	fundsAt(e, r.XMR)
	if err := e.stepReverseOwner(ctx, r, pendingAfterLockIn(), dripNow); err != nil || r.Pending == nil {
		t.Fatalf("want a pending drip: %v", err)
	}
	f.mu.Lock()
	f.knownTx = true
	f.failSend = true
	f.mu.Unlock()
	r.Pending.SentAt -= dripTimeout + 1
	hash := r.Pending.Hash
	if done, err := e.settlePending(ctx, r, &eth.Head{Number: 1000, Timestamp: dripNow}); done || err != nil {
		t.Fatalf("done=%v err=%v", done, err)
	}
	if r.Pending == nil || r.Pending.Hash != hash || !r.DripSent {
		t.Fatalf("the drip must stay pending: %+v", r.Pending)
	}
	// once the node takes the replacement, it is dropped
	f.mu.Lock()
	f.failSend = false
	f.mu.Unlock()
	if done, err := e.settlePending(ctx, r, &eth.Head{Number: 1001, Timestamp: dripNow}); !done || err != nil || r.Pending != nil || r.DripSent {
		t.Fatalf("done=%v err=%v pending=%+v", done, err, r.Pending)
	}
}

// A replacement the node already holds ("already known", for example after a
// timeout on the first send) or whose nonce is already spent ("nonce too low",
// the replacement was mined) counts as done, and the drip is dropped.
func TestReplacementAlreadyKnownOrMinedDropsTheDrip(t *testing.T) {
	for _, msg := range []string{"already known", "nonce too low"} {
		f, e, r := dripSetup(t)
		ctx := context.Background()
		fundsAt(e, r.XMR)
		if err := e.stepReverseOwner(ctx, r, pendingAfterLockIn(), dripNow); err != nil || r.Pending == nil {
			t.Fatalf("%s: want a pending drip: %v", msg, err)
		}
		f.mu.Lock()
		f.knownTx = true
		f.sendErr = msg
		f.mu.Unlock()
		r.Pending.SentAt -= dripTimeout + 1
		if done, err := e.settlePending(ctx, r, &eth.Head{Number: 1000, Timestamp: dripNow}); !done || err != nil || r.Pending != nil || r.DripSent {
			t.Fatalf("%s: done=%v err=%v pending=%+v dripSent=%v", msg, done, err, r.Pending, r.DripSent)
		}
	}
}
