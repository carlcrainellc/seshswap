package e2e

import (
	"encoding/json"
	"math/big"
	"net/http"
	"strings"
	"testing"

	"github.com/carlcrainellc/seshswap/swapd/internal/api"
	"github.com/carlcrainellc/seshswap/swapd/internal/eth"
	"github.com/carlcrainellc/seshswap/swapd/internal/keys"
	"github.com/carlcrainellc/seshswap/swapd/internal/swap"
	"github.com/carlcrainellc/seshswap/swapd/internal/xmr"
)

// xmr2eth: the maker buys XMR. It is the contract owner and locks ETH first;
// the taker (no ETH at all) locks XMR, claims with the gas the maker sends
// to its claimer address, and the maker sweeps the XMR.

var halfEth = big.NewInt(5e17)

func reverseOffer() *api.ReverseOffer {
	return &api.ReverseOffer{PicoPerUnit: big.NewInt(2_000_000_000_000), // 2 XMR per 1e18 wei
		Min: big.NewInt(1e15), Max: new(big.Int).Mul(big.NewInt(5), oneEth), TTL: 600,
		D1: 3600, D2: 3600, MinConfs: 2, XmrLockBy: 1500}
}

// reverseParties: a maker with a reverse offer and an ETH key, and a taker
// with 5 XMR and no ETH key (its intents go through the relayer).
func reverseParties(t *testing.T, e *Env) (taker, maker *Party) {
	maker = e.NewParty(swap.Maker, nil)
	maker.reverse = reverseOffer()
	maker.Restart()
	taker = e.NewParty(swap.Taker, nil)
	taker.relayers = []string{e.relayURL}
	taker.Restart()
	var addr string
	_ = e.walletT.Session(e.ctx, "main", func(s *xmr.Sess) error { a, err := s.Address(e.ctx); addr = a; return err })
	revSendXMR(t, e, addr, 5_000_000_000_000)
	e.mineXMR(12) // received outputs unlock after 10 blocks
	return taker, maker
}

func takeReverse(t *testing.T, e *Env, taker, maker *Party, value *big.Int, payout eth.Address) *swap.Record {
	rec, err := api.TakeReverse(e.ctx, taker.eng, api.ReverseParams{MakerURL: maker.makerSrv.URL, Value: value,
		MaxXMR: 3_000_000_000_000, PayoutTo: payout, MinConfs: 2})
	if err != nil {
		t.Fatal("take reverse:", err)
	}
	return rec
}

func freshAddr() eth.Address { k, _ := eth.NewKey(); return k.Address() }

func TestReverseQuote(t *testing.T) {
	e := NewEnv(t)
	_, maker := reverseParties(t, e)
	q, err := api.GetReverseQuote(e.ctx, nil, maker.makerSrv.URL, halfEth, 0)
	if err != nil {
		t.Fatal(err)
	}
	check(t, q.XMR > 1_000_000_000_000 && q.GasPico > 0 && q.XMR == 1_000_000_000_000+q.GasPico,
		"quote: 0.5 ETH costs 1 XMR plus the maker's gas (%d piconero)", q.GasPico)
	check(t, q.GasDrip.Sign() > 0 && q.GasWei.Cmp(q.GasDrip) > 0, "quote carries the gas drip %s wei inside the gas cost %s wei", q.GasDrip, q.GasWei)
	check(t, q.MinConfs >= 10 && q.XmrLockBy == 1500, "at least 10 confirmations (%d); XMR lock window %d s", q.MinConfs, q.XmrLockBy)
	check(t, q.D1 >= q.XmrLockBy+swap.ConfirmSecs(q.MinConfs, q.BlockSecs), "t1 (%d s) leaves room for the lock window and the confirmations", q.D1)
	var fq api.Terms
	if err := getJSONTest(e, maker.makerSrv.URL+"/v1/quote?value=500000000000000000", &fq); err != nil {
		t.Fatal(err)
	}
	check(t, fq.XMR == 1_000_000_000_000, "the default direction is still eth2xmr (%d piconero for 0.5 ETH)", fq.XMR)
}

func TestReverseHappyPathWithRestarts(t *testing.T) {
	e := NewEnv(t)
	taker, maker := reverseParties(t, e)
	payout := freshAddr()
	takerXmr0, makerXmr0 := taker.xmrBalance(), maker.xmrBalance()
	rec := takeReverse(t, e, taker, maker, halfEth, payout)
	id := rec.ID
	check(t, rec.Role == swap.Maker && rec.Reverse() && rec.MinConfs >= 10, "taker is the claimer of an xmr2eth swap with %d confirmations", rec.MinConfs)

	e.drive("taker locked XMR", 40, func() bool {
		ph := taker.phase(id)
		return ph == swap.MXmrLocking || ph == swap.MXmrLocked
	}, maker, taker)
	taker.Restart()
	maker.Restart()
	e.drive("taker claimed", 80, func() bool { return taker.phase(id) == swap.MClaimed }, maker, taker)
	bal, _ := e.eth.Balance(e.ctx, payout)
	check(t, bal.Cmp(halfEth) == 0, "payout address received the full 0.5 ETH (%s wei)", bal)
	tr := lockedRecord(taker, id)
	cb, _ := e.eth.Balance(e.ctx, tr.Claimer)
	mr := lockedRecord(maker, id)
	check(t, mr.DripSent && mr.DripAmt != nil && mr.DripAmt.Cmp(mr.GasDrip) <= 0 && cb.Sign() >= 0 && cb.Cmp(mr.DripAmt) < 0,
		"the claim was paid from the maker's gas drip (%s wei left of %s sent; ceiling %s)", cb, mr.DripAmt, mr.GasDrip)

	e.drive("maker swept", 60, func() bool { return maker.phase(id) == swap.PDone }, maker, taker)
	e.mineXMR(2)
	got := maker.xmrBalance() - makerXmr0
	fee := sweepFees(maker, id)
	check(t, got == rec.XMR-fee, "maker received the XMR minus its sweep fee: %d = %d - %d", got, rec.XMR, fee)
	sent := takerXmr0 - taker.xmrBalance()
	check(t, sent == rec.XMR+tr.XmrLock.Fee, "taker sent exactly the quoted XMR plus the network fee (%d)", sent)
}

func TestReverseTakerNeverLocksMakerCancels(t *testing.T) {
	e := NewEnv(t)
	taker, maker := reverseParties(t, e)
	rec := takeReverse(t, e, taker, maker, halfEth, freshAddr())
	id := rec.ID
	ethBefore := e.ethBalance(maker.ethKey.Address())
	// the taker goes offline before locking any XMR
	e.drive("maker locked", 20, func() bool { return maker.phase(id) == swap.TLocked }, maker)
	revDriveWarp(e, "maker refunded", 60, 120, func() bool { return maker.phase(id) == swap.TRefunded }, maker)
	mr := lockedRecord(maker, id)
	h, _ := e.eth.Head(e.ctx)
	check(t, h.Timestamp < mr.Swap.T1, "refund came through a cancel intent, before t1 (now %d, t1 %d)", h.Timestamp, mr.Swap.T1)
	check(t, !mr.DripSent, "no gas drip was sent for a swap without XMR")
	lost := new(big.Int).Sub(ethBefore, e.ethBalance(maker.ethKey.Address()))
	check(t, lost.Sign() > 0 && lost.Cmp(big.NewInt(1e16)) < 0, "maker got its 0.5 ETH back and lost only gas (%s wei)", lost)
	// the taker comes back: it never locked XMR, and stops.
	e.drive("taker stopped", 10, func() bool { return taker.phase(id).Terminal() }, taker)
	check(t, taker.phase(id) == swap.MAborted, "taker sees the refund and stops without locking (%s)", taker.phase(id))
}

func TestReverseTakerOfflineAfterLock(t *testing.T) {
	e := NewEnv(t)
	taker, maker := reverseParties(t, e)
	takerXmr0 := taker.xmrBalance()
	rec := takeReverse(t, e, taker, maker, halfEth, freshAddr())
	id := rec.ID
	e.drive("taker locked XMR", 40, func() bool { return taker.phase(id) == swap.MXmrLocking }, maker, taker)
	// taker offline from here; the maker drips, marks ready, and refunds after t2
	e.drive("maker ready", 40, func() bool { return maker.phase(id) == swap.TReady }, maker)
	revDriveWarp(e, "maker refunded", 80, 600, func() bool { return maker.phase(id) == swap.TRefunded }, maker)
	// taker returns: the maker's key share is public, so it takes its XMR back
	e.drive("taker recovered XMR", 60, func() bool { return taker.phase(id) == swap.PDone }, taker)
	e.mineXMR(2)
	tr := lockedRecord(taker, id)
	lost := takerXmr0 - taker.xmrBalance()
	check(t, lost == tr.XmrLock.Fee+sweepFees(taker, id), "taker lost only the two Monero network fees (%d)", lost)
}

func TestReverseMakerOfflineAfterReady(t *testing.T) {
	e := NewEnv(t)
	taker, maker := reverseParties(t, e)
	payout := freshAddr()
	makerXmr0 := maker.xmrBalance()
	rec := takeReverse(t, e, taker, maker, halfEth, payout)
	id := rec.ID
	// the maker drips at the ready depth and marks ready right after
	e.drive("gas drip and ready mined", 80, func() bool {
		mr := lockedRecord(maker, id)
		return mr.DripSent && mr.ReadyMined && mr.Pending == nil
	}, maker, taker)
	// maker offline from here: the taker claims with the dripped gas, without it
	revDriveWarp(e, "taker claimed", 80, 300, func() bool { return taker.phase(id) == swap.MClaimed }, taker)
	bal, _ := e.eth.Balance(e.ctx, payout)
	check(t, bal.Cmp(halfEth) == 0, "payout received 0.5 ETH without the maker (%s)", bal)
	// the maker returns and sweeps the XMR with the revealed share
	e.drive("maker swept", 60, func() bool { return maker.phase(id) == swap.PDone }, maker)
	e.mineXMR(2)
	check(t, maker.xmrBalance()-makerXmr0 == rec.XMR-sweepFees(maker, id), "maker received the XMR after coming back")
}

func TestReverseMakerOfflineNoDripTakerTopsUp(t *testing.T) {
	e := NewEnv(t)
	taker, maker := reverseParties(t, e)
	payout := freshAddr()
	rec := takeReverse(t, e, taker, maker, halfEth, payout)
	id := rec.ID
	e.drive("maker locked", 20, func() bool { return maker.phase(id) == swap.TLocked }, maker)
	// maker offline before it sees any XMR: no gas drip
	e.drive("taker locked XMR", 40, func() bool { return taker.phase(id) == swap.MXmrLocked }, taker)
	revDriveWarp(e, "taker waits for gas", 40, 300, func() bool { return lockedRecord(taker, id).GasWaiting }, taker)
	check(t, taker.phase(id) == swap.MXmrLocked, "without gas the taker sends no claim intent")
	revFund(t, e, lockedRecord(taker, id).Claimer) // the user tops up the claim address
	revDriveWarp(e, "taker claimed", 80, 300, func() bool { return taker.phase(id) == swap.MClaimed }, taker)
	bal, _ := e.eth.Balance(e.ctx, payout)
	check(t, bal.Cmp(halfEth) == 0, "payout received 0.5 ETH (%s)", bal)
	e.drive("maker swept", 60, func() bool { return maker.phase(id) == swap.PDone }, maker)
}

func TestReverseLimits(t *testing.T) {
	e := NewEnv(t)
	taker, maker := reverseParties(t, e)
	// default: two swaps waiting for XMR at once, and at most Max per taker
	takeReverse(t, e, taker, maker, oneEth, freshAddr())
	takeReverse(t, e, taker, maker, oneEth, freshAddr())
	_, err := api.TakeReverse(e.ctx, taker.eng, api.ReverseParams{MakerURL: maker.makerSrv.URL, Value: oneEth,
		MaxXMR: 3_000_000_000_000, PayoutTo: freshAddr(), MinConfs: 2})
	check(t, err != nil, "a third unfunded reverse swap is refused: %v", err)
	_ = keys.Regtest
}

func revSendXMR(t *testing.T, e *Env, addr string, amt uint64) {
	err := e.walletM.Session(e.ctx, "main", func(s *xmr.Sess) error {
		if err := s.Refresh(e.ctx); err != nil {
			return err
		}
		p, err := s.PrepareTransfer(e.ctx, addr, amt)
		if err != nil {
			return err
		}
		return s.Relay(e.ctx, p)
	})
	if err != nil {
		t.Fatal("send xmr:", err)
	}
}

func revFund(t *testing.T, e *Env, a eth.Address) {
	dk, _ := eth.KeyFromHex(deployerPK)
	if _, err := e.eth.SendAndWait(e.ctx, dk, &a, big.NewInt(1e17), nil); err != nil {
		t.Fatal("fund:", err)
	}
}

func getJSONTest(e *Env, url string, out any) error {
	resp, err := http.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(out)
}

// revDriveWarp is drive with a chain-time jump of step seconds per round.
func revDriveWarp(e *Env, what string, maxRounds int, step uint64, cond func() bool, parties ...*Party) {
	for i := 0; i < maxRounds && !cond(); i++ {
		for _, p := range parties {
			p.eng.StepAll(e.ctx)
		}
		e.mineXMR(1)
		e.warp(step)
	}
	if !cond() {
		for _, p := range parties {
			for _, id := range p.eng.IDs() {
				ph, lg, _ := p.eng.Get(id)
				e.t.Logf("%s %s phase=%s log:\n  %s", p.role, id[:8], ph, strings.Join(lg, "\n  "))
			}
		}
		e.t.Fatalf("timeout: %s", what)
	}
}
