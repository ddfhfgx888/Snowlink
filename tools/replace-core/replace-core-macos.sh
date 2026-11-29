#!/bin/sh
# snowlink: one-click core replacement, rollback and link import for macOS
# (Clash Verge Rev, Mihomo Party / Clash Party). Clears quarantine and ad-hoc signs the core.
# The stock core is kept once as <core>.snowlink-orig; --restore puts it back.
set -eu

CLIENT="auto"
TARGET=""
CORE_FILE=""
KERNEL_DIR=""
BASE_URL=""
EXPECTED_SHA=""
SHA_SUMS_FILE=""
IMPORT=""
NAME=""
RESTORE=0
NO_STOP=0
NO_REPLACE=0
LIST=0
RESIGN_APP=0
SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)

usage() {
  cat <<'EOF'
Usage: replace-core-macos.sh [options]
  --client clash-verge|mihomo-party|auto  Target GUI (default: every one found)
  --target PATH            Explicit core path inside an .app
  --core-file PATH         Local snowlink mihomo binary
  --kernel-dir DIR         Folder with mihomo-darwin-<arch> and SHA256SUMS (here or parent)
  --sha256 HEX             Expected SHA256 of --core-file
  --sha256sums FILE        SHA256SUMS file
  --base-url https://...   Release base URL (SHA256SUMS + core, https only)
  --import "LINK..."       Subscription URL, or one or more snowlink:// links
  --name NAME              Profile name for --import
  --no-replace             Only import
  --restore                Put the stock core back
  --list                   Show what was found and exit
  --resign-app             Also ad-hoc re-sign the whole .app (only if macOS refuses to start it)
  --no-stop                Do not quit the app before replacing
Without --core-file/--kernel-dir/--base-url a kernels folder next to this script is used.
EOF
}

say() { printf '[snowlink] %s\n' "$*"; }
die() { printf '[snowlink] ERROR: %s\n' "$*" >&2; exit 1; }

while [ $# -gt 0 ]; do
  case "$1" in
    --client)     CLIENT="$2"; shift 2 ;;
    --target)     TARGET="$2"; shift 2 ;;
    --core-file)  CORE_FILE="$2"; shift 2 ;;
    --kernel-dir) KERNEL_DIR="$2"; shift 2 ;;
    --base-url)   BASE_URL="$2"; shift 2 ;;
    --sha256)     EXPECTED_SHA=$(printf '%s' "$2" | tr 'A-F' 'a-f'); shift 2 ;;
    --sha256sums) SHA_SUMS_FILE="$2"; shift 2 ;;
    --import)     IMPORT="$2"; shift 2 ;;
    --name)       NAME="$2"; shift 2 ;;
    --no-replace) NO_REPLACE=1; shift ;;
    --restore)    RESTORE=1; shift ;;
    --list)       LIST=1; shift ;;
    --resign-app) RESIGN_APP=1; shift ;;
    --no-stop)    NO_STOP=1; shift ;;
    -h|--help)    usage; exit 0 ;;
    *)            die "Unknown option: $1" ;;
  esac
done

case "$(uname -m)" in
  arm64|aarch64) ARCH="arm64" ;;
  x86_64|amd64)  ARCH="amd64" ;;
  *) die "Unsupported macOS architecture: $(uname -m)" ;;
esac
# Rosetta shells report x86_64 on Apple Silicon; prefer the native core.
if [ "$ARCH" = "amd64" ] && [ "$(sysctl -in hw.optional.arm64 2>/dev/null || echo 0)" = "1" ]; then ARCH="arm64"; fi

sha256_file() {
  if command -v shasum >/dev/null 2>&1; then shasum -a 256 "$1" | awk '{print tolower($1)}'
  else sha256sum "$1" | awk '{print tolower($1)}'; fi
}

lookup_sha() {
  awk -v f="$2" '{
    h = tolower($1); n = $2; sub(/^\*/, "", n); sub(/^.*\//, "", n);
    if (n == f && length(h) == 64) { print h; exit }
  }' "$1"
}

download_https() {
  case "$1" in https://*) ;; *) die "Refusing non-HTTPS URL: $1 (only https:// is permitted)" ;; esac
  curl -fsSL --proto '=https' -o "$2" "$1"
}

# ------------------------------------------------------------- targets ("<client>|<path>" lines)
TARGETS=""
# add <client> <kind> <path>: only cores that exist
add() { [ -f "$3" ] && TARGETS="$TARGETS
$1|$2|$3"; return 0; }
want() { [ "$CLIENT" = "auto" ] || [ "$CLIENT" = "$1" ]; }
SUPPORT="$HOME/Library/Application Support"
if [ -n "$TARGET" ]; then
  c="$CLIENT"; k="mihomo"
  [ "$c" = "auto" ] && case "$TARGET" in *Verge*) c="clash-verge" ;; *Nyanpasu*) c="clash-nyanpasu" ;; *GUI.for.SingBox*) c="gui-for-singbox" ;; *GUI.for.Clash*) c="gui-for-clash" ;; *ClashX*) c="clashx-meta" ;; *) c="mihomo-party" ;; esac
  case "$TARGET" in *sing-box*) k="snowbox" ;; esac
  TARGETS="$c|$k|$TARGET"
else
  for root in /Applications "$HOME/Applications"; do
    if want clash-verge; then
      add clash-verge mihomo "$root/Clash Verge.app/Contents/MacOS/verge-mihomo"
      add clash-verge mihomo "$root/Clash Verge.app/Contents/MacOS/verge-mihomo-alpha"
    fi
    if want mihomo-party; then
      for app in "$root/Mihomo Party.app" "$root/Clash Party.app"; do
        add mihomo-party mihomo "$app/Contents/Resources/sidecar/mihomo"
        add mihomo-party mihomo "$app/Contents/Resources/sidecar/mihomo-alpha"
      done
    fi
    if want clash-nyanpasu; then
      add clash-nyanpasu mihomo "$root/Clash Nyanpasu.app/Contents/MacOS/mihomo"
      add clash-nyanpasu mihomo "$root/Clash Nyanpasu.app/Contents/MacOS/mihomo-alpha"
    fi
    # GUI.for.*: cores live in the data dir, "data" next to the .app when present, else Application Support.
    for g in GUI.for.Clash GUI.for.SingBox; do
      [ -d "$root/$g.app" ] || continue
      if [ "$g" = GUI.for.Clash ]; then cl=gui-for-clash; sub=mihomo; k=mihomo; names="mihomo mihomo-alpha"
      else cl=gui-for-singbox; sub=sing-box; k=snowbox; names="sing-box sing-box-latest"; fi
      want "$cl" || continue
      for d in "$root/data" "$SUPPORT/$g"; do
        for n in $names; do add "$cl" "$k" "$d/$sub/$n"; done
      done
    done
    # ClashX Meta md5-checks its bundled core; only the "alpha" slot in Application Support is swappable.
    if want clashx-meta && [ -d "$root/ClashX Meta.app" ]; then
      cx="$SUPPORT/com.metacubex.ClashX.meta/com.metacubex.ClashX.ProxyConfigHelper.meta"
      mkdir -p "$(dirname "$cx")"; [ -f "$cx" ] || : > "$cx"
      add clashx-meta mihomo "$cx"
    fi
  done
fi
TARGETS=$(printf '%s\n' "$TARGETS" | awk 'NF && !seen[$0]++')
if [ -z "$TARGETS" ] && [ "$NO_REPLACE" -eq 0 ]; then
  die "No supported client found (Clash Verge Rev, Mihomo/Clash Party, Clash Nyanpasu, GUI.for.Clash/SingBox, ClashX Meta). Pass --target PATH."
fi

app_of() { printf '%s' "$1" | sed 's#\(.*\.app\)/Contents/.*#\1#'; }

stop_app() {
  [ "$NO_STOP" -eq 1 ] && return 0
  case "$1" in
    clash-verge)  osascript -e 'quit app "Clash Verge"' 2>/dev/null || true; sleep 2
                  pkill -x clash-verge 2>/dev/null || true; pkill -x verge-mihomo 2>/dev/null || true; pkill -x verge-mihomo-alpha 2>/dev/null || true ;;
    mihomo-party) osascript -e 'quit app "Mihomo Party"' 2>/dev/null || true; osascript -e 'quit app "Clash Party"' 2>/dev/null || true; sleep 2
                  pkill -x mihomo 2>/dev/null || true; pkill -x mihomo-alpha 2>/dev/null || true ;;
    clash-nyanpasu) osascript -e 'quit app "Clash Nyanpasu"' 2>/dev/null || true; sleep 2
                  pkill -x mihomo 2>/dev/null || true; pkill -x mihomo-alpha 2>/dev/null || true ;;
    gui-for-clash) osascript -e 'quit app "GUI.for.Clash"' 2>/dev/null || true; sleep 2
                  pkill -x mihomo 2>/dev/null || true; pkill -x mihomo-alpha 2>/dev/null || true ;;
    gui-for-singbox) osascript -e 'quit app "GUI.for.SingBox"' 2>/dev/null || true; sleep 2
                  pkill -x sing-box 2>/dev/null || true; pkill -x sing-box-latest 2>/dev/null || true ;;
    clashx-meta)  osascript -e 'quit app "ClashX Meta"' 2>/dev/null || true; sleep 2 ;;
  esac
  sleep 1
}

fix_attrs() {
  xattr -d com.apple.quarantine "$1" 2>/dev/null || true
  codesign --force --sign - "$1" 2>/dev/null || say "WARNING: codesign failed for $1 (install Xcode command line tools?)"
  if [ "$RESIGN_APP" -eq 1 ]; then
    a=$(app_of "$1")
    xattr -cr "$a" 2>/dev/null || true
    codesign --force --deep --sign - "$a" && say "Re-signed $a (ad-hoc)"
  fi
}

if [ "$LIST" -eq 1 ]; then
  printf '%s\n' "$TARGETS" | while IFS='|' read -r c k t; do
    [ -n "$t" ] || continue
    if [ -f "$t.snowlink-orig" ]; then st="snowlink (stock saved)"; else st="stock"; fi
    say "$c $k $t [$st]"
  done
  exit 0
fi

oldest_legacy_bak() { ls -1 "$1".bak.* 2>/dev/null | sort | head -n 1 || true; }

write_core() {   # src dst
  cp "$1" "$2.snowlink.tmp" 2>/dev/null || die "Cannot write into $(app_of "$2"). Re-run with sudo."
  chmod 755 "$2.snowlink.tmp"
  mv "$2.snowlink.tmp" "$2"
}

if [ "$RESTORE" -eq 1 ]; then
  printf '%s\n' "$TARGETS" | while IFS='|' read -r c k t; do
    [ -n "$t" ] || continue
    if [ -f "$t.snowlink-orig" ]; then src="$t.snowlink-orig"; else src=$(oldest_legacy_bak "$t"); fi
    if [ -z "$src" ]; then say "No backup for $t (never replaced?)"; continue; fi
    stop_app "$c"
    write_core "$src" "$t"
    rm -f "$t.snowlink-orig" "$t.snowlink-sha" "$t".bak.*
    fix_attrs "$t"
    say "Restored stock core: $t"
  done
  exit 0
fi

TMPDIR_WORK=$(mktemp -d)
NC_PID=""
trap 'rm -rf "$TMPDIR_WORK"; [ -n "$NC_PID" ] && kill "$NC_PID" 2>/dev/null; true' EXIT

find_kernel_dir() {
  if [ -n "$KERNEL_DIR" ]; then echo "$KERNEL_DIR"; return; fi
  for c in "$SCRIPT_DIR" "$SCRIPT_DIR/kernels" "$SCRIPT_DIR/../kernels" "$SCRIPT_DIR/../cores"; do
    if ls "$c"/mihomo-darwin-* >/dev/null 2>&1; then echo "$c"; return; fi
  done
  for c in $(ls -1dt "$SCRIPT_DIR"/../../dist/*/kernels 2>/dev/null); do echo "$c"; return; done
}

find_sums() {
  if [ -n "$SHA_SUMS_FILE" ]; then echo "$SHA_SUMS_FILE"; return; fi
  for c in "$1/SHA256SUMS" "$1/../SHA256SUMS"; do [ -f "$c" ] && { echo "$c"; return; }; done
}

# get_kernel <kind>: sets SRC and ACTUAL_SHA to a verified core for this Mac
get_kernel() {
  case "$1" in mihomo) ASSET="mihomo-darwin-$ARCH" ;; snowbox) ASSET="snowbox-darwin-$ARCH" ;; esac
  EXPECTED=""
  if [ -n "$CORE_FILE" ]; then
    [ -f "$CORE_FILE" ] || die "Core file not found: $CORE_FILE"
    case "$(basename "$CORE_FILE")" in
      snowbox*|sing-box*) [ "$1" = snowbox ] || return 1 ;;
      *) [ "$1" = mihomo ] || return 1 ;;
    esac
    SRC="$CORE_FILE"; EXPECTED="$EXPECTED_SHA"
    if [ -z "$EXPECTED" ]; then
      s=$(find_sums "$(dirname "$SRC")"); [ -n "$s" ] && EXPECTED=$(lookup_sha "$s" "$(basename "$SRC")")
    fi
    [ -n "$EXPECTED" ] || die "SHA256 verification required: pass --sha256 HEX or --sha256sums FILE"
  elif [ -n "$BASE_URL" ]; then
    BASE_TRIM=$(printf '%s' "$BASE_URL" | sed 's:/*$::')
    [ -f "$TMPDIR_WORK/SHA256SUMS" ] || download_https "$BASE_TRIM/SHA256SUMS" "$TMPDIR_WORK/SHA256SUMS"
    EXPECTED=$(lookup_sha "$TMPDIR_WORK/SHA256SUMS" "$ASSET")
    [ -n "$EXPECTED" ] || die "$ASSET is not listed in SHA256SUMS"
    SRC="$TMPDIR_WORK/$ASSET"
    [ -f "$SRC" ] || download_https "$BASE_TRIM/$ASSET" "$SRC" 2>/dev/null || download_https "$BASE_TRIM/kernels/$ASSET" "$SRC"
  else
    KD=$(find_kernel_dir)
    [ -n "$KD" ] || die "No kernels found. Use --kernel-dir, --core-file or --base-url."
    SRC="$KD/$ASSET"; [ -f "$SRC" ] || die "$ASSET not found in $KD"
    s=$(find_sums "$KD"); [ -n "$s" ] || die "SHA256SUMS not found next to $KD"
    EXPECTED=$(lookup_sha "$s" "$ASSET"); [ -n "$EXPECTED" ] || die "$ASSET is not listed in $s"
  fi
  ACTUAL_SHA=$(sha256_file "$SRC")
  [ "$ACTUAL_SHA" = "$EXPECTED" ] || die "SHA256 mismatch for $ASSET! expected=$EXPECTED actual=$ACTUAL_SHA"
  say "SHA256 OK $ASSET $ACTUAL_SHA"
}

if [ "$NO_REPLACE" -eq 0 ]; then
  printf '%s\n' "$TARGETS" > "$TMPDIR_WORK/targets"
  CHANGED=""
  while IFS='|' read -r c k t; do
    [ -n "$t" ] || continue
    get_kernel "$k" || { say "Skip $t: --core-file is for another core kind"; continue; }
    # The installed copy is re-signed ad hoc, so its hash differs from the release; a marker records the source hash.
    if [ -f "$t.snowlink-orig" ] && [ "$(cat "$t.snowlink-sha" 2>/dev/null)" = "$ACTUAL_SHA" ]; then say "Already snowlink: $t"; continue; fi
    stop_app "$c"
    if [ ! -f "$t.snowlink-orig" ]; then
      legacy=$(oldest_legacy_bak "$t")
      if [ -n "$legacy" ]; then cp "$legacy" "$t.snowlink-orig"; else cp "$t" "$t.snowlink-orig"; fi
      say "Stock core saved as $t.snowlink-orig"
    fi
    write_core "$SRC" "$t"
    fix_attrs "$t"
    echo "$ACTUAL_SHA" > "$t.snowlink-sha"
    if [ "$k" = snowbox ]; then v=$("$t" version 2>/dev/null | head -n 1 || true); else v=$("$t" -v 2>/dev/null | head -n 1 || true); fi
    [ -n "$v" ] && say "Replaced $t ($v)" || say "WARNING: $t does not run after replacement"
    if [ "$c" = clashx-meta ]; then
      say "ClashX Meta: turn on Settings > Meta > 'Use Alpha Meta core' to run this core."
      # ClashX Meta only accepts a core whose -v line has 13 words (build time like 'Fri Nov 28 12:00:00 UTC 2026').
      [ "$(printf '%s\n' "$v" | wc -w | tr -d ' ')" = 13 ] \
        || say "WARNING: this core's version line ('$v') is not in the format ClashX Meta checks, so it will fall back to its built-in core. Needs a kernel built after the build-time fix."
    fi
    CHANGED="$CHANGED $c"
  done < "$TMPDIR_WORK/targets"
  case "$CHANGED" in *clash-verge*)
    say "Clash Verge Rev: if Service Mode/TUN is on, reinstall the service in Settings so it accepts the new core."
    say "  Do not use 'upgrade core' in the app. If macOS says the app is damaged: run again with --resign-app." ;;
  esac
  case "$CHANGED" in *gui-for-*) say "GUI.for.*: do not use its core updater, or the stock core comes back." ;; esac
fi

# ------------------------------------------------------------- import
[ -n "$IMPORT" ] || { say "Done."; exit 0; }

urlencode() {
  printf '%s' "$1" | od -An -tx1 -v | tr -s ' \n' ' ' | awk '{
    for (i = 1; i <= NF; i++) {
      c = $i; d = 0; hex = "0123456789abcdef"
      d = (index(hex, substr(c, 1, 1)) - 1) * 16 + index(hex, substr(c, 2, 1)) - 1
      if ((d >= 48 && d <= 57) || (d >= 65 && d <= 90) || (d >= 97 && d <= 122) || d == 45 || d == 46 || d == 95 || d == 126)
        printf "%c", d
      else printf "%%%s", toupper(c)
    }
  }'
}
urldecode() {
  printf '%b' "$(printf '%s' "$1" | sed 's/\\/\\\\/g' | awk '{
    s = $0; out = ""; hex = "0123456789abcdef"
    while ((i = index(s, "%")) > 0) {
      h = tolower(substr(s, i + 1, 2))
      a = index(hex, substr(h, 1, 1)); b = index(hex, substr(h, 2, 1))
      if (length(h) == 2 && a > 0 && b > 0) {
        out = out substr(s, 1, i - 1) sprintf("\\0%03o", (a - 1) * 16 + (b - 1)); s = substr(s, i + 3)
      } else { out = out substr(s, 1, i); s = substr(s, i + 1) }
    }
    printf "%s", out s
  }')"
}
yq() { printf '"%s"' "$(printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g')"; }
link_name() {
  case "$1" in
    *'#'?*) urldecode "${1#*#}" ;;
    *) h=${1#*@}; h=${h%%[/?#]*}; h=${h%:*}; printf 'snowlink %s' "$(printf '%s' "$h" | tr -d '[]')" ;;
  esac
}

LINKS=""; SUB=""; NLINKS=0
for item in $IMPORT; do
  case "$item" in
    snowlink://*) LINKS="$LINKS $item"; NLINKS=$((NLINKS + 1)) ;;
    http://*|https://*) [ -z "$SUB" ] || die "Import one subscription URL at a time."; SUB="$item" ;;
    *) die "Import expects a subscription URL or snowlink:// links, got: $item" ;;
  esac
done
[ -z "$SUB" ] || [ -z "$LINKS" ] || die "Import either a subscription URL or snowlink:// links, not both."

# Start the client first: a cold-started Clash Verge Rev drops the link it was opened with.
if ! pgrep -x clash-verge >/dev/null 2>&1 && ! pgrep -f "Mihomo Party|Clash Party|Clash Nyanpasu" >/dev/null 2>&1; then
  for a in "/Applications/Clash Verge.app" "/Applications/Clash Party.app" "/Applications/Mihomo Party.app" "/Applications/Clash Nyanpasu.app"; do
    [ -d "$a" ] && { open -g "$a"; sleep 10; break; }
  done
fi
open_link() { open "clash://install-config?name=$(urlencode "$NAME")&url=$(urlencode "$1")"; }

if [ -n "$SUB" ]; then
  [ -n "$NAME" ] || NAME=$(printf '%s' "$SUB" | sed 's#^[a-z]*://##; s#[/:?].*##')
  open_link "$SUB"
  say "Subscription sent to the Clash client."
  say "Done."; exit 0
fi

names=""
OUTDIR="$HOME/Documents/snowlink"; mkdir -p "$OUTDIR"
PROFILE="$TMPDIR_WORK/profile.yaml"
{
  echo "# Generated by snowlink replace-core. Needs the snowlink mihomo core (type: snowlink)."
  echo "proxies:"
  for l in $LINKS; do
    n=$(link_name "$l"); base="$n"; i=2
    while printf '%s\n' "$names" | grep -Fxq "$n"; do n="$base $i"; i=$((i + 1)); done
    names="$names
$n"
    echo "  - name: $(yq "$n")"; echo "    type: snowlink"; echo "    uri: $(yq "$l")"
  done
  echo "proxy-groups:"; echo "  - name: PROXY"; echo "    type: select"; echo "    proxies:"
  printf '%s\n' "$names" | while IFS= read -r n; do [ -n "$n" ] && echo "      - $(yq "$n")"; done
  echo "      - DIRECT"
  echo "rules:"
  for c in 127.0.0.0/8 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 100.64.0.0/10 169.254.0.0/16; do echo "  - IP-CIDR,$c,DIRECT,no-resolve"; done
  for c in ::1/128 fc00::/7 fe80::/10; do echo "  - IP-CIDR6,$c,DIRECT,no-resolve"; done
  echo "  - MATCH,PROXY"
} > "$PROFILE"
if [ -z "$NAME" ]; then
  if [ "$NLINKS" -eq 1 ]; then NAME=$(printf '%s\n' "$names" | awk 'NF { print; exit }'); else NAME="snowlink"; fi
fi
SAFE=$(printf '%s' "$NAME" | tr -c 'A-Za-z0-9._-' '_' | sed 's/^_*//; s/_*$//'); [ -n "$SAFE" ] || SAFE="snowlink"
OUT="$OUTDIR/$SAFE.yaml"; cp "$PROFILE" "$OUT"
say "Profile written: $OUT"

# Serve it once on 127.0.0.1 so the client can import it through the deep link.
PORT=$(awk 'BEGIN { srand(); print 20000 + int(rand() * 40000) }')
LEN=$(wc -c < "$OUT" | tr -d ' ')
{ printf 'HTTP/1.0 200 OK\r\nContent-Type: text/yaml; charset=utf-8\r\nContent-Length: %s\r\nConnection: close\r\n\r\n' "$LEN"; cat "$OUT"; } > "$TMPDIR_WORK/resp"
nc -l 127.0.0.1 "$PORT" < "$TMPDIR_WORK/resp" > /dev/null 2>&1 &
NC_PID=$!
sleep 1
open_link "http://127.0.0.1:$PORT/$SAFE.yaml"
i=0
while kill -0 "$NC_PID" 2>/dev/null && [ "$i" -lt 60 ]; do sleep 1; i=$((i + 1)); done
if kill -0 "$NC_PID" 2>/dev/null; then
  say "The client did not fetch the profile. Import it by hand: Profiles > New > Local file: $OUT"
else
  NC_PID=""
  say "Profile handed to the Clash client. Select it on the Profiles page if it is not active."
fi
say "Done."
