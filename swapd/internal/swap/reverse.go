package swap

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/carlcrainellc/seshswap/swapd/internal/eth"
	"github.com/carlcrainellc/seshswap/swapd/internal/keys"
)

// Swap directions. The contract roles never change: whoever holds ETH or the
// token is the owner and locks first; whoever holds XMR is the claimer. The
// direction only says which of the two runs the maker service.
const (
	DirEth2Xmr = "eth2xmr" // the maker sells XMR (claimer); the taker locks ETH/tokens
	DirXmr2Eth = "xmr2eth" // the maker buys XMR (owner, locks ETH/tokens); the taker locks XMR
)

// Reverse reports whether r is an xmr2eth swap.
func (r *Record) Reverse() bool { return r.Direction == DirXmr2Eth }

// Reverse-direction defaults.
const (
	// DefaultXmrLockWindow is how long after its ETH lock the maker waits for
	// the taker's XMR to show up at the shared address (in the pool or mined)
	// before it cancels. The taker only locks once the maker's ETH lock is
	// final, which on Arbitrum is the safe head, 10 to 20 minutes behind. The
	// default covers 20 minutes of that, the margin below, and a buffer to
	// build and broadcast the Monero transaction. It can't be shorter than
	// the contract's lock-in (eth.LockIn): the contract refuses a cancel
	// intent before that.
	DefaultXmrLockWindow = 45 * 60
	// ReverseLockMargin: the taker locks XMR only if at least this much of the
	// maker's XMR lock window is left, so its lock is seen before the cancel.
	ReverseLockMargin = 5 * 60
)

// ReverseLockBy is the chain time by which the taker's XMR must be visible at
// the shared address, or the maker cancels. It is counted from t1 - D1, which
// is the lock time when the maker locked with the agreed d1, and earlier
// otherwise (so the taker's estimate is never later than the maker's).
func ReverseLockBy(r *Record) uint64 {
	if r.Swap == nil || r.Swap.T1 < r.D1 {
		return 0
	}
	w := r.XmrLockBy
	if w == 0 {
		w = DefaultXmrLockWindow
	}
	return r.Swap.T1 - r.D1 + w
}

// claimGas is the gas limit of the taker's own claim (claim() sent by the
// claimer address) at current Ethereum data prices.
func (e *Engine) claimGas(ctx context.Context, s *eth.Swap) uint64 {
	n := len(eth.EncodeClaim(s, big.NewInt(1), eth.Address{}))
	return e.K.C.RevealGasLimit(ctx, e.K.Addr, n, execGasReveal, GasClaim)
}

// claimDataLen is the calldata length of a claim.
func claimDataLen() int {
	z := func() *big.Int { return new(big.Int) }
	return len(eth.EncodeClaim(&eth.Swap{ClaimKey: z(), RefundKey: z(), Value: z()}, big.NewInt(1), eth.Address{}))
}

// ClaimReserve is what the taker's claim costs at most at current fees: the
// gas limit it would be signed with times the fee cap. The taker sends no
// claim intent until its claimer address holds this much, and the maker's
// gas drip is built on the same number.
func ClaimReserve(ctx context.Context, c *eth.Client, contract eth.Address) (*big.Int, error) {
	_, cap, err := c.Fees(ctx)
	if err != nil {
		return nil, err
	}
	gas := c.RevealGasLimit(ctx, contract, claimDataLen(), execGasReveal, GasClaim)
	return new(big.Int).Mul(cap, new(big.Int).SetUint64(gas)), nil
}

// ClaimCost is ClaimReserve for this engine's contract.
func (e *Engine) ClaimCost(ctx context.Context, _ *eth.Swap) (*big.Int, error) {
	return ClaimReserve(ctx, e.K.C, e.K.Addr)
}

// The gas drip is the ETH the maker sends to the taker's claimer address once
// the XMR has the confirmations for setReady. It is the claim reserve at the
// time of sending plus half again, so a moderate fee rise before the claim
// does not leave the taker short. The quote signs a ceiling (twice the
// reserve at quote time) and prices the usual amount. If fees have risen past
// the ceiling by the time the maker sends, it sends the current reserve plus a
// quarter instead: the taker's threshold is always the reserve itself.

// DripFor is the amount the maker sends for a claim reserve.
func DripFor(reserve *big.Int) *big.Int {
	d := new(big.Int).Mul(reserve, big.NewInt(3))
	return d.Div(d, big.NewInt(2))
}

// DripCeiling is the most the maker commits to in its signed quote.
func DripCeiling(reserve *big.Int) *big.Int { return new(big.Int).Lsh(reserve, 1) }

// dripAmount is what to send now for r: DripFor the reserve at current fees,
// held to the signed ceiling unless the claim would otherwise be unaffordable.
func (e *Engine) dripAmount(ctx context.Context, r *Record) (*big.Int, error) {
	reserve, err := e.ClaimCost(ctx, r.Swap)
	if err != nil {
		return nil, err
	}
	amt := DripFor(reserve)
	if r.GasDrip != nil && r.GasDrip.Sign() > 0 && amt.Cmp(r.GasDrip) > 0 {
		floor := new(big.Int).Mul(reserve, big.NewInt(5))
		floor.Div(floor, big.NewInt(4))
		amt = bigMax(r.GasDrip, floor)
	}
	return amt, nil
}

func bigMax(a, b *big.Int) *big.Int {
	if a.Cmp(b) >= 0 {
		return a
	}
	return b
}

// txKey is the key that sends r's transactions: the per-swap claimer key for
// the taker of an xmr2eth swap (funded by the maker's gas drip), otherwise
// the engine's ETH key. Nil if there is none.
func (e *Engine) txKey(r *Record) *eth.Key {
	if r.Reverse() && r.Role == Maker {
		if r.ClaimerKey == "" {
			return nil
		}
		k, err := eth.KeyFromHex(r.ClaimerKey)
		if err != nil {
			return nil
		}
		return k
	}
	return e.EthKey
}

func (e *Engine) forgetNonce(r *Record, nonce uint64) {
	if k := e.txKey(r); k != nil {
		e.K.C.ForgetNonce(k.Address(), nonce)
		if k != e.EthKey {
			k.Zero()
		}
	}
}

// revealGasReady (xmr2eth taker): the claimer address holds enough ETH for
// the claim at current fees. Until it does, the taker sends no claim intent:
// an intent it could not follow with a reveal would only freeze the maker.
func (e *Engine) revealGasReady(ctx context.Context, r *Record) (bool, error) {
	need, err := e.ClaimCost(ctx, r.Swap)
	if err != nil {
		return false, err
	}
	bal, err := e.K.C.Balance(ctx, r.Claimer)
	if err != nil {
		return false, err
	}
	return bal.Cmp(need) >= 0, nil
}

// maxDripSends bounds the gas drip transfers the maker signs for one swap: a
// first one and a few more after a drop (the node lost it, or it sat unmined).
const maxDripSends = 3

// dripTimeout is how long a broadcast gas drip may stay unmined before it is
// replaced at the same nonce and dropped, so it can't hold up setReady.
const dripTimeout = 10 * 60

// drip (xmr2eth maker) sends the taker's claimer address its gas money, once
// the XMR has the confirmations for setReady. It is skipped when the address
// already holds that much. DripSent is set before the transfer is stored so a
// crash after that can't send twice; it is cleared again if the transfer could
// not be stored or the node did not take it, so a later step may try again.
func (e *Engine) drip(ctx context.Context, r *Record) error {
	if r.DripSends >= maxDripSends {
		return fmt.Errorf("gas drip already signed %d times", r.DripSends)
	}
	amt, err := e.dripAmount(ctx, r)
	if err != nil {
		return err
	}
	if bal, err := e.K.C.Balance(ctx, r.Claimer); err == nil && bal.Cmp(amt) >= 0 {
		r.DripSent = true
		return nil
	}
	if e.EthKey == nil {
		return errors.New("no ETH key to send the gas drip")
	}
	e.logf(r, "XMR confirmed; sending %s wei to the taker's claimer address for its claim gas", amt)
	k := *e.K
	k.Addr = r.Claimer
	tmp := &Engine{Role: e.Role, Store: e.Store, K: &k, Logf: e.Logf, CrashAfterIntent: e.CrashAfterIntent}
	prevAmt := r.DripAmt
	r.DripSent, r.DripAmt = true, amt
	r.DripSends++
	if err := tmp.sendIntent(ctx, r, "gas-drip", e.EthKey, amt, nil, r.Phase); err != nil {
		if !errors.Is(err, errCrashed) {
			r.DripSent, r.DripAmt = false, prevAmt
			r.DripSends--
		}
		return err
	}
	if p := r.Pending; p != nil && !p.Broadcast {
		if known, err := e.K.C.TxKnown(ctx, p.Hash); err != nil || !known {
			e.dropDrip(r, "the node did not accept it", true)
			return errors.New("the node did not accept the gas drip")
		}
		p.Broadcast = true
	}
	return nil
}

// settleDrip handles an unmined gas drip. One the node does not know is dropped
// and its nonce given back. One the node holds stays until the cancel, the t2
// refund or setReady can't wait any longer; then it is replaced by a same-nonce
// no-op and dropped. DripSent is cleared after a drop, so one more drip may go.
func (e *Engine) settleDrip(ctx context.Context, r *Record, p *PendingTx, now uint64) (bool, error) {
	known, err := e.K.C.TxKnown(ctx, p.Hash)
	if err != nil {
		return false, err
	}
	if !known {
		raw, _ := hex.DecodeString(p.Raw)
		if _, err := e.K.C.SendRaw(ctx, raw); err == nil || alreadyKnown(err) {
			p.Broadcast = true
			if !e.dripDue(r, p, now) {
				return false, nil
			}
		} else {
			e.dropDrip(r, "the node does not know it", true)
			return true, nil
		}
	}
	if !e.dripDue(r, p, now) {
		return false, nil
	}
	// Drop the drip only once its replacement is accepted. If the replacement
	// is refused and the original is still known, leave it pending: the next
	// transaction would otherwise be signed at the nonce the drip still holds.
	if !e.cancelSameNonce(ctx, r, p) {
		return false, nil
	}
	e.dropDrip(r, "it is still unmined and the swap can't wait for it", false)
	return true, nil
}

// dripDue: an unmined gas drip must give way when a cancel or refund is
// required: the XMR is not confirmed and the lock deadline or the cancel point
// has come, the lock does not match, or t2 has arrived. While the XMR is
// confirmed only the drip timeout applies, because only setReady is waiting.
func (e *Engine) dripDue(r *Record, p *PendingTx, now uint64) bool {
	s := r.Swap
	if s == nil {
		return false
	}
	late := now >= ReverseLockBy(r) && r.XmrSeenAmt < r.XMR
	stale := p.SentAt != 0 && time.Now().Unix() >= p.SentAt+dripTimeout
	cancelDue := r.XmrSeenAmt < r.XMR && now+2*e.Policy.Margin >= s.T1
	return late || stale || cancelDue || r.LockMismatch != "" || now >= s.T2
}

func (e *Engine) dropDrip(r *Record, why string, giveBackNonce bool) {
	p := r.Pending
	r.Pending, r.DripSent = nil, false
	if p == nil {
		return
	}
	if giveBackNonce {
		e.forgetNonce(r, p.Nonce)
	}
	e.logf(r, "dropping the gas drip %s: %s", p.Hash.Hex(), why)
}

// ReverseExposure (xmr2eth maker) sums the asset value in unfinished reverse
// swaps (locked or about to be), in total and per taker, and counts those
// whose XMR has not been seen yet.
func (e *Engine) ReverseExposure(asset eth.Address) (total *big.Int, perClient map[string]*big.Int, unfunded int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	total, perClient = new(big.Int), map[string]*big.Int{}
	for _, r := range e.records {
		if !r.Reverse() || r.Role != Taker || r.Phase.Terminal() || r.Phase == PSweeping || r.Asset != asset || r.Value == nil {
			continue
		}
		total.Add(total, r.Value)
		if r.Client != "" {
			if perClient[r.Client] == nil {
				perClient[r.Client] = new(big.Int)
			}
			perClient[r.Client].Add(perClient[r.Client], r.Value)
		}
		if r.XmrSeenAmt < r.XMR {
			unfunded++
		}
	}
	return total, perClient, unfunded
}

// CountWhere counts records for which fn is true (fn sees the live record
// under the engine lock and must not keep or change it).
func (e *Engine) CountWhere(fn func(r *Record) bool) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, r := range e.records {
		if fn(r) {
			n++
		}
	}
	return n
}

// stepReverseOwner is the xmr2eth maker's step while the swap is PENDING
// before t1 (the maker is the owner and locked first):
//
//	gas drip     once the full XMR amount has the required confirmations
//	setReady     right after, with the same confirmations (never fewer than 10)
//	cancel       after the lock-in, if the XMR is not visible by ReverseLockBy,
//	             if our lock does not match the terms, or when t1 is near
func (e *Engine) stepReverseOwner(ctx context.Context, r *Record, state *eth.State, now uint64) error {
	s := r.Swap
	need, err := e.requiredConfs(ctx, r)
	if err != nil {
		return err
	}
	lockBy := ReverseLockBy(r)
	nearT1 := now+2*e.Policy.Margin >= s.T1
	funds, _, ferr := e.sharedFunds(ctx, r, need)
	if ferr != nil {
		if (now < lockBy && !nearT1) || !cancelAllowed(state, now) {
			return ferr
		}
		// A cancel is safe for both sides: the refund reveals our share, so the
		// taker can take back any XMR it did lock.
		e.logf(r, "cannot check the shared XMR (%v) and the lock window is over; cancelling", ferr)
		return e.cancelIntent(ctx, r, now)
	}
	if r.LockMismatch == "" && funds >= r.XMR && !r.DripSent && r.DripSends < maxDripSends {
		// same depth as setReady: a shallow reorg can't take it
		err := e.drip(ctx, r)
		switch {
		case errors.Is(err, errCrashed):
			return err
		case err != nil:
			e.logf(r, "gas drip not sent (%v); marking ready anyway, the taker can top up its claimer address", err)
		case r.Pending != nil:
			return nil // setReady follows once the drip is mined
		}
	}
	if funds >= r.XMR && r.LockMismatch == "" {
		e.logf(r, "XMR at shared address confirmed (%d >= %d piconero, %d+ confs); marking ready", funds, r.XMR, need)
		return e.sendIntent(ctx, r, "setReady", e.EthKey, nil, eth.EncodeSetReady(s), TReadying)
	}
	late := now >= lockBy && r.XmrSeenAmt < r.XMR
	if !late && !nearT1 && r.LockMismatch == "" {
		return nil
	}
	if !cancelAllowed(state, now) {
		return nil // lock-in window: the contract refuses a cancel until it ends
	}
	switch {
	case r.LockMismatch != "":
		e.logf(r, "our lock does not match the terms; cancelling")
	case late:
		e.logf(r, "taker's XMR not at the shared address by the lock deadline (%d/%d piconero); cancelling", r.XmrSeenAmt, r.XMR)
	default:
		e.logf(r, "XMR not confirmed in time (%d/%d); sending a cancel intent (no secret) before t1", funds, r.XMR)
	}
	return e.cancelIntent(ctx, r, now)
}

func (e *Engine) cancelIntent(ctx context.Context, r *Record, now uint64) error {
	r.IntentAt = now
	return e.sendIntent(ctx, r, "cancel-intent", e.EthKey, nil, eth.EncodeCancelIntent(r.Swap), TCancelling)
}

// claimReverse (xmr2eth taker) sends the claim from the claimer address
// itself, paid by the maker's gas drip. The claim holds our secret, so it is
// never given to a relayer or to the maker (the owner): either could hold it
// until the intent deadline, refund, and still take our XMR.
func (e *Engine) claimReverse(ctx context.Context, r *Record, to eth.Address, now, deadline uint64) error {
	ck, err := eth.KeyFromHex(r.ClaimerKey)
	if err != nil {
		return err
	}
	defer ck.Zero()
	my, err := keys.ScalarFromHex(r.MySpend)
	if err != nil {
		return err
	}
	defer my.Zero()
	r.RelaySentAt = now
	return e.sendReveal(ctx, r, "claim", ck, eth.EncodeClaim(r.Swap, my.Int(), to), MClaiming, deadline, now)
}
