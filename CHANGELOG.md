# Changelog

## 0.1.10 — 20 December 2026

- Sell XMR (XMR to ETH or USDC). The maker locks first; the taker locks XMR
  and needs no ETH, because the maker sends a small gas payment to the
  taker's claim address once the XMR is confirmed. The taker submits its
  own claim; the claim is never handed to a relayer or the maker. Same
  contracts as before. GET /v1/quote and POST /v1/swaps take
  direction=xmr2eth; the default direction is unchanged. Makers enable it with
  offer.reverse.
- Reverse swaps protect the maker: it cancels if the XMR is not at the shared
  address within 45 minutes of its lock, its gas is priced into the quote, and
  reverse swaps are capped per taker, in total, and by how many wait for XMR.
- A gas payment the node refuses or does not mine never holds up a reverse
  swap: it is dropped (or replaced at its nonce when the cancel or refund is
  due) and setReady still goes out. Unsent gas payments count as held ETH.
  A lock to the claimer address from anyone but the counterparty is skipped
  instead of ending the swap.
- The wallet's Swap screen has a Buy XMR / Sell XMR toggle with time estimates
  and the XMR deadline. swapd take has -direction xmr2eth.
- The maker submits its own claim with its gas key. Claims are no longer
  handed to relayers, and the relayer rejects them; relayers still carry
  intents and acks for free.
- Before refunding a swap whose registry commitment the taker never
  acknowledged, the maker slashes that commitment first.
- On Arbitrum chains the maker and wallet use a 1 hour margin and treat a block
  as final only at or below the RPC's safe head.
- The maker steps swaps concurrently, nearest deadline first, so one slow swap
  no longer holds up the others.
- Swap secrets are wiped from the swap record once a swap finishes.
- Open unfunded quotes and total exposure are capped by default, and the quote
  and swap endpoints are rate-limited per client.
- USDC offers quote the taker premium (converted through the ETH/USD feed).
- The fair price check is off on networks whose XMR/USD feed is a mock, and
  the wallet says so instead of showing a number.
- Windows: Rusty's Session Router service now runs only while SeshSwap is open.
  SeshSwap starts it when it opens and stops it when it quits; setup installs it
  as a start-on-demand service with no restart actions, and resets a service
  that 0.1.9 set to delayed automatic start. If SeshSwap is killed or crashes, a
  small helper process stops the service. After a reboot the service stays
  stopped until SeshSwap is opened, and open swaps carry on from there.
- Windows: quitting SeshSwap with a swap open no longer stops the swap. SeshSwap
  shows a notice and a tray icon, keeps the wallet and the router running in
  the background, and quits by itself once the last open swap is finished. With
  no open swap it quits at once. `seshswap stop -now` quits regardless.
- The swap screens say that shutting down the computer before a swap finishes
  can lose coins. The Windows account that installed Rusty, or
  an administrator, can start and stop it.

## 0.1.9 — 7 December 2026

- The app is now called SeshSwap Testnet: window title, Start menu entry
  (setup removes the old `SeshSwap` entry), a testnet strip at the top of
  every screen, and a violet accent. The program folder and the wallet data in
  `%LOCALAPPDATA%\SeshSwap` keep their names, so installing over 0.1.8 keeps
  the same wallet and seed. A mainnet build will be a separate program.
- Monero node failover. The wallet used to pick a stagenet node once at start
  and keep it even when it stopped answering. Now it checks the node every 20
  seconds and moves to the next healthy one on its list after two failures (or
  as soon as a request fails). When none answers, the page says so plainly
  and keeps trying. `node.sethforprivacy.com:38089` joins the default list.
- Setup asks before it closes a wallet that has a swap open (with `-quiet` it
  leaves the wallet running and stops), and checks free disk space before it
  changes anything. If Rusty's update fails, setup starts its service again.
- A swap row no longer shows more Monero confirmations than it needs (it once
  read "14/10"), and a swap whose "ready" step is already mined stays ready
  even if a Monero node lags behind.
- The testnet faucet gives 5 test USDC per claim (with 0.0005 test ETH and
  0.02 stagenet XMR), once a day per address.

- Another account on the same computer can no longer read the wallet page's
  API token. The page is served only to a browser that opens SeshSwap's own
  link (a one-time key after the `#`, traded for an HttpOnly, SameSite=Strict
  cookie). `seshswap open` makes a fresh link. If another program or another
  Windows account already holds port 7676, SeshSwap uses the next free port
  instead of opening their wallet.
- Windows setup makes Rusty's service start by itself after Windows starts
  (delayed automatic start) and restart if it stops. When the router is
  installed but stopped, the wallet says so and offers Restart router, not
  the Linux `fetch-session-router.sh` text.
- Claims and refunds on Arbitrum now size their gas limit for the Ethereum
  data charge, and double it after an out-of-gas revert. A fixed 400,000 limit
  was used up by that charge on 2 Dec 2026 and a testnet claim waited four
  hours.
- A maker whose relayer answers "fee too low: need >= N wei" now offers N
  plus 10% on the next try, as long as that is under half the swap, instead
  of falling back to paying for the claim itself. The maker follows the
  relayer's minimum.
- Windows: a user name with accents or other non-ASCII letters (for example
  `Zoë`) no longer stops the Monero wallet from opening. SeshSwap starts
  `monero-wallet-rpc` with relative ASCII paths.
- The wallet menu stays usable in narrow windows (half-screen snap, 200%
  zoom). It used to disappear below 720 px with nothing in its place, and
  Directory and Settings overflowed sideways at 800 px.
- Unlocking shows "Unlocking…" while the wallet opens (up to a minute on a
  small Windows machine).
- `SeshSwap-setup.exe` pins Rusty v0.1.2 (a published release, checked by
  SHA-256) instead of needing a local file.
- Restart router: if the Session Router answers but this computer can't
  reach the address it gives out, the wallet shows a Restart router button
  in the error (and in Settings). It restarts the Rusty service (or the
  router the wallet started itself). It is off while a swap is open
  (unless the router service is stopped, for example after a reboot, when
  starting it can only help), and it can't restart a router you run yourself. The wallet no longer tells you to
  open PowerShell.

## 0.1.8 — 23 November 2026

- You can choose how many Monero confirmations to wait for: Settings →
  Monero confirmations, with Standard, Safer (at least 20) and Safest (at
  least 30). The quote shows the count and how much longer it takes.
- The wallet asks the maker for that number. Makers quote it with longer
  timeouts to match, or decline if it's over their limit (`maxConfs`,
  default 60). A quote from an older maker that offers fewer is refused.
  `swapd take -min-confs` sends the same request.
- A maker's fixed `d1` now grows with the extra confirmation time when a
  swap needs more than the offer's `minConfs`, so wallets (which keep a
  30-minute margin) accept Safer and Safest quotes from makers with tight
  settings.
- Makers can set size-based spreads with `spreadTiers` (for example 1 %
  under 5 XMR, 2 % from 5 XMR, 4 % from 20 XMR). Without it the flat
  `spreadBps` works as before. The quote screen now shows the market rate,
  the maker's markup and your rate before you confirm.
- Larger swaps wait longer sooner: 15 confirmations from 1 XMR, 20 from
  5 XMR and 30 from 20 XMR (was 10, 50 and 200 XMR). Under 1 XMR is still 10.

No contract changes; same Arbitrum Sepolia contracts as 0.1.7. Makers
before 0.1.8 still work; a wallet set to Safer or Safest skips them.

## 0.1.7

- Makers now need a gas key. `swapd maker` won't start without
  `SWAPD_ETH_KEY` (ETH makers too, not just token makers), so a maker can
  always submit its own claim if the relayer refuses or never sends it.
  Fund the key with a little ETH for gas.
- A taker now cancels before t1 even when it can't reach its Monero wallet
  or node, instead of retrying the check until the window closes.
- swapd reopens its Monero wallet if monero-wallet-rpc restarts underneath
  it, rather than failing every step until swapd is restarted.
- The relayer and maker HTTP servers have read, write and idle timeouts.
- New optional `service.maxOpenQuotes` caps unfunded quotes (off by default).
- New end-to-end tests with misbehaving makers, takers and relayers
  (build tag `hostile`).

No contract changes; same Arbitrum Sepolia contracts as 0.1.6.

## 0.1.6

- The wallet no longer freezes when the Monero node stops answering. Screens
  stay responsive and a stuck step gives up after a few minutes and retries.
- Two sends confirmed quickly one after another can no longer spend funds an
  open swap still needs.
- The relayer drops a repeated copy of a transaction it already sent, instead
  of paying for it again.
- New fuzz and sequence tests for Send, the lock-in window, the relayer and
  Monero stalls.

No contract changes; same Arbitrum Sepolia contracts as 0.1.5.
