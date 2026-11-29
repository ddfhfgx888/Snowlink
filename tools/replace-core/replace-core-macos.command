#!/bin/sh
# snowlink: double-click in Finder. Replaces the core of Clash Verge Rev / Mihomo Party / Clash Party,
# then asks for a subscription URL or snowlink:// link to import.
cd "$(dirname "$0")" || exit 1
sh ./replace-core-macos.sh "$@" || { printf 'Press Enter to close'; read -r _; exit 1; }
printf '\n[snowlink] Paste a subscription URL or snowlink:// link to import (Enter to skip): '
read -r LINK
[ -n "$LINK" ] && sh ./replace-core-macos.sh --no-replace --import "$LINK"
printf 'Press Enter to close'; read -r _
