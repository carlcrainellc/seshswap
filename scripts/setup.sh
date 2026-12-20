#!/usr/bin/env bash
# One-time setup for the LOCAL end-to-end tests: official Monero CLI binaries,
# checked by SHA-256 against binaryFate's signed hashes.txt for that version.
# Foundry (forge/anvil) and Go must already be installed.
set -euo pipefail
cd "$(dirname "$0")/.."
V=v0.18.5.4
mkdir -p .monero && cd .monero
if [ ! -x "monero-x86_64-linux-gnu-$V/monerod" ]; then
  # SHA-256 of monero-linux-x64-v0.18.5.4.tar.bz2 from binaryFate's signed
  # hashes.txt for v0.18.5.4. Pinned here because getmonero.org/downloads/hashes.txt
  # lists only the current release, so a later Monero release would drop this entry.
  want=ba2928962c101b609434bf8c1b43ad59ebe96c5525977284ca599d8bf0f02d10
  curl -sfL "https://downloads.getmonero.org/cli/monero-linux-x64-$V.tar.bz2" -o monero.tar.bz2
  echo "$want  monero.tar.bz2" | sha256sum -c -
  tar xjf monero.tar.bz2 && rm monero.tar.bz2
fi
echo "setup ok: $(pwd)/monero-x86_64-linux-gnu-$V"
