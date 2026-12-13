SeshSwap Testnet @VERSION@ for Windows x64 (test coins only)

Swap test ETH or test USDC for stagenet XMR, and rent Session Router exits by
the hour. Testnet only: Arbitrum Sepolia and Monero stagenet. Not audited.
Don't use it with real money.

Easiest: run SeshSwap-setup.exe. It installs Rusty (the Session Router
service) if it isn't there yet, keeping any key you already have, then this
wallet, with a "SeshSwap Testnet" Start menu entry.

This zip on its own
1. Install Rusty first (the rusty-setup-*.exe asset on the latest release at
   github.com/carlcrainellc/rusty-windows). It installs a service that starts
   on demand: SeshSwap starts it when it opens and stops it when it closes.
2. Unzip this folder anywhere and double-click seshswap.exe.

Your browser opens the wallet at http://127.0.0.1:7676 (or the next free port
if another program or another Windows account is using 7676). The link carries
a one-time key, so only your account can open the page. If the browser doesn't
open, use the link printed in the SeshSwap window, or run  seshswap.exe open
for a new one. Make a wallet, write down the 24 words, then press Get test
coins. Keep the SeshSwap window open while you use it; closing it (or Ctrl-C)
quits.

How it uses Rusty
Private swaps and exits go through Rusty's Session Router service:
  RPC  tcp://127.0.0.1:1190   (map and unmap exits)
  DNS  127.0.0.1:53           (.sesh names)
Exit time is bought for Rusty's own .sesh address (C:\Rusty\my-client-address.txt).
Rusty handles routes and DNS while an exit is mapped and puts them back when
it is unmapped, when the service stops, or after a crash. The wallet never
changes Windows network settings itself.

The service runs only while SeshSwap is open or a swap is still open. SeshSwap
starts it when it opens and stops it when it quits. If you quit with a swap open,
SeshSwap shows a notice and a tray icon, keeps running in the background, and
stops the service and itself once the last swap is finished (seshswap.exe stop
-now quits at once; that can lose coins). If SeshSwap is killed or crashes, a
small helper process stops the service a moment later. After a reboot it stays
stopped until SeshSwap is opened, and open swaps carry on from there. Shutting
down the computer before a swap finishes can lose coins. The Windows account that installed Rusty (or an
administrator) may start and stop it; for another account, see
C:\Rusty\README.txt.

Exits
On the Exits screen: Buy time, then Map (all traffic through the exit) and
Unmap. The panel at the top shows what Rusty has mapped right now and whether
the exit routes are up, including an exit mapped outside the wallet
(rusty-ctl). The wallet unmaps when you quit or lock it, and warns 5 minutes
before your paid time ends; at the end it unmaps by itself.
If SeshSwap is killed while an exit is mapped, the helper stops the service,
which puts routes and DNS back. If it didn't, run
C:\Rusty\rusty-ctl.exe unmap <exit>.sesh (admin), or stop the service.

Other commands (in a terminal in this folder)
  seshswap.exe check     check monero-wallet-rpc and Rusty's service
  seshswap.exe open      open the running wallet with a fresh link
  seshswap.exe stop      quit a running SeshSwap

Your wallet
Everything is in %LOCALAPPDATA%\SeshSwap: the encrypted wallet, the Monero
wallet files and logs. Settings are built in. To change one, copy
config.example.json to %LOCALAPPDATA%\SeshSwap\config.json and keep only the
lines you want to change.

What's inside, and the licences: THIRD-PARTY-NOTICES.txt
