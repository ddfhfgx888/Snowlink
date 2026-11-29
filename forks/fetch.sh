#!/bin/sh
# Re-create pinned upstream clones under <name>/src and apply our patches.
# usage: ./fetch.sh [name...]     (default: all)
set -eu
cd "$(dirname "$0")"
grep -v '^#' PINS.txt | while read -r name repo commit _ branch _; do
  [ $# -gt 0 ] && ! echo " $* " | grep -q " $name " && continue
  [ -d "$name/src/.git" ] || git clone -q --filter=blob:none --no-checkout "$repo" "$name/src"
  git -C "$name/src" fetch -q --depth 1 origin "$commit"
  git -C "$name/src" checkout -q -B snowlink "$commit"
  if ls "$name"/patches/*.patch >/dev/null 2>&1; then
    git -C "$name/src" -c user.name=snowlink -c user.email=snowlink@localhost am -q --3way "$PWD/$name"/patches/*.patch
  fi
  # v2rayN.Desktop (the macOS/Linux Avalonia app) needs the GlobalHotKeys submodule.
  # FlClash lists its submodules (core/Clash.Meta, plugins/prism_ui) by SSH URL; fetch them over HTTPS.
  [ -f "$name/src/.gitmodules" ] && git -C "$name/src" -c url.https://github.com/.insteadOf=git@github.com: submodule update -q --init --depth 1
  echo "$name: $(git -C "$name/src" log --oneline -1)"
done
