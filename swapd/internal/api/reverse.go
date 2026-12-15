package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"time"

	"github.com/carlcrainellc/seshswap/swapd/internal/eth"
	"github.com/carlcrainellc/seshswap/swapd/internal/keys"
	"github.com/carlcrainellc/seshswap/swapd/internal/swap"
	"github.com/carlcrainellc/seshswap/swapd/internal/xmr"
)

// ReverseOffer is the maker's xmr2eth side: it buys XMR for the offer's asset.
// The maker is the contract owner and locks first; the taker locks XMR.
//
// The taker holds a free option here (it may never lock XMR, leaving the
// maker's funds locked until it cancels), so the limits are tighter than on
// the eth2xmr side and every swap pays the maker's gas.
type ReverseOffer struct {
	// PicoPerUnit: piconero the taker sends per 1e18 base units of the asset.
	// Without a price oracle this static rate is used as is; with one, it is
	// filled in from the live rate plus SpreadBps.
	PicoPerUnit *big.Int `json:"picoPerUnit"`
	Min         *big.Int `json:"min"`
	Max         *big.Int `json:"max"`
	SpreadBps   uint64   `json:"spreadBps"` // added to the market rate (the taker sends more XMR)
	TTL         int64    `json:"ttl"`       // quote lifetime, seconds (default 120)
	D1          uint64   `json:"d1"`        // floors for the windows
	D2          uint64   `json:"d2"`
	MinConfs    uint64   `json:"minConfs"`
	MaxConfs    uint64   `json:"maxConfs,omitempty"`
	// XmrLockBy: seconds after the maker's lock for the taker's XMR to show
	// up at the shared address; later, the maker cancels. At least the
	// contract's lock-in plus 5 minutes (default swap.DefaultXmrLockWindow).
	XmrLockBy uint64 `json:"xmrLockBy"`
	// MaxPerTaker caps the asset value in unfinished reverse swaps for one
	// client (transport address); default Max.
	MaxPerTaker *big.Int `json:"maxPerTaker,omitempty"`
	// MaxExposure caps the asset value in unfinished reverse swaps in total;
	// default DefaultReverseExposureSwaps × Max.
	MaxExposure *big.Int `json:"maxExposure,omitempty"`
	// MaxUnfunded caps reverse swaps whose XMR has not been seen yet
	// (default DefaultReverseUnfunded).
	MaxUnfunded int `json:"maxUnfunded,omitempty"`
	// GasPico prices the maker's gas in piconero when there is no price
	// oracle and the asset is a token. 0 = derive from the oracle or rate.
	GasPico uint64 `json:"gasPico,omitempty"`
}

// Check refuses a reverse offer that can't be used. hasOracle: the maker
// prices from a live oracle.
func (o *ReverseOffer) Check(asset eth.Address, hasOracle bool) error {
	switch {
	case o.Min == nil || o.Max == nil || o.Min.Sign() <= 0 || o.Min.Cmp(o.Max) > 0:
		return errors.New("reverse: min and max are required, with 0 < min <= max")
	case o.XmrLockBy != 0 && o.XmrLockBy < eth.LockIn+swap.ReverseLockMargin:
		return fmt.Errorf("reverse: xmrLockBy must be at least %d s", eth.LockIn+swap.ReverseLockMargin)
	case o.SpreadBps >= 10000:
		return errors.New("reverse: spreadBps must be under 10000")
	case !hasOracle && (o.PicoPerUnit == nil || o.PicoPerUnit.Sign() <= 0):
		return errors.New("reverse: picoPerUnit is required without a price oracle")
	case !hasOracle && !asset.IsZero() && o.GasPico == 0:
		return errors.New("reverse: a token offer without a price oracle needs gasPico")
	}
	return nil
}

const (
	DefaultReverseTTL           = 120
	DefaultReverseExposureSwaps = 2
	DefaultReverseUnfunded      = 2
)

// Gas the maker pays in a reverse swap (execution; the Ethereum data charge
// on Arbitrum is added from the node). The quote charges the larger of the
// completed path (lock, gas drip, setReady) and the cancelled one (lock,
// cancel intent, refund), plus the drip itself.
const (
	gasRevLock     = 150_000
	gasRevApprove  = 60_000
	gasRevReady    = 60_000
	gasRevTransfer = 21_000
	gasRevCancel   = 70_000
	gasRevRefund   = 200_000
)

// ReverseTerms are what the maker agrees to for an xmr2eth swap of Value.
type ReverseTerms struct {
	Direction     string   `json:"direction"`
	Value         *big.Int `json:"value"` // asset base units the taker receives
	XMR           uint64   `json:"xmr"`   // piconero the taker must lock (rate plus gas)
	PicoPerUnit   *big.Int `json:"picoPerUnit"`
	MarketPerUnit *big.Int `json:"marketPerUnit,omitempty"`
	SpreadBps     uint64   `json:"spreadBps,omitempty"`
	GasWei        *big.Int `json:"gasWei"`  // maker's gas for this swap, including the drip
	GasPico       uint64   `json:"gasPico"` // the same in piconero (included in XMR)
	GasDrip       *big.Int `json:"gasDrip"` // wei sent to the taker's claimer for its claim
	D1            uint64   `json:"d1"`
	D2            uint64   `json:"d2"`
	MinConfs      uint64   `json:"minConfs"`
	Grace         uint64   `json:"grace"`
	XmrLockBy     uint64   `json:"xmrLockBy"`
	Expires       int64    `json:"expires"`
	BlockSecs     uint64   `json:"blockSecs"`
	// Estimates (seconds from the swap request): the maker's lock is final,
	// the XMR is confirmed and the swap is ready, and the taker's claim is in.
	EstLockSecs  uint64 `json:"estLockSecs"`
	EstReadySecs uint64 `json:"estReadySecs"`
	EstDoneSecs  uint64 `json:"estDoneSecs"`
}

func (m *Maker) reverseLockBy() uint64 {
	w := m.Offer.Reverse.XmrLockBy
	if w == 0 {
		w = swap.DefaultXmrLockWindow
	}
	return max(w, eth.LockIn+swap.ReverseLockMargin)
}

// reverseRate is piconero per 1e18 base units the taker must send.
func (m *Maker) reverseRate() (ppu, market *big.Int, bps uint64, err error) {
	o := m.Offer.Reverse
	if m.Oracle == nil {
		if o.PicoPerUnit == nil || o.PicoPerUnit.Sign() <= 0 {
			return nil, nil, 0, errors.New("no reverse rate configured")
		}
		return o.PicoPerUnit, nil, 0, nil
	}
	mid, err := m.marketPerUnit()
	if err != nil {
		return nil, nil, 0, err
	}
	if o.SpreadBps >= 10000 {
		return nil, nil, 0, errors.New("spread must be under 100%")
	}
	ppu = new(big.Int).Mul(mid, big.NewInt(int64(10000+o.SpreadBps)))
	ppu.Div(ppu, big.NewInt(10000))
	return ppu, mid, o.SpreadBps, nil
}

// reverseGas is the maker's gas for one reverse swap in wei and piconero.
func (m *Maker) reverseGas(ctx context.Context, mid *big.Int) (wei, drip *big.Int, pico uint64, err error) {
	c := m.Engine.K.C
	_, cap, err := c.Fees(ctx)
	if err != nil {
		return nil, nil, 0, err
	}
	lock := uint64(gasRevLock)
	if !m.Offer.Asset.IsZero() {
		lock += gasRevApprove
	}
	units := lock + max(gasRevReady+gasRevTransfer, gasRevCancel+gasRevRefund)
	if l1, err := c.L1GasComponent(ctx, m.Engine.K.Addr, 600); err == nil {
		units += 3 * l1 // three contract calls with about this much data each
	}
	reserve, err := swap.ClaimReserve(ctx, c, m.Engine.K.Addr)
	if err != nil {
		return nil, nil, 0, err
	}
	drip = swap.DripCeiling(reserve) // signed; the usual amount sent is lower and is what the quote prices
	wei = new(big.Int).Mul(cap, new(big.Int).SetUint64(units))
	wei.Add(wei, swap.DripFor(reserve))
	var p *big.Int
	switch {
	case m.Oracle != nil:
		snap, err := m.Oracle.Current()
		if err != nil {
			return nil, nil, 0, err
		}
		f := new(big.Float).Mul(new(big.Float).SetInt(wei), big.NewFloat(snap.XmrPerEth()*1e12/1e18))
		p, _ = f.Int(nil)
	case m.Offer.Asset.IsZero() && mid != nil:
		p = new(big.Int).Div(new(big.Int).Mul(wei, mid), one18)
	case m.Offer.Reverse.GasPico > 0:
		p = new(big.Int).SetUint64(m.Offer.Reverse.GasPico)
	default:
		return nil, nil, 0, errors.New("can't price gas for a token offer without a price oracle (set reverse.gasPico)")
	}
	if !p.IsUint64() {
		return nil, nil, 0, errors.New("gas cost out of range")
	}
	return wei, drip, p.Uint64() + 1, nil
}

// reverseQuote computes the binding terms of an xmr2eth swap for value.
func (m *Maker) reverseQuote(ctx context.Context, value *big.Int, want uint64) (*ReverseTerms, error) {
	o := m.Offer.Reverse
	if o == nil {
		return nil, errors.New("this maker does not buy XMR")
	}
	if value == nil || o.Min == nil || o.Max == nil || value.Cmp(o.Min) < 0 || value.Cmp(o.Max) > 0 {
		return nil, errors.New("amount outside the offer")
	}
	ppu, market, bps, err := m.reverseRate()
	if err != nil {
		return nil, fmt.Errorf("not quoting: %w", err)
	}
	x := new(big.Int).Mul(value, ppu)
	x.Div(x, one18)
	if x.Sign() <= 0 || !x.IsUint64() {
		return nil, errors.New("amount too small")
	}
	mid := market
	if mid == nil {
		mid = ppu
	}
	gasWei, drip, gasPico, err := m.reverseGas(ctx, mid)
	if err != nil {
		return nil, fmt.Errorf("not quoting: %w", err)
	}
	if x.Uint64() > math.MaxUint64-gasPico {
		return nil, errors.New("amount too large")
	}
	xmrAmt := x.Uint64() + gasPico
	pol := m.Engine.Policy
	maxConfs := o.MaxConfs
	if maxConfs == 0 {
		maxConfs = swap.XmrConfMax
	}
	if want > maxConfs {
		return nil, fmt.Errorf("this maker waits for at most %d Monero confirmations; you asked for %d", maxConfs, want)
	}
	confs := max(o.MinConfs, swap.XmrConfs(xmrAmt, m.Engine.ReorgDepth(ctx)), want)
	bs, err := m.Engine.BlockSecs(ctx)
	if err != nil {
		return nil, err
	}
	lockBy := m.reverseLockBy()
	d1, d2 := swap.Windows(confs, bs, pol)
	// The taker's XMR may arrive as late as lockBy and still needs its
	// confirmations before our cancel point t1 - 2*margin.
	d1 = max(d1, o.D1, lockBy+swap.ConfirmSecs(confs, bs)+2*pol.Margin)
	d2 = max(d2, o.D2)
	ttl := o.TTL
	if ttl <= 0 {
		ttl = DefaultReverseTTL
	}
	ethFinal := 60 + 2*pol.EthConfs
	return &ReverseTerms{Direction: swap.DirXmr2Eth, Value: value, XMR: xmrAmt, PicoPerUnit: ppu, MarketPerUnit: market, SpreadBps: bps,
		GasWei: gasWei, GasPico: gasPico, GasDrip: drip, D1: d1, D2: d2, MinConfs: confs, Grace: swap.Grace(pol),
		XmrLockBy: lockBy, Expires: time.Now().Unix() + ttl, BlockSecs: bs,
		EstLockSecs:  ethFinal,
		EstReadySecs: ethFinal + 120 + (confs+1)*bs,
		EstDoneSecs:  ethFinal + 120 + (confs+1)*bs + 2*ethFinal,
	}, nil
}

// clientID hashes a transport address so per-taker caps can be kept without
// storing the address itself.
func clientID(client string) string {
	h := sha256.Sum256([]byte("seshswap-client|" + client))
	return hex.EncodeToString(h[:8])
}

func (m *Maker) checkReverseLimits(value *big.Int, client string) error {
	o := m.Offer.Reverse
	total, per, unfunded := m.Engine.ReverseExposure(m.Offer.Asset)
	maxUnf := o.MaxUnfunded
	if maxUnf == 0 {
		maxUnf = DefaultReverseUnfunded
	}
	if unfunded >= maxUnf {
		return fmt.Errorf("maker has too many swaps waiting for XMR (%d); try again shortly", unfunded)
	}
	maxTotal := o.MaxExposure
	if maxTotal == nil || maxTotal.Sign() == 0 {
		maxTotal = new(big.Int).Mul(o.Max, big.NewInt(DefaultReverseExposureSwaps))
	}
	if new(big.Int).Add(total, value).Cmp(maxTotal) > 0 {
		return errors.New("maker exposure limit reached for buying XMR")
	}
	maxPer := o.MaxPerTaker
	if maxPer == nil || maxPer.Sign() == 0 {
		maxPer = o.Max
	}
	cur := per[client]
	if cur == nil {
		cur = new(big.Int)
	}
	if new(big.Int).Add(cur, value).Cmp(maxPer) > 0 {
		return errors.New("per-taker limit reached; finish your open swap first")
	}
	return nil
}

// newReverseSwap handles POST /v1/swaps with direction xmr2eth. The maker
// becomes the owner: it saves the record and its engine locks the funds with
// the taker's claimer address on its next step.
func (m *Maker) newReverseSwap(ctx context.Context, q *SwapRequest, client string) (*SwapResponse, error) {
	o := m.Offer.Reverse
	if o == nil {
		return nil, errors.New("this maker does not buy XMR")
	}
	if !sessionRe.MatchString(q.Session) {
		return nil, errors.New("bad session id")
	}
	if q.Asset != m.Offer.Asset || q.Value == nil {
		return nil, errors.New("asset or amount outside the offer")
	}
	if q.Claimer.IsZero() {
		return nil, errors.New("missing claimer address")
	}
	if m.Engine.EthKey == nil {
		return nil, errors.New("maker has no ETH key to lock with")
	}
	theirSpend, err := keys.PointFromHex(q.SpendPub)
	if err != nil {
		return nil, fmt.Errorf("spend key: %w", err)
	}
	if err := keys.Verify(theirSpend, pokCtx(q.Session, "taker"), q.Proof); err != nil {
		return nil, err
	}
	theirView, err := keys.ScalarFromHex(q.ViewShare)
	if err != nil {
		return nil, fmt.Errorf("view share: %w", err)
	}
	terms, err := m.reverseQuote(ctx, q.Value, q.MinConfs)
	if err != nil {
		m.count("quote_rejected")
		return nil, err
	}
	cid := clientID(client)
	if err := m.checkReverseLimits(q.Value, cid); err != nil {
		m.count("quote_rejected")
		return nil, err
	}
	// funds: the lock, every reverse lock not yet sent, and the gas
	owner := m.Engine.EthKey.Address()
	heldWei, heldTok, _ := m.Engine.TakerHeld()
	needWei := new(big.Int).Add(heldWei, terms.GasWei)
	c := m.Engine.K.C
	if m.Offer.Asset.IsZero() {
		needWei.Add(needWei, q.Value)
	} else {
		tb, err := eth.TokenBalance(ctx, c, m.Offer.Asset, owner)
		if err != nil {
			return nil, err
		}
		needTok := new(big.Int).Add(q.Value, heldTok[m.Offer.Asset])
		if tb.Cmp(needTok) < 0 {
			m.count("quote_rejected")
			return nil, errors.New("maker does not have enough funds right now")
		}
	}
	if bal, err := c.Balance(ctx, owner); err != nil {
		return nil, err
	} else if bal.Cmp(needWei) < 0 {
		m.count("quote_rejected")
		return nil, errors.New("maker does not have enough funds right now")
	}
	var height uint64
	if err := m.Engine.Wallet.Session(ctx, m.Engine.MainWal, func(s *xmr.Sess) error {
		h, err := s.Height(ctx)
		height = h
		return err
	}); err != nil {
		return nil, err
	}
	head, err := c.Head(ctx)
	if err != nil {
		return nil, err
	}
	mySpend, err := keys.RandomScalar()
	if err != nil {
		return nil, err
	}
	myView, err := keys.RandomScalar()
	if err != nil {
		return nil, err
	}
	sh, err := keys.SharedAddress(m.Offer.XmrNet, theirSpend, mySpend.Public(), theirView, myView)
	if err != nil {
		return nil, err
	}
	proof, err := keys.Prove(mySpend, pokCtx(q.Session, "maker"))
	if err != nil {
		return nil, err
	}
	var salt eth.Hash
	if _, err := rand.Read(salt[:]); err != nil {
		return nil, err
	}
	rh := uint64(0)
	if height > 10 {
		rh = height - 10
	}
	rec := &swap.Record{
		ID: q.Session, Role: swap.Taker, Phase: swap.TNegotiated, Created: time.Now().Unix(), Expires: terms.Expires,
		Contract: m.Offer.Contract, ChainID: m.Offer.ChainID, Asset: m.Offer.Asset, Value: q.Value, XMR: terms.XMR,
		D1: terms.D1, D2: terms.D2, MinConfs: terms.MinConfs, XmrNet: m.Offer.XmrNet, BlockSecs: terms.BlockSecs,
		Grace: terms.Grace, Premium: new(big.Int), EthConfs: m.Engine.Policy.EthConfs, Direction: swap.DirXmr2Eth,
		XmrLockBy: terms.XmrLockBy, GasDrip: terms.GasDrip, Client: cid,
		MySpend: mySpend.Hex(), MyView: myView.Hex(), TheirSpend: theirSpend.Hex(), TheirView: theirView.Hex(),
		Owner: owner, Claimer: q.Claimer, SharedAddr: sh.Address, Salt: salt,
		RestoreHeight: rh, StartBlock: head.Number,
	}
	if err := m.Engine.Add(rec); err != nil { // secrets on disk before we answer
		return nil, err
	}
	resp := &SwapResponse{ID: rec.ID, SpendPub: mySpend.Public().Hex(), ViewShare: myView.Hex(), Proof: proof,
		Claimer: q.Claimer, XMR: terms.XMR, D1: rec.D1, D2: rec.D2, MinConfs: rec.MinConfs,
		RestoreHeight: rh, StartBlock: head.Number, Expires: rec.Expires, Grace: rec.Grace, Premium: new(big.Int),
		Direction: swap.DirXmr2Eth, Owner: owner, XmrLockBy: terms.XmrLockBy, GasDrip: terms.GasDrip}
	if m.Identity != nil {
		resp.MakerID = m.Identity.ID()
		resp.Sig = hex.EncodeToString(ed25519.Sign(m.Identity.Key, reverseQuoteBytes(resp, q.Value)))
	}
	m.count("swaps_accepted_xmr2eth")
	return resp, nil
}

func reverseQuoteBytes(r *SwapResponse, value *big.Int) []byte {
	b := []byte("xmrswap-quote-xmr2eth-v1|" + r.ID + "|")
	b = append(b, r.Claimer[:]...)
	b = append(b, r.Owner[:]...)
	drip := r.GasDrip
	if drip == nil {
		drip = new(big.Int)
	}
	b = append(b, []byte(value.String()+"|"+drip.String()+"|")...)
	for _, x := range []uint64{r.XMR, r.D1, r.D2, r.MinConfs, r.Grace, uint64(r.Expires), r.XmrLockBy} {
		b = binary.BigEndian.AppendUint64(b, x)
	}
	return b
}

func verifyReverseQuote(r *SwapResponse, value *big.Int) error {
	pub, err := hex.DecodeString(r.MakerID)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return errors.New("bad maker id")
	}
	sig, err := hex.DecodeString(r.Sig)
	if err != nil || !ed25519.Verify(pub, reverseQuoteBytes(r, value), sig) {
		return errors.New("quote signature does not verify")
	}
	return nil
}

// ---------------------------------------------------------------- taker client

// ReverseParams are the xmr2eth taker's own limits.
type ReverseParams struct {
	MakerURL string
	Value    *big.Int    // asset base units we want to receive
	MaxXMR   uint64      // refuse to lock more than this (piconero)
	PayoutTo eth.Address // where the claim pays
	MinConfs uint64      // ask for at least this many confirmations (0 = maker's)
	MaxConfs uint64      // refuse more than this (0 = swap.XmrConfMax)
	MaxD1    uint64      // refuse a longer wait before we may claim on our own (0 = 8 h)
	MinD2    uint64      // our claim window (0 = 2 × margin)
	MaxGrace uint64      // 0 = 12 h
	MakerID  string      // if set, the answer must be signed by this maker
	HTTP     *http.Client
}

// GetReverseQuote asks a maker for xmr2eth terms.
func GetReverseQuote(ctx context.Context, c *http.Client, makerURL string, value *big.Int, minConfs uint64) (*ReverseTerms, error) {
	if c == nil {
		c = httpClient(60 * time.Second)
	}
	q := url.Values{"direction": {swap.DirXmr2Eth}, "value": {value.String()}}
	if minConfs > swap.XmrConfFloor {
		q.Set("minConfs", fmt.Sprint(minConfs))
	}
	var t ReverseTerms
	if err := getJSON(ctx, c, makerURL+"/v1/quote?"+q.Encode(), &t); err != nil {
		return nil, err
	}
	if t.Direction != swap.DirXmr2Eth {
		return nil, errors.New("maker does not support selling XMR (xmr2eth)")
	}
	return &t, nil
}

// CheckReverseTerms runs the xmr2eth taker's checks on a maker's answer and
// returns the confirmations the maker will wait for.
func CheckReverseTerms(e *swap.Engine, p ReverseParams, xmrAmt, d1, d2, minConfs, grace, lockBy uint64) error {
	maxConfs := p.MaxConfs
	if maxConfs == 0 {
		maxConfs = swap.XmrConfMax
	}
	maxD1 := p.MaxD1
	if maxD1 == 0 {
		maxD1 = 8 * 3600
	}
	minD2 := max(p.MinD2, 2*e.Policy.Margin)
	maxGrace := p.MaxGrace
	if maxGrace == 0 {
		maxGrace = 12 * 3600
	}
	minGrace := max(e.Policy.MinGrace, swap.ContractMinGrace)
	switch {
	case p.MaxXMR != 0 && xmrAmt > p.MaxXMR:
		return TermsError{fmt.Sprintf("maker wants %d piconero, above our limit %d", xmrAmt, p.MaxXMR)}
	case minConfs < swap.XmrConfFloor || minConfs > maxConfs || minConfs < p.MinConfs:
		return TermsError{fmt.Sprintf("unacceptable confirmation count %d", minConfs)}
	case d1 > maxD1:
		return TermsError{fmt.Sprintf("maker's t1 (%d s) is longer than we accept (%d s)", d1, maxD1)}
	case d2 < minD2:
		return TermsError{fmt.Sprintf("claim window %d s shorter than our minimum %d s", d2, minD2)}
	case grace < minGrace || grace > maxGrace:
		return TermsError{fmt.Sprintf("intent freeze %ds outside our range [%d, %d]", grace, minGrace, maxGrace)}
	case lockBy < eth.LockIn+swap.ReverseLockMargin || lockBy >= d1:
		return TermsError{fmt.Sprintf("XMR lock window %d s is unusable", lockBy)}
	}
	return nil
}

// TakeReverse negotiates an xmr2eth swap: we sell XMR for the maker's asset.
// The maker locks first (with our fresh claimer address); our engine then
// locks the XMR, claims once the maker marks ready, and the maker sweeps.
func TakeReverse(ctx context.Context, e *swap.Engine, p ReverseParams) (*swap.Record, error) {
	c := p.HTTP
	if c == nil {
		c = httpClient(60 * time.Second)
	}
	var o Offer
	if err := getJSON(ctx, c, p.MakerURL+"/v1/offer", &o); err != nil {
		return nil, err
	}
	if o.Contract != e.K.Addr || o.ChainID.Cmp(e.K.ChainID) != 0 {
		return nil, errors.New("maker uses a different contract or chain than ours")
	}
	if o.XmrNet != e.XmrNet {
		return nil, errors.New("maker is on a different Monero network")
	}
	if o.Reverse == nil {
		return nil, errors.New("this maker does not buy XMR")
	}
	if p.PayoutTo.IsZero() {
		return nil, errors.New("no payout address")
	}
	q, err := GetReverseQuote(ctx, c, p.MakerURL, p.Value, p.MinConfs)
	if err != nil {
		return nil, err
	}
	if err := CheckReverseTerms(e, p, q.XMR, q.D1, q.D2, q.MinConfs, q.Grace, q.XmrLockBy); err != nil {
		return nil, err
	}
	// We must be able to lock the XMR at once: the maker cancels if it is not
	// visible within the lock window.
	var unlocked, height uint64
	if err := e.Wallet.Session(ctx, e.MainWal, func(s *xmr.Sess) error {
		if err := s.Refresh(ctx); err != nil {
			return err
		}
		_, u, err := s.Balance(ctx)
		unlocked = u
		if err != nil {
			return err
		}
		height, err = s.Height(ctx)
		return err
	}); err != nil {
		return nil, err
	}
	if unlocked < q.XMR+q.XMR/100+xmrFeeReserve {
		return nil, fmt.Errorf("not enough unlocked XMR: need %d piconero plus fees, have %d", q.XMR, unlocked)
	}
	sb := make([]byte, 16)
	if _, err := rand.Read(sb); err != nil {
		return nil, err
	}
	session := hex.EncodeToString(sb)
	mySpend, err := keys.RandomScalar()
	if err != nil {
		return nil, err
	}
	myView, err := keys.RandomScalar()
	if err != nil {
		return nil, err
	}
	proof, err := keys.Prove(mySpend, pokCtx(session, "taker"))
	if err != nil {
		return nil, err
	}
	claimer, err := eth.NewKey() // fresh per swap; funded only by the maker's gas drip
	if err != nil {
		return nil, err
	}
	head, err := e.K.C.Head(ctx) // before the request: the maker's lock comes after it
	if err != nil {
		return nil, err
	}
	req := SwapRequest{Session: session, Direction: swap.DirXmr2Eth, Asset: o.Asset, Value: p.Value, Claimer: claimer.Address(),
		SpendPub: mySpend.Public().Hex(), ViewShare: myView.Hex(), Proof: proof}
	if p.MinConfs > swap.XmrConfFloor {
		req.MinConfs = p.MinConfs
	}
	var resp SwapResponse
	if err := postJSON(ctx, c, p.MakerURL+"/v1/swaps", req, &resp); err != nil {
		return nil, err
	}
	theirSpend, err := keys.PointFromHex(resp.SpendPub)
	if err != nil {
		return nil, fmt.Errorf("maker spend key: %w", err)
	}
	if err := keys.Verify(theirSpend, pokCtx(session, "maker"), resp.Proof); err != nil {
		return nil, fmt.Errorf("maker proof: %w", err)
	}
	theirView, err := keys.ScalarFromHex(resp.ViewShare)
	if err != nil {
		return nil, err
	}
	if err := CheckReverseTerms(e, p, resp.XMR, resp.D1, resp.D2, resp.MinConfs, resp.Grace, resp.XmrLockBy); err != nil {
		return nil, err
	}
	switch {
	case resp.ID != session:
		return nil, errors.New("maker changed the session id")
	case resp.Direction != swap.DirXmr2Eth:
		return nil, errors.New("maker answered for a different direction")
	case resp.Claimer != claimer.Address():
		return nil, errors.New("maker changed our claimer address")
	case resp.Owner.IsZero():
		return nil, errors.New("no owner address")
	case resp.XMR > q.XMR+q.XMR/50:
		return nil, fmt.Errorf("maker asks %d piconero, more than its quote (%d)", resp.XMR, q.XMR)
	case resp.Premium != nil && resp.Premium.Sign() != 0:
		return nil, errors.New("a reverse swap carries no premium")
	}
	if resp.Sig != "" || p.MakerID != "" {
		if err := verifyReverseQuote(&resp, p.Value); err != nil {
			return nil, err
		}
		if p.MakerID != "" && resp.MakerID != p.MakerID {
			return nil, errors.New("quote signed by a different maker than the one we pinned")
		}
	}
	sh, err := keys.SharedAddress(e.XmrNet, mySpend.Public(), theirSpend, myView, theirView)
	if err != nil {
		return nil, err
	}
	rh := resp.RestoreHeight
	if height > 10 && height-10 < rh {
		rh = height - 10
	}
	rec := &swap.Record{
		ID: session, Role: swap.Maker, Phase: swap.MNegotiated, Created: time.Now().Unix(),
		Expires:  resp.Expires + 300, // the maker locks at once; allow for a slow chain
		Contract: e.K.Addr, ChainID: e.K.ChainID, Asset: o.Asset, Value: p.Value, XMR: resp.XMR,
		D1: resp.D1, D2: resp.D2, MinConfs: resp.MinConfs, XmrNet: e.XmrNet, Grace: resp.Grace, Premium: new(big.Int),
		Direction: swap.DirXmr2Eth, XmrLockBy: resp.XmrLockBy, GasDrip: resp.GasDrip,
		MySpend: mySpend.Hex(), MyView: myView.Hex(), ClaimerKey: claimer.Hex(),
		TheirSpend: theirSpend.Hex(), TheirView: theirView.Hex(), Owner: resp.Owner,
		Claimer: claimer.Address(), PayoutTo: p.PayoutTo, SharedAddr: sh.Address,
		RestoreHeight: rh, StartBlock: head.Number, MakerURL: p.MakerURL,
	}
	if bs, err := e.BlockSecs(ctx); err == nil {
		rec.BlockSecs = bs
	}
	if err := e.Add(rec); err != nil {
		return nil, err
	}
	return rec, nil
}

// xmrFeeReserve is kept back for the Monero network fee of the lock.
const xmrFeeReserve = 1_000_000_000 // 0.001 XMR
