package swap

import (
	"context"
	"errors"
	"math/big"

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
	// before it cancels. It can't be shorter than the contract's lock-in
	// (eth.LockIn): the contract refuses a cancel intent before that.
	DefaultXmrLockWindow = 25 * 60
	// ReverseLockMargin: the taker locks XMR only if at least this much of the
	// maker's XMR lock window is left, so its lock is seen before the cancel.
	ReverseLockMargin = 5 * 60
	// GasIntent is the gas a claim intent may use when the taker has to send it
	// itself (relayers send it for free otherwise).
	GasIntent = 150_000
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

// ClaimCost is what the taker's claim costs at most at current fees (gas
// limit times the fee cap the transaction would be signed with).
func (e *Engine) ClaimCost(ctx context.Context, s *eth.Swap) (*big.Int, error) {
	_, cap, err := e.K.C.Fees(ctx)
	if err != nil {
		return nil, err
	}
	return new(big.Int).Mul(cap, new(big.Int).SetUint64(e.claimGas(ctx, s))), nil
}

// GasDrip is the ETH the maker sends to the taker's claimer address in an
// xmr2eth swap once the full XMR amount is visible: enough for the claim and
// a self-sent claim intent at about one and a quarter times today's fee
// (5/8 of the fee cap, which is twice the base fee plus the tip). If fees rise
// before the claim, the claimer address can be topped up.
func GasDrip(ctx context.Context, c *eth.Client, contract eth.Address, s *eth.Swap) (*big.Int, error) {
	_, cap, err := c.Fees(ctx)
	if err != nil {
		return nil, err
	}
	n := 4 + 13*32
	if s != nil {
		n = len(eth.EncodeClaim(s, big.NewInt(1), eth.Address{}))
	}
	gas := c.RevealGasLimit(ctx, contract, n, execGasReveal, GasClaim) + GasIntent
	d := new(big.Int).Mul(cap, new(big.Int).SetUint64(gas))
	d.Mul(d, big.NewInt(5))
	return d.Div(d, big.NewInt(8)), nil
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

// drip (xmr2eth maker) sends the taker's claimer address the agreed gas
// money, once. It is skipped when the address already holds that much.
func (e *Engine) drip(ctx context.Context, r *Record) error {
	r.DripSent = true // set before sending, like an approve: at most once
	amt := r.GasDrip
	if amt == nil || amt.Sign() <= 0 {
		return nil
	}
	if bal, err := e.K.C.Balance(ctx, r.Claimer); err == nil && bal.Cmp(amt) >= 0 {
		return nil
	}
	if e.EthKey == nil {
		return errors.New("no ETH key to send the gas drip")
	}
	e.logf(r, "full XMR amount visible; sending %s wei to the taker's claimer address for its claim gas", amt)
	k := *e.K
	k.Addr = r.Claimer
	tmp := &Engine{Role: e.Role, Store: e.Store, K: &k, Logf: e.Logf, CrashAfterIntent: e.CrashAfterIntent}
	return tmp.sendIntent(ctx, r, "gas-drip", e.EthKey, amt, nil, r.Phase)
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
//	gas drip     once the full XMR amount has a confirmation
//	setReady     once it has the required confirmations (never fewer than 10)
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
	if r.LockMismatch == "" && r.XmrMinedAmt >= r.XMR && !r.DripSent {
		return e.drip(ctx, r)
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
