#!/bin/sh
# Cross-build the patched cores. Needs Go >= 1.26 and the repo root two levels above <name>/src.
# usage: ./build.sh mihomo|sing-box|xray [os/arch ...]
# Default targets: linux/amd64 linux/arm64 linux/arm linux/mips linux/mipsle windows/amd64 windows/arm64 darwin/amd64 darwin/arm64 android/arm64 android/arm
set -eu
cd "$(dirname "$0")"
name="$1"; shift
[ $# -gt 0 ] || set -- \
  linux/amd64 linux/arm64 linux/arm linux/mips linux/mipsle \
  windows/amd64 windows/arm64 \
  darwin/amd64 darwin/arm64 \
  android/arm64 android/arm

shortrev=$(git rev-parse --short HEAD 2>/dev/null || echo dev)
# Upstream format (`date -u`): ClashX Meta only accepts a core whose -v line ends with it.
builddate=$(LC_ALL=C date -u)
mkdir -p "$name/build"
for t in "$@"; do
  os=${t%/*}; ar=${t#*/}; extra=""; ext=""; arname="$ar"
  case $ar in
    mips|mipsle) extra="GOMIPS=softfloat" ;;
    arm)         extra="GOARM=7"; arname="armv7" ;;
  esac
  [ "$os" = windows ] && ext=.exe
  ver=""; tags=""; ldflags="-s -w"; pkg=.
  case $name in
    mihomo)
      out="$PWD/$name/build/mihomo-$os-$arname$ext"
      pkg=.
      ver="${SNOWLINK_VERSION:-v1.19.34-snowlink.$shortrev}"
      ldflags="-s -w -X github.com/metacubex/mihomo/constant.Version=$ver -X 'github.com/metacubex/mihomo/constant.BuildTime=$builddate'"
      ;;
    sing-box)
      out="$PWD/$name/build/snowbox-$os-$arname$ext"
      pkg=./cmd/sing-box
      tags="with_gvisor,with_quic,with_utls,with_clash_api,with_v2ray_api,with_dhcp,with_wireguard,with_acme,with_tailscale"
      ver="${SNOWLINK_VERSION:-snowbox-$shortrev}"
      ldflags="-s -w -X github.com/sagernet/sing-box/constant.Version=$ver"
      ;;
    xray)
      out="$PWD/$name/build/snowxray-$os-$arname$ext"
      pkg=./main
      ldflags="-s -w -buildid= -checklinkname=0"
      ;;
    *)
      echo "unknown core: $name" >&2; exit 2
      ;;
  esac
  cgo=0; cc_env=""
  case "$os/$ar" in
    android/arm)   triple=armv7a-linux-androideabi21 ;;
    android/amd64) triple=x86_64-linux-android21 ;;
    android/386)   triple=i686-linux-android21 ;;
    *)             triple="" ;;
  esac
  if [ -n "$triple" ]; then
    # Go requires external linking (NDK clang) for these android targets.
    ndk="${ANDROID_NDK_HOME:-${ANDROID_NDK_ROOT:-}}"
    if [ -z "$ndk" ]; then
      # Fall back to the newest side-by-side NDK inside the Android SDK (Android Studio's SDK Manager installs it there).
      for sdk in "${ANDROID_HOME:-}" "${ANDROID_SDK_ROOT:-}" "${LOCALAPPDATA:-}/Android/Sdk" "$HOME/Android/Sdk" "$HOME/Library/Android/sdk"; do
        [ -n "$sdk" ] && [ -d "$sdk/ndk" ] || continue
        ndk=$(ls -d "$sdk"/ndk/*/ 2>/dev/null | sort -V | tail -1 | sed 's:/$::')
        [ -n "$ndk" ] && break
      done
    fi
    if [ -n "$ndk" ]; then
      # On Windows the NDK ships .cmd wrappers; the extensionless files are shell scripts Go cannot exec there.
      cc=$(ls "$ndk"/toolchains/llvm/prebuilt/windows-*/bin/$triple-clang.cmd 2>/dev/null | head -1 || true)
      [ -n "$cc" ] || cc=$(ls "$ndk"/toolchains/llvm/prebuilt/*/bin/$triple-clang 2>/dev/null | head -1 || true)
      if [ -n "$cc" ]; then
        cgo=1
        cc_env="CC=$cc"
      fi
    fi
    if [ "$cgo" = 0 ]; then
      echo "skip $t: $t requires Android NDK (set ANDROID_NDK_HOME)" >&2
      continue
    fi
  fi
  (cd "$name/src" && env CGO_ENABLED=$cgo $cc_env GOOS=$os GOARCH=$ar $extra go build -trimpath -ldflags="$ldflags" ${tags:+-tags "$tags"} -o "$out" "$pkg")
  echo "built $out"
done
