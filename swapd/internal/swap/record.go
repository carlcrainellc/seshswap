// Package swap implements both sides of the protocol as restartable state
// machines driven by a watchtower loop (Engine). Every irreversible action is
// persisted as an "intent" (a signed ETH transaction or a signed-but-unrelayed
// Monero transaction) before it is broadcast, so a restart re-broadcasts the
// very same transaction instead of creating a second one.
package swap

import (
	"github.com/carlcrainellc/seshswap/swapd/internal/exitpay"
	"math/big"

	"github.com/carlcrainellc/seshswap/swapd/internal/eth"
	"github.com/carlcrainellc/seshswap/swapd/internal/keys"
	"github.com/carlcrainellc/seshswap/swapd/internal/xmr"
)

type Role string

const (
	Maker Role = "maker" // XMR seller ("Bob"): claims ETH/tokens
	Taker Role = "taker" // ETH/token buyer ("Alice"): locks first, receives XMR
)

type Phase string

// Taker phases
const (
	TNegotiated Phase = "negotiated"
	TLocking    Phase = "locking"
	TLocked     Phase = "locked" // waiting for XMR
	TReadying   Phase = "readying"
	TReady      Phase = "ready"      // waiting for claim
	TCancelling Phase = "cancelling" // cancel intent sent: the maker is frozen; refund follows
	TRefunding  Phase = "refunding"
	TRefunded   Phase = "refunded" // terminal
)

// Maker phases
const (
	MNegotiated Phase = "negotiated" // waiting for taker's lock
	MEthLocked  Phase = "eth_locked"
	MXmrLocking Phase = "xmr_locking"
	MXmrLocked  Phase = "xmr_locked"
	MIntent     Phase = "claim_intent" // claim intent sent (no secret): the taker is frozen
	MClaiming   Phase = "claiming"
	MWaitRefund Phase = "wait_refund" // too late to claim safely
	MClaimed    Phase = "claimed"     // terminal
	MAborted    Phase = "aborted"     // terminal: nothing was locked by us
)

// Shared phases
const (
	PSweeping Phase = "sweeping" // we hold the full Monero key; moving coins to our wallet
	PDone     Phase = "done"     // terminal
	PFailed   Phase = "failed"   // terminal; needs a human
)

func (p Phase) Terminal() bool {
	switch p {
	case TRefunded, MClaimed, MAborted, PDone, PFailed:
		return true
	}
	return false
}

// PendingTx is a signed ETH transaction we intend to broadcast (crash-safe).
type PendingTx struct {
	Kind string   `json:"kind"`
	Raw  string   `json:"raw"`
	Hash eth.Hash `json:"hash"`

	// Reveal transactions (claim, refund) carry our secret in calldata. It is
	// public from the moment the node sees the tx, whether or not it is mined or
	// reverts. These fields stop a crash-and-restart from publishing it too late.
	Reveal    bool   `json:"reveal,omitempty"`
	SafeUntil uint64 `json:"safeUntil,omitempty"` // first broadcast only while chain time < this (deadline - margin)
	Deadline  uint64 `json:"deadline,omitempty"`  // contract deadline; after it the tx can only revert
	Broadcast bool   `json:"broadcast,omitempty"` // a node accepted it at least once
	Nonce     uint64 `json:"nonce,omitempty"`
	Gas       uint64 `json:"gas,omitempty"`    // gas limit signed
	FeeCap    string `json:"feeCap,omitempty"` // decimal wei, for a same-nonce cancel
	TipCap    string `json:"tipCap,omitempty"`
	SentAt    int64  `json:"sentAt,omitempty"` // unix time it was signed (wall clock)
}

// Record is everything a daemon needs to finish (or safely abort) one swap.
// It contains secrets and is only ever stored encrypted.
type Record struct {
	ID      string `json:"id"`
	GasBump int    `json:"gasBump,omitempty"` // times a claim/refund ran out of gas; each doubles the next limit (max 3)
	Role    Role   `json:"role"`
	Phase   Phase  `json:"phase"`
	Created int64  `json:"created"`
	Expires int64  `json:"expires"` // unix; maker aborts if no lock seen by then

	// agreed terms
	Contract  eth.Address  `json:"contract"`
	ChainID   *big.Int     `json:"chainId"`
	Asset     eth.Address  `json:"asset"`
	Value     *big.Int     `json:"value"`
	XMR       uint64       `json:"xmr"` // piconero
	D1        uint64       `json:"d1"`
	D2        uint64       `json:"d2"`
	MinConfs  uint64       `json:"minConfs"` // XMR confirmations before the taker marks ready
	XmrNet    keys.Network `json:"xmrNet"`
	Grace     uint64       `json:"grace"`               // freeze length of an intent (in the Swap struct)
	Premium   *big.Int     `json:"premium,omitempty"`   // taker premium, native coin (in the Swap struct)
	EthConfs  uint64       `json:"ethConfs,omitempty"`  // ETH blocks before a lock/intent counts as final
	BlockSecs uint64       `json:"blockSecs,omitempty"` // Monero mean block time the windows were planned with
	Direction string       `json:"direction,omitempty"` // DirEth2Xmr (default) or DirXmr2Eth: who is the maker

	// xmr2eth only (see reverse.go)
	XmrLockBy    uint64     `json:"xmrLockBy,omitempty"` // seconds after the ETH lock for the taker's XMR to appear
	GasDrip      *big.Int   `json:"gasDrip,omitempty"`   // wei the maker sends the taker's claimer for its claim gas
	DripSent     bool       `json:"dripSent,omitempty"`  // maker: gas drip sent (or not needed)
	DripSends    int        `json:"dripSends,omitempty"`
	SkippedLocks []eth.Hash `json:"skippedLocks,omitempty"` // maker: locks to our claimer that did not match the terms  // maker: gas drip transfers signed so far
	ClaimSignBy  uint64     `json:"claimSignBy,omitempty"`  // xmr2eth claimer: last chain time the claim is still signed (intent deadline - margin)
	DripAmt      *big.Int   `json:"dripAmt,omitempty"`      // maker: wei in the last gas drip signed
	Client       string     `json:"client,omitempty"`       // maker: hashed transport address of the taker (per-taker caps)
	GasWaiting   bool       `json:"gasWaiting,omitempty"`   // taker: claim waits for gas at the claimer address

	// key material (secret)
	MySpend    string `json:"mySpend"`              // scalar hex
	MyView     string `json:"myView"`               // scalar hex
	ClaimerKey string `json:"claimerKey,omitempty"` // claimer: per-swap secp256k1 key (funded only by an xmr2eth gas drip)

	// counterparty / shared
	TheirSpend string      `json:"theirSpend"` // point hex
	TheirView  string      `json:"theirView"`  // scalar hex
	Owner      eth.Address `json:"owner"`      // taker's ETH address
	Claimer    eth.Address `json:"claimer"`
	PayoutTo   eth.Address `json:"payoutTo,omitempty"`
	// ExitPay: the claim buys exit time (PayoutTo is its forwarder address).
	ExitPay       *exitpay.Target `json:"exitPay,omitempty"`
	ExitPayDone   bool            `json:"exitPayDone,omitempty"`
	SharedAddr    string          `json:"sharedAddr"`
	RestoreHeight uint64          `json:"restoreHeight"`
	StartBlock    uint64          `json:"startBlock"` // ETH block at negotiation (log scans start here)

	// on-chain
	Salt     eth.Hash   `json:"salt"`
	Swap     *eth.Swap  `json:"swap,omitempty"`
	SwapID   eth.Hash   `json:"swapId"`
	LockHint eth.Hash   `json:"lockHint,omitempty"`
	Pending  *PendingTx `json:"pending,omitempty"`

	// relayed claim bookkeeping (maker)
	Approved     bool     `json:"approved"`
	RelayTries   int      `json:"relayTries"`
	RelayFeeAsk  *big.Int `json:"relayFeeAsk,omitempty"` // unused: claims are self-relayed; kept so old records load
	IntentTries  int      `json:"intentTries,omitempty"`
	IntentAt     uint64   `json:"intentAt,omitempty"`   // chain time the claim/cancel intent was sent
	CancelFrom   uint64   `json:"cancelFrom,omitempty"` // taker: chain time an early cancel becomes possible (end of the lock-in)
	AckSent      bool     `json:"ackSent,omitempty"`
	RelaySentAt  uint64   `json:"relaySentAt"` // chain time of the last relay submission
	ClaimTxHash  string   `json:"claimTxHash,omitempty"`
	RefundTxHash string   `json:"refundTxHash,omitempty"`

	// monero
	XmrLock       *xmr.Prepared  `json:"xmrLock,omitempty"`
	Sweep         []xmr.Prepared `json:"sweep,omitempty"`
	SweepDest     string         `json:"sweepDest,omitempty"`
	TheirSecret   string         `json:"theirSecret,omitempty"`   // counterparty scalar once revealed
	XmrLockHeight uint64         `json:"xmrLockHeight,omitempty"` // Monero height of the lock tx (for "spendable at")
	SweepHeight   uint64         `json:"sweepHeight,omitempty"`
	XmrSeenConfs  uint64         `json:"xmrSeenConfs,omitempty"` // taker: confirmations so far on the incoming XMR lock
	ReadyMined    bool           `json:"readyMined,omitempty"`   // taker: our setReady was mined with status OK
	XmrSeenTx     string         `json:"xmrSeenTx,omitempty"`    // taker: that lock's tx id (public)
	XmrMinedAmt   uint64         `json:"xmrMinedAmt,omitempty"`  // owner: of that, mined (1+ confirmations)
	XmrSeenAmt    uint64         `json:"xmrSeenAmt,omitempty"`   // owner: XMR seen at the shared address, any confirmations or in the pool

	// SeshRegistry link (maker listed in the registry); nil = unlisted maker
	Registry *RegLink `json:"registry,omitempty"`

	MakerURL string   `json:"makerUrl,omitempty"` // taker: where to send the optional lock hint
	LockTx   eth.Hash `json:"lockTx,omitempty"`

	// taker: our own lock, read back from the chain, did not match what we meant
	// to lock. We then never mark it ready; we only refund.
	LockMismatch string `json:"lockMismatch,omitempty"`

	// SecretsWiped: the swap finished and its key material moved to the
	// "keys-<id>" store entry (see Engine.retire).
	SecretsWiped bool `json:"secretsWiped,omitempty"`

	Log []string `json:"log"`
}

func (r *Record) name() string { return "swap-" + r.ID }

// SwapSecrets is the key material of a finished swap, kept in its own
// encrypted store entry ("keys-<id>") after the record drops it.
type SwapSecrets struct {
	MySpend     string `json:"mySpend,omitempty"`
	MyView      string `json:"myView,omitempty"`
	ClaimerKey  string `json:"claimerKey,omitempty"`
	TheirSecret string `json:"theirSecret,omitempty"`
}

func (r *Record) secrets() SwapSecrets {
	return SwapSecrets{MySpend: r.MySpend, MyView: r.MyView, ClaimerKey: r.ClaimerKey, TheirSecret: r.TheirSecret}
}

// wipeSecrets drops the record's key material. Go strings cannot be
// overwritten, so this only drops the references; the memory is reused once
// the garbage collector frees it. Scalars and keys decoded from these strings
// are zeroed where they are used.
func (r *Record) wipeSecrets() {
	r.MySpend, r.MyView, r.ClaimerKey, r.TheirSecret = "", "", "", ""
	if r.Pending != nil && r.Pending.Reveal {
		r.Pending.Raw = ""
	}
	r.SecretsWiped = true
}
