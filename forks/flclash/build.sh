#!/bin/sh
# Build FlClash Snowlink.
#
#   sh forks/fetch.sh flclash                     # clone the pinned FlClash, apply patches/, init submodules
#   sh forks/flclash/build.sh android [outdir]    # arm64-v8a, armeabi-v7a, x86_64 APKs
#   sh forks/flclash/build.sh macos|windows|linux [outdir]   # this host's desktop packages
#
# Needs Go, Flutter 3.50.x, rustup (the rust-toolchain.toml files pull Rust 1.99.0 and its targets)
# and, for Android, a JDK 17+ and the Android SDK in ANDROID_HOME (AGP installs NDK 28.2).
# Desktop packaging is upstream's tool/package.dart: macOS needs `npm i -g appdmg`, Windows needs
# Inno Setup 6 (INNO_SETUP_PATH), Linux the packages in upstream's .agents/project.md.
# Android signing: FLCLASH_KEYSTORE_B64 + FLCLASH_STORE_PASSWORD (+ FLCLASH_KEY_ALIAS, default
# snowlink) sign the release APKs as io.github.snowlink.flclash. Without them, or an existing
# src/android/app/keystore.jks + local.properties, Gradle signs with the debug key and the app
# id gets upstream's ".dev" suffix.
# On Windows run Flutter from PowerShell (its scripts need pwsh on PATH); the Android build there
# also needs a libclang.dll for rquickjs's bindgen, which Windows NDKs do not ship.
set -eu
target="${1:?usage: build.sh android|macos|windows|linux [outdir]}"
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && (pwd -W 2>/dev/null || pwd))
src="$here/src"
out="${2:-$here/build}"
meta="$src/core/Clash.Meta"
[ -e "$meta/.git" ] || { echo "run: sh forks/fetch.sh flclash" >&2; exit 2; }

rev=$(git -C "$here" rev-parse --short HEAD 2>/dev/null || echo dev)

# The core is a submodule, so fetch.sh's git am leaves it alone: add the snowlink outbound
# (shared with the standalone mihomo build) and the share-link converter on top of its pin.
if ! git -C "$meta" log --format=%s | grep -qx 'Add snowlink outbound adapter'; then
  git -C "$meta" -c user.name=snowlink -c user.email=snowlink@localhost am -q --3way \
    "$here"/../mihomo/patches/*.patch "$here"/core-patches/*.patch
fi

# The core embeds this bundle; upstream's release workflow fetches the same pinned file.
bundle="$meta/component/ca/ca-certificates.crt"
if [ ! -s "$bundle" ]; then
  curl -fsSL --retry 3 -o "$bundle" https://curl.se/ca/cacert-2026-09-25.pem
  echo "a41b5d356aea97a529fe27e0f7316d2f9d946d75927476cf9cf1b90637d00505  $bundle" | sha256sum -c -
fi

# patches/ points snowlink.local at the repo root relative to src/core; SNOWLINK_ROOT
# builds against another checkout of the snowlink core instead.
(cd "$src/core" && go mod edit -replace=snowlink.local="${SNOWLINK_ROOT:-$root}")
sed -i.bak "s/^core_version: .*/core_version: v1.19.34-snowlink.$rev/" "$src/build_config.yaml"
rm -f "$src/build_config.yaml.bak"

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
    flutter build apk --dart-define-from-file=env.json --split-per-abi \
      --target-platform android-arm64,android-arm,android-x64
    for abi in arm64-v8a armeabi-v7a x86_64; do
      cp "build/app/outputs/flutter-apk/app-$abi-release.apk" "$out/FlClash-Snowlink_${ver}_$abi-$rev.apk"
    done
    ;;
  macos|windows|linux)
    flutter pub get
    rm -rf dist
    dart tool/package.dart "$target" --env stable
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
