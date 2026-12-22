#!/bin/sh
# Build the hev-socks5-tunnel libraries v2rayNG loads for its VPN and root modes, which upstream
# keeps out of the repository, and put them where Gradle packages them.
# Requires: Android NDK (NDK_HOME or ANDROID_NDK_HOME). Run forks/fetch.sh v2rayng first.
set -eu
SRC=$(cd "$(dirname "$0")/src" && pwd)
[ -f "$SRC/hev-socks5-tunnel/third-part/lwip/Android.mk" ] || { echo "Run forks/fetch.sh v2rayng first" >&2; exit 1; }
NDK_HOME="${NDK_HOME:-${ANDROID_NDK_HOME:-}}" bash "$SRC/compile-hevtun.sh"
mkdir -p "$SRC/V2rayNG/app/libs"
cp -r "$SRC/libs/." "$SRC/V2rayNG/app/libs/"
for abi in arm64-v8a armeabi-v7a x86_64 x86; do
  for lib in libhev-socks5-tunnel.so libhevsockstun.so; do
    [ -s "$SRC/V2rayNG/app/libs/$abi/$lib" ] || { echo "missing $abi/$lib" >&2; exit 1; }
  done
done
