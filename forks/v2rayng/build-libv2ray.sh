#!/bin/sh
# Build custom libv2ray.aar for v2rayNG using our snowlink-enabled Xray-core.
# Builds the AndroidLibXrayLite commit v2rayNG pins, which fetch.sh patches for our Xray.
# Requires: Go >= 1.27, Android SDK + NDK (ANDROID_HOME, ANDROID_NDK_HOME), gomobile.
set -eu
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
XRAY_SRC="$ROOT/forks/xray/src"
OUT_AAR="${1:-$ROOT/forks/v2rayng/src/V2rayNG/app/libs/libv2ray.aar}"

LIB_SRC="$ROOT/forks/v2rayng/src/AndroidLibXrayLite"

[ -d "$XRAY_SRC/proxy/snowlink" ] && [ -f "$LIB_SRC/go.mod" ] \
  || { echo "Run forks/fetch.sh xray v2rayng first" >&2; exit 1; }

WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

cp -r "$LIB_SRC" "$WORK/AndroidLibXrayLite"
rm -rf "$WORK/AndroidLibXrayLite/.git"
cd "$WORK/AndroidLibXrayLite"

go mod edit \
  -replace="github.com/xtls/xray-core=$XRAY_SRC" \
  -replace="snowlink.local=$ROOT"
go mod tidy

go install golang.org/x/mobile/cmd/gomobile@latest
go install golang.org/x/mobile/cmd/gobind@latest
gomobile init

mkdir -p "$(dirname "$OUT_AAR")"
CGO_LDFLAGS="-Wl,-z,max-page-size=16384" gomobile bind -v -androidapi 21 \
  -target="${GOMOBILE_TARGETS:-android/arm64,android/arm,android/amd64,android/386}" \
  -ldflags="-s -w -buildid= -checklinkname=0" \
  -o "$OUT_AAR" .
echo "Built $OUT_AAR"
