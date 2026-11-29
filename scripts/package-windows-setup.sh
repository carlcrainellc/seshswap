#!/usr/bin/env bash
# Build SeshSwap-setup.exe: one download that installs Rusty (Session Router
# as a Windows service) if needed, then the wallet.
#
#   dist/release/SeshSwap-setup.exe (+ .sha256)
#
# It embeds the Windows zip from scripts/package-windows.sh (built first if it
# isn't there) and Rusty's rusty-setup.exe, pinned by SHA-256 below.
#
# Usage:
#   scripts/package-windows-setup.sh VERSION
#
# The pinned Rusty below is a LOCAL build that has no GitHub release yet, so
# rusty-setup.exe must be given as a file: RUSTY_SETUP=/path/rusty-setup.exe.
# It must match RUSTY_SHA256. Set RUSTY_RELEASE to a published rusty-windows
# release tag (with that release's RUSTY_SHA256, RUSTY_COMMIT) to download it
# instead. RUSTY_VERSION is the name setup shows; RUSTY_SOURCE is where its
# source is, for the notices.
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$HERE"
VER="${1:?usage: $0 VERSION}"
# Local build of rusty-windows branch fix/preflight-acl-clippy (not pushed, no release).
RUSTY_RELEASE="${RUSTY_RELEASE:-}"
RUSTY_VERSION="${RUSTY_VERSION:-237b2f9-local}"
RUSTY_SHA256="${RUSTY_SHA256:-e5a11c9fa9bc8388fd2c19db36dac303653c800b8ed44209514f4656e9d5fa45}"
RUSTY_COMMIT="${RUSTY_COMMIT:-237b2f9136ea91e92fb5e5f7902c428f0297424e}"
if [[ -n "$RUSTY_RELEASE" ]]; then
  RUSTY_SOURCE="${RUSTY_SOURCE:-https://github.com/carlcrainellc/rusty-windows/tree/$RUSTY_COMMIT}"
else
  RUSTY_SOURCE="${RUSTY_SOURCE:-rusty-windows commit $RUSTY_COMMIT (local build; source not published yet)}"
fi
OUTDIR="${OUTDIR:-$HERE/dist/release}"
CACHE="${SESHSWAP_CACHE:-${XDG_CACHE_HOME:-$HOME/.cache}/seshswap-build}"
NAME="seshswap-$VER-windows-x86_64"
ZIP="$OUTDIR/$NAME.zip"
PAYLOAD="$HERE/swapd/cmd/seshswap-setup/payload"
mkdir -p "$OUTDIR" "$CACHE"

[[ -f "$ZIP" ]] || OUTDIR="$OUTDIR" "$HERE/scripts/package-windows.sh" "$VER"

echo "== rusty-setup.exe $RUSTY_VERSION"
if [[ -n "${RUSTY_SETUP:-}" ]]; then
  RS="$RUSTY_SETUP"
  [[ -f "$RS" ]] || { echo "RUSTY_SETUP=$RS: no such file" >&2; exit 1; }
elif [[ -n "$RUSTY_RELEASE" ]]; then
  RS="$CACHE/rusty-setup-$RUSTY_RELEASE.exe"
  if [[ ! -f "$RS" ]]; then
    curl -fsSL --retry 3 -o "$RS.part" \
      "https://github.com/carlcrainellc/rusty-windows/releases/download/$RUSTY_RELEASE/rusty-setup.exe"
    mv "$RS.part" "$RS"
  fi
else
  echo "Rusty $RUSTY_VERSION is a local build with no GitHub release: set RUSTY_SETUP to its rusty-setup.exe (sha256 $RUSTY_SHA256)" >&2
  exit 1
fi
echo "$RUSTY_SHA256  $RS" | sha256sum -c --status || { echo "rusty-setup.exe: SHA-256 mismatch ($RS)" >&2; exit 1; }

echo "== payload"
WORK="$(mktemp -d)"
SYSO="$HERE/swapd/cmd/seshswap-setup/rsrc_windows_amd64.syso"
cleanup() { rm -rf --one-file-system "$WORK" "$PAYLOAD"; rm -f "$SYSO"; }
trap cleanup EXIT
rm -rf --one-file-system "$PAYLOAD"
mkdir -p "$PAYLOAD"
unzip -q "$ZIP" -d "$WORK"
mv "$WORK/$NAME" "$PAYLOAD/wallet"
cp "$RS" "$PAYLOAD/rusty-setup.exe"
printf '\nInstalled by SeshSwap-setup.exe: Rusty %s (rusty-setup.exe, sha256\n%s), Session Router and a Windows service, GPL-3.0.\nSource: %s\n' \
  "$RUSTY_VERSION" "$RUSTY_SHA256" "$RUSTY_SOURCE" >> "$PAYLOAD/wallet/THIRD-PARTY-NOTICES.txt"
(cd "$PAYLOAD/wallet" && find . -type f ! -name SHA256SUMS -print0 | sort -z | xargs -0 sha256sum > SHA256SUMS)

echo "== SeshSwap-setup.exe ($VER)"
OUT="$OUTDIR/SeshSwap-setup.exe"
"$HERE/scripts/winres.sh" "$HERE/swapd/cmd/seshswap-setup" "$VER" "SeshSwap setup (testnet)" SeshSwap-setup.exe
(cd swapd && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -tags seshswap_setup -trimpath \
  -ldflags "-s -w -buildid= -X main.version=$VER -X main.rustyVersion=$RUSTY_VERSION -X main.rustySHA256=$RUSTY_SHA256" \
  -o "$OUT" ./cmd/seshswap-setup)
(cd "$OUTDIR" && sha256sum "$(basename "$OUT")" > "$(basename "$OUT").sha256")
echo
echo "built $OUT ($(du -h "$OUT" | cut -f1))"
cat "$OUT.sha256"
