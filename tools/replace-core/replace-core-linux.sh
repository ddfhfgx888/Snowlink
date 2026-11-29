#!/bin/sh
# snowlink: one-click core replacement, rollback and link import for Linux & OpenWrt.
# POSIX sh / busybox ash compatible.
#
# Targets: OpenClash (/etc/openclash/core/clash_meta), Clash Verge Rev desktop
# (/usr/bin/verge-mihomo + alpha), mihomo / sing-box / xray system binaries, or any --target.
# The stock core is kept once as <core>.snowlink-orig; --restore puts it back.
set -eu

MODE="auto"
TARGET=""
CORE_FILE=""
KERNEL_DIR=""
BASE_URL=""
EXPECTED_SHA=""
SHA_SUMS_FILE=""
IMPORT=""
NAME=""
RESTORE=0
NO_SERVICE=0
NO_REPLACE=0
LIST=0
SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)

usage() {
  cat <<'EOF'
Usage: replace-core-linux.sh [options]
  --mode MODE              openclash | nikki | shellcrash | clash-verge | clash-nyanpasu |
                           gui-for-clash | gui-for-singbox | mihomo | sing-box | xray | auto
  --target PATH            Explicit core path (portable / custom installs)
  --core-file PATH         Local snowlink core binary
  --kernel-dir DIR         Folder with <core>-linux-<arch> files and SHA256SUMS (here or parent)
  --sha256 HEX             Expected SHA256 of --core-file
  --sha256sums FILE        SHA256SUMS file to look the core up in
  --base-url https://...   Release base URL (SHA256SUMS + core, https only)
  --import "LINK..."       Subscription URL, or one or more snowlink:// links
  --name NAME              Profile name for --import
  --no-replace             Only import
  --restore                Put the stock core back
  --list                   Show what was found and exit
  --no-service             Do not stop/start services
Without --core-file/--kernel-dir/--base-url a kernels folder next to this script is used.
EOF
}

say() { printf '[snowlink] %s\n' "$*"; }
die() { printf '[snowlink] ERROR: %s\n' "$*" >&2; exit 1; }

while [ $# -gt 0 ]; do
  case "$1" in
    --mode)       MODE="$2"; shift 2 ;;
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
    --no-service) NO_SERVICE=1; shift ;;
    -h|--help)    usage; exit 0 ;;
    *)            die "Unknown option: $1" ;;
  esac
done

detect_arch() {
  case "$(uname -m)" in
    x86_64|amd64)   echo "amd64" ;;
    aarch64|arm64)  echo "arm64" ;;
    armv7*|armhf)   echo "armv7" ;;
    mipsel|mipsle)  echo "mipsle" ;;
    mips)
      # OpenWrt reports "mips" for both endians; mipsel_* in DISTRIB_ARCH means little endian.
      if [ -f /etc/openwrt_release ] && grep -q "DISTRIB_ARCH='mipsel" /etc/openwrt_release; then echo "mipsle"; else echo "mips"; fi ;;
    *) die "Unsupported architecture: $(uname -m)" ;;
  esac
}

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | awk '{print tolower($1)}'
  elif command -v openssl >/dev/null 2>&1; then openssl dgst -sha256 "$1" | awk '{print tolower($NF)}'
  else die "Neither sha256sum nor openssl is available for SHA256 verification"; fi
}

lookup_sha() {
  awk -v f="$2" '{
    h = tolower($1); n = $2; sub(/^\*/, "", n); sub(/^.*\//, "", n);
    if (n == f && length(h) == 64) { print h; exit }
  }' "$1"
}

download_https() {
  case "$1" in https://*) ;; *) die "Refusing non-HTTPS URL: $1 (only https:// is permitted)" ;; esac
  if command -v curl >/dev/null 2>&1; then curl -fsSL --proto '=https' -o "$2" "$1"
  elif command -v wget >/dev/null 2>&1; then wget -q -O "$2" "$1"
  else die "Neither curl nor wget is available"; fi
}

# ------------------------------------------------------------- targets
# Each target line: "<kind> <path>" (kind: mihomo|snowbox|xray)
if [ "$MODE" = "auto" ]; then
  if [ -d /etc/openclash ] || [ -f /etc/init.d/openclash ]; then MODE="openclash"
  elif [ -f /etc/init.d/nikki ]; then MODE="nikki"
  elif [ -n "${CRASHDIR:-}" ] || [ -d /etc/ShellCrash ] || [ -d /data/ShellCrash ]; then MODE="shellcrash"
  elif [ -x /usr/bin/verge-mihomo ] || [ -x /usr/lib/clash-verge/verge-mihomo ]; then MODE="clash-verge"
  elif [ -x /usr/bin/clash-nyanpasu ]; then MODE="clash-nyanpasu"
  elif [ -d "${XDG_DATA_HOME:-$HOME/.local/share}/GUI.for.Clash/mihomo" ]; then MODE="gui-for-clash"
  elif [ -d "${XDG_DATA_HOME:-$HOME/.local/share}/GUI.for.SingBox/sing-box" ]; then MODE="gui-for-singbox"
  elif command -v mihomo >/dev/null 2>&1; then MODE="mihomo"
  elif command -v sing-box >/dev/null 2>&1; then MODE="sing-box"
  elif command -v xray >/dev/null 2>&1; then MODE="xray"
  elif [ -n "$TARGET" ]; then MODE="mihomo"
  else die "Could not detect a supported client or core. Pass --mode (and --target)."; fi
fi

case "$MODE" in
  openclash|nikki|shellcrash|clash-verge|clash-nyanpasu|gui-for-clash|mihomo) KIND="mihomo" ;;
  sing-box|gui-for-singbox) KIND="snowbox" ;;
  xray)     KIND="xray" ;;
  *) die "Invalid --mode: $MODE" ;;
esac

TARGETS=""
add_target() { [ -f "$1" ] && TARGETS="$TARGETS
$1"; return 0; }
if [ -n "$TARGET" ]; then
  TARGETS="$TARGET"
else
  case "$MODE" in
    openclash)
      add_target /etc/openclash/core/clash_meta
      add_target /tmp/etc/openclash/core/clash_meta
      [ -n "$TARGETS" ] || TARGETS="/etc/openclash/core/clash_meta"   # fresh install: no core yet
      ;;
    clash-verge)
      for d in /usr/bin /usr/lib/clash-verge /opt/clash-verge; do
        add_target "$d/verge-mihomo"; add_target "$d/verge-mihomo-alpha"
      done ;;
    nikki)
      # /usr/bin/mihomo is an alternatives link to /usr/libexec/mihomo(-alpha); replace what it points at.
      add_target /usr/bin/mihomo ;;
    shellcrash)
      # ShellCrash installs cores itself: it offers to load a core it finds in /tmp when its menu (crash) starts.
      TARGETS="/tmp/CrashCore" ;;
    clash-nyanpasu)
      add_target /usr/bin/mihomo; add_target /usr/bin/mihomo-alpha ;;
    gui-for-clash)
      for d in "${XDG_DATA_HOME:-$HOME/.local/share}/GUI.for.Clash"; do add_target "$d/mihomo/mihomo"; add_target "$d/mihomo/mihomo-alpha"; done ;;
    gui-for-singbox)
      for d in "${XDG_DATA_HOME:-$HOME/.local/share}/GUI.for.SingBox"; do add_target "$d/sing-box/sing-box"; add_target "$d/sing-box/sing-box-latest"; done ;;
    mihomo|sing-box|xray)
      p=$(command -v "$MODE" 2>/dev/null || true)
      [ -n "$p" ] && add_target "$p"
      for d in /usr/local/bin /usr/bin; do add_target "$d/$MODE"; done ;;
  esac
fi
TARGETS=$(printf '%s\n' "$TARGETS" | while IFS= read -r t; do [ -n "$t" ] || continue; [ -L "$t" ] && t=$(readlink -f "$t"); echo "$t"; done | awk 'NF && !seen[$0]++')
[ -n "$TARGETS" ] || [ "$NO_REPLACE" -eq 1 ] || die "No $MODE core found. Pass --target PATH."

service_ctl() {
  [ "$NO_SERVICE" -eq 1 ] && return 0
  case "$MODE" in
    openclash) [ -x /etc/init.d/openclash ] && /etc/init.d/openclash "$1" >/dev/null 2>&1 || true ;;
    nikki) [ -x /etc/init.d/nikki ] && /etc/init.d/nikki "$1" >/dev/null 2>&1 || true ;;
    shellcrash) ;;
    clash-nyanpasu|gui-for-clash|gui-for-singbox)
      if [ "$1" = "stop" ]; then
        for n in clash-nyanpasu GUI.for.Clash GUI.for.SingBox; do pkill -x "$n" 2>/dev/null || true; done
        for t in $TARGETS; do pkill -x "$(basename "$t")" 2>/dev/null || true; done; sleep 1
      fi ;;
    clash-verge)
      if [ "$1" = "stop" ]; then pkill -x clash-verge 2>/dev/null || true; pkill -x verge-mihomo 2>/dev/null || true; pkill -x verge-mihomo-alpha 2>/dev/null || true; sleep 1; fi ;;
    mihomo|sing-box|xray)
      if command -v systemctl >/dev/null 2>&1 && systemctl cat "$MODE.service" >/dev/null 2>&1; then systemctl "$1" "$MODE" || true
      elif [ -x "/etc/init.d/$MODE" ]; then "/etc/init.d/$MODE" "$1" >/dev/null 2>&1 || true; fi ;;
  esac
}

if [ "$LIST" -eq 1 ]; then
  printf '%s\n' "$TARGETS" | while IFS= read -r t; do
    [ -n "$t" ] || continue
    if [ -f "$t.snowlink-orig" ]; then st="snowlink (stock saved)"; else st="stock"; fi
    say "$MODE $KIND $t [$st]"
  done
  exit 0
fi

oldest_legacy_bak() { ls -1 "$1".bak.* 2>/dev/null | sort | head -n 1 || true; }

if [ "$RESTORE" -eq 1 ]; then
  service_ctl stop
  printf '%s\n' "$TARGETS" | while IFS= read -r t; do
    [ -n "$t" ] || continue
    src=""
    if [ -f "$t.snowlink-orig" ]; then src="$t.snowlink-orig"; else src=$(oldest_legacy_bak "$t"); fi
    if [ -z "$src" ]; then say "No backup for $t (never replaced?)"; continue; fi
    cp "$src" "$t.snowlink.tmp" && chmod 755 "$t.snowlink.tmp" && mv "$t.snowlink.tmp" "$t"
    rm -f "$t.snowlink-orig" "$t".bak.*
    say "Restored stock core: $t"
  done
  service_ctl start
  exit 0
fi

# ------------------------------------------------------------- kernel
TMPDIR_WORK=$(mktemp -d 2>/dev/null || mktemp -d -t snowlink)
SERVER_PID=""
trap 'rm -rf "$TMPDIR_WORK"; [ -n "$SERVER_PID" ] && kill "$SERVER_PID" 2>/dev/null; true' EXIT

find_kernel_dir() {
  if [ -n "$KERNEL_DIR" ]; then echo "$KERNEL_DIR"; return; fi
  for c in "$SCRIPT_DIR" "$SCRIPT_DIR/kernels" "$SCRIPT_DIR/../kernels" "$SCRIPT_DIR/../cores"; do
    if ls "$c"/*-linux-* >/dev/null 2>&1; then echo "$c"; return; fi
  done
  for c in $(ls -1dt "$SCRIPT_DIR"/../../dist/*/kernels 2>/dev/null); do echo "$c"; return; done
}

find_sums() {
  if [ -n "$SHA_SUMS_FILE" ]; then echo "$SHA_SUMS_FILE"; return; fi
  for c in "$1/SHA256SUMS" "$1/../SHA256SUMS"; do [ -f "$c" ] && { echo "$c"; return; }; done
}

SRC=""
if [ "$NO_REPLACE" -eq 0 ]; then
  ARCH=$(detect_arch)
  case "$KIND" in mihomo) ASSET="mihomo-linux-$ARCH" ;; snowbox) ASSET="snowbox-linux-$ARCH" ;; xray) ASSET="snowxray-linux-$ARCH" ;; esac

  if [ -n "$CORE_FILE" ]; then
    [ -f "$CORE_FILE" ] || die "Core file not found: $CORE_FILE"
    SRC="$CORE_FILE"
    if [ -z "$EXPECTED_SHA" ]; then
      s=$(find_sums "$(dirname "$SRC")")
      [ -n "$s" ] && EXPECTED_SHA=$(lookup_sha "$s" "$(basename "$SRC")")
    fi
    [ -n "$EXPECTED_SHA" ] || die "SHA256 verification required: pass --sha256 HEX or --sha256sums FILE"
  elif [ -n "$BASE_URL" ]; then
    BASE_TRIM=$(printf '%s' "$BASE_URL" | sed 's:/*$::')
    download_https "$BASE_TRIM/SHA256SUMS" "$TMPDIR_WORK/SHA256SUMS"
    EXPECTED_SHA=$(lookup_sha "$TMPDIR_WORK/SHA256SUMS" "$ASSET")
    [ -n "$EXPECTED_SHA" ] || die "$ASSET is not listed in SHA256SUMS"
    SRC="$TMPDIR_WORK/$ASSET"
    download_https "$BASE_TRIM/$ASSET" "$SRC" 2>/dev/null || download_https "$BASE_TRIM/kernels/$ASSET" "$SRC"
  else
    KD=$(find_kernel_dir)
    [ -n "$KD" ] || die "No kernels found. Use --kernel-dir, --core-file or --base-url."
    SRC="$KD/$ASSET"
    if [ ! -f "$SRC" ] && [ -f "$SRC.gz" ]; then gunzip -c "$SRC.gz" > "$TMPDIR_WORK/$ASSET"; SRC="$TMPDIR_WORK/$ASSET"; fi
    [ -f "$SRC" ] || die "$ASSET not found in $KD"
    s=$(find_sums "$KD"); [ -n "$s" ] || die "SHA256SUMS not found next to $KD"
    EXPECTED_SHA=$(lookup_sha "$s" "$ASSET")
    [ -n "$EXPECTED_SHA" ] || die "$ASSET is not listed in $s"
  fi

  ACTUAL_SHA=$(sha256_file "$SRC")
  [ "$ACTUAL_SHA" = "$EXPECTED_SHA" ] || die "SHA256 mismatch! expected=$EXPECTED_SHA actual=$ACTUAL_SHA"
  say "SHA256 OK $ASSET $ACTUAL_SHA"
  chmod 755 "$SRC" 2>/dev/null || true
  if [ "$KIND" = "mihomo" ]; then
    v=$("$SRC" -v 2>/dev/null | head -n 1 || true)
    [ -n "$v" ] && say "core: $v" || say "WARNING: the core does not run on this machine ($(uname -m)); wrong arch/endian?"
  fi

  STOPPED=0
  printf '%s\n' "$TARGETS" > "$TMPDIR_WORK/targets"
  while IFS= read -r t; do
    [ -n "$t" ] || continue
    if [ -f "$t" ] && [ "$(sha256_file "$t")" = "$ACTUAL_SHA" ]; then say "Already snowlink: $t"; continue; fi
    [ "$STOPPED" -eq 1 ] || { service_ctl stop; STOPPED=1; }
    mkdir -p "$(dirname "$t")"
    if [ -f "$t" ] && [ ! -f "$t.snowlink-orig" ]; then
      legacy=$(oldest_legacy_bak "$t")
      if [ -n "$legacy" ]; then cp "$legacy" "$t.snowlink-orig"; else cp "$t" "$t.snowlink-orig"; fi
      say "Stock core saved as $t.snowlink-orig"
    fi
    cp "$SRC" "$t.snowlink.tmp" || die "Cannot write $t (run as root?)"
    chmod 755 "$t.snowlink.tmp"
    mv "$t.snowlink.tmp" "$t"
    [ "$(sha256_file "$t")" = "$ACTUAL_SHA" ] || die "Post-copy SHA256 check failed for $t"
    say "Replaced $t"
  done < "$TMPDIR_WORK/targets"

  if [ "$MODE" = "openclash" ] && command -v uci >/dev/null 2>&1; then
    # Smart mode re-downloads the official core when the version string lacks "smart".
    uci set openclash.config.smart_enable=0 2>/dev/null || true
    uci set openclash.config.core_type=Meta 2>/dev/null || true
    uci commit openclash 2>/dev/null || true
    say "OpenClash: smart_enable=0, core_type=Meta. Do not press 'update core' in LuCI."
  fi
  [ "$MODE" = "clash-verge" ] && say "Clash Verge Rev: if Service Mode/TUN is on, reinstall the service in Settings so it accepts the new core."
  [ "$MODE" = "nikki" ] && say "nikki: 'opkg upgrade mihomo-meta' (or mihomo-alpha) puts the stock core back; re-run this script after upgrades."
  if [ "$MODE" = "shellcrash" ]; then
    rm -f /tmp/CrashCore.snowlink-orig
    say "ShellCrash: run 'crash', answer 1 when it offers to load /tmp/CrashCore, and pick the Meta (mihomo) core type."
    say "  ShellCrash keeps the core from then on; to go back, reinstall the core from its menu."
  fi
  case "$MODE" in gui-for-*) say "GUI.for.*: do not use its core updater, or the stock core comes back." ;; esac
  [ "$STOPPED" -eq 1 ] && service_ctl start
fi

# ------------------------------------------------------------- import
[ -n "$IMPORT" ] || { say "Done."; exit 0; }

urlencode() {
  printf '%s' "$1" | od -An -tx1 -v | tr -s ' \n' ' ' | awk '{
    for (i = 1; i <= NF; i++) {
      c = $i; d = sprintf("%d", ("0x" c) + 0)
      if ((d >= 48 && d <= 57) || (d >= 65 && d <= 90) || (d >= 97 && d <= 122) || d == 45 || d == 46 || d == 95 || d == 126)
        printf "%c", d
      else printf "%%%s", toupper(c)
    }
  }'
}
# %XX -> \0ooo for printf %b (dash/busybox printf have no \x escapes)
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

write_yaml() {   # $1 = output file; links in $LINKS
  names=""
  {
    echo "# Generated by snowlink replace-core. Needs the snowlink mihomo core (type: snowlink)."
    echo "proxies:"
    for l in $LINKS; do
      n=$(link_name "$l"); base="$n"; i=2
      while printf '%s\n' "$names" | grep -Fxq "$n"; do n="$base $i"; i=$((i + 1)); done
      names="$names
$n"
      echo "  - name: $(yq "$n")"
      echo "    type: snowlink"
      echo "    uri: $(yq "$l")"
    done
    echo "proxy-groups:"
    echo "  - name: PROXY"
    echo "    type: select"
    echo "    proxies:"
    printf '%s\n' "$names" | while IFS= read -r n; do [ -n "$n" ] && echo "      - $(yq "$n")"; done
    echo "      - DIRECT"
    echo "rules:"
    for c in 127.0.0.0/8 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 100.64.0.0/10 169.254.0.0/16; do echo "  - IP-CIDR,$c,DIRECT,no-resolve"; done
    for c in ::1/128 fc00::/7 fe80::/10; do echo "  - IP-CIDR6,$c,DIRECT,no-resolve"; done
    echo "  - MATCH,PROXY"
  } > "$1"
  FIRST_NAME=$(printf '%s\n' "$names" | awk 'NF { print; exit }')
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

safe_name() { printf '%s' "$1" | tr -c 'A-Za-z0-9._-' '_' | sed 's/^_*//; s/_*$//'; }

if [ -n "$LINKS" ]; then
  write_yaml "$TMPDIR_WORK/profile.yaml"
  [ -n "$NAME" ] || { if [ "$NLINKS" -eq 1 ]; then NAME="$FIRST_NAME"; else NAME="snowlink"; fi; }
fi
[ -n "$NAME" ] || NAME=$(printf '%s' "$SUB" | sed 's#^[a-z]*://##; s#[/:?].*##')
SAFE=$(safe_name "$NAME"); [ -n "$SAFE" ] || SAFE="snowlink"

case "$MODE" in
  openclash)
    command -v uci >/dev/null 2>&1 || die "uci not found; is this OpenWrt?"
    mkdir -p /etc/openclash/config
    CFG="/etc/openclash/config/$SAFE.yaml"
    if [ -n "$LINKS" ]; then
      cp "$TMPDIR_WORK/profile.yaml" "$CFG"
      say "Config written: $CFG"
    else
      sid=$(uci add openclash config_subscribe)
      uci set "openclash.$sid.enabled=1"
      uci set "openclash.$sid.name=$SAFE"
      uci set "openclash.$sid.address=$SUB"
      uci set "openclash.$sid.sub_convert=0"
      uci commit openclash
      say "Subscription added to OpenClash as '$SAFE'; downloading..."
      if [ -x /usr/share/openclash/openclash.sh ]; then /usr/share/openclash/openclash.sh >/dev/null 2>&1 || true; fi
      [ -f "$CFG" ] || say "Not downloaded yet: LuCI > OpenClash > Config Subscribe > Update, then pick $SAFE.yaml."
    fi
    if [ -f "$CFG" ]; then
      uci set openclash.config.config_path="$CFG"
      uci commit openclash
      [ "$NO_SERVICE" -eq 1 ] || { /etc/init.d/openclash restart >/dev/null 2>&1 || true; }
      say "OpenClash now uses $CFG (log: /tmp/openclash.log)."
    fi
    ;;
  nikki)
    command -v uci >/dev/null 2>&1 || die "uci not found; is this OpenWrt?"
    if [ -n "$LINKS" ]; then
      mkdir -p /etc/nikki/profiles
      cp "$TMPDIR_WORK/profile.yaml" "/etc/nikki/profiles/$SAFE.yaml"
      uci set nikki.config.profile="file:$SAFE.yaml"
      say "nikki profile written: /etc/nikki/profiles/$SAFE.yaml"
    else
      sid=$(uci add nikki subscription)
      uci set "nikki.$sid.name=$SAFE"
      uci set "nikki.$sid.url=$SUB"
      uci set "nikki.$sid.user_agent=clash.meta"
      uci set "nikki.$sid.prefer=remote"
      uci set nikki.config.profile="subscription:$sid"
      say "nikki subscription added as '$SAFE'."
    fi
    uci commit nikki
    if [ "$NO_SERVICE" -eq 0 ]; then
      [ -n "$SUB" ] && { /etc/init.d/nikki update_subscription "$sid" >/dev/null 2>&1 || true; }
      /etc/init.d/nikki restart >/dev/null 2>&1 || true
    fi
    say "nikki now uses it (enable nikki in LuCI if it is off)."
    ;;
  shellcrash)
    OUT="/tmp/$SAFE.yaml"
    if [ -n "$LINKS" ]; then cp "$TMPDIR_WORK/profile.yaml" "$OUT"; say "Profile written: $OUT"
      say "ShellCrash: crash > 6 (config) > local config: copy it to \$CRASHDIR/yamls/config.yaml, then restart."
    else say "ShellCrash: crash > 6 (config) > subscription link: paste $SUB"; fi
    ;;
  clash-verge|clash-nyanpasu)
    open_link() {
      if command -v xdg-open >/dev/null 2>&1; then xdg-open "clash://install-config?name=$(urlencode "$NAME")&url=$(urlencode "$1")" >/dev/null 2>&1 &
      else die "xdg-open not found"; fi
    }
    app=clash-verge; [ "$MODE" = clash-nyanpasu ] && app=clash-nyanpasu
    pgrep -x "$app" >/dev/null 2>&1 || { ("$app" >/dev/null 2>&1 &) ; sleep 10; }
    if [ -n "$SUB" ]; then open_link "$SUB"; say "Subscription sent to Clash Verge Rev."
    else
      OUT="$HOME/snowlink/$SAFE.yaml"; mkdir -p "$HOME/snowlink"; cp "$TMPDIR_WORK/profile.yaml" "$OUT"
      say "Profile written: $OUT"
      if command -v python3 >/dev/null 2>&1; then
        TOKEN=$(od -An -tx1 -N16 /dev/urandom | tr -d ' \n')
        python3 - "$OUT" "$TOKEN" > "$TMPDIR_WORK/port" <<'PY' &
import http.server, sys, socketserver, time
body = open(sys.argv[1], 'rb').read(); want = '/' + sys.argv[2] + '/p.yaml'
deadline = time.time() + 120
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        ok = self.path == want
        self.send_response(200 if ok else 404)
        self.send_header('Content-Length', str(len(body) if ok else 0)); self.end_headers()
        if ok: self.wfile.write(body); self.server.done = True
    def log_message(self, *a): pass
s = socketserver.TCPServer(('127.0.0.1', 0), H); s.done = False; s.timeout = 2
print(s.server_address[1], flush=True)
while not s.done and time.time() < deadline:
    s.handle_request()
PY
        SERVER_PID=$!
        sleep 1
        PORT=$(cat "$TMPDIR_WORK/port")
        open_link "http://127.0.0.1:$PORT/$TOKEN/p.yaml"
        say "Profile handed to Clash Verge Rev (if nothing appears: Profiles > Import local file $OUT)."
        sleep 15
      else
        say "python3 not found: in Clash Verge Rev use Profiles > New > Local and pick $OUT"
      fi
    fi
    ;;
  *)
    if [ -n "$LINKS" ]; then
      OUT="./$SAFE.yaml"; cp "$TMPDIR_WORK/profile.yaml" "$OUT"
      say "mihomo profile written: $OUT (use it as config.yaml for the snowlink mihomo core)."
    else
      say "Nothing to import into for --mode $MODE; give the subscription URL to your client."
    fi
    ;;
esac
say "Done."
