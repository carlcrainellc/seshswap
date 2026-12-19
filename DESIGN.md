# ETH/ERC-20 ⇄ XMR atomic swap — v3 design

v3 builds on v2 (sections 1–11, updated where v3 changed them) and adds the
two-step "freeze, then reveal" claim and cancel (§12), the taker premium against
the free option (§13), an always-on maker service (§14), the confirmation and
timing policy (§9, §15), and the reverse direction, XMR to ETH (§16). The
contract is a new one, `XmrSwapV3.sol`; `XmrSwapV2.sol` and its tests are kept
unchanged.

The desktop wallet ([docs/WALLET.md](docs/WALLET.md)) is the UI: it runs the
swap daemon and talks to makers directly or over Session Router. Exits
([docs/EXITS.md](docs/EXITS.md)) are a paid feature on top of it, testnet only:
the wallet rents a Session Router exit by the hour.

> Testnet only (Arbitrum Sepolia or Sepolia, Monero stagenet). Not audited. No real money.

## Goal
The safest practical way for someone holding ETH or a token (USDC etc.) to buy
XMR from someone holding XMR, with no middleman, no custody and low fees. The
XMR seller needs only a little ETH for gas: relayers submit its intents for
free, and it submits its own claim.

## What we learned from earlier projects
| Project | Lesson |
|---|---|
| AthanorLabs (archived) | Protocol is sound, but ~$11 mainnet gas, ~40 min, no liquidity, and the ETH side couldn't be an automated market maker (gas griefing). |
| MoneroSwap (hbs, Gnosis) | Cheap chains matter; a simple contract is easier to trust. |
| eigenwallet / COMIT (BTC-XMR) | Liquidity comes from always-on **makers** (the "ASB") that quote and swap automatically. Watchtower-style daemons with saved state are what make it usable. |
| Silo (Solana) | Checks Monero (ed25519) keys **on-chain**, so no cross-curve proof is needed. |

## Choices (and why)

### 1. Check the Monero key on-chain instead of a cross-curve proof
Options:
* **A. secp256k1 `ecrecover` trick + cross-curve DLEq proof** (AthanorLabs, v1 prototype). ~4k gas to check, but safety depends on an unaudited DLEq library (go-dleq, LGPL) and a ~1–2 kB proof exchanged off-chain. A bug there loses funds silently.
* **B. Verify ed25519 directly in Solidity.** The contract stores each party's Monero key share (a public ed25519 point) and checks `secret·B == point` when the secret is revealed. No DLEq, no second curve, no proof library. Costs ~94k gas per check.
* **C. Adaptor signatures** (Gugger paper). Needs ECDSA adaptor signatures plus DLEq again; more moving parts for Ethereum, which already has programmable timelocks.

**Pick B.** On the target chains (Base, Arbitrum, Optimism, Gnosis) execution gas is cheap, so ~94k extra gas costs a fraction of a cent, while removing the single riskiest dependency. The scalar multiplication is written from the curve definition (two 15-entry precomputed tables, extended coordinates, MODEXP precompile for the one inversion), checked against `filippo.io/edwards25519` with fixed vectors and differential fuzzing. On Ethereum mainnet option A would be cheaper; we don't target mainnet.

### 2. One contract, many swaps, minimal storage
Each swap is one status slot (stage, a 64-bit deadline, and the premium recipient — v2 used one byte) keyed by `keccak256(params)`; the parameters live in the `Locked` event and in calldata. No admin, no upgrade key, no fees to the contract, no owner. Same address can serve everyone on a chain.

### 3. Exclusive windows (why they never overlap)
v3 splits every secret-revealing action into two steps: first a notice *without*
the secret (an "intent"), then the reveal inside a freeze that the notice starts
(details in §12). The windows for the notices:

| Time | Alice (ETH side) | Bob (XMR side) |
|---|---|---|
| lock → t1, not ready | may mark ready, or send a **cancel intent** | — |
| ready → t2 | — | may send a **claim intent** |
| t1 → t2 (even if not ready) | — | may send a **claim intent** |
| after a claim intent, until its deadline | frozen | may reveal (claim) |
| after a cancel intent, until its deadline | may reveal (refund) | frozen |
| after t2 with no claim intent, or after an unrevealed intent expires | may refund | — |

At any moment **at most one person can act** (a fuzz test checks this for every second of a swap's life). This matters because both actions publish a key share: if both were allowed at once, whoever saw the other's transaction in the mempool could submit theirs too and end up knowing both halves. We considered letting Bob claim after t2 "until Alice refunds" (to rescue a late Bob), but it lets Bob front-run Alice's refund, so we rejected it.

**A secret is public the moment its transaction is broadcast.** A claim or refund that is censored, delayed past its deadline, or reverts still exposes the key share: reverted transactions are on-chain with their calldata, and pending ones sit in the mempool. Nothing in the contract can make it private again. So:

* **Contract floor:** each window (`d1`, `d2`) must be at least 30 minutes (`MIN_D1`, `MIN_D2`), so a swap with a 1-second window can't be created.
* **Daemon margin (the real protection):** `swapd` never *signs* a claim or refund unless more than `margin` of its window is left (default 30 min; on Arbitrum, whose sequencer may skew timestamps by up to ~1 h, `swapd` uses 1 h automatically). In v3 the window for a reveal is the freeze started by the party's own intent (default 6 h), not t1/t2, so the margin is easy to meet. A refund after which the other side can never act again (a final block is past t2 with no claim intent, or the maker's intent expired) has no deadline. Time is always the chain's block timestamp, never the local clock.
* **Finality before revealing (new in v3):** a daemon reveals only after its own intent is final (on Arbitrum: at or below the RPC's `safe` head, i.e. posted to L1; elsewhere, or if the node has no safe head: `ethConfs` blocks deep), and a late refund only once a block `ethConfs` deep has a timestamp past t2 (or past the expired intent's deadline). Otherwise a short reorg could remove the intent, or bring back a moment at which the other side could still act, after the secret is public.
* **Crash safety for reveals:** a signed claim/refund is saved with its limits before it is broadcast. If the daemon crashes and comes back after `deadline − margin`, a transaction the node has never seen is **dropped, unpublished** (the secret stays private). One that was already broadcast is re-sent until its deadline; after that it is replaced by a same-nonce no-op with higher fees (best effort — by then it may already be public).
* **No early leak to the RPC node:** claims and refunds use a fixed gas limit instead of `eth_estimateGas`, so the secret isn't sent to the node before we decide to broadcast.
* The maker never hands a signed claim to anyone: it submits the claim itself (see 5).

### 3a. What a swap id binds, and who checks it
The swap id is `keccak256(abi.encode(Swap))`, and `Swap` holds owner, claimer, both Monero key shares (`claimKey`, `refundKey`), t1, t2, the intent freeze `grace`, asset, value, `premium` and salt. The keys are stored as the **full 32-byte ed25519 point encoding** (read as a little-endian integer), and `checkSecret` compares all 256 bits of `secret·B` against it (with `0 < secret < l`). There is no hashing or truncation (unlike v1, which compared only the low 160 bits — an Ethereum address). So a swap id binds every term of the trade.

Each daemon checks the swap **as read back from the chain** (the `Locked` event in the receipt or log scan of the configured contract, whose fields must hash to the event's id), never what the other side claims:
* The **maker**, before it locks any XMR, checks: id = hash(fields), claimer = its fresh claimer address, `claimKey` = its own share, `refundKey` = the taker's share that passed the proof-of-knowledge check, asset, value **exactly** the agreed amount, owner = the taker's announced address, t2 > t1, the claim window ≥ agreed `d2`, t1 not later than agreed, `grace` and `premium` exactly as agreed, and enough time before t1 to lock XMR and let it confirm. It also requires the on-chain status to be PENDING.
* The **taker** reads its own lock back the same way and checks every field against what it meant to lock and the maker's verified key. On any mismatch it never marks the swap ready; it only refunds.

**Peer keys:** every point received from the other side is decoded canonically and refused if it is the identity, small-order, or has any small-order component (checked as `[8⁻¹]([8]P) = P`), and must come with a Schnorr proof of knowledge bound to the session and role. Only then is it added into the shared Monero key. Scalars are decoded with `SetCanonicalBytes` (exactly 32 bytes, < l, non-zero); random scalars come from 64 bytes of `crypto/rand` with the error checked.

**Secrets at rest:** each daemon stores only its own key share (plus the other side's *public* point and the view-key shares), encrypted in its own store. The other side's spend share is stored only after it has been revealed on-chain.

### 4. Payouts never revert after the secret is checked
If sending ETH or a token fails (recipient contract rejects ETH, USDC blacklist, paused token, a token returning `false`), the amount is credited to `owed[asset][recipient]` and can be withdrawn later to any address. Otherwise a failed payout would publish the secret in a reverted transaction (calldata of a reverted tx is still public) and hand the other side both halves. Token calls copy at most 32 bytes of return data and accept no-return (USDT-style) tokens. Fee-on-transfer tokens are rejected at lock time. Rebasing tokens are not supported (daemons use a token allowlist).

### 5. Gasless claim for the XMR seller
The contract still accepts an EIP-712 `Claim(swapId, to, relayer, fee)` signed by the `claimer` key, but `swapd` no longer gives a signed claim to a relayer: the claim carries Bob's secret, and a relayer that held it past the intent deadline and shared it with Alice could let her refund *and* take the XMR. Every maker has a gas key (`SWAPD_ETH_KEY`, required since 0.1.7; `swapd maker` won't start without it) and submits its own claim with fee 0. The relayer rejects claims (`POST /v1/relay` returns an error before any RPC call). The intents carry no secret, so relayers still submit them (and the "XMR locked" ack, §13) for free through `POST /v1/intent`; Bob's daemon sends them itself if relayers refuse or stall for `RelayTimeout`.

### 6. Who is the maker
The **XMR holder is the maker** (like eigenwallet's ASB): it publishes a quote, waits for a taker to lock ETH/tokens *first*, then locks XMR. This way the maker never pays for a swap that doesn't happen and can't be gas-griefed; relayers send its intents for free and it sends its own claim with its gas key (§5). The taker (ETH side) only risks their own gas. Makers can quote ETH or allowlisted ERC-20s, with min/max sizes and a spread.

### 7. Transport
Plain HTTP+JSON, designed to sit behind a **Tor onion service** or a **Session Router `.sesh` address** (the name authenticates the server and hides both IPs). Only the setup messages go over it (quote, key shares, view-key shares); after the lock, everything else is read from the two chains, so a broken connection can't lose funds. libp2p was considered (AthanorLabs used it) but adds a large dependency and NAT/peer-discovery complexity for little gain at our scale. The `.sesh` transport is in `swapd/internal/sesh`: `.sesh` URLs are dialled only through Session Router DNS, never the system resolver. A Satchel offer board and companion remain design-only. A Tor onion service remains a valid way to publish the same HTTP API.

### 8. Liveness: the daemon is a watchtower
`swapd` keeps one encrypted state file per swap (Argon2id passphrase → XChaCha20-Poly1305; write-temp, fsync, rename). Secrets are saved **before** the matching public key is sent anywhere, and every irreversible step is recorded as "intent" before it is taken and checked against chain state on restart (for example, it re-checks the shared Monero address before re-sending XMR). On start it resumes every unfinished swap and keeps acting before each deadline: Bob claims as soon as ready (or after t1), Alice marks ready once the XMR has enough confirmations, refunds at t2, and both sides sweep the XMR once they hold the full key. If Alice can't reach her Monero wallet or node near t1, she cancels anyway rather than retrying the check until the window closes (she can't mark ready without seeing the XMR, so cancelling is the safe side). If monero-wallet-rpc restarts, `swapd` reopens its wallet instead of failing every step. A step that hangs on an unresponsive node gives up after a few minutes and retries.

### 9. Speed and confirmations (corrected in v3)
v2 said Alice could mark ready after "2–3 confirmations for small amounts". **That was wrong, and v3 drops it.** Monero mainnet had an **18-block reorg on 14 Sep 2025** (Qubic mining pool; blocks 3,499,659–3,499,676, 118 transactions invalidated) and a 10-block one on 18 Sep 2025. If Alice marks ready on a lock that is later reorged out, Bob claims the ETH and Alice's XMR is gone. And there is nothing to gain from fewer confirmations anyway: a received Monero output cannot be **spent** until it is 10 blocks deep, so Alice could not use coins confirmed 3 times any sooner.

v3 rule (`swap.XmrConfs`): **never fewer than 10 confirmations**, rising with the amount and with the deepest recent reorg our monerod has seen (`get_alternate_chains`, if `xmrDaemonRpc` is set):

| XMR in the swap | Confirmations before Alice marks ready |
|---|---|
| < 1 XMR | 10 |
| 1 – 5 XMR | 15 |
| 5 – 20 XMR | 20 |
| ≥ 20 XMR | 30 |
| any, after a reorg of depth d was seen | at least d + 4 |

(Before 0.1.8 the steps were at 10, 50 and 200 XMR.)

The taker applies this rule itself (the maker cannot lower it), and the maker sets t1 long enough for it (§15).

**The taker can ask for more (0.1.8).** The swap request (`POST /v1/swaps`, field `minConfs`) and the quote (`GET /v1/quote?minConfs=`) can carry the least confirmations the taker wants. The maker quotes the highest of its own minimum, the table above and the taker's number, and sizes t1 for it. If the taker asks for more than the maker allows (`maxConfs` in the offer, default 60), the maker declines with a plain error. Makers before 0.1.8 ignore the field, so the taker refuses any answer below what it asked for instead of quietly waiting longer on windows sized for less. In the wallet this is Settings → Monero confirmations: Standard (the table), Safer (at least 20) or Safest (at least 30). `swapd take -min-confs N` does the same. Standard sends nothing new.

Because the count is ≥ 10, the shared output is already spendable when Bob claims, so Alice's sweep goes out at once; her coins are spendable in her own wallet 10 blocks after the sweep. The quote and the daemon tell her when: `estReadySecs` / `estSpendableSecs` in the quote, "spendable from height N" in the log, `spendableAtHeight` in the swap status. README has the expected times.

**Reorg trade-off, honestly:** more confirmations make a swap slower (each block ~2 min) but not safer than the deepest reorg an attacker can afford. 10 blocks would not have survived the 18-block Qubic reorg; a swap that marked ready at 10 confirmations during that attack could have been robbed. The `d + 4` rule reacts only after our daemon has *seen* a deep reorg, and an attacker who can do a 30-block reorg can defeat every tier. Large swaps should be split, or wait longer. There is no reorg tracking after `setReady` (once ready, Bob can claim; that is the point of no return). On the Ethereum side `ethConfs` (default 2 blocks) guards the lock, the intents and the late-refund timing; on L2s with a centralized sequencer that is a soft finality and a sequencer reorg remains a risk.

### 10. Chains and cost
Target: Base, Optimism, Arbitrum, Gnosis. Deployed today on Arbitrum Sepolia (the default) and Sepolia (addresses in `swapd/internal/chaincfg`). No chain-specific code; the contract uses Cancun opcodes (`TSTORE`) available on all four. Measured (forge, V3): lock with premium ~66k, setReady ~34k, claim intent ~46k, relayed claim ~189k — about 335k for a full ETH swap (~77k more than v2, for the intent step and the premium); see README.md.

### 11. Privacy (the Ethereum side is public)
* The `Locked` event links Alice's address, amount and timing; the claim links Bob's `to` address. Mitigations: fresh addresses per swap (the daemon derives one for `to` and for `claimer`), relayers for intents so the `claimer` address is never funded (the claim itself is sent from the maker's gas key, which links that maker's swaps to each other but not to `to`), round amounts/standard sizes, and random delays before sweeping.
* Monero side: both parties know the shared view key, so each sweeps to their own wallet immediately after the outputs unlock; the counterparty cannot see where it goes.
* Network: makers are reached at a Session Router `.sesh` name by default, so neither side sees the other's IP (a Tor onion service works too); use a privacy-respecting RPC (own node) for Ethereum.
* Exits are web only: while one is connected the exit carries TCP 80/443 and its own DNS, and everything else is dropped. The wallet's chain RPCs work through it because they are on 443; an RPC on another port (such as your own node) can't be reached until you disconnect.

### 12. Freeze, then reveal (two-step claim and cancel)
**Problem in v2:** the claim and the refund each publish a key share, and each had a hard deadline (t2 for Bob, t1 for Alice). A reveal that was censored, delayed by a congested or halted chain, or simply landed a minute late was public *and* failed, handing the other side both halves. The daemon's only defence was to refuse to reveal near the deadline, so a maker who came back 20 minutes before t2 had to give up a swap it could still have finished.

**v3:** each side first sends an *intent*, which carries no secret:
* `claimIntent(swap, sig)` — Bob (signed by the claimer key, so anyone can submit it; relayers do it for free). Allowed when Bob may claim (ready, or after t1, before t2). It moves the swap to CLAIMING with `deadline = max(t2, now + grace)`. Until that deadline only `claim` is possible: Alice cannot refund, even after t2.
* `cancelIntent(swap)` — Alice, before t1, while not ready, and not during the first `LOCK_IN` (20 min) after the lock (§13). It moves the swap to CANCELLING with `deadline = now + grace`. Until then only Alice's `refund` is possible: Bob cannot claim, even after t1.

Then the reveal: Bob's `claim` (or `claimRelayed`) only while CLAIMING and before the deadline; Alice's `refund` while CANCELLING and before the deadline. Each intent can be sent once. If a freeze ends without a reveal the swap goes on as if the intent had not happened, except that it cannot be repeated: an expired claim intent lets Alice refund at once; an expired cancel intent lets Bob send a claim intent from t1 on (never earlier, so an offline Alice is not rushed). `grace` is part of the swap terms (30 min ≤ grace ≤ 48 h in the contract; `swapd` default 6 h).

The daemons reveal only after their intent is final (`ethConfs` deep) and while more than `margin` is left before the deadline. So a reveal can be late by up to `grace − margin` (5½ hours by default) without any loss, instead of `margin` minutes.

**Why the intent does not leak anything:** it contains only the swap id (and Bob's signature over it). An observer learns "Bob intends to claim", nothing about either key share.

**What the sketch had and we did not keep:** an earlier sketch kept a one-step early refund for Alice next to the two-step one. v3 has **no** one-step reveal at all: both claim and cancel are two-step, because a one-step refund before t1 has exactly the v2 problem (a refund landing after t1 is public while Bob may claim). It costs Alice one extra transaction (~39k gas) and `ethConfs` blocks when she cancels.

**Tests:** forge unit tests for every stage transition and boundary, signature rules and replay; fuzz tests that for any time the intents' freezes are exclusive (`testFuzz_ExclusiveWindows`, `testFuzz_ClaimIntentFreeze`, `testFuzz_CancelIntentFreeze`); an invariant suite (random sequences of every call and time warps) that checks solvency, conservation of funds, final states stay final, no reveal during the other side's freeze, and premium routing. E2E: maker returns after t2−margin and still claims via intent; reveal censored by the relayer while the taker stays frozen past t2; intent censored → clean refund; reveal persisted then the maker returns inside deadline−margin → dropped unpublished → refund after the deadline → maker sweeps; cancel refund persisted then the taker returns inside deadline−margin → dropped → refund after t2.

### 13. The free option and the taker premium
**Problem:** after Bob locks XMR, Alice can still cancel before t1. If the XMR price rises she can walk away for the cost of gas, while Bob's XMR was tied up for hours (an option worth roughly 0.4·σ·√T of the notional, ~0.15–0.6 % for a few hours of XMR volatility). Repeated, this also griefs makers' liquidity.

**Options considered:** (a) a bond Alice posts and loses on any cancel (punishes honest cancels when Bob was slow); (b) a fee to the maker on every swap (taxes honest takers); (c) shorter t1 (limited by the 10+ confirmations); (d) **a premium that Alice locks with the swap and gets back unless she cancels *after* Bob proved his XMR is locked**. We picked (d).

**How it works:** the swap carries `premium` (native coin, paid with `lock` on top of the value; for ERC-20 swaps msg.value is the premium; for a USD stablecoin `swapd` converts `premiumBps` of the token value to ETH with the chain's Chainlink ETH/USD feed and refuses to quote when the feed is stale, and the taker checks its cap the same way). After Bob's daemon has broadcast the XMR lock, it calls `ackLocked(swap, premiumTo, sig)` — a signed "my XMR is locked" from the claimer key, free via a relayer. The contract records `premiumTo`. Then:
* claim → premium back to Alice (owner), with the value to Bob;
* refund after a cancel intent made **after** the ack → premium to `premiumTo` (Bob), value back to Alice — even if Alice waits until after t2 to refund, so waiting out the freeze does not dodge it;
* any other refund (no ack, Bob never locked, Bob let t2 pass without claiming, Bob's intent expired) → premium back to Alice.

**Can Bob abuse the ack?** He could ack without locking XMR. Then Alice's daemon never sees the XMR, cancels, and loses the premium. This is why the premium is small (the maker's `premiumBps`, default 0, e2e 0.5 %; the taker refuses more than `MaxPremiumBps`, default 1 %), and why the ack is only possible before t1 and while PENDING. A taker who sees no XMR at all after an ack has evidence against that maker's identity key (§14). The ack is not a proof of the Monero lock; making it one would need the maker to prove a Monero output to the contract, which we did not attempt.

**Lock-in window (fixes a front-run of the ack):** Alice can watch the XMR arrive (she has the shared view key) and send `cancelIntent` before Bob's `ackLocked` is mined; the ack then fails and she keeps the premium. So for `LOCK_IN` = 20 minutes after `lock` the contract refuses `cancelIntent` (the end time is kept in the status slot's `deadline` while PENDING/READY; no extra storage). An ack inside the window always lands before any cancel. `LOCK_IN` is a constant (nobody can lengthen or shorten it), shorter than `MIN_D1` (30 min), so it ends before t1; it never touches refunds, setReady, or Bob's claim window. Bob's daemon acks as soon as its XMR lock is broadcast and logs when an ack is late; an ack sent after the window can still be front-run. Alice's daemon waits for the window before it cancels, and the wallet shows when an early cancel becomes possible. Tests: `test_PoC_M1_AckFrontRunKeepsPremium`, `testFuzz_M1_LockInBoundary`, `testFuzz_M1_AckInWindowAlwaysPaysPremium`, `invariant_LockInProtectsAck`, Halmos `check_cancelOnlyAfterLockIn`.

**Reputation waiver:** the maker can set `waiveAfter`: no premium for a taker address that already completed that many swaps with it.

### 14. Always-on maker service
Like eigenwallet's ASB, `swapd maker` runs unattended:
* **Price:** median of Kraken, CoinGecko, Bitfinex and KuCoin (all public, no keys; checked live while writing this). A source more than 2 % from the median is dropped; at least 2 must agree; an optional XMR-per-ETH sanity range; a refresh that moves the rate by more than 10 % trips a circuit breaker; a price older than 2 minutes stops quoting. The maker's `spreadBps` is taken off the mid price. A USD stablecoin asset is priced at 1 USD.
* **Size-based spread (0.1.8):** optional `spreadTiers`, e.g. `[{"fromXmr":0,"bps":100},{"fromXmr":5,"bps":200},{"fromXmr":20,"bps":400}]`. The swap's size is measured at the market rate, and the tier with the highest `fromXmr` at or below it replaces `spreadBps` (which still applies below the first tier). Without tiers nothing changes. A maker with a fixed `picoPerUnit` treats it as the market rate when tiers are set; without tiers the fixed rate is used as is. Each quote carries `marketPerUnit` and `spreadBps`, and the wallet shows the market rate, the markup and the final rate before you confirm. The market rate is the maker's own number; the wallet's independent check is the price feed (fair-price warning).
* **Quotes with an expiry:** `GET /v1/quote?value=` returns the terms (XMR amount, confirmations, t1/t2, grace, premium, time estimates) and `expires`. The taker will not lock after `expires`; the maker aborts a swap whose lock it has not seen by then (and never locks XMR for it).
* **Limits and inventory:** per-swap min/max (offer), a total exposure cap (`maxExposure`: XMR promised plus XMR locked in unfinished swaps), and the wallet's unlocked balance. All three are checked before every new swap. Optional `maxOpenQuotes` caps quotes that are still waiting for the taker's lock (off by default).
* **Confirmations:** the maker quotes at least what the taker asks for, up to `maxConfs` (default 60), and declines above it (§9).
* **HTTP:** the maker and relayer servers have read, write and idle timeouts (30 s, 60 s, 120 s) and small request size limits.
* **Recovery:** every swap's state is on disk before each irreversible step (as in v2); a panic in one swap's step is caught and retried without stopping the others.
* **Health and metrics:** `GET /healthz` (503 if the price breaker is open, or the wallet or Ethereum RPC is down) and `GET /metrics` (Prometheus text: swaps by phase, XMR reserved/locked/balance/unlocked, exposure limit, prices, sources, price age, breaker state, reorg depth, request counters).
* **Offer discovery hook:** `GET /v1/offer.signed` (and `swapd offer-doc`) returns a signed offer document: JSON bytes plus an ed25519 signature from the maker's long-term identity key (kept in the encrypted store). Because the exact bytes are signed, the document can be carried by anything — HTTP, a bulletin board, Nostr, a Satchel/.sesh session — and checked without trusting the carrier. Each swap response is also signed by the same key, binding the per-swap claimer address and every term to the maker; a taker that pinned the maker id (`-maker-id`) refuses quotes signed by anyone else.
* **Registry and bond:** makers are found in `SeshRegistry`, an on-chain list of `.sesh` names with an ETH bond (contracts in `contracts/src/registry`, details in [docs/REGISTRY.md](docs/REGISTRY.md)). On the testnet deployment a maker bonds at least 0.002 ETH and may quote swaps up to 5× its bond. For each swap it signs a commitment; after the taker locks, it must post its "XMR locked" note within the window it chose (10 to 30 minutes, default 10), or the taker can take a penalty from the bond (5 % of the swap, at least 0.00005 ETH). A maker that leaves can withdraw its bond 3 days later if it has no open swaps. The bond only punishes a slow or missing note; the swap's safety never depends on it.

### 15. Timing: t1, t2 and the 30-minute floors
`swap.Windows` picks the windows from the confirmations needed: `d1 = XmrLockBudget + ConfirmSecs(confs, blockSecs) + 2 × margin`, where `ConfirmSecs = confs × 2 × max(observed mean, 120 s)` (twice the observed Monero block time, never below the 2-minute target); `d2 = 2 × margin`; both at least the contract's 30 minutes. `blockSecs` is measured by monerod. A missing daemon is a hard error when the maker builds windows and when the taker checks t1, unless `xmrBlockSecs` is set explicitly — assuming 120 s silently made stagenet windows too short (stagenet blocks are ~280 s). With defaults and a 120 s mean (margin 30 min, 10 confirmations) that is d1 ≈ 1 h 45 min, d2 = 1 h, grace 6 h. A maker's configured `d1`/`d2` are floors. Since 0.1.8 the `d1` floor also grows by `ConfirmSecs` for every confirmation above the offer's `minConfs` (size tier or taker request), so a maker with a smaller margin than the taker's still gives a t1 the taker accepts.

**Should the contract's 30-minute minimums be lowered?** We argue no, and did not change them:
* The happy path never waits for t1 or t2. A swap finishes as soon as the confirmations are in and the two short transactions are mined. Shorter windows would only make the *failure* cases faster.
* With ≥ 10 Monero confirmations (~20 min plus variance), d1 cannot usefully be below ~30 min anyway.
* d2 only has to cover getting the claim intent mined (§12). 30 minutes is already short for an L2 sequencer outage; the floor protects careless configurations.
* The windows are a floor, not a target: the daemons choose longer ones.
So `MIN_D1 = MIN_D2 = 30 min` stay, and no test for a lower floor was needed.

Worst cases with defaults: if Bob vanishes after locking ETH-side terms, Alice gets her refund at t2 ≈ 2 h 45 min after her lock. If Bob sends a claim intent and never reveals, Alice waits until the intent deadline (≤ t2 + 6 h). If Alice vanishes, Bob claims from t1 on and Alice sweeps her XMR whenever she returns.

### 16. Reverse direction (XMR → ETH)
Here the maker buys XMR with ETH or the offer's token. The contract roles do not change: **whoever holds ETH is the owner and locks first; whoever holds XMR is the claimer.** So the maker is the owner and the taker is the claimer. No contract change was needed; it runs on the 22 Nov 2026 deployments. The engine dispatches by contract role, so the maker daemon steps these swaps with the owner code and the taker with the claimer code; `Record.Direction` (`xmr2eth`) switches on the parts below.

**Flow**
1. The taker asks `GET /v1/quote?direction=xmr2eth&value=` (value = asset base units it wants) and gets the XMR it must lock, the windows, the confirmations, the XMR lock deadline (`xmrLockBy`, seconds after the maker's lock) and time estimates. The default direction stays `eth2xmr`.
2. `POST /v1/swaps` with `direction: "xmr2eth"` carries the taker's key share and proof, view share and a fresh claimer address. The maker saves the record and locks at once, with premium 0.
3. The taker reads the lock back from the chain (§3a checks, plus: no premium, and at least 5 minutes of the lock window left) and locks XMR to the shared address.
4. Once the full amount has the required confirmations (§9, never fewer than 10), the maker sends the taker's claimer address a small amount of ETH for gas (the **gas drip**, below) and then marks ready.
5. The taker sends a claim intent (through a relayer, free; it carries no secret), then the claim from its claimer address. The maker reads the revealed share and sweeps the XMR.

**The taker's claim and gas.** The claim carries the taker's key share. It is never given to a relayer or to the maker: either could hold it until the intent deadline, let the maker refund, and still sweep the XMR (§5). The contract's `claim` must come from the claimer address, so that address needs ETH. The maker sends it the drip once the XMR has the confirmations for setReady, the same depth as the ready mark, so a shallow Monero reorg cannot take it. The **claim reserve** is the gas limit the claim is signed with times the current fee cap (the limit includes the Ethereum data charge on Arbitrum). The drip is the reserve at the time of sending plus half again, so a moderate fee rise before the claim does not leave the taker short; against the earlier full amount (1.25 × the reserve plus a 150,000 gas allowance for a self-sent intent) it is about 13% less at the minimum gas limit. The signed quote carries a ceiling of twice the reserve at quote time, and the quote prices the usual amount; if fees have passed the ceiling when the maker sends, it sends the current reserve plus a quarter instead, because the taker's threshold is always the reserve itself. The taker sends no claim intent until its claimer address holds the reserve at current fees, because an intent it could not follow with a reveal would only freeze the maker. If the drip never comes (a maker that went offline before seeing the XMR), the wallet shows the claimer address so the user can top it up from anywhere; otherwise the maker's refund after t2 gives the taker its XMR back. The taker needs no ETH of its own.

**When the drip goes wrong.** The drip is one ordinary transfer from the maker's ETH key, so it must never hold up the swap. A drip the node refuses or forgets is dropped and its nonce given back; one the node holds but has not mined is replaced at its nonce by a no-op, and dropped only once that replacement is accepted or is already in the node or mined ("already known" or "nonce too low"). This happens when a cancel or refund is required (the XMR is not confirmed and the lock deadline or cancel point has come, the lock does not match, or t2 has arrived) or, when only setReady is waiting, after 10 minutes. A confirmed XMR lock close to t1 does not by itself replace the drip. A drip is never sent again while the node still holds the previous one, and at most three are signed per swap. If the maker can't pay the drip at all, it still marks ready: the taker waits at its claimer address and can top it up. Until the drip is sent, its signed ceiling counts as ETH the maker holds, so other swaps can't spend it. The taker checks its claimer balance again before signing the claim (a self-sent intent spends from the drip) and waits for a top-up rather than store a claim it can't pay for. Anyone can lock to the taker's claimer address once it is public. The contract records the sender as the owner, so a lock whose owner is not the maker's announced address is skipped, and the taker gives up only when the quote expires without the maker's lock; a lock from the maker with the wrong terms still ends the swap.

**Maker protection (the free option is now the taker's).** The taker may request a swap and never lock XMR, leaving the maker's funds locked and costing it gas. The contract has no taker bond (that would need a contract change), so the limits are off-chain:
* **Cancel policy:** the taker's XMR must be visible at the shared address (in the pool or mined) within `xmrLockBy` of the maker's lock (default 45 min: the taker locks only after the maker's ETH lock is final, which on Arbitrum is the safe head, 10 to 20 minutes behind, and it needs the 5-minute margin and time to send; at least the 20-minute lock-in plus 5 minutes, since the contract refuses an earlier cancel). After that the maker sends a cancel intent and refunds. A refund is safe for both sides: it reveals the maker's share, so a taker that locked late takes its XMR back. The near-t1 cancel of §8 still applies, and a Monero link that is down past the deadline also cancels.
* **Gas priced in:** the quote adds the maker's gas in piconero: the larger of the completed path (lock, drip, setReady) and the cancelled one (lock, cancel intent, refund), at the current fee cap with the Ethereum data charge on Arbitrum, plus the usual drip.
* **Caps:** at most `maxUnfunded` reverse swaps waiting for XMR (default 2), `maxPerTaker` per client (default the offer maximum; the client is the transport address, stored only as a hash) and `maxExposure` in total (default 2 × the maximum). Quotes live `ttl` seconds (default 120). `/v1/quote` and `/v1/swaps` keep the per-client rate limits of §14.
* **Windows:** d1 covers the lock window plus the confirmations plus twice the margin, so XMR that arrives at the deadline can still be confirmed before the maker's cancel point.

**Remaining risk for the maker.** A taker with many transport addresses can keep the unfunded slots full and make the maker pay lock, cancel and refund gas each time; the caps and the short lock window bound how much is tied up at once, not the total over time. A taker that locks real XMR and then never claims costs the maker lock, drip, setReady and refund gas while its own XMR waits until t2 (it gets it back, less two Monero fees); the drip is the most such a taker gains, and it is only sent once the XMR has the setReady confirmations.

**Chosen approach: no taker deposit.** The contract has no taker bond, and none is added for now. The maker instead prices the cost of a walk-away into its quote: the gas term above already covers the cancelled path (lock, cancel intent, refund) whenever that is the larger one. The caps bound what is at risk at once. A later maker setting could ask the taker for an optional XMR pre-deposit before the maker locks; it is not built. Neither can take the maker's funds.

**Remaining risk for the taker.** The same as for the XMR side of §8 and §12: it must be online to claim between ready (or t1) and t2. If it is offline through t2, the maker refunds and the taker takes its XMR back when it returns. If the maker goes offline after the drip, the taker claims on its own from t1.

**Rules shared with the forward direction:** the 1-hour margin and safe-head finality on Arbitrum (§3), freeze-then-reveal with the crash-safe reveal handling (§12), secrets wiped from finished swaps, and swaps stepping concurrently, nearest deadline first (the XMR lock deadline counts as a deadline). The registry commitment and its slash (§14, REGISTRY.md) are for a maker's XMR lock and do not apply here; neither does the premium of §13.

**Wallet:** a Buy/Sell toggle on the Swap screen; the sell quote shows the XMR to send (gas included), the three waits and the XMR deadline; the progress screen shows the deadline while the XMR is on its way, and the shutdown warning stays up until the swap ends. Registry discovery is for the forward direction only; selling uses the configured maker. CLI: `swapd take -direction xmr2eth -maker URL -value UNITS -max-xmr PICO [-payout ADDR]`.

**Maker config** (`offer.reverse`; the asset is the offer's asset):

    "reverse": {"picoPerUnit": "300000000000000", "min": "1000000000000000", "max": "100000000000000000",
                "d1": 3600, "d2": 3600, "minConfs": 10, "xmrLockBy": 1500, "spreadBps": 100}

With a live price, `spreadBps` is added to the market rate; without one, `picoPerUnit` is used as is. A token offer without a live price also needs `gasPico`. The maker needs `SWAPD_ETH_KEY` holding the funds it buys with.

**Tests:** unit tests for the lock deadline, the key that sends each transaction, the exposure counts, the quote signature, the taker's term checks and the caps; E2E (`E2E=1`, anvil and Monero regtest): happy path with a restart of both sides, a taker that never locks XMR (the maker cancels before t1), a taker offline after locking (the maker refunds after t2, the taker sweeps its XMR back), a maker offline after it has dripped and marked ready (the taker claims with the dripped gas; the maker sweeps when it returns), a maker offline before the drip (the taker waits, is topped up and claims), and the caps. Unit tests cover the drip against the claim reserve at a flat fee and after a fee rise, the retry of a drip that could not be built, and the default lock window.

## Remaining gaps (before an audit / real money)
1. **Independent audit** of `XmrSwapV3.sol` (and `XmrSwapV2.sol`), `Ed25519.sol` (hand-written assembly; checked by vectors and differential fuzzing, not formally verified) and the daemon.
2. **Relayer trust window:** closed: the maker submits its own claim, so no relayer sees Bob's secret before it is on-chain. Relayers still carry intents and acks, which hold no secret; a relayer can only delay them, and Bob falls back to sending them himself.
3. **L2 specifics:** sequencer downtime or censorship near a deadline; forced-inclusion delays (~12 h OP Stack, ~24 h Arbitrum) are longer than our default windows. Arbitrum timestamps can drift ~1 h, so on Arbitrum chains (42161, 42170, 421614) `swapd` uses a 1 h margin and sizes `d1` for it. Other L2s still use the default policy; their margins need to be set and tested.
4. **Monero reorgs:** ≥ 10 confirmations, scaling with amount and observed reorg depth (§9), but an attacker able to reorg deeper than our count can still rob the ETH side; no reorg tracking after `setReady`; the sweep is considered done at 1 confirmation.
5. **Daemon robustness:** swaps step concurrently, nearest deadline first, each under its own writer lock, so a stuck step (bounded by the 5-minute step timeout) no longer delays another swap's ETH-side cancel, claim or refund; Monero calls still share one monero-wallet-rpc and wait for each other; metrics exist but no alerting; every accepted `/v1/swaps` request **reserves** maker XMR until its quote expires, so `/v1/quote` and `/v1/swaps` are rate-limited per client (30 and 6 a minute by default), unfunded quotes are capped (`maxOpenQuotes`, default 5) and so is XMR in flight (`maxExposure`, default 4 swaps of the offer's maximum); a spammer with many transport addresses can still hold the open-quote slots until the quotes expire (the short TTL bounds it); key material is wiped best effort: a finished swap's keys move from its record to a separate encrypted store entry (`keys-<id>`, kept in case a Monero reorg undoes the sweep), decoded scalars and keys are zeroed after use, and a reveal's calldata and signed bytes are zeroed once stored. Go strings and garbage-collector copies cannot be overwritten, so this shortens how long secrets stay in memory rather than guaranteeing it.
6. **Pricing:** live median price with breakers (§14), but prices are last-trade/aggregate values with no depth; an attacker who moves two of four venues can still skew quotes within the deviation and jump limits. The reverse direction (§16) prices the maker's gas into each quote from the same sources.
7. **Free option:** reduced, not removed. The premium is small and depends on the maker's ack, which is not a proof that XMR was locked (§13). A taker who cancels *before* the ack pays nothing, but cannot cancel during the 20-minute lock-in, so a prompt ack always counts. In the reverse direction (§16) the taker holds the option and posts nothing; the maker is protected only by caps, a short XMR lock window and gas priced into the quote.
8. **ERC-20 coverage:** rebasing, fee-on-transfer (rejected), upgradeable tokens that change behavior later; the daemons should use an allowlist (relayer already does).
9. **Transport:** plain HTTP; Tor onion setup is not built into swapd (bind `listen` and publish yourself). Session Router `.sesh` dialling is built (`swapd/internal/sesh`) and is the wallet's private connection. Signed offer documents and signed quotes exist (§14), and makers are found in the on-chain registry; a separate offer *board* (Satchel) is not built.
10. **Public testnet soak:** releases are smoke-tested with real swaps on Arbitrum Sepolia and Monero stagenet, but there has been no long soak with many independent makers and takers.
11. **Finality on L2s:** `ethConfs` blocks on a sequencer chain are not real finality. On Arbitrum `swapd` treats a block as final only at or below the RPC's `safe` head (posted to L1; currently ~10–15 min behind on Arbitrum Sepolia), falling back to `ethConfs` depth if the node does not serve it. Other L2s still use depth only.
