#!/bin/sh
# Build "Clash Verge Snowlink" (Clash Verge Rev + patches/ + the snowlink mihomo as both sidecars).
# usage: sh forks/clash-verge/build.sh <rust-target-triple> <kernels-dir> [src-dir]
#   e.g. sh forks/clash-verge/build.sh x86_64-pc-windows-msvc dist/d20640f/kernels
#        sh forks/clash-verge/build.sh aarch64-apple-darwin release/cores
# Needs: Rust (rustup), Node 24 + pnpm, and on Linux the Tauri system packages.
# Run `sh forks/fetch.sh clash-verge` first unless src-dir is an already patched tree.
set -eu
TRIPLE="$1"
KERNELS=$(cd "$2" && pwd)
SRC="${3:-$(dirname "$0")/src}"
cd "$SRC"

case "$TRIPLE" in
  x86_64-pc-windows-msvc)    core="mihomo-windows-amd64.exe"; ext=".exe" ;;
  aarch64-pc-windows-msvc)   core="mihomo-windows-arm64.exe"; ext=".exe" ;;
  aarch64-apple-darwin)      core="mihomo-darwin-arm64"; ext="" ;;
  x86_64-apple-darwin)       core="mihomo-darwin-amd64"; ext="" ;;
  x86_64-unknown-linux-gnu)  core="mihomo-linux-amd64"; ext="" ;;
  aarch64-unknown-linux-gnu) core="mihomo-linux-arm64"; ext="" ;;
  *) echo "unsupported target: $TRIPLE" >&2; exit 1 ;;
esac

# prebuild.mjs keeps sidecars that already exist, so the snowlink core is never replaced by an upstream download.
mkdir -p src-tauri/sidecar
for name in verge-mihomo verge-mihomo-alpha; do
  cp "$KERNELS/$core" "src-tauri/sidecar/$name-$TRIPLE$ext"
  chmod 755 "src-tauri/sidecar/$name-$TRIPLE$ext"
done
"src-tauri/sidecar/verge-mihomo-$TRIPLE$ext" -v 2>/dev/null | grep -q snowlink \
  || echo "note: cannot run the $TRIPLE core here (cross build?), skipping the version check"

pnpm install --frozen-lockfile
pnpm run prebuild "$TRIPLE"
pnpm run build --target "$TRIPLE"
echo "bundles: $SRC/target/$TRIPLE/release/bundle"
