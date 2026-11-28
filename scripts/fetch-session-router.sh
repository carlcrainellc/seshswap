#!/usr/bin/env bash
# Fetch a pinned Session Router (1.1.1-2) and the shared libraries it needs,
# check every download against a pinned SHA-256, and unpack them next to the
# wallet so the wallet can start the router only while a swap needs it.
#
# By default the three Session Router packages are our
# patched 1.1.1-2 build (MapExit/UnmapExit, Linux route fixes, exit lease
# admission), shipped in dist/session-router-$SR_BUILD/ (default srnetx6) and
# pinned by SHA-256 below (or by the SHA256SUMS next to them). Stock 1.1.1 cannot route your traffic through an
# exit. SR_OFFICIAL=1 fetches the stock oxen packages instead (no exits).
#
# Output (not committed; swapd/bin/ is in .gitignore):
#   swapd/bin/session-router/bin/session-router
#   swapd/bin/session-router/lib/*.so*
#   swapd/bin/session-router/VERSION
#
# The router binary gets an absolute RUNPATH to that lib dir (patchelf), so it
# keeps finding its libraries after `setcap` (the loader ignores
# LD_LIBRARY_PATH for programs with file capabilities).
#
# Session Router 1.1.0 cannot build paths on the live network. Do not pin
# anything older than 1.1.1.
#
# Usage:
#   scripts/fetch-session-router.sh [OUT_DIR]          # fetch + unpack
#   scripts/fetch-session-router.sh --setcap [OUT_DIR] # also: sudo setcap cap_net_admin+ep
#
# Needs: curl, sha256sum, dpkg-deb (or ar + tar), patchelf.
# Linux x86_64 only. Licences: Session Router and the Oxen libraries are
# GPL-3.0; the Ubuntu libraries keep their own licences (copyright files are
# copied into OUT_DIR/share/doc).
set -euo pipefail

SETCAP=0
if [[ "${1:-}" == "--setcap" ]]; then SETCAP=1; shift; fi
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT="${1:-$HERE/swapd/bin/session-router}"
SR_BUILD="${SR_BUILD:-srnetx6}"
VERSION="1.1.1-2+${SR_BUILD}~ubuntu2404"
if [[ "${SR_OFFICIAL:-0}" == 1 ]]; then VERSION="1.1.1-2~ubuntu2404"; fi

if [[ "$(uname -s)/$(uname -m)" != "Linux/x86_64" ]]; then
  echo "This script is for Linux x86_64. On Windows, see docs/WALLET.md (Windows)." >&2
  exit 1
fi
for t in curl sha256sum patchelf; do
  command -v "$t" >/dev/null || { echo "missing tool: $t (Ubuntu/Debian: apt install $t; or: pip install patchelf)" >&2; exit 1; }
done

# sha256  url   (oxen = deb.oxen.io noble; ubuntu = snapshot.ubuntu.com 20261127T000000Z, newest noble/-updates/-security build of each lib, so the bundled libunbound, gnutls, libsodium, libevent, libtasn1, p11-kit, libidn2 and nettle carry the Ubuntu security fixes)
PINS=$(cat <<'PINS'
1ac17678679e030559e4382b2343f38fcaf7eceb98e6c6921c96cacd7c2bdb73 https://deb.oxen.io/pool/main/s/session-router/session-router-bin_1.1.1-2~ubuntu2404_amd64.deb
2f253c869c716a78e16505a57efa512a8074c535f820628834549f7bae3ece80 https://deb.oxen.io/pool/main/s/session-router/libsessionrouter1.1_1.1.1-2~ubuntu2404_amd64.deb
d274a87a8dec7aa319d907eecb4196267058250a6ef6c56649bbc751b259fc40 https://deb.oxen.io/pool/main/s/session-router/libsessionrouter-core1.1_1.1.1-2~ubuntu2404_amd64.deb
215549eceba16eda99e7f514fe1ca96304404374e99ea6a9a74254995f25e17e https://deb.oxen.io/pool/main/n/ngtcp2/libngtcp2-16_1.26.0+stf1-1~ubuntu2404_amd64.deb
a051969a2ab3005e4038a048d8948a4fc379d523ea072802d8169dc5362874c5 https://deb.oxen.io/pool/main/n/ngtcp2/libngtcp2-crypto-gnutls8_1.26.0+stf1-1~ubuntu2404_amd64.deb
dc1b918e1dc04d6255396fbac545aa2bcde57406ecb726216db60bf180dcfa33 https://deb.oxen.io/pool/main/o/oxen-logging/liboxen-logging1.2_1.2.0-2~ubuntu2404_amd64.deb
18d2374dc12c4957d7512d8a5dfb75149fe403f16ea102c07180a58897b638a4 https://deb.oxen.io/pool/main/o/oxen-libquic/liboxen-quic-event1.14_1.14.1-1~ubuntu2404_amd64.deb
ef4efe92ad9b0e7b19230a3e3298b6f8a7a867ab58384d5cfcf7463995986119 https://deb.oxen.io/pool/main/o/oxen-libquic/liboxen-quic-utils1.14_1.14.1-1~ubuntu2404_amd64.deb
ea2886203371f75b1992b0926e11463007f9fb8176ef1a235fa16216a78a6f53 https://deb.oxen.io/pool/main/o/oxen-libquic/liboxen-quic1.14_1.14.1-1~ubuntu2404_amd64.deb
187f7b8efd28d43da9d16dcc4af0896b6fb63d01bd94189c0cc86ddd32af7259 https://deb.oxen.io/pool/main/o/oxenmq/liboxenmq1.3.2_1.3.2-6~ubuntu2404_amd64.deb
083ced6efb23476cb4de4e441b741af02db5653e67fa7fcd6cf7e5f7b78f6101 https://snapshot.ubuntu.com/ubuntu/20261127T000000Z/pool/main/libe/libevent/libevent-2.1-7t64_2.1.12-stable-9ubuntu2.2_amd64.deb
2a5264b572f5fe50fc9d63e115d308c79b9fb746d13cc55b5ea1f0f01a78daa7 https://snapshot.ubuntu.com/ubuntu/20261127T000000Z/pool/main/libe/libevent/libevent-core-2.1-7t64_2.1.12-stable-9ubuntu2.2_amd64.deb
0adf5bc30f0326ad4aa36541f4dfa4a0d5f42c5564f74c0112caf8b3c13a7fbb https://snapshot.ubuntu.com/ubuntu/20261127T000000Z/pool/main/libe/libevent/libevent-pthreads-2.1-7t64_2.1.12-stable-9ubuntu2.2_amd64.deb
637e6a7744de08cd331a41f4efd0d24e6ea9064843dea9d1c6ca87bdb5f038a2 https://snapshot.ubuntu.com/ubuntu/20261127T000000Z/pool/main/libf/libffi/libffi8_3.4.6-1build1_amd64.deb
0a9dd337aea7ae59aba44994a92dd2780365b534a714518477c4e906f0efd297 https://snapshot.ubuntu.com/ubuntu/20261127T000000Z/pool/universe/f/fmtlib/libfmt9_9.1.0+ds1-2_amd64.deb
285f8a505dfa8e1b33f357a9d8d3477ad35bf18c0b34771a6df4c25923f3ae0d https://snapshot.ubuntu.com/ubuntu/20261127T000000Z/pool/main/g/gmp/libgmp10_6.3.0+dfsg-2ubuntu6.1_amd64.deb
b8944756260c5ea6b7fac019745f931f905aa7a4df0763676b1b25c911b692e2 https://snapshot.ubuntu.com/ubuntu/20261127T000000Z/pool/main/g/gnutls28/libgnutls30t64_3.8.3-1.1ubuntu3.6_amd64.deb
a9b5f7e9d49ba9060e1c933567046fbc6feab6096799cbf550b7214dc9b0f49b https://snapshot.ubuntu.com/ubuntu/20261127T000000Z/pool/main/n/nettle/libhogweed6t64_3.9.1-2.2build1.1_amd64.deb
46bfd10df095a23b65f58115de47a547c9a2d14627749bd0423ae78c14be77d3 https://snapshot.ubuntu.com/ubuntu/20261127T000000Z/pool/main/libi/libidn2/libidn2-0_2.3.7-2build1.1_amd64.deb
0cccf7701765b5a633b964ed551c2bd1c074cad17daea8fa20a4e9cad0adb5a8 https://snapshot.ubuntu.com/ubuntu/20261127T000000Z/pool/universe/j/jemalloc/libjemalloc2_5.3.0-2build1_amd64.deb
6d97fbc1972633083f08f51ccab433606c97bbceb897c631c66495117ca3406f https://snapshot.ubuntu.com/ubuntu/20261127T000000Z/pool/main/n/nettle/libnettle8t64_3.9.1-2.2build1.1_amd64.deb
e7c58aeac19d89f5f1492dfaa52b8623bcd56edc40983f5243ad56d94f477bf2 https://snapshot.ubuntu.com/ubuntu/20261127T000000Z/pool/main/p/p11-kit/libp11-kit0_0.25.3-4ubuntu2.2_amd64.deb
74d6f8fbd65f7f71b6f4f4223bef5fb57c1c14cd4e9ce788ead2b88e8c3ee236 https://snapshot.ubuntu.com/ubuntu/20261127T000000Z/pool/main/libs/libsodium/libsodium23_1.0.18-1ubuntu0.24.04.1_amd64.deb
e69e315e1596b6cf97a714ae797e55d42765664a739a0b30beac35164a4edaff https://snapshot.ubuntu.com/ubuntu/20261127T000000Z/pool/universe/s/spdlog/libspdlog1.12_1.12.0+ds-2build1_amd64.deb
f82c9ad142f952ea523bda5bfca7bb0802af3a50b8c0f0dd9ec18cdfa104bde7 https://snapshot.ubuntu.com/ubuntu/20261127T000000Z/pool/main/libt/libtasn1-6/libtasn1-6_4.19.0-3ubuntu0.24.04.2_amd64.deb
e1d2295698567b1dfadc940d7fd69a8bab9be617bb886de2fc8297de514df3b0 https://snapshot.ubuntu.com/ubuntu/20261127T000000Z/pool/main/u/unbound/libunbound8_1.19.2-1ubuntu3.12_amd64.deb
203d7657b5f54633fba1a9c9b784d556ef83c9f6787b3185ba55a88e07b865a3 https://snapshot.ubuntu.com/ubuntu/20261127T000000Z/pool/main/libu/libunistring/libunistring5_1.1-2build1.1_amd64.deb
PINS
)

# The patched build (exits): pinned by dist/session-router-$SR_BUILD/SHA256SUMS
LOCAL_PINS=""
LOCAL_DIR="${SR_EXIT_DEBS:-$HERE/dist/session-router-$SR_BUILD}"
if [[ -z "$LOCAL_PINS" && "${SR_OFFICIAL:-0}" != 1 ]]; then
  # A newer build: drop its three .debs and a SHA256SUMS (sha256sum format)
  # into dist/session-router-<build>/, commit them, and run with SR_BUILD=<build>.
  if [[ -f "$LOCAL_DIR/SHA256SUMS" ]]; then
    LOCAL_PINS=$(grep -E '^[0-9a-f]{64}  (session-router-bin|libsessionrouter1\.1|libsessionrouter-core1\.1)_.*\.deb$' "$LOCAL_DIR/SHA256SUMS" || true)
  fi
  if [[ $(grep -c . <<<"$LOCAL_PINS") != 3 ]]; then
    echo "no pins for build $SR_BUILD (need $LOCAL_DIR/SHA256SUMS listing the three router .debs)" >&2; exit 1
  fi
  VERSION=$(sed -nE 's/^[0-9a-f]{64}  session-router-bin_(.*)_amd64\.deb$/\1/p' <<<"$LOCAL_PINS")
fi
if [[ "${SR_OFFICIAL:-0}" != 1 ]]; then
  # drop the stock router packages; the patched ones replace them
  PINS=$(grep -vE '/(session-router-bin|libsessionrouter1\.1|libsessionrouter-core1\.1)_' <<<"$PINS")
fi

CACHE="${SR_FETCH_CACHE:-${XDG_CACHE_HOME:-$HOME/.cache}/swap-wallet/session-router-debs}"
mkdir -p "$CACHE"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

unpack() { # deb dir
  if command -v dpkg-deb >/dev/null; then
    dpkg-deb -x "$1" "$2"
  else
    (cd "$WORK" && rm -f data.tar.* && ar x "$1" && tar -xf data.tar.* -C "$2")
  fi
}

while read -r sum url; do
  [[ -z "$sum" ]] && continue
  f="$CACHE/$(basename "$url")"
  if [[ ! -f "$f" ]] || ! echo "$sum  $f" | sha256sum -c --status; then
    echo "fetch $(basename "$url")"
    curl -fsSL --retry 3 -o "$f.part" "$url"
    mv "$f.part" "$f"
  fi
  if ! echo "$sum  $f" | sha256sum -c --status; then
    echo "CHECKSUM MISMATCH for $(basename "$url"); refusing to continue" >&2
    rm -f "$f"
    exit 1
  fi
  unpack "$f" "$WORK/root"
done <<<"$PINS"

if [[ "${SR_OFFICIAL:-0}" != 1 ]]; then
  while read -r sum name; do
    [[ -z "$sum" ]] && continue
    f="$LOCAL_DIR/$name"
    if [[ ! -f "$f" ]] || ! echo "$sum  $f" | sha256sum -c --status; then
      echo "CHECKSUM MISMATCH or missing $name in $LOCAL_DIR; refusing to continue" >&2
      exit 1
    fi
    unpack "$f" "$WORK/root"
  done <<<"$LOCAL_PINS"
fi

rm -rf "$OUT.new"
mkdir -p "$OUT.new/bin" "$OUT.new/lib" "$OUT.new/share/doc"
cp "$WORK/root/usr/bin/session-router" "$OUT.new/bin/"
cp -a "$WORK/root/usr/lib/x86_64-linux-gnu/"*.so* "$OUT.new/lib/"
cp -a "$WORK/root/usr/share/doc/"* "$OUT.new/share/doc/" 2>/dev/null || true
OUT_ABS="$(mkdir -p "$OUT" && cd "$OUT" && pwd)"
patchelf --set-rpath "$OUT_ABS/lib" "$OUT.new/bin/session-router"
for so in "$OUT.new/lib/"*.so*; do
  [[ -L "$so" ]] && continue
  patchelf --set-rpath "$OUT_ABS/lib" "$so" 2>/dev/null || true
done
echo "$VERSION" > "$OUT.new/VERSION"
rm -rf "$OUT"
mv "$OUT.new" "$OUT"

if ! "$OUT/bin/session-router" --version >/dev/null 2>&1; then
  echo "session-router does not run here (missing system library?):" >&2
  ldd "$OUT/bin/session-router" | grep "not found" >&2 || true
  exit 1
fi
echo "installed $("$OUT/bin/session-router" --version 2>/dev/null | head -1) in $OUT"

if [[ $SETCAP == 1 ]]; then
  echo "Giving the router permission to create its private network adapter (needs sudo once):"
  if command -v setcap >/dev/null; then
    sudo setcap cap_net_admin+ep "$OUT/bin/session-router"
  else
    # No libcap tools: write the same xattr setcap would (v2, cap_net_admin, +ep).
    sudo python3 -c 'import os,struct,sys; os.setxattr(sys.argv[1],"security.capability",struct.pack("<IIIII",0x02000001,1<<12,0,0,0))' "$OUT/bin/session-router"
  fi
  echo "done: the router can create its own adapter; it still runs as you, not root."
else
  echo
  echo "One more step (once, needs sudo): let the router create its private network"
  echo "adapter without running as root:"
  echo "  sudo setcap cap_net_admin+ep $OUT/bin/session-router"
fi
