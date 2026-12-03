package eth

import (
	"context"
	crand "crypto/rand"
	"encoding/binary"
	"math/big"
)

// Arbitrum charges every transaction for posting its data to Ethereum, and it
// takes that charge out of the gas limit. When Ethereum gas is expensive the
// charge can be several hundred thousand gas, so a fixed limit that was
// "plenty" on a quiet day fails: the node refuses the transaction ("intrinsic
// gas too low"), or it is mined and runs out of gas halfway through.
//
// nodeInterface is Arbitrum's helper contract for asking what that charge is.
var nodeInterface = Address{19: 0xC8}

var selL1Component = selector("gasEstimateL1Component(address,bool,bytes)")

// L1GasComponent asks an Arbitrum node how much gas a transaction to `to` with
// calldata of length dataLen will be charged for its Ethereum data. It sends
// random bytes of the same length, never the real data: claims and refunds carry
// a secret that must not reach the RPC node before the transaction is broadcast.
// It fails on a chain that has no NodeInterface (the caller then keeps its
// fixed limit).
func (c *Client) L1GasComponent(ctx context.Context, to Address, dataLen int) (uint64, error) {
	dummy := make([]byte, dataLen)
	if _, err := crand.Read(dummy); err != nil {
		return 0, err
	}
	pad := (32 - dataLen%32) % 32
	in := append([]byte{}, selL1Component...)
	in = append(in, wAddr(to)...)
	in = append(in, make([]byte, 32)...) // contractCreation = false
	off := make([]byte, 32)
	binary.BigEndian.PutUint64(off[24:], 0x60)
	in = append(in, off...)
	ln := make([]byte, 32)
	binary.BigEndian.PutUint64(ln[24:], uint64(dataLen))
	in = append(in, ln...)
	in = append(in, dummy...)
	in = append(in, make([]byte, pad)...)
	out, err := c.EthCall(ctx, CallMsg{To: &nodeInterface, Data: in})
	if err != nil {
		return 0, err
	}
	if len(out) < 32 {
		return 0, errShortL1
	}
	g := new(big.Int).SetBytes(out[:32])
	if !g.IsUint64() {
		return 0, errShortL1
	}
	return g.Uint64(), nil
}

type l1Err string

func (e l1Err) Error() string { return string(e) }

const errShortL1 = l1Err("NodeInterface returned no gas figure")

// MaxRevealGas caps the limit we will ever sign for a claim or refund.
const MaxRevealGas = 3_000_000

// RevealGasLimit is the gas limit for a transaction that carries a secret: what
// the contract itself uses (execGas) plus twice the Ethereum-data charge, so the
// price can rise a little before the transaction is mined. It is never lower
// than floor, and never asks the node anything about the real calldata.
func (c *Client) RevealGasLimit(ctx context.Context, to Address, dataLen int, execGas, floor uint64) uint64 {
	l1, err := c.L1GasComponent(ctx, to, dataLen)
	if err != nil {
		return floor
	}
	g := execGas + 2*l1 + 20_000
	if g < floor {
		g = floor
	}
	if g > MaxRevealGas {
		g = MaxRevealGas
	}
	return g
}
