#!/bin/sh
# Re-create pinned upstream clones under <name>/src and apply our patches: <name>/patches to the
# clone itself, <name>/submodule-patches/<path>/ to its submodule at <path>.
# usage: ./fetch.sh [name...]     (default: all)
set -eu
cd "$(dirname "$0")"
here=$PWD

apply() { # <repo-dir> <patch-dir>
  ls "$2"/*.patch >/dev/null 2>&1 || return 0
  git -C "$1" -c user.name=snowlink -c user.email=snowlink@localhost am -q --3way "$2"/*.patch
}

grep -v '^#' PINS.txt | while read -r name repo commit _ branch _; do
  [ $# -gt 0 ] && ! echo " $* " | grep -q " $name " && continue
  [ -d "$name/src/.git" ] || git clone -q --filter=blob:none --no-checkout "$repo" "$name/src"
  git -C "$name/src" fetch -q --depth 1 origin "$commit"
  git -C "$name/src" checkout -q -B snowlink "$commit"
  apply "$name/src" "$here/$name/patches"
  # v2rayN.Desktop needs GlobalHotKeys, v2rayNG its core library and hev-socks5-tunnel (which has
  # submodules of its own), FlClash its core. FlClash lists some by SSH URL; fetch them over HTTPS.
  if [ -f "$name/src/.gitmodules" ]; then
    git -C "$name/src" -c url.https://github.com/.insteadOf=git@github.com: \
      submodule update -q --init --recursive --force --depth 1
    for dir in "$here/$name"/submodule-patches/*/; do
      [ -d "$dir" ] && apply "$name/src/$(basename "$dir")" "${dir%/}"
    done
  fi
  echo "$name: $(git -C "$name/src" log --oneline -1)"
done
