#!/bin/sh
# Install the snowlink-enabled mihomo as OpenClash's Meta core on an OpenWrt router.
# usage (on the router):  sh install-core.sh /tmp/mihomo-linux-arm64
# Keeps the stock core as clash_meta.orig so you can roll back.
set -eu
SRC="${1:?path to mihomo binary built from forks/mihomo}"
DEST=/etc/openclash/core
# OpenClash keeps the core in /tmp on small-flash devices (see init.d/openclash)
[ -d /tmp/etc/openclash/core ] && [ ! -e /etc/openclash/core/clash_meta ] && DEST=/tmp/etc/openclash/core
mkdir -p "$DEST"
[ -f "$DEST/clash_meta" ] && [ ! -f "$DEST/clash_meta.orig" ] && cp "$DEST/clash_meta" "$DEST/clash_meta.orig"
cp "$SRC" "$DEST/clash_meta.new"
chmod 755 "$DEST/clash_meta.new"
"$DEST/clash_meta.new" -v
mv "$DEST/clash_meta.new" "$DEST/clash_meta"
echo "installed to $DEST/clash_meta"
echo "NOTE: turn off OpenClash 'update core' / auto update, or it will replace this binary."
/etc/init.d/openclash restart 2>/dev/null || true
