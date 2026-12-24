#!/bin/sh
# Build FlClash Snowlink.
#
#   sh forks/fetch.sh flclash                     # clone the pinned FlClash, apply patches/, init submodules
#   sh forks/flclash/build.sh android [outdir]    # arm64-v8a, armeabi-v7a, x86_64 APKs
#   sh forks/flclash/build.sh macos|windows|linux [outdir]   # this host's desktop packages
#
# Needs Flutter 3.50.3, Go 1.27.3 exactly (Concord builds its Go library with no other; go.mod in
# concord/crates/tsnet/go names it), a C compiler, rustup (rust-toolchain.toml pulls Rust 1.100.0 and
# its targets) and, for Android, a JDK 17+ and the Android SDK in ANDROID_HOME with NDK r28c.
# Desktop packaging is upstream's tool/package.dart: macOS needs `npm i -g appdmg`, Windows needs
# Inno Setup 6 (INNO_SETUP_PATH), NASM, LLVM (LIBCLANG_PATH) and MinGW gcc, Linux the packages in
# upstream's .agents/project.md.
# Android signing: FLCLASH_KEYSTORE_B64 + FLCLASH_STORE_PASSWORD (+ FLCLASH_KEY_ALIAS, default
# snowlink) sign the release APKs as io.github.snowlink.flclash. Without them, or an existing
# src/android/app/keystore.jks + local.properties, Gradle signs with the debug key and the app
# id gets upstream's ".dev" suffix.
# On Windows run Flutter from PowerShell (its scripts need pwsh on PATH).
set -eu
target="${1:?usage: build.sh android|macos|windows|linux [outdir]}"
here=$(cd "$(dirname "$0")" && pwd)
src="$here/src"
out="${2:-$here/build}"
tsnet="$src/concord/crates/tsnet/go"
[ -f "$tsnet/snowlink.go" ] || { echo "run: sh forks/fetch.sh flclash" >&2; exit 2; }

rev=$(git -C "$here" rev-parse --short HEAD 2>/dev/null || echo dev)

# The core embeds this bundle; upstream's release workflow fetches the same pinned file.
bundle="$src/concord/assets/ca-certificates.crt"
sum=a41b5d356aea97a529fe27e0f7316d2f9d946d75927476cf9cf1b90637d00505
if ! echo "$sum  $bundle" | sha256sum -c - >/dev/null 2>&1; then
  curl -fsSL --retry 3 -o "$bundle" https://curl.se/ca/cacert-2026-09-25.pem
  echo "$sum  $bundle" | sha256sum -c -
fi

# The patches point snowlink.local at the repo root, but Concord's release build (xtask dist) refuses
# a source directory outside its workspace. Build from a copy of the packages the core needs;
# SNOWLINK_ROOT takes them from another checkout.
root="${SNOWLINK_ROOT:-$here/../..}"
copy="$src/concord/crates/tsnet/snowlink"
rm -rf "$copy"
mkdir -p "$copy"
cp -R "$root/go.mod" "$root/go.sum" "$root/api" "$root/core" "$copy/"
find "$copy" -name '*_test.go' -exec rm -f {} +
(cd "$tsnet" && GOTOOLCHAIN=local go mod edit -replace=snowlink.local=../snowlink)
# A core without its Go library has no snowlink outbound: fail instead of shipping one.
export CONCORD_TSNET_REQUIRED=1

ver=$(sed -n 's/^version: *\([^+]*\).*/\1/p' "$src/pubspec.yaml")
cd "$src"
mkdir -p "$out"

case $target in
  android)
    if [ -n "${FLCLASH_KEYSTORE_B64:-}" ]; then
      printf '%s' "$FLCLASH_KEYSTORE_B64" | base64 -d > android/app/keystore.jks
      {
        echo "storePassword=$FLCLASH_STORE_PASSWORD"
        echo "keyAlias=${FLCLASH_KEY_ALIAS:-snowlink}"
        echo "keyPassword=${FLCLASH_KEY_PASSWORD:-$FLCLASH_STORE_PASSWORD}"
      } >> android/local.properties
    fi
    printf '{"APP_ENV":"stable","RELEASE_TAG":"v%s"}' "$ver" > env.json
    flutter pub get
    # Upstream's build number stays the same between our releases; Android needs it to grow.
    flutter build apk --dart-define-from-file=env.json --split-per-abi --build-number="$(date -u +%Y%m%d)01" \
      --target-platform android-arm64,android-arm,android-x64
    for abi in arm64-v8a armeabi-v7a x86_64; do
      cp "build/app/outputs/flutter-apk/app-$abi-release.apk" "$out/FlClash-Snowlink_${ver}_$abi-$rev.apk"
    done
    ;;
  macos|windows|linux)
    flutter pub get
    rm -rf dist
    dart tool/package.dart "$target" --env stable --tag "v$ver"
    for f in dist/FlClash-*; do
      case $f in *SHA256SUMS) continue ;; esac
      b=$(basename "$f")
      cp "$f" "$out/FlClash-Snowlink_${b#FlClash-}"
    done
    ;;
  *)
    echo "unknown target: $target" >&2; exit 2 ;;
esac
(cd "$out" && sha256sum FlClash-Snowlink_*)
