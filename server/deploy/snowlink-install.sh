#!/usr/bin/env bash
# snowlink 服务端交互式安装脚本 / snowlink server interactive installer
#
#   wget -O install.sh https://github.com/ddfhfgx888/Snowlink/releases/latest/download/snowlink-install.sh
#   less install.sh                                           # 请先看一遍脚本 / read it first
#   sha256sum install.sh                                      # 与发布页公布的哈希核对 / compare with the release page
#   sudo bash install.sh                                      # 打开菜单 / opens the menu
#
# 不要把没看过的脚本直接管道给 shell。Do not pipe a script you have not read into a shell.
#
# 非交互 / automation:  sudo bash install.sh recommended -y --domain example.com --email me@example.com
#                      sudo bash install.sh --help
set -u -o pipefail

SCRIPT_VERSION="1.1"

# ---------------------------------------------------------------------------
# 下载地址 / download location
# 约定的 GitHub Releases 文件 / release layout:
#   $SNOWLINK_BASE_URL/snowlink-server-linux-amd64   (及 -arm64)
#   $SNOWLINK_BASE_URL/SHA256SUMS                    ("<sha256>  <文件名>" 每行一个)
# 指定 --version vX.Y.Z 时自动切换到 /releases/download/vX.Y.Z
# ---------------------------------------------------------------------------
SNOWLINK_BASE_URL="${SNOWLINK_BASE_URL:-https://github.com/ddfhfgx888/Snowlink/releases/latest/download}"
SNOWLINK_VERSION="${SNOWLINK_VERSION:-latest}"

# ------------------------------- 常量 / constants ---------------------------
REAL_BIN=/usr/local/bin/snowlink-server
REAL_ETC=/etc/snowlink
COVER_DEFAULT_PORT=18080

# ------------------------------- 状态 / state ------------------------------
CMD=""
ASSUME_YES=0
LANG_UI="${SNOWLINK_LANG:-zh}"
DEST="${SNOWLINK_DEST:-}"            # 测试/干跑：把所有文件写到这个目录下 / dry run: write everything under this dir
NO_SYSTEMD="${SNOWLINK_NO_SYSTEMD:-0}"
LOCAL_BIN=""                         # --binary
EXPECT_SHA=""                        # --sha256
PURGE=""
ALLOW_HTTP="${SNOWLINK_TEST_ALLOW_HTTP:-0}"
WANT_SWAP=""
INITCWND_REQ=0

# 旧脚本的环境变量与下面的设置同名：先存下来，读完已保存的设置后再覆盖 / legacy env vars share names with the settings: stash them first
ENV_PORTS="${PORTS:-}"; ENV_UDP_PORT="${UDP_PORT:-}"; ENV_ACME_EMAIL="${ACME_EMAIL:-}"
ENV_ACME_STAGING="${ACME_STAGING:-}"; ENV_ACME_CA="${ACME_CA:-}"; ENV_ACME_DOMAIN="${ACME_DOMAIN:-}"
ENV_CERT="${CERT:-}"; ENV_KEY="${KEY:-}"; ENV_NAME="${NAME:-}"; ENV_COVER="${COVER:-}"; ENV_INITCWND="${INITCWND:-0}"
unset PORTS UDP_PORT ACME_EMAIL ACME_STAGING ACME_CA ACME_DOMAIN CERT KEY NAME COVER INITCWND

# 持久化到 install.conf 的设置 / settings persisted in install.conf
CONF_VARS="HOST PORTS UDP_PORT TLS_MODE ACME_DOMAINS ACME_EMAIL ACME_CAS ACME_STAGING ACME_CHALLENGE ACME_HTTP_PORT ACME_ALPN_PORT SELF_NAME COVER_MODE COVER_UPSTREAM COVER_PORT UDPMODE UP DOWN CC SPLIT MAX_UDP HOP_PORTS USER_KEY SUB_PORT SUB_TOKEN SUB_NAME LANG_UI"
HOST=""; PORTS=""; UDP_PORT=""; TLS_MODE=""
ACME_DOMAINS=""; ACME_EMAIL=""; ACME_CAS="letsencrypt,zerossl"; ACME_STAGING=0
ACME_CHALLENGE="auto"; ACME_HTTP_PORT=""; ACME_ALPN_PORT=""
SELF_NAME=""; COVER_MODE=""; COVER_UPSTREAM=""; COVER_PORT="$COVER_DEFAULT_PORT"
UDPMODE="auto"; UP=""; DOWN=""; CC="stable"; SPLIT=0; MAX_UDP=""; HOP_PORTS=""; USER_KEY=""
# 订阅：SUB_PORT 为空 = 还没设置过（安装时自动选一个），off = 关闭 / subscription: empty = not chosen yet (install picks one), off = disabled
SUB_PORT=""; SUB_TOKEN=""; SUB_NAME=""

# 本次运行的输入（不落盘）/ inputs of this run (never persisted)
IN_CERT=""; IN_KEY=""; CF_TOKEN_IN=""; CF_TOKEN_FILE_IN=""
TLS_TOUCHED=0

# Cloudflare 令牌绝不放进子进程环境 / keep the token out of every child process' environment
if [ -n "${CF_API_TOKEN:-}" ]; then CF_TOKEN_IN="$CF_API_TOKEN"; fi
unset CF_API_TOKEN

# ------------------------------- 输出 / output -----------------------------
if [ -t 1 ] && [ -z "${NO_COLOR:-}" ]; then
  C_R=$'\033[31m'; C_G=$'\033[32m'; C_Y=$'\033[33m'; C_B=$'\033[1m'; C_0=$'\033[0m'
else
  C_R=""; C_G=""; C_Y=""; C_B=""; C_0=""
fi

# L "中文" "English" -> 按当前语言选一句 / pick one by language
L() { if [ "$LANG_UI" = en ]; then printf '%s' "$2"; else printf '%s' "$1"; fi; }
logf() { # 只写不含密钥的信息 / messages only, never secrets
  [ -n "${LOGFILE:-}" ] || return 0
  { printf '%s %s\n' "$(date '+%F %T')" "$1" >>"$LOGFILE"; } 2>/dev/null || true
}
say()  { printf '%s\n' "$(L "$1" "$2")"; }
info() { printf '%s==>%s %s\n' "$C_G" "$C_0" "$(L "$1" "$2")"; logf "INFO $2"; }
warn() { printf '%s警告/warn:%s %s\n' "$C_Y" "$C_0" "$(L "$1" "$2")" >&2; logf "WARN $2"; }
err()  { printf '%s错误/error:%s %s\n' "$C_R" "$C_0" "$(L "$1" "$2")" >&2; logf "ERROR $2"; }
die()  { err "$1" "$2"; exit 1; }

# ------------------------------- 输入 / input ------------------------------
IN_FD=""
init_input() {
  if [ -t 0 ]; then exec 3<&0; IN_FD=3
  elif { : </dev/tty; } 2>/dev/null; then exec 3</dev/tty; IN_FD=3
  fi
}
interactive() { [ -n "$IN_FD" ] && [ "$ASSUME_YES" != 1 ]; }

# ask VAR "中文" "English" "默认值" [校验函数]
ask() {
  local __var=$1 zh=$2 en=$3 def=${4-} chk=${5-} val
  if ! interactive; then printf -v "$__var" '%s' "$def"; return 0; fi
  while :; do
    printf '%s%s: ' "$(L "$zh" "$en")" "${def:+ [$def]}" >&2
    IFS= read -r val <&3 || die "输入结束" "input closed"
    val=${val:-$def}
    if [ -z "$chk" ] || "$chk" "$val"; then break; fi
    warn "输入不合法，请重试" "invalid input, try again"
  done
  printf -v "$__var" '%s' "$val"
}
ask_secret() { # ask_secret VAR "中文" "English"
  local __var=$1 val
  interactive || { printf -v "$__var" '%s' ""; return 0; }
  printf '%s: ' "$(L "$2" "$3")" >&2
  IFS= read -rs val <&3 || die "输入结束" "input closed"
  printf '\n' >&2
  printf -v "$__var" '%s' "$val"
}
# confirm "中文" "English" y|n  （-y 时按默认值） / honours the default under -y
confirm() {
  local def=${3:-y} a
  if ! interactive; then [ "$def" = y ]; return; fi
  while :; do
    printf '%s [%s]: ' "$(L "$1" "$2")" "$([ "$def" = y ] && echo 'Y/n' || echo 'y/N')" >&2
    IFS= read -r a <&3 || die "输入结束" "input closed"
    a=${a:-$def}
    case "${a,,}" in y|yes|是) return 0;; n|no|否) return 1;; esac
  done
}
pause() { interactive && { printf '%s' "$(L '按回车继续…' 'Press Enter to continue…')" >&2; IFS= read -r _ <&3 || true; }; return 0; }

# ------------------------------- 校验 / validators -------------------------
valid_port()   { [[ $1 =~ ^[0-9]+$ ]] && [ "$1" -ge 1 ] && [ "$1" -le 65535 ]; }
valid_ports()  { local -a w; local p; read -ra w <<<"${1//,/ }"; [ "${#w[@]}" -gt 0 ] || return 1; for p in "${w[@]}"; do valid_port "$p" || return 1; done; }
valid_domain() { [[ $1 =~ ^(\*\.)?([A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?\.)+[A-Za-z]{2,}$ ]]; }
valid_domains(){ local -a w; local d; read -ra w <<<"${1//,/ }"; [ "${#w[@]}" -gt 0 ] || return 1; for d in "${w[@]}"; do valid_domain "$d" || return 1; done; }
valid_email()  { [ -z "$1" ] || [[ $1 =~ ^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}$ ]]; }
valid_host()   { valid_domain "$1" || [[ $1 =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]] || [[ $1 =~ ^[0-9A-Fa-f:]+:[0-9A-Fa-f:]*$ ]]; }
valid_num()    { [ -z "$1" ] || [[ $1 =~ ^[0-9]+$ ]]; }
valid_upstream(){ [[ $1 =~ ^[A-Za-z0-9.\[\]:-]+:[0-9]+$ ]]; }
valid_ca() {
  local c; local -a w
  read -ra w <<<"${1//,/ }"
  for c in "${w[@]}"; do
    case "$c" in letsencrypt|zerossl) ;; https://*) [[ $c =~ ^https://[A-Za-z0-9._~:/?#@!\$\&\(\)*+\;=%-]+$ ]] || return 1;; *) return 1;; esac
  done
  [ -n "$1" ]
}
valid_hop() {
  [ -z "$1" ] && return 0
  [[ $1 =~ ^([0-9]+)-([0-9]+)$ ]] || return 1
  local lo=${BASH_REMATCH[1]} hi=${BASH_REMATCH[2]}
  valid_port "$lo" && valid_port "$hi" && [ "$lo" -lt "$hi" ]
}
valid_subport() { [ "$1" = off ] || valid_port "$1"; }
valid_subname() { [ "${#1}" -le 40 ] && [[ ! $1 =~ [\"\\[:cntrl:]] ]]; }
valid_udpmode() { case "$1" in auto|off|force) return 0;; esac; return 1; }
# 规范化 "a, b  c" -> "a b c" / normalise a list
norm_list() { local -a w; read -ra w <<<"${1//,/ }"; echo "${w[*]}"; }

# ------------------------------- 路径 / paths ------------------------------
set_paths() {
  ETC="$DEST$REAL_ETC"; BIN="$DEST$REAL_BIN"; CTL="$DEST/usr/local/bin/snowlink"
  UNIT="$DEST/etc/systemd/system/snowlink.service"
  COVER_UNIT="$DEST/etc/systemd/system/snowlink-cover.service"
  SYSCTL_F="$DEST/etc/sysctl.d/99-snowlink.conf"
  STATE="$DEST/var/lib/snowlink"; COVER_DIR="$DEST/usr/share/snowlink/cover"
  CONF="$ETC/install.conf"; LOGFILE="$DEST/var/log/snowlink-install.log"
  mkdir -p "$(dirname "$LOGFILE")" 2>/dev/null || LOGFILE=""
}
use_systemd() { [ "$NO_SYSTEMD" != 1 ] && [ -z "$DEST" ]; }

# ------------------------------- 设置的读写 / settings --------------------
load_conf() {
  [ -f "$CONF" ] || return 0
  # install.conf 由本脚本以 printf %q 写出，属 root、0600 / written by this script with printf %q, root-owned 0600
  # shellcheck disable=SC1090
  . "$CONF"
}
save_conf() {
  local v tmp="$CONF.tmp"
  ( umask 077; : >"$tmp"
    for v in $CONF_VARS; do printf '%s=%q\n' "$v" "${!v}" >>"$tmp"; done )
  chmod 0600 "$tmp" && mv -f "$tmp" "$CONF"
}
installed() { [ -f "$BIN" ] && [ -f "$ETC/server.json" ]; }
managed()   { [ -f "$CONF" ]; }

# ------------------------------- 系统检测 / system detection ---------------
detect_arch() {
  case "$(uname -m)" in
    x86_64|amd64) ARCH=amd64;;
    aarch64|arm64) ARCH=arm64;;
    *) die "不支持的 CPU 架构：$(uname -m)（仅 amd64 / arm64）" "unsupported CPU architecture: $(uname -m) (amd64 / arm64 only)";;
  esac
}
detect_distro() {
  DISTRO_ID=unknown; PKG=""
  if [ -r /etc/os-release ]; then
    # shellcheck disable=SC1091
    DISTRO_ID="$(. /etc/os-release; echo "${ID:-unknown} ${ID_LIKE:-}")"
  fi
  case " $DISTRO_ID " in
    *debian*|*ubuntu*) PKG=apt;;
    *rhel*|*centos*|*fedora*|*rocky*|*almalinux*|*ol*|*amzn*) command -v dnf >/dev/null 2>&1 && PKG=dnf || PKG=yum;;
  esac
  if [ -z "$PKG" ]; then
    for c in apt-get dnf yum; do command -v "$c" >/dev/null 2>&1 && { PKG=${c%-get}; break; }; done
  fi
}
pkg_install() { # pkg_install <apt名> <rpm名>
  local a=$1 r=$2
  case "$PKG" in
    apt) DEBIAN_FRONTEND=noninteractive apt-get install -y "$a" >/dev/null;;
    dnf) dnf install -y "$r" >/dev/null;;
    yum) yum install -y "$r" >/dev/null;;
    *) return 1;;
  esac
}
preflight() {
  [ -n "$DEST" ] || [ "$(id -u)" = 0 ] || die "请用 root 运行（sudo bash $0）" "run as root (sudo bash $0)"
  [ "$(uname -s)" = Linux ] || die "只支持 Linux" "Linux only"
  detect_arch; detect_distro
  if use_systemd && [ ! -d /run/systemd/system ]; then
    die "没有检测到 systemd。本脚本用 systemd 管理服务；容器/OpenRC 请手动运行 snowlink-server。" \
        "systemd not detected. This installer manages the service with systemd; run snowlink-server by hand on containers/OpenRC."
  fi
  command -v curl >/dev/null 2>&1 || command -v wget >/dev/null 2>&1 || {
    info "安装 curl" "installing curl"; pkg_install curl curl || die "需要 curl 或 wget" "curl or wget is required"; }
  command -v sha256sum >/dev/null 2>&1 || die "需要 sha256sum（coreutils）" "sha256sum (coreutils) is required"
  if [ -n "$PKG" ] && [ -z "$DEST" ]; then :; fi
}

# ------------------------------- 端口 / ports ------------------------------
# 端口是否被占用（读 /proc，不依赖 ss）/ is a port in use (reads /proc, no ss needed)
port_in_use() { # proto port
  local proto=$1 hex f
  hex=$(printf '%04X' "$2")
  for f in "/proc/net/$proto" "/proc/net/${proto}6"; do
    [ -r "$f" ] || continue
    if [ "$proto" = tcp ]; then
      awk -v h=":$hex" 'NR>1 && $4=="0A" && index($2,h)==length($2)-4 {f=1} END{exit !f}' "$f" && return 0
    else
      awk -v h=":$hex" 'NR>1 && index($2,h)==length($2)-4 {f=1} END{exit !f}' "$f" && return 0
    fi
  done
  return 1
}
port_owner() { # proto port -> 进程名 / process name
  local out=""
  if command -v ss >/dev/null 2>&1; then
    if [ "$1" = tcp ]; then out=$(ss -H -ltnp "sport = :$2" 2>/dev/null); else out=$(ss -H -lunp "sport = :$2" 2>/dev/null); fi
    out=$(printf '%s' "$out" | sed -n 's/.*users:(("\([^"]*\)".*/\1/p' | head -n1)
  fi
  printf '%s' "${out:-?}"
}
# 被别的程序占用则返回 0 并打印是谁；被我们自己的服务占用不算 / 0 + owner if taken by something else; our own service does not count
port_taken() {
  local owner
  port_in_use "$1" "$2" || return 1
  owner=$(port_owner "$1" "$2")
  case "$owner" in snowlink-server) return 1;; esac
  printf '%s' "$owner"; return 0
}
rand_port() { echo $(( (RANDOM % 30000) + 20000 )); }
choose_default_ports() {
  local first="" p extra=0 out=""
  if ! port_taken tcp 443 >/dev/null && ! port_taken udp 443 >/dev/null; then first=443
  else
    warn "443 已被占用，主端口改用随机高位端口" "443 is in use; using a random high port as the main port"
    for _ in 1 2 3 4 5 6 7 8; do p=$(rand_port); port_taken tcp "$p" >/dev/null || port_taken udp "$p" >/dev/null || { first=$p; break; }; done
    [ -n "$first" ] || die "找不到空闲端口" "no free port found"
  fi
  out=$first
  for p in 8443 2053 2083 2087 2096; do
    [ "$extra" -ge 2 ] && break
    [ "$p" = "$first" ] && continue
    port_taken tcp "$p" >/dev/null && continue
    out="$out $p"; extra=$((extra+1))
  done
  PORTS=$out
  UDP_PORT=$first
}
sub_on() { valid_port "$SUB_PORT"; }
# 订阅端口默认 2096（Cloudflare 也代理的 HTTPS 端口），被占用就随机 / subscription port: 2096 unless taken, else random
choose_sub_port() {
  local p
  for p in 2096 $(rand_port) $(rand_port) $(rand_port); do
    [[ " $PORTS " == *" $p "* ]] && continue
    port_taken tcp "$p" >/dev/null && continue
    SUB_PORT=$p; return 0
  done
  SUB_PORT=off
}
new_sub_token() { SUB_TOKEN=$("$BIN" genkey | tr -d '='); [ -n "$SUB_TOKEN" ]; }
check_ports_report() { # 打印冲突并返回冲突数 / report conflicts, return count
  local p o n=0 first=${PORTS%% *}
  for p in $PORTS; do
    if o=$(port_taken tcp "$p"); then warn "TCP $p 已被 $o 占用" "TCP $p is already used by $o"; n=$((n+1)); fi
  done
  if sub_on; then
    if [[ " $PORTS " == *" $SUB_PORT "* ]]; then warn "订阅端口 $SUB_PORT 和节点端口重复" "subscription port $SUB_PORT clashes with a node port"; n=$((n+1))
    elif o=$(port_taken tcp "$SUB_PORT"); then warn "订阅端口 TCP $SUB_PORT 已被 $o 占用" "subscription port TCP $SUB_PORT is already used by $o"; n=$((n+1)); fi
  fi
  if o=$(port_taken udp "${UDP_PORT:-$first}"); then warn "UDP ${UDP_PORT:-$first} 已被 $o 占用" "UDP ${UDP_PORT:-$first} is already used by $o"; n=$((n+1)); fi
  return $n
}

# ------------------------------- 公网地址 / public address -----------------
is_private_v4() { [[ $1 =~ ^(10\.|127\.|192\.168\.|169\.254\.|172\.(1[6-9]|2[0-9]|3[01])\.|100\.(6[4-9]|[7-9][0-9]|1[01][0-9]|12[0-7])\.) ]]; }
detect_ip() {
  local ip=""
  command -v ip >/dev/null 2>&1 && ip=$(ip -4 route get 1.1.1.1 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p' | head -n1)
  if [ -z "$ip" ] || is_private_v4 "$ip"; then
    # 本机地址是内网（NAT）时才问外部服务，只用来给出默认值 / only to suggest a default when behind NAT
    local pub=""
    if command -v curl >/dev/null 2>&1; then pub=$(curl -4fsS --max-time 4 https://api.ipify.org 2>/dev/null || true); fi
    valid_host "$pub" && ip=$pub
  fi
  printf '%s' "$ip"
}

# ------------------------------- 下载与校验 / download + verify ------------
fetch() { # fetch URL OUT
  local url=$1 out=$2
  case "$url" in
    https://*) ;;
    http://*) [ "$ALLOW_HTTP" = 1 ] || die "拒绝非 HTTPS 下载地址：$url" "refusing non-HTTPS download URL: $url";;
    *) die "下载地址必须是 https:// : $url" "download URL must be https:// : $url";;
  esac
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --retry 3 --connect-timeout 15 --max-time 600 -o "$out" "$url"
  else
    wget -q -T 30 -t 3 -O "$out" "$url"
  fi
}
sha_of() { sha256sum "$1" | awk '{print $1}'; }

# 找到并校验二进制，结果放到 $NEW_BIN / locate + verify the binary into $NEW_BIN
obtain_binary() {
  TMPD=$(mktemp -d) || die "无法创建临时目录" "cannot create temp dir"
  # shellcheck disable=SC2064
  trap "rm -rf '$TMPD'" EXIT
  NEW_BIN="$TMPD/snowlink-server"
  local asset="snowlink-server-linux-$ARCH" url sums want got here
  here="$(cd "$(dirname "${BASH_SOURCE[0]}")" 2>/dev/null && pwd)"
  if [ -z "$LOCAL_BIN" ] && [[ $SNOWLINK_BASE_URL == *.invalid/* || $SNOWLINK_BASE_URL == *"<OWNER>"* || $SNOWLINK_BASE_URL == *"<REPO>"* ]]; then
    # 尚未配置下载地址：尝试脚本旁边的二进制（解压发布包的用法）/ no URL yet: try a binary next to the script
    local c
    for c in "$here/$asset" "$here/snowlink-server" "./$asset" "./snowlink-server"; do
      [ -f "$c" ] && { LOCAL_BIN=$c; break; }
    done
    [ -n "$LOCAL_BIN" ] || die \
      "未配置下载地址（脚本里的 SNOWLINK_BASE_URL 还是占位符）。请设置 SNOWLINK_BASE_URL，或用 --binary 指向本地二进制。" \
      "No download URL configured (SNOWLINK_BASE_URL is still the placeholder). Set SNOWLINK_BASE_URL or pass --binary PATH."
    info "使用脚本旁边的二进制：$LOCAL_BIN" "using the binary next to the script: $LOCAL_BIN"
  fi
  if [ -n "$LOCAL_BIN" ]; then
    [ -f "$LOCAL_BIN" ] || die "找不到 $LOCAL_BIN" "binary $LOCAL_BIN not found"
    cp "$LOCAL_BIN" "$NEW_BIN"
    got=$(sha_of "$NEW_BIN")
    if [ -n "$EXPECT_SHA" ]; then
      [ "$got" = "${EXPECT_SHA,,}" ] || die "SHA256 不匹配：期望 $EXPECT_SHA，实际 $got" "SHA256 mismatch: expected $EXPECT_SHA, got $got"
      info "SHA256 校验通过" "SHA256 verified"
    elif [ -f "$(dirname "$LOCAL_BIN")/SHA256SUMS" ]; then
      want=$(awk -v f="$(basename "$LOCAL_BIN")" '$2==f || $2=="*"f {print $1; exit}' "$(dirname "$LOCAL_BIN")/SHA256SUMS")
      if [ -n "$want" ]; then
        [ "$got" = "$want" ] || die "SHA256 与旁边的 SHA256SUMS 不一致" "SHA256 differs from the SHA256SUMS next to it"
        info "SHA256 校验通过（旁边的 SHA256SUMS）" "SHA256 verified against the neighbouring SHA256SUMS"
      fi
    else
      warn "本地二进制没有可核对的哈希；SHA256 = $got" "local binary has no hash to check against; SHA256 = $got"
    fi
  else
    url="${SNOWLINK_BASE_URL//\{version\}/$SNOWLINK_VERSION}"
    if [ "$SNOWLINK_VERSION" != "latest" ] && [[ $url == */releases/latest/download ]]; then
      url="${url%/releases/latest/download}/releases/download/$SNOWLINK_VERSION"
    fi
    info "下载 $asset" "downloading $asset"
    fetch "$url/$asset" "$NEW_BIN" || die "下载失败：$url/$asset" "download failed: $url/$asset"
    got=$(sha_of "$NEW_BIN")
    if [ -n "$EXPECT_SHA" ]; then want=${EXPECT_SHA,,}
    else
      sums="$TMPD/SHA256SUMS"
      fetch "$url/SHA256SUMS" "$sums" || die "下载 SHA256SUMS 失败" "failed to download SHA256SUMS"
      want=$(awk -v f="$asset" '$2==f || $2=="*"f {print $1; exit}' "$sums")
      [ -n "$want" ] || die "SHA256SUMS 里没有 $asset" "$asset is not listed in SHA256SUMS"
      say "注意：SHA256SUMS 与二进制来自同一地址，只能防传输损坏；要防篡改请用 --sha256 传入发布页公布的哈希。" \
          "Note: SHA256SUMS comes from the same origin as the binary, so it only catches corruption; pass --sha256 with the hash from the release page to guard against tampering."
    fi
    [ "$got" = "$want" ] || die "SHA256 校验失败（期望 $want，实际 $got），已丢弃下载" "SHA256 verification failed (expected $want, got $got); download discarded"
    info "SHA256 校验通过：$got" "SHA256 verified: $got"
  fi
  chmod 0755 "$NEW_BIN"
  # 必须是本机能运行的 ELF / must be an ELF this machine can run
  [ -z "$DEST" ] || return 0
  "$NEW_BIN" genkey >/dev/null 2>&1 || die "二进制无法运行（架构不对或文件损坏）" "the binary does not run (wrong architecture or corrupt file)"
}

# ------------------------------- 配置生成 / config generation --------------
has_ipv6() { [ -f /proc/net/if_inet6 ] && [ "$(cat /proc/sys/net/ipv6/conf/all/disable_ipv6 2>/dev/null || echo 0)" != 1 ]; }

json_list() { # json_list a b c -> "a", "b", "c"
  local out="" x
  for x in "$@"; do out="$out\"$x\", "; done
  printf '%s' "${out%, }"
}
gen_tls_json() {
  case "$TLS_MODE" in
    acme)
      local doms cas extra=""
      local -a dl cl
      read -ra dl <<<"$(norm_list "$ACME_DOMAINS")"; read -ra cl <<<"$(norm_list "$ACME_CAS")"
      doms=$(json_list "${dl[@]}"); cas=$(json_list "${cl[@]}")
      [ -z "$ACME_EMAIL" ] || extra="$extra, \"email\": \"$ACME_EMAIL\""
      [ "$ACME_STAGING" != 1 ] || extra="$extra, \"staging\": true"
      case "$ACME_CHALLENGE" in
        http) extra="$extra, \"challenges\": [\"http\"]";;
        tls-alpn) extra="$extra, \"challenges\": [\"tls-alpn\"]";;
        dns) extra="$extra, \"challenges\": [\"dns\"], \"dns\": {\"provider\": \"cloudflare\", \"api_token_file\": \"cf_api_token\"}";;
      esac
      [ -z "$ACME_HTTP_PORT" ] || extra="$extra, \"http_port\": $ACME_HTTP_PORT"
      [ -z "$ACME_ALPN_PORT" ] || extra="$extra, \"tls_alpn_port\": $ACME_ALPN_PORT"
      printf '{"acme": {"domains": [%s], "ca": [%s]%s}}' "$doms" "$cas" "$extra";;
    *) printf '{"cert": "cert.pem", "key": "key.pem"}';;
  esac
}
gen_server_json() {
  local first=${PORTS%% *} lt="" lu="" p v6=1 udp=${UDP_PORT:-${PORTS%% *}} cover limits="" lsn
  has_ipv6 || v6=0
  for p in $PORTS; do
    [ "$p" = "$first" ] && continue
    lt="$lt\"0.0.0.0:$p\", "; [ $v6 = 1 ] && lt="$lt\"[::]:$p\", "
  done
  lt=${lt%, }
  [ "$udp" = "$first" ] || { lu="\"0.0.0.0:$udp\""; [ $v6 = 1 ] && lu="$lu, \"[::]:$udp\""; }
  lsn="\"0.0.0.0:$first\""; [ $v6 = 1 ] && lsn="$lsn, \"[::]:$first\""
  case "$COVER_MODE" in
    site) cover="127.0.0.1:$COVER_PORT";;
    upstream) cover=$COVER_UPSTREAM;;
    *) cover="";;
  esac
  [ -z "$MAX_UDP" ] || limits="  \"limits\": {\"max_udp_mbps\": $MAX_UDP},"$'\n'
  [ -z "$HOP_PORTS" ] || limits="$limits  \"udp_hop_ports\": \"$HOP_PORTS\","$'\n'
  if sub_on; then
    local sl="\"0.0.0.0:$SUB_PORT\""; [ $v6 = 1 ] && sl="$sl, \"[::]:$SUB_PORT\""
    limits="$limits  \"subscription\": {\"listen\": [$sl], \"token\": \"$SUB_TOKEN\", \"host\": \"$HOST\", \"params\": \"$(uri_params)\"${SUB_NAME:+, \"name\": \"$SUB_NAME\"}},"$'\n'
  fi
  cat <<JSON
{
  "listen": [$lsn],
  "listen_tcp": [$lt],
  "listen_udp": [$lu],
  "users": [{"name": "me", "key": "$USER_KEY"}],
  "tls": $(gen_tls_json),
  "cover": {"upstream": "$cover"},
  "dns": {"servers": ["1.1.1.1:53", "8.8.8.8:53"]},
${limits}  "log_level": "warn"
}
JSON
}

mem_total_mb() { awk '/^MemTotal:/ {print int($2/1024)}' /proc/meminfo 2>/dev/null || echo 1024; }
gen_unit() {
  local mem gl mh mm f
  mem=$(mem_total_mb)
  if [ "$mem" -le 1100 ]; then gl=550MiB; mh=600M; mm=750M          # 1 GB 机器 / 1 GB host
  elif [ "$mem" -le 2200 ]; then gl=1200MiB; mh=1300M; mm=1600M
  else gl=2500MiB; mh=2800M; mm=3500M; fi
  cat <<'EOF'
[Unit]
Description=snowlink server
After=network-online.target
Wants=network-online.target

[Service]
LoadCredential=server.json:/etc/snowlink/server.json
EOF
  for f in cert.pem key.pem cf_api_token; do
    if [ -f "$ETC/$f" ]; then printf 'LoadCredential=%s:/etc/snowlink/%s\n' "$f" "$f"; fi
  done
  cat <<'EOF'
# ACME account keys and certificates (/var/lib/snowlink/acme, 0700)
StateDirectory=snowlink
StateDirectoryMode=0700
ExecStartPre=/usr/local/bin/snowlink-server check -c ${CREDENTIALS_DIRECTORY}/server.json
# UDP port hopping (udp_hop_ports): the REDIRECT rules need root, the server
# does not have it, so these two run privileged ("+"); "-" = never block
# start/stop. Without udp_hop_ports they do nothing.
ExecStartPre=-+/usr/local/bin/snowlink-server hop-rules add -c /etc/snowlink/server.json
ExecStart=/usr/local/bin/snowlink-server run -c ${CREDENTIALS_DIRECTORY}/server.json
ExecStopPost=-+/usr/local/bin/snowlink-server hop-rules del -c /etc/snowlink/server.json
Restart=on-failure
RestartSec=3s
DynamicUser=yes
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
LimitNOFILE=1048576
# 1 GB host: keep the Go heap well under physical memory
EOF
  printf 'Environment=GOMEMLIMIT=%s\nMemoryHigh=%s\nMemoryMax=%s\n' "$gl" "$mh" "$mm"
  cat <<'EOF'

[Install]
WantedBy=multi-user.target
EOF
}

gen_sysctl() {
  cat <<'EOF'
# snowlink server kernel tuning (protocol-spec v0.3 §7.2)
net.core.default_qdisc = fq
net.ipv4.tcp_congestion_control = bbr
# keep pooled connections warm: do not reset cwnd after idle (spec C11)
net.ipv4.tcp_slow_start_after_idle = 0
# buffers >= 3 x BDP (300 Mbit/s x 133 ms ~ 5 MB)
net.core.rmem_max = 33554432
net.core.wmem_max = 33554432
net.ipv4.tcp_rmem = 4096 131072 33554432
net.ipv4.tcp_wmem = 4096 65536 33554432
# small unsent queue so interactive frames are not stuck behind bulk data
net.ipv4.tcp_notsent_lowat = 131072
net.ipv4.tcp_mtu_probing = 1
net.core.somaxconn = 4096
net.ipv4.tcp_max_syn_backlog = 8192
# QUIC socket buffers
net.core.netdev_max_backlog = 16384
EOF
}

# 伪装站点：一个只回 GET/HEAD 的极小静态服务，仅监听 127.0.0.1 / decoy site: tiny GET/HEAD-only static server on 127.0.0.1
write_cover_files() {
  mkdir -p "$COVER_DIR"
  cat >"$COVER_DIR/serve.py" <<'PY'
#!/usr/bin/env python3
# snowlink decoy site: serves index.html on "/", an nginx-style 404 elsewhere. Loopback only.
import http.server, os, sys
ROOT, PORT = sys.argv[1], int(sys.argv[2])
INDEX = open(os.path.join(ROOT, "index.html"), "rb").read()
NOTFOUND = (b"<html>\r\n<head><title>404 Not Found</title></head>\r\n<body>\r\n"
            b"<center><h1>404 Not Found</h1></center>\r\n<hr><center>nginx</center>\r\n</body>\r\n</html>\r\n")
class H(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    timeout = 15
    def version_string(self): return "nginx"
    def log_message(self, *a): pass
    def do_GET(self):
        ok = self.path.split("?")[0] in ("/", "/index.html")
        body = INDEX if ok else NOTFOUND
        self.send_response(200 if ok else 404)
        self.send_header("Content-Type", "text/html; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(body)
    do_HEAD = do_POST = do_PUT = do_DELETE = do_OPTIONS = do_GET
class S(http.server.ThreadingHTTPServer):
    daemon_threads = True
    request_queue_size = 64
S(("127.0.0.1", PORT), H).serve_forever()
PY
  chmod 0755 "$COVER_DIR/serve.py"
  if [ ! -f "$COVER_DIR/index.html" ]; then
    cat >"$COVER_DIR/index.html" <<'HTML'
<!DOCTYPE html>
<html lang="en">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Welcome</title>
<style>body{font-family:system-ui,sans-serif;max-width:34em;margin:12vh auto;padding:0 1em;color:#333;line-height:1.6}h1{font-weight:500}small{color:#888}</style></head>
<body><h1>Welcome</h1><p>This site is currently being set up. Please check back later.</p><p><small>&copy; All rights reserved.</small></p></body>
</html>
HTML
  fi
}
gen_cover_unit() {
  local py=${1:-/usr/bin/python3}
  cat <<EOF
[Unit]
Description=snowlink decoy site (127.0.0.1:$COVER_PORT)
After=network.target

[Service]
ExecStart=$py /usr/share/snowlink/cover/serve.py /usr/share/snowlink/cover $COVER_PORT
Restart=on-failure
RestartSec=3s
DynamicUser=yes
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictAddressFamilies=AF_INET AF_INET6
MemoryMax=64M

[Install]
WantedBy=multi-user.target
EOF
}
find_python() {
  local p
  p=$(command -v python3 2>/dev/null || true)
  if [ -z "$p" ] && [ -z "$DEST" ] && confirm "没有 python3，安装它用于伪装站点吗？" "python3 is missing; install it for the decoy site?" y; then
    pkg_install python3 python3 && p=$(command -v python3 2>/dev/null || true)
  fi
  printf '%s' "$p"
}

# ------------------------------- 证书相关 / certificates -------------------
install_cf_token() { # 令牌只经 shell 内建写入 0600 文件 / token only goes through shell builtins into a 0600 file
  ( umask 077; printf '%s\n' "$1" >"$ETC/cf_api_token.tmp" ) && chmod 0600 "$ETC/cf_api_token.tmp" && mv -f "$ETC/cf_api_token.tmp" "$ETC/cf_api_token"
}
verify_cf_token() {
  command -v curl >/dev/null 2>&1 || return 0
  local resp
  # 令牌走 curl 配置的标准输入，不出现在命令行/进程列表 / token goes via curl's stdin config: never in argv
  resp=$(printf 'header = "Authorization: Bearer %s"\n' "$1" | curl -fsS --max-time 15 -K - https://api.cloudflare.com/client/v4/user/tokens/verify 2>/dev/null) || return 2
  case "$resp" in *'"success":true'*) return 0;; *) return 1;; esac
}
cert_matches_key() {
  command -v openssl >/dev/null 2>&1 || return 0
  local a b
  a=$(openssl x509 -in "$1" -noout -pubkey 2>/dev/null | openssl sha256 2>/dev/null) || return 1
  b=$(openssl pkey -in "$2" -pubout 2>/dev/null | openssl sha256 2>/dev/null) || return 1
  [ -n "$a" ] && [ "$a" = "$b" ]
}
# 域名是否解析到本机（仅提示）/ does the domain point here (hint only)
check_dns_hint() {
  local d=${1%% *} ips mine
  command -v getent >/dev/null 2>&1 || return 0
  ips=$(getent ahosts "$d" 2>/dev/null | awk '{print $1}' | sort -u | tr '\n' ' ')
  [ -n "$ips" ] || { warn "$d 暂时没有解析记录（HTTP/TLS-ALPN 验证需要它指向本机）" "$d does not resolve yet (HTTP/TLS-ALPN validation needs it to point here)"; return 0; }
  mine=" $(hostname -I 2>/dev/null) $(detect_ip) "
  local i hit=0
  for i in $ips; do case "$mine" in *" $i "*) hit=1;; esac; done
  [ $hit = 1 ] || warn "$d 解析到 ${ips% }，不像是本机地址；HTTP/TLS-ALPN 验证会失败（用 Cloudflare DNS 验证则不要紧）" \
                       "$d resolves to ${ips% }, which does not look like this host; HTTP/TLS-ALPN validation will fail (fine with Cloudflare DNS validation)"
}

# 自签名证书用 IP 做名字时，客户端会因为 SNI 为空拒绝链接；改用一个占位域名（客户端按指纹固定，名字无所谓）
# a self-signed cert named after an IP gives a link without SNI, which clients reject; use a placeholder name (the pin does the trusting)
selfname_fix() {
  if ! valid_domain "$SELF_NAME"; then
    HOST=${HOST:-$SELF_NAME}
    SELF_NAME=snowlink.local
    say "证书名使用占位域名 snowlink.local（链接里带指纹，客户端靠指纹信任，名字不影响）。" "Using the placeholder certificate name snowlink.local (the link carries the pin, which is what clients trust)."
  else
    HOST=${HOST:-$SELF_NAME}
  fi
}
# 选择并填好证书设置 / pick and fill in the certificate settings
wizard_tls() {
  local choice="" d
  TLS_TOUCHED=1
  if interactive; then
    say "" ""
    say "证书方式：" "Certificate method:"
    say "  1) 自动申请免费证书（Let's Encrypt → ZeroSSL；HTTP-01 / TLS-ALPN 自动选择，需要 80 或 443 能从公网到达本机）" "  1) free certificate, automatic (Let's Encrypt → ZeroSSL; HTTP-01 / TLS-ALPN, needs port 80 or 443 reachable from the Internet)"
    say "  2) 自动申请，只用 HTTP-01（临时监听 80 端口）" "  2) automatic, HTTP-01 only (temporarily listens on port 80)"
    say "  3) 自动申请，只用 TLS-ALPN-01（由 snowlink 自己的 443 应答）" "  3) automatic, TLS-ALPN-01 only (answered by snowlink's own port 443)"
    say "  4) 自动申请，Cloudflare DNS-01（不需要开放 80/443，支持通配符）" "  4) automatic, Cloudflare DNS-01 (no inbound 80/443 needed, wildcards OK)"
    say "  5) 使用我已有的证书文件（fullchain.pem + privkey.pem）" "  5) use my own certificate files (fullchain.pem + privkey.pem)"
    say "  6) 自签名证书（没有域名；客户端会按链接里的指纹固定它）" "  6) self-signed certificate (no domain; clients pin it from the link)"
    local dflt=6
    [ -z "$ACME_DOMAINS" ] || dflt=1
    [ -z "$CF_TOKEN_IN$CF_TOKEN_FILE_IN" ] || dflt=4
    ask choice "请选择" "Choose" "$dflt" valid_num
  else
    if [ -n "$IN_CERT" ]; then choice=5
    elif [ -n "$ACME_DOMAINS" ]; then
      case "$ACME_CHALLENGE" in http) choice=2;; tls-alpn) choice=3;; dns) choice=4;; *) choice=1;; esac
      [ -n "$CF_TOKEN_IN$CF_TOKEN_FILE_IN" ] && choice=4
    else choice=6; fi
  fi
  case "$choice" in
    1|2|3|4)
      TLS_MODE=acme
      case "$choice" in 1) ACME_CHALLENGE=auto;; 2) ACME_CHALLENGE=http;; 3) ACME_CHALLENGE=tls-alpn;; 4) ACME_CHALLENGE=dns;; esac
      ask ACME_DOMAINS "域名（多个用逗号分隔，必须是你的域名）" "Domain name(s), comma separated" "$(norm_list "$ACME_DOMAINS")" valid_domains
      valid_domains "$ACME_DOMAINS" || die "需要有效的域名（--domain）" "a valid domain is required (--domain)"
      ACME_DOMAINS=$(norm_list "$ACME_DOMAINS")
      ask ACME_EMAIL "联系邮箱（ZeroSSL 必需，Let's Encrypt 建议；可留空）" "Contact email (needed for ZeroSSL, recommended for Let's Encrypt; may be empty)" "$ACME_EMAIL" valid_email
      valid_email "$ACME_EMAIL" || die "邮箱格式不对" "invalid email address"
      [ -n "$ACME_EMAIL" ] || warn "没有邮箱：ZeroSSL 会被跳过，只用 Let's Encrypt" "no email: ZeroSSL will be skipped, only Let's Encrypt is used"
      HOST=${HOST:-${ACME_DOMAINS%% *}}
      [ "$HOST" = "${ACME_DOMAINS%% *}" ] || confirm "分享链接的地址是 $HOST，而证书域名是 ${ACME_DOMAINS%% *}，保持不变吗？" "Link host is $HOST but the certificate name is ${ACME_DOMAINS%% *}; keep it?" n || HOST=${ACME_DOMAINS%% *}
      if [ "$ACME_CHALLENGE" = dns ]; then
        wizard_cf_token
      else
        check_dns_hint "$ACME_DOMAINS"
        acme_port_warnings
      fi
      if confirm "先用 Let's Encrypt 测试环境试一次（证书不受信任，但不会触发频率限制）？" "Try the Let's Encrypt staging CA first (untrusted certificate, no rate limits)?" n; then ACME_STAGING=1; else ACME_STAGING=0; fi;;
    5)
      TLS_MODE=manual
      ask IN_CERT "证书链文件路径（fullchain.pem）" "Certificate chain file (fullchain.pem)" "$IN_CERT"
      ask IN_KEY "私钥文件路径" "Private key file" "$IN_KEY"
      [ -r "$IN_CERT" ] && [ -r "$IN_KEY" ] || die "证书或私钥文件读不到" "certificate or key file is not readable"
      cert_matches_key "$IN_CERT" "$IN_KEY" || die "证书与私钥不匹配" "the certificate and the private key do not match"
      if command -v openssl >/dev/null 2>&1; then
        local nm; nm=$(openssl x509 -in "$IN_CERT" -noout -ext subjectAltName 2>/dev/null | grep -o 'DNS:[^,]*' | head -n1 | sed 's/^DNS://')
        [ -z "$nm" ] || [ -n "$HOST" ] || HOST=$nm
      fi
      say "提示：手动证书不会自动续期；换了新证书后重新运行本脚本的'配置 SSL'（或 snowlink ssl）即可。" \
          "Note: manual certificates are not renewed automatically; after getting a new one, run this script's \"SSL\" option again (or: snowlink ssl).";;
    6)
      TLS_MODE=selfsigned
      d=${SELF_NAME:-${HOST:-$(detect_ip)}}
      ask SELF_NAME "证书里的名字（域名或服务器 IP）" "Name in the certificate (domain or server IP)" "$d" valid_host
      valid_host "$SELF_NAME" || die "名字必须是域名或 IP" "the name must be a domain or an IP"
      selfname_fix;;
    *) die "无效选择" "invalid choice";;
  esac
  if [ "$TLS_MODE" = acme ] && [ "$ACME_CHALLENGE" != dns ]; then :; fi
}
wizard_cf_token() {
  local tok="$CF_TOKEN_IN" r=0
  if [ -z "$tok" ] && [ -n "$CF_TOKEN_FILE_IN" ]; then
    [ -r "$CF_TOKEN_FILE_IN" ] || die "读不到令牌文件 $CF_TOKEN_FILE_IN" "cannot read token file $CF_TOKEN_FILE_IN"
    tok=$(head -n1 "$CF_TOKEN_FILE_IN")
  fi
  if [ -z "$tok" ] && [ -f "$ETC/cf_api_token" ]; then
    if confirm "沿用已保存的 Cloudflare 令牌？" "Keep the saved Cloudflare token?" y; then return 0; fi
  fi
  if [ -z "$tok" ]; then
    say "需要一个 Cloudflare API 令牌：权限 Zone → DNS → Edit，范围限定到该域名所在的 Zone。输入时不会回显。" \
        "A Cloudflare API token is needed: permission Zone → DNS → Edit, scoped to the zone of your domain. Input is not echoed."
    ask_secret tok "Cloudflare API 令牌" "Cloudflare API token"
  fi
  [[ $tok =~ ^[A-Za-z0-9_-]{20,}$ ]] || die "令牌为空或格式不对（需要 Cloudflare API 令牌，不是全局 API Key）" "the token is empty or malformed (a Cloudflare API token is needed, not the global API key)"
  if confirm "现在向 Cloudflare 验证这个令牌吗？" "Verify the token with Cloudflare now?" y; then
    verify_cf_token "$tok"; r=$?
    case $r in
      0) info "令牌有效" "token is valid";;
      1) confirm "Cloudflare 说这个令牌无效，仍然使用吗？" "Cloudflare says the token is invalid; use it anyway?" n || die "已取消" "cancelled";;
      *) warn "连不上 Cloudflare，无法验证" "cannot reach Cloudflare to verify it";;
    esac
  fi
  PENDING_CF_TOKEN=$tok
}
PENDING_CF_TOKEN=""
acme_port_warnings() {
  local first=${PORTS%% *} o
  case "$ACME_CHALLENGE" in http|auto)
    if [ -z "$ACME_HTTP_PORT" ] && o=$(port_taken tcp 80); then
      warn "80 端口被 $o 占用：HTTP-01 无法使用（不会去动它）。可改用 TLS-ALPN 或 Cloudflare DNS 验证" \
           "port 80 is used by $o: HTTP-01 cannot work (it is left alone). Use TLS-ALPN or Cloudflare DNS validation instead"
    fi;; esac
  case "$ACME_CHALLENGE" in tls-alpn|auto)
    if [ "$first" != 443 ] && [ -z "$ACME_ALPN_PORT" ]; then
      warn "主端口是 $first 而不是 443：TLS-ALPN 验证需要公网 443 到达 snowlink（或把 443 转发过来并设置 --acme-alpn-port）" \
           "main port is $first, not 443: TLS-ALPN validation needs public port 443 to reach snowlink (or forward it and set --acme-alpn-port)"
    fi;; esac
}

# ------------------------------- 应用配置 / applying -----------------------
SNAP=""
snapshot() {
  SNAP="$ETC.rollback"; rm -rf "$SNAP"
  [ -d "$ETC" ] && cp -a "$ETC" "$SNAP"
  SNAP_UNIT=""; [ -f "$UNIT" ] && { cp -a "$UNIT" "$UNIT.rollback" && SNAP_UNIT=1; }
}
rollback() {
  warn "回滚到修改前的配置" "rolling back to the previous configuration"
  if [ -d "$SNAP" ]; then rm -rf "$ETC"; mv "$SNAP" "$ETC"; fi
  if [ -n "${SNAP_UNIT:-}" ] && [ -f "$UNIT.rollback" ]; then mv -f "$UNIT.rollback" "$UNIT"; fi
  if use_systemd; then systemctl daemon-reload; systemctl restart snowlink >/dev/null 2>&1 || true; fi
}
commit_snapshot() { rm -rf "$SNAP" "$UNIT.rollback" 2>/dev/null || true; }

sysctl_setup() {
  [ -z "$DEST" ] || { mkdir -p "$(dirname "$SYSCTL_F")"; gen_sysctl >"$SYSCTL_F"; return 0; }
  mkdir -p "$(dirname "$SYSCTL_F")"
  gen_sysctl >"$SYSCTL_F"; chmod 0644 "$SYSCTL_F"
  command -v modprobe >/dev/null 2>&1 && modprobe tcp_bbr 2>/dev/null || true
  sysctl -q -p "$SYSCTL_F" >/dev/null 2>&1 || warn "部分内核参数没能应用（容器/旧内核？），不影响运行" "some kernel parameters could not be applied (container / old kernel?); not fatal"
  if [ "$(sysctl -n net.ipv4.tcp_congestion_control 2>/dev/null)" != bbr ]; then
    warn "BBR 没有生效：高延迟线路的速度会明显变差" "BBR is not active: throughput on high-latency links will be noticeably worse"
  fi
  if [ "$INITCWND_REQ" = 1 ]; then
    local r; r=$(ip route show default 2>/dev/null | head -n1)
    # shellcheck disable=SC2086
    [ -n "$r" ] && ip route change $r initcwnd 20 initrwnd 20 2>/dev/null || true
  fi
}
swap_check() { # 1 核 1 GB：没有 swap 时可建 512 MB / offer a 512 MB swapfile on small hosts without swap
  [ -z "$DEST" ] || return 0
  local mem swap
  mem=$(mem_total_mb); swap=$(awk '/^SwapTotal:/ {print int($2/1024)}' /proc/meminfo)
  [ "$mem" -le 1100 ] && [ "$swap" -eq 0 ] || return 0
  [ -e /swapfile-snowlink ] && return 0
  warn "内存 ${mem} MB 且没有 swap；突发连接多时可能被系统杀进程" "${mem} MB RAM and no swap; the OOM killer may strike under connection bursts"
  if [ "$WANT_SWAP" = 1 ] || { [ "$WANT_SWAP" != 0 ] && interactive && confirm "创建 512 MB swap 文件 /swapfile-snowlink 吗？" "Create a 512 MB swap file /swapfile-snowlink?" n; }; then
    if ( umask 077; fallocate -l 512M /swapfile-snowlink 2>/dev/null || dd if=/dev/zero of=/swapfile-snowlink bs=1M count=512 status=none ) \
      && chmod 600 /swapfile-snowlink && mkswap /swapfile-snowlink >/dev/null && swapon /swapfile-snowlink; then
      grep -q '^/swapfile-snowlink ' /etc/fstab || echo '/swapfile-snowlink none swap sw 0 0' >>/etc/fstab
      info "swap 已启用" "swap enabled"
    else
      warn "创建 swap 失败，已跳过" "creating swap failed; skipped"
    fi
  fi
}

write_all() { # 用当前设置生成全部文件、校验、重启，失败回滚 / generate everything, validate, restart, roll back on failure
  [ -n "$PORTS" ] || die "没有端口设置" "no ports configured"
  [ -n "$HOST" ] || die "没有公网地址（--host / --domain）" "no public host (--host / --domain)"
  [ -n "$USER_KEY" ] || USER_KEY=$("$BIN" genkey) || die "生成密钥失败" "key generation failed"
  if sub_on && [ -z "$SUB_TOKEN" ]; then new_sub_token || die "生成订阅令牌失败" "subscription token generation failed"; fi
  mkdir -p "$ETC"; chmod 0700 "$ETC"
  snapshot
  local ok=1 tmp="$ETC/server.json.new"

  # 证书文件 / certificate files
  case "$TLS_MODE" in
    manual)
      if [ -n "$IN_CERT" ]; then
        install -m 0644 "$IN_CERT" "$ETC/cert.pem" && install -m 0600 "$IN_KEY" "$ETC/key.pem" || ok=0
      fi;;
    selfsigned)
      "$BIN" selfsign -name "$SELF_NAME" -dir "$ETC" >/dev/null || ok=0;;
    acme)
      rm -f "$ETC/cert.pem" "$ETC/key.pem";;
  esac
  # Cloudflare 令牌：只在用 DNS 验证时保留 / keep the Cloudflare token only while DNS validation uses it
  if [ "$TLS_MODE" = acme ] && [ "$ACME_CHALLENGE" = dns ]; then
    [ -z "$PENDING_CF_TOKEN" ] || install_cf_token "$PENDING_CF_TOKEN"
    [ -f "$ETC/cf_api_token" ] || { err "DNS 验证需要 Cloudflare 令牌" "DNS validation needs a Cloudflare token"; ok=0; }
  else
    rm -f "$ETC/cf_api_token"
  fi
  PENDING_CF_TOKEN=""

  if [ $ok = 1 ]; then
    ( umask 077; gen_server_json >"$tmp" ) || ok=0
  fi
  if [ $ok = 1 ]; then
    # 用一个临时 STATE_DIRECTORY 校验，避免 root 在 /var/lib 里留下 ACME 目录 / validate with a scratch STATE_DIRECTORY so root leaves no ACME dir behind
    local sd; sd=$(mktemp -d)
    if ! STATE_DIRECTORY=$sd "$BIN" check -c "$tmp"; then ok=0; fi
    rm -rf "$sd"
  fi
  if [ $ok != 1 ]; then rm -f "$tmp"; rollback; die "配置没有通过校验，未做任何更改" "the configuration did not validate; nothing was changed"; fi
  mv -f "$tmp" "$ETC/server.json"; chmod 0600 "$ETC/server.json"

  # 伪装站点 / decoy site
  local py=""
  if [ "$COVER_MODE" = site ]; then
    py=$(find_python)
    if [ -z "$py" ]; then warn "没有 python3，伪装站点改用内置 404 页面" "no python3; the decoy site falls back to the built-in 404 page"; COVER_MODE=none
      ( umask 077; gen_server_json >"$tmp" ) && mv -f "$tmp" "$ETC/server.json"; fi
  fi
  if [ "$COVER_MODE" = site ]; then
    write_cover_files
    mkdir -p "$(dirname "$COVER_UNIT")"; gen_cover_unit "$py" >"$COVER_UNIT"; chmod 0644 "$COVER_UNIT"
  fi
  mkdir -p "$(dirname "$UNIT")"; gen_unit >"$UNIT"; chmod 0644 "$UNIT"
  sysctl_setup
  save_conf

  if use_systemd; then
    systemctl daemon-reload
    if [ "$COVER_MODE" = site ]; then
      systemctl enable snowlink-cover >/dev/null 2>&1; systemctl restart snowlink-cover
    elif [ -f /etc/systemd/system/snowlink-cover.service ]; then
      systemctl disable --now snowlink-cover >/dev/null 2>&1 || true; rm -f /etc/systemd/system/snowlink-cover.service; systemctl daemon-reload
    fi
    systemctl enable snowlink >/dev/null 2>&1
    systemctl restart snowlink
    local i=0 up=0
    while [ $i -lt 8 ]; do sleep 1; systemctl is-active --quiet snowlink && port_in_use tcp "${PORTS%% *}" && { up=1; break; }; i=$((i+1)); done
    if [ $up != 1 ]; then
      err "服务没有正常启动，最近的日志：" "the service did not start; recent log:"
      journalctl -u snowlink -n 25 --no-pager 2>/dev/null | sed 's/^/    /' >&2
      rollback; die "已回滚。请看上面的日志。" "rolled back. See the log above."
    fi
  else
    say "干跑模式：没有操作 systemd（文件在 ${DEST:-/}）" "dry-run mode: systemd untouched (files under ${DEST:-/})"
  fi
  commit_snapshot
  if use_systemd; then info "配置已应用并启动" "configuration applied and service started"
  else info "文件已写入（未启动服务）" "files written (service not started)"; fi
  logf "applied: tls=$TLS_MODE ports=$PORTS"
}

install_self() {
  local me="${BASH_SOURCE[0]}"
  [ -f "$me" ] || return 0
  [ "$(readlink -f "$me")" = "$(readlink -f "$CTL" 2>/dev/null)" ] && return 0
  mkdir -p "$(dirname "$CTL")"
  install -m 0755 "$me" "$CTL" 2>/dev/null && info "以后直接运行 snowlink 就能打开这个菜单" "run \"snowlink\" any time to open this menu again"
}

install_binary_files() { # NEW_BIN -> BIN，保留上一版 / keeps the previous one
  mkdir -p "$(dirname "$BIN")"
  [ -f "$BIN" ] && cp -p "$BIN" "$BIN.prev"
  install -m 0755 "$NEW_BIN" "$BIN.new" && mv -f "$BIN.new" "$BIN"
}

# ------------------------------- 节点信息 / node info ----------------------
uri_params() { # 客户端侧参数（服务端配置里没有）/ client-side link fields the server config does not hold
  local extra=""
  [ "$UDPMODE" = auto ] || extra="$extra&udpmode=$UDPMODE"
  [ -z "$UP" ] || extra="$extra&up=$UP"
  [ -z "$DOWN" ] || extra="$extra&down=$DOWN"
  [ "$CC" = stable ] || extra="$extra&cc=$CC"
  [ "$SPLIT" != 1 ] || extra="$extra&split=1"
  printf '%s' "${extra#&}"
}
add_uri_params() {
  local u=$1 frag="" extra
  case "$u" in *'#'*) frag="#${u#*#}"; u=${u%%#*};; esac
  extra=$(uri_params)
  if [ -n "$extra" ]; then
    case "$u" in *\?*) u="$u&$extra";; *) u="$u?$extra";; esac
  fi
  printf '%s%s' "$u" "$frag"
}
transport_name() {
  case "$UDPMODE" in
    off) L "TCP 单模式" "TCP only";; force) L "UDP 单模式" "UDP only";;
    *) L "自动$([ "$SPLIT" = 1 ] && echo '+split')" "auto$([ "$SPLIT" = 1 ] && echo '+split')";;
  esac
}
cert_summary() {
  local f="" end=""
  case "$TLS_MODE" in
    acme) f=$(find -L "$STATE/acme" -name '*.crt' 2>/dev/null | head -n1);;
    manual|selfsigned) f="$ETC/cert.pem";;
  esac
  if [ -n "$f" ] && [ -f "$f" ] && command -v openssl >/dev/null 2>&1; then
    end=$(openssl x509 -in "$f" -noout -enddate 2>/dev/null | sed 's/^notAfter=//')
    [ -z "$end" ] || { printf '%s' "$(L "有效期至 $end" "valid until $end")"; return; }
  fi
  [ "$TLS_MODE" = acme ] && printf '%s' "$(L '证书尚未签发（或还没找到）' 'certificate not issued yet (or not found)')"
}
show_info() {
  installed || die "还没有安装" "not installed yet"
  local uri line first ports_tcp
  if [ -z "$HOST" ]; then
    ask HOST "分享链接里的服务器地址（域名或 IP）" "Server address for the link (domain or IP)" "$(detect_ip)" valid_host
    valid_host "$HOST" || die "需要有效的地址" "a valid address is required (--host)"
    managed && save_conf
  fi
  first=${PORTS%% *}; ports_tcp=${PORTS:-?}
  say "" ""
  say "================ 节点信息 ================" "================ Node info ================"
  printf '%s  %s\n' "$(L '地址      ' 'Host     ')" "$HOST"
  printf '%s  TCP: %s   UDP(QUIC): %s\n' "$(L '端口      ' 'Ports    ')" "$ports_tcp" "${UDP_PORT:-$first}"
  printf '%s  %s %s\n' "$(L '证书      ' 'Cert     ')" "${TLS_MODE:-?}" "$(cert_summary)"
  printf '%s  %s (udpmode=%s) up=%s down=%s cc=%s split=%s\n' "$(L '传输模式  ' 'Transport')" "$(transport_name)" "$UDPMODE" "${UP:-自动/auto}" "${DOWN:-自动/auto}" "$CC" "$SPLIT"
  say "" ""
  say "分享链接（含密钥，请勿公开）：" "Share link (contains the key, keep it private):"
  "$BIN" uri -c "$ETC/server.json" -host "$HOST" | while IFS= read -r line; do
    uri=$(add_uri_params "$line"); printf '%s%s%s\n' "$C_B" "$uri" "$C_0"
    if command -v qrencode >/dev/null 2>&1; then qrencode -t ANSIUTF8 "$uri"; fi
  done
  show_sub
  if ! command -v qrencode >/dev/null 2>&1; then
    say "（装上 qrencode 可显示二维码：apt install qrencode / yum install qrencode）" "(install qrencode to get a QR code: apt install qrencode / yum install qrencode)"
  fi
  say "" ""
  say "防火墙/云安全组需放行：TCP $PORTS$(sub_on && echo " $SUB_PORT")，UDP ${UDP_PORT:-$first}${HOP_PORTS:+，UDP $HOP_PORTS（端口跳跃）}" "Open in your firewall / cloud security group: TCP $PORTS$(sub_on && echo " $SUB_PORT"), UDP ${UDP_PORT:-$first}${HOP_PORTS:+, UDP $HOP_PORTS (port hopping)}"
  if [ "$TLS_MODE" = acme ]; then
    case "$ACME_CHALLENGE" in http|auto) say "  证书验证另需 TCP 80" "  certificate validation also needs TCP 80";; esac
  fi
}

show_sub() {
  local url
  say "" ""
  if ! sub_on; then
    say "订阅链接：未开启（菜单 4 → 8 开启）" "Subscription URL: off (enable it in menu 4 → 8)"
    return 0
  fi
  if ! grep -q '"subscription"' "$ETC/server.json" 2>/dev/null; then
    say "订阅链接：已设置但还没写进配置，请在菜单 4 → 8 里应用一次" "Subscription URL: set but not applied yet; apply it once in menu 4 → 8"
    return 0
  fi
  url=$("$BIN" sub-url -c "$ETC/server.json" 2>/dev/null) || { warn "读不出订阅地址" "could not read the subscription URL"; return 0; }
  say "订阅链接（自适应：按客户端返回 Clash/mihomo YAML、sing-box JSON 或 v2rayN/v2rayNG 的 base64；含密钥，请勿公开）：" \
      "Subscription URL (adaptive: Clash/mihomo YAML, sing-box JSON or v2rayN/v2rayNG base64 by client; contains the key, keep it private):"
  printf '%s%s%s\n' "$C_B" "$url" "$C_0"
  if command -v qrencode >/dev/null 2>&1; then qrencode -t ANSIUTF8 "$url"; fi
  say "  手动指定格式：末尾加 ?target=clash / ?target=singbox / ?target=v2ray" "  Force a format: append ?target=clash / ?target=singbox / ?target=v2ray"
  say "  Clash 类客户端要用带 snowlink 的 mihomo 内核；以后改了设置，客户端里点“更新订阅”就行" \
      "  Clash clients need the mihomo core with snowlink support; after changing settings, just refresh the subscription in the client"
  if [ "$TLS_MODE" = selfsigned ]; then
    warn "自签名证书：客户端拉订阅时要允许不受信任的证书（或者换成域名 + 自动证书）" \
         "self-signed certificate: the client must accept an untrusted certificate when fetching the subscription (or switch to a domain + automatic certificate)"
  fi
}
wizard_sub() {
  local c d
  say "" ""
  say "---- 订阅链接（当前: $(sub_on && echo "TCP $SUB_PORT" || echo 关闭)）----" "---- Subscription URL (now: $(sub_on && echo "TCP $SUB_PORT" || echo off)) ----"
  say "  1) 开启 / 修改端口" "  1) enable / change port"
  say "  2) 重置订阅令牌（旧订阅地址立即失效）" "  2) reset the token (the old URL stops working)"
  say "  3) 节点名称（当前: ${SUB_NAME:-snowlink}）" "  3) node name (now: ${SUB_NAME:-snowlink})"
  say "  4) 关闭" "  4) disable"
  say "  0) 返回" "  0) back"
  ask c "请选择" "Choose" 1 valid_num
  case "$c" in
    1) d=$SUB_PORT; sub_on || { choose_sub_port; d=$SUB_PORT; }
       ask SUB_PORT "订阅端口（TCP，HTTPS，和节点用同一张证书）" "Subscription port (TCP, HTTPS, same certificate as the node)" "$d" valid_port
       valid_port "$SUB_PORT" || { warn "端口不合法" "invalid port"; SUB_PORT=$d; return 1; }
       local n=0; check_ports_report || n=$?
       if [ "$n" -gt 0 ]; then confirm "有端口冲突，仍然应用？" "There is a port conflict; apply anyway?" n || return 1; fi;;
    2) sub_on || { warn "订阅没有开启" "the subscription is off"; return 1; }
       confirm "确定重置？所有客户端要换新的订阅地址。" "Reset? Every client needs the new subscription URL." n || return 1
       new_sub_token || die "生成订阅令牌失败" "subscription token generation failed";;
    3) ask SUB_NAME "节点名称（客户端里显示；多个用户时自动加 -用户名）" "Node name (shown in clients; -user is appended with several users)" "${SUB_NAME:-snowlink}" valid_subname
       valid_subname "$SUB_NAME" || { warn "名称不能含引号、反斜杠，最长 40 字" "no quotes or backslashes, at most 40 characters"; SUB_NAME=""; return 1; }
       [ "$SUB_NAME" != snowlink ] || SUB_NAME="";;
    4) SUB_PORT=off;;
    *) return 1;;
  esac
  return 0
}

# ------------------------------- 流程 / flows ------------------------------
wait_acme() {
  [ "$TLS_MODE" = acme ] || return 0
  use_systemd || return 0
  local i=0
  info "等待证书签发（最多 90 秒，可按 Ctrl-C 跳过，服务在后台继续申请）…" "waiting for the certificate (up to 90 s; Ctrl-C to skip, issuance continues in the background)…"
  while [ $i -lt 45 ]; do
    [ -n "$(find -L "$STATE/acme" -name '*.crt' 2>/dev/null | head -n1)" ] && { info "证书已签发" "certificate issued"; return 0; }
    sleep 2; i=$((i+1))
  done
  warn "90 秒内没有看到证书。服务仍在重试；用 'snowlink logs' 查看原因（常见：域名没指向本机、80/443 不通）" \
       "no certificate after 90 s. The service keeps retrying; check \"snowlink logs\" (common causes: DNS not pointing here, ports 80/443 unreachable)"
}

summary_preview() {
  say "" ""
  say "即将应用：" "About to apply:"
  say "  地址 / host:    $HOST" "  host:    $HOST"
  say "  端口 / ports:   TCP $PORTS  UDP ${UDP_PORT:-${PORTS%% *}}" "  ports:   TCP $PORTS  UDP ${UDP_PORT:-${PORTS%% *}}"
  say "  证书 / tls:     $TLS_MODE ${ACME_DOMAINS:+($ACME_DOMAINS, $ACME_CHALLENGE)}" "  tls:     $TLS_MODE ${ACME_DOMAINS:+($ACME_DOMAINS, $ACME_CHALLENGE)}"
  say "  伪装站点 / decoy: ${COVER_MODE:-none}" "  decoy:   ${COVER_MODE:-none}"
  say "  订阅 / sub:      $(sub_on && echo "https TCP $SUB_PORT" || echo off)" "  sub:     $(sub_on && echo "https TCP $SUB_PORT" || echo off)"
}

# 安装向导 advanced=0 是“一键推荐”，1 是自定义 / install wizard: 0 = one-click recommended, 1 = custom
wizard_install() {
  local advanced=${1:-0} reinstall=0
  preflight
  if installed && managed && [ -z "$TLS_MODE$ACME_DOMAINS$IN_CERT" ]; then reinstall=1; fi
  if installed; then
    confirm "已经安装过了。重新配置会保留密钥并覆盖当前设置，继续吗？" "Already installed. Reconfiguring keeps the key and overwrites the current settings. Continue?" n || return 0
  fi
  obtain_binary
  # 端口 / ports
  if [ -z "$PORTS" ] || [ "$advanced" = 1 ]; then
    [ -n "$PORTS" ] || choose_default_ports
    if [ "$advanced" = 1 ]; then
      ask PORTS "端口列表（空格分隔；第一个同时用于 TCP 和 UDP）" "Ports (space separated; the first one serves TCP and UDP)" "$PORTS" valid_ports
      PORTS=$(norm_list "$PORTS"); valid_ports "$PORTS" || die "端口不合法" "invalid ports"
      ask UDP_PORT "UDP 端口" "UDP port" "${UDP_PORT:-${PORTS%% *}}" valid_port
    fi
  fi
  PORTS=$(norm_list "$PORTS"); UDP_PORT=${UDP_PORT:-${PORTS%% *}}
  [ -n "$SUB_PORT" ] || choose_sub_port
  if [ "$advanced" = 1 ] && interactive; then
    ask SUB_PORT "订阅链接端口（TCP，HTTPS；off = 不开订阅）" "Subscription URL port (TCP, HTTPS; off = no subscription)" "$SUB_PORT" valid_subport
    valid_subport "$SUB_PORT" || die "端口不合法" "invalid port"
  fi
  local conflicts=0
  check_ports_report || conflicts=$?
  if [ "$conflicts" -gt 0 ]; then
    say "上面的端口已被其他程序占用，本脚本不会去动它们。请换端口（自定义安装，或 --ports）。" \
        "The ports above are used by other programs and this installer will not touch them. Pick other ports (custom install or --ports)."
    confirm "仍然继续（服务可能起不来）？" "Continue anyway (the service may fail to start)?" n || return 1
  fi
  # 域名与证书 / domain and certificate
  if [ "$advanced" = 0 ] && [ "$TLS_TOUCHED" = 0 ] && [ -z "$TLS_MODE" ]; then
    if interactive; then
      ask ACME_DOMAINS "你的域名（已解析到本机，推荐；留空 = 没有域名，用自签名证书）" "Your domain (pointing at this server, recommended; empty = no domain, self-signed certificate)" "$ACME_DOMAINS" "valid_domains_or_empty"
    fi
  fi
  if [ "$reinstall" = 1 ] && [ "$advanced" = 0 ]; then :; else
    if [ "$advanced" = 1 ] || [ -z "$TLS_MODE" ]; then
      if [ "$advanced" = 0 ] && interactive; then
        # 一键推荐：有域名→自动证书（有令牌→DNS），没有→自签名 / recommended: domain → ACME (token → DNS), none → self-signed
        if [ -n "$ACME_DOMAINS" ]; then
          if [ -n "$CF_TOKEN_IN$CF_TOKEN_FILE_IN" ]; then ACME_CHALLENGE=dns
          elif [ "${PORTS%% *}" != 443 ] || port_taken tcp 80 >/dev/null; then
            say "80/443 不能同时用于验证，建议用 Cloudflare DNS 验证。" "Ports 80/443 are not both usable for validation; Cloudflare DNS validation is recommended."
            if confirm "使用 Cloudflare DNS 验证？" "Use Cloudflare DNS validation?" y; then ACME_CHALLENGE=dns; fi
          fi
          wizard_tls_quick
        else
          wizard_tls_quick
        fi
      else
        wizard_tls
      fi
    fi
  fi
  [ -n "$TLS_MODE" ] || wizard_tls
  # 伪装站点 / decoy
  if [ -z "$COVER_MODE" ]; then
    if [ "$advanced" = 1 ] && interactive; then wizard_cover; else COVER_MODE=site; fi
  fi
  if [ "$COVER_MODE" = site ] && port_taken tcp "$COVER_PORT" >/dev/null; then
    local p
    for p in 18081 18082 18083 28080; do port_taken tcp "$p" >/dev/null || { COVER_PORT=$p; break; }; done
    warn "伪装站点端口改用 127.0.0.1:$COVER_PORT" "decoy site port changed to 127.0.0.1:$COVER_PORT"
  fi
  # 公网地址 / public host
  if [ -z "$HOST" ]; then
    ask HOST "分享链接里的服务器地址（域名或 IP）" "Server address for the link (domain or IP)" "$(detect_ip)" valid_host
  fi
  valid_host "$HOST" || die "需要有效的服务器地址（--host）" "a valid server address is required (--host)"
  if [ "$advanced" = 1 ] && interactive; then wizard_udp; elif interactive; then wizard_transport; fi
  swap_check
  summary_preview
  interactive && { confirm "开始安装？" "Proceed?" y || return 0; }
  install_binary_files
  install_self
  write_all
  wait_acme
  show_info
}
valid_domains_or_empty() { [ -z "$1" ] || valid_domains "$1"; }
# 一键推荐里的证书步骤：不再问菜单，按已收集的信息直接决定 / recommended path: decide from what we already know
wizard_tls_quick() {
  TLS_TOUCHED=1
  if [ -n "$IN_CERT" ]; then wizard_tls; return; fi
  if [ -z "$ACME_DOMAINS" ]; then
    TLS_MODE=selfsigned
    SELF_NAME=${SELF_NAME:-${HOST:-$(detect_ip)}}
    ask SELF_NAME "没有域名：证书里用的名字（服务器 IP）" "No domain: name for the self-signed certificate (server IP)" "$SELF_NAME" valid_host
    valid_host "$SELF_NAME" || die "名字必须是域名或 IP" "the name must be a domain or an IP"
    selfname_fix
    say "自签名证书：客户端按链接里的指纹固定它；浏览器访问会提示不受信任。有域名后可在菜单'配置 SSL'里改成自动证书。" \
        "Self-signed: clients pin it via the link; browsers will warn. Once you have a domain, switch to an automatic certificate in the \"SSL\" menu."
    return
  fi
  ACME_DOMAINS=$(norm_list "$ACME_DOMAINS")
  valid_domains "$ACME_DOMAINS" || die "域名不合法" "invalid domain"
  TLS_MODE=acme
  [ -n "$CF_TOKEN_IN$CF_TOKEN_FILE_IN" ] && ACME_CHALLENGE=dns
  ask ACME_EMAIL "联系邮箱（ZeroSSL 必需，Let's Encrypt 建议；可留空）" "Contact email (needed for ZeroSSL, recommended for Let's Encrypt; may be empty)" "$ACME_EMAIL" valid_email
  valid_email "$ACME_EMAIL" || die "邮箱格式不对" "invalid email address"
  [ -n "$ACME_EMAIL" ] || warn "没有邮箱：ZeroSSL 会被跳过，只用 Let's Encrypt" "no email: ZeroSSL will be skipped, only Let's Encrypt is used"
  HOST=${HOST:-${ACME_DOMAINS%% *}}
  if [ "$ACME_CHALLENGE" = dns ]; then wizard_cf_token; else check_dns_hint "$ACME_DOMAINS"; acme_port_warnings; fi
}
wizard_cover() {
  local c
  say "" ""
  say "伪装站点（没通过认证的访问者看到的网页）：" "Decoy site (what visitors without the key see):"
  say "  1) 安装一个极小的本地静态站点（仅监听 127.0.0.1，推荐）" "  1) install a tiny local static site (127.0.0.1 only, recommended)"
  say "  2) 转发到我已有的网站（如本机 nginx 的 127.0.0.1:8080，明文 HTTP）" "  2) forward to a site I already run (e.g. local nginx at 127.0.0.1:8080, plain HTTP)"
  say "  3) 只用内置的 404 页面" "  3) built-in 404 page only"
  ask c "请选择" "Choose" 1 valid_num
  case "$c" in
    2) COVER_MODE=upstream; ask COVER_UPSTREAM "上游地址 host:port" "Upstream host:port" "${COVER_UPSTREAM:-127.0.0.1:8080}" valid_upstream
       valid_upstream "$COVER_UPSTREAM" || die "地址格式不对" "invalid upstream";;
    3) COVER_MODE=none;;
    *) COVER_MODE=site;;
  esac
}
# 传输模式：对应链接里的 udpmode（auto / off / force），字段以 API.md 为准 / transport mode = the link's udpmode
wizard_transport() {
  local c d=1
  case "$UDPMODE" in off) d=2;; force) d=3;; esac
  say "" ""
  say "传输模式（写进分享链接，客户端按它工作；之后可随时在'修改配置'里改）：" "Transport mode (stored in the share link; change it later under 'Change settings'):"
  say "  1) 自动（TCP 优先，UDP 实测达标才切换，推荐）" "  1) Auto (TCP first; switches to UDP only when UDP measures better; recommended)"
  say "  2) TCP 单模式（锁定 TCP；链接里仍保留 udp 端口，以后改模式不用换链接）" "  2) TCP only (locked; the link keeps its udp port, so switching later needs no new link)"
  say "  3) UDP 单模式（锁定 UDP/QUIC；TCP 被干扰而 UDP 通畅时选它）" "  3) UDP only (locked to UDP/QUIC; pick it when TCP is disrupted but UDP is fine)"
  ask c "请选择" "Choose" "$d" valid_num
  case "$c" in 2) UDPMODE=off;; 3) UDPMODE=force;; *) UDPMODE=auto;; esac
  if [ "$UDPMODE" = auto ]; then
    if confirm "开启 split（UDP 被限速时只让小流量/实时数据走 UDP，TCP 流走 TCP）？默认关" "Enable split (when UDP is throttled, only small realtime flows use UDP and TCP flows stay on TCP)? Off by default" "$([ "$SPLIT" = 1 ] && echo y || echo n)"; then SPLIT=1; else SPLIT=0; fi
  else SPLIT=0; fi
}
wizard_udp() {
  wizard_transport
  wizard_bandwidth
}
wizard_hop() {
  ask HOP_PORTS "UDP 端口跳跃范围（如 20000-20100，抗 UDP 限速；需要 iptables；留空关闭）" "UDP port-hopping range (e.g. 20000-20100, helps against UDP throttling; needs iptables; empty = off)" "$HOP_PORTS" valid_hop
  [ -z "$SUB_PORT" ] || valid_subport "$SUB_PORT" || { err "--sub-port 要写端口号或 off" "--sub-port must be a port number or off"; bad=1; }
  valid_subname "$SUB_NAME" || { err "--sub-name 不能含引号、反斜杠，最长 40 字" "--sub-name: no quotes or backslashes, at most 40 characters"; bad=1; }
  valid_hop "$HOP_PORTS" || die "格式不对" "invalid range"
  if [ -n "$HOP_PORTS" ] && ! command -v iptables >/dev/null 2>&1 && [ -z "$DEST" ]; then
    warn "没有找到 iptables，端口跳跃的转发规则装不上" "iptables not found; the port-hopping redirect rules cannot be installed"
    confirm "仍然启用？" "Enable anyway?" n || HOP_PORTS=""
  fi
}
wizard_bandwidth() {
  ask UP "客户端上行带宽 Mbps（填了 UDP 用固定速率 Brutal，留空用 BBR）" "Client upload Mbps (set → UDP uses fixed-rate Brutal; empty → BBR)" "$UP" valid_num
  ask DOWN "客户端下行带宽 Mbps（同上）" "Client download Mbps (same)" "$DOWN" valid_num
  ask MAX_UDP "服务端对单个客户端 UDP 发送速率的上限 Mbps（留空不限）" "Server cap on a client's UDP send rate in Mbps (empty = none)" "$MAX_UDP" valid_num
}

cmd_update() {
  preflight
  installed || die "还没有安装，请先选'安装'" "not installed yet; run the install option first"
  obtain_binary
  if [ -f "$BIN" ] && [ "$(sha_of "$BIN")" = "$(sha_of "$NEW_BIN")" ]; then
    info "已经是这个版本，无需更新" "already at this version; nothing to update"; return 0
  fi
  if [ -z "$DEST" ]; then
    local sd; sd=$(mktemp -d)
    if ! STATE_DIRECTORY="$sd" "$NEW_BIN" check -c "$ETC/server.json"; then
      rm -rf "$sd"
      die "新版本无法读取现有配置，未更新（可能需要同时更新配置）" "the new version cannot read the current config; not updated"
    fi
    rm -rf "$sd"
  fi
  install_binary_files
  install_self
  if use_systemd; then
    systemctl restart snowlink; sleep 2
    if ! systemctl is-active --quiet snowlink; then
      err "新版本启动失败，恢复上一版" "the new version failed to start; restoring the previous one"
      [ -f "$BIN.prev" ] && mv -f "$BIN.prev" "$BIN"; systemctl restart snowlink || true
      die "已恢复" "restored"
    fi
  fi
  info "更新完成（上一版保存在 $BIN.prev）" "updated (previous binary kept at $BIN.prev)"
}

cmd_ssl() {
  preflight
  installed || die "还没有安装" "not installed yet"
  [ -f "$CONF" ] || adopt_warn
  [ -n "$PORTS" ] || load_ports_from_config
  [ -n "$USER_KEY" ] || USER_KEY=$(sed -n 's/.*"key"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$ETC/server.json" | head -n1)
  wizard_tls
  [ -n "$HOST" ] || HOST=$(detect_ip)
  [ -n "$COVER_MODE" ] || COVER_MODE=none
  summary_preview
  interactive && { confirm "应用？" "Apply?" y || return 0; }
  write_all
  wait_acme
  show_info
}
adopt_warn() {
  warn "现有配置不是本脚本生成的；继续会把它备份为 server.json.bak 并按新设置重写（密钥保留）" \
       "the current config was not created by this installer; continuing backs it up as server.json.bak and rewrites it (the key is kept)"
  confirm "继续？" "Continue?" n || exit 0
  cp -p "$ETC/server.json" "$ETC/server.json.bak"
}
load_ports_from_config() {
  local ps
  ps=$(grep -o '"[0-9.]*:[0-9]*"\|"\[::\]:[0-9]*"' "$ETC/server.json" 2>/dev/null | sed 's/.*:\([0-9]*\)"/\1/' | awk '!s[$0]++' | tr '\n' ' ')
  PORTS=$(norm_list "$ps"); UDP_PORT=${UDP_PORT:-${PORTS%% *}}
  [ -n "$PORTS" ] || { PORTS=443; UDP_PORT=443; }
}

reapply() { # 菜单 4 的公共尾部 / common tail of menu 4
  [ -n "$COVER_MODE" ] || COVER_MODE=none
  if [ "$TLS_MODE" = manual ] && [ -z "$IN_CERT" ] && [ ! -f "$ETC/cert.pem" ]; then die "没有证书" "no certificate"; fi
  write_all
  show_info
}
cmd_config() {
  preflight
  installed || die "还没有安装" "not installed yet"
  managed || { adopt_warn; load_ports_from_config; USER_KEY=$(sed -n 's/.*"key"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$ETC/server.json" | head -n1)
    TLS_MODE=$(grep -q '"acme"' "$ETC/server.json" && echo acme || echo manual); }
  local c
  while :; do
    say "" ""
    say "---- 修改配置 ----" "---- Change settings ----"
    say "  1) 端口（当前 TCP: $PORTS  UDP: ${UDP_PORT:-${PORTS%% *}}）" "  1) ports (now TCP: $PORTS  UDP: ${UDP_PORT:-${PORTS%% *}})"
    say "  2) 域名 / 链接里的地址（当前: ${HOST:-未设置}）" "  2) domain / address in the link (now: ${HOST:-unset})"
    say "  3) 重置密码（随机新密钥，旧链接立即失效）" "  3) reset the password (new random key; old links stop working)"
    say "  4) 传输模式：自动 / TCP 单模式 / UDP 单模式（当前: $(transport_name)）" "  4) transport: auto / TCP only / UDP only (now: $(transport_name))"
    say "  5) 带宽与 UDP 速率（up=${UP:-自动} down=${DOWN:-自动}）" "  5) bandwidth and UDP rate (up=${UP:-auto} down=${DOWN:-auto})"
    say "  6) 伪装站点（当前: ${COVER_MODE:-none}）" "  6) decoy site (now: ${COVER_MODE:-none})"
    say "  7) UDP 端口跳跃（当前: ${HOP_PORTS:-关闭}）" "  7) UDP port hopping (now: ${HOP_PORTS:-off})"
    say "  8) 订阅链接（当前: $(sub_on && echo "TCP $SUB_PORT" || echo 关闭)）" "  8) subscription URL (now: $(sub_on && echo "TCP $SUB_PORT" || echo off))"
    say "  0) 返回" "  0) back"
    if ! interactive; then return 0; fi
    ask c "请选择" "Choose" 0 valid_num
    case "$c" in
      1) ask PORTS "端口列表（空格分隔；第一个同时用于 TCP 和 UDP）" "Ports (space separated; first serves TCP and UDP)" "$PORTS" valid_ports
         PORTS=$(norm_list "$PORTS"); ask UDP_PORT "UDP 端口" "UDP port" "${PORTS%% *}" valid_port
         local n=0; check_ports_report || n=$?
         if [ "$n" -gt 0 ]; then confirm "有端口被占用，仍然应用？" "Some ports are taken; apply anyway?" n || continue; fi
         reapply; pause;;
      2) ask HOST "服务器地址（域名或 IP）" "Server address (domain or IP)" "$HOST" valid_host
         valid_host "$HOST" || { warn "地址不合法" "invalid address"; continue; }
         if [ "$TLS_MODE" = acme ] && ! [[ " $(norm_list "$ACME_DOMAINS") " == *" $HOST "* ]]; then
           warn "证书域名是 $ACME_DOMAINS；想换证书域名请用'配置 SSL'" "the certificate domain is $ACME_DOMAINS; use the SSL menu to change it"
         fi
         if sub_on; then reapply; else save_conf; show_info; fi; pause;; # 订阅里也有地址 / the subscription carries the address too
      3) if confirm "确定重置密码？所有客户端要换新链接。" "Reset the password? Every client needs the new link." n; then
           USER_KEY=$("$BIN" genkey); reapply
         fi; pause;;
      4) wizard_transport; if sub_on; then reapply; else save_conf; show_info; fi; pause;;
      5) wizard_bandwidth; save_conf; reapply; pause;;
      6) wizard_cover; reapply; pause;;
      7) wizard_hop; reapply; pause;;
      8) if wizard_sub; then reapply; fi; pause;;
      0|"") return 0;;
    esac
  done
}

cmd_service() { # start|stop|restart|status
  installed || die "还没有安装" "not installed yet"
  use_systemd || die "干跑模式没有服务" "no service in dry-run mode"
  case "$1" in
    start|stop|restart) systemctl "$1" snowlink && info "已执行 $1" "$1 done";;
    status)
      systemctl --no-pager -n 0 status snowlink || true
      say "" ""
      say "监听端口：" "Listening:"
      for p in $PORTS; do printf '  TCP %s: %s\n' "$p" "$(port_in_use tcp "$p" && echo OK || echo '-')"; done
      printf '  UDP %s: %s\n' "${UDP_PORT:-${PORTS%% *}}" "$(port_in_use udp "${UDP_PORT:-${PORTS%% *}}" && echo OK || echo '-')"
      if sub_on; then printf '  %s TCP %s: %s\n' "$(L '订阅' 'sub')" "$SUB_PORT" "$(port_in_use tcp "$SUB_PORT" && echo OK || echo '-')"; fi
      printf '  %s: %s\n' "$(L '证书' 'cert')" "$(cert_summary)";;
  esac
}
cmd_logs() {
  use_systemd || die "干跑模式没有日志" "no logs in dry-run mode"
  if interactive && confirm "实时跟踪日志（Ctrl-C 退出）？" "Follow the log live (Ctrl-C to quit)?" n; then journalctl -u snowlink -f
  else journalctl -u snowlink -n 100 --no-pager; fi
}

cmd_uninstall() {
  preflight
  installed || [ -f "$BIN" ] || [ -f "$UNIT" ] || [ -d "$ETC" ] || die "没有发现安装" "no installation found"
  [ "$ASSUME_YES" = 1 ] || confirm "卸载 snowlink 服务端？不会动本机上的其他服务。" "Uninstall the snowlink server? Other services on this host are left alone." n || return 0
  local purge=0
  if [ -n "$PURGE" ]; then purge=$PURGE
  elif confirm "同时删除配置、密钥、证书（/etc/snowlink、/var/lib/snowlink）？不可恢复" "Also delete config, keys and certificates (/etc/snowlink, /var/lib/snowlink)? Not recoverable" n; then purge=1; fi
  if use_systemd; then
    systemctl disable --now snowlink >/dev/null 2>&1 || true
    systemctl disable --now snowlink-cover >/dev/null 2>&1 || true
  fi
  rm -f "$UNIT" "$COVER_UNIT" "$SYSCTL_F" "$BIN" "$BIN.prev" "$CTL"
  rm -rf "$COVER_DIR"; rmdir "$(dirname "$COVER_DIR")" 2>/dev/null || true
  use_systemd && { systemctl daemon-reload; systemctl reset-failed >/dev/null 2>&1 || true; }
  if [ "$purge" = 1 ]; then rm -rf "$ETC" "$ETC.rollback" "$STATE" /var/lib/private/snowlink 2>/dev/null || true
  else say "配置与证书保留在 $ETC 和 $STATE（重装后可继续使用）" "config and certificates kept in $ETC and $STATE (reinstalling picks them up)"; fi
  [ -z "$DEST" ] && [ -f /swapfile-snowlink ] && say "swap 文件 /swapfile-snowlink 没有删除（如不需要请自行 swapoff 后删除）" "the swap file /swapfile-snowlink was not removed (swapoff and delete it if unwanted)"
  info "已卸载" "uninstalled"
}

# ------------------------------- 菜单 / menu -------------------------------
menu_service() {
  local c
  while :; do
    say "" ""
    say "---- 服务管理 ----" "---- Service ----"
    say "  1) 启动  2) 停止  3) 重启  4) 状态  5) 日志  0) 返回" "  1) start  2) stop  3) restart  4) status  5) logs  0) back"
    ask c "请选择" "Choose" 0 valid_num
    case "$c" in
      1) cmd_service start;; 2) cmd_service stop;; 3) cmd_service restart;;
      4) cmd_service status;; 5) cmd_logs;; 0|"") return 0;;
    esac
    pause
  done
}
main_menu() {
  local c st
  while :; do
    if installed; then st=$(L "已安装" "installed"); use_systemd && { systemctl is-active --quiet snowlink && st="$st, $(L 运行中 running)" || st="$st, $(L 未运行 stopped)"; }
    else st=$(L "未安装" "not installed"); fi
    say "" ""
    printf '%s%s%s  (%s)\n' "$C_B" "snowlink 服务端 / server  v$SCRIPT_VERSION" "$C_0" "$st"
    say "  1) 一键推荐安装" "  1) One-click recommended install"
    say "  2) 安装 / 更新（自定义）" "  2) Install / update (custom)"
    say "  3) 配置 SSL 证书" "  3) Configure SSL certificate"
    say "  4) 修改端口 / 域名 / 密码 / UDP 与带宽" "  4) Change port / domain / password / UDP & bandwidth"
    say "  5) 查看节点信息、分享链接与订阅链接" "  5) Show node info, share link and subscription URL"
    say "  6) 服务管理（启动/停止/重启/状态/日志）" "  6) Service (start/stop/restart/status/logs)"
    say "  7) 卸载" "  7) Uninstall"
    say "  l) English / 中文    0) 退出 / exit" "  l) English / 中文    0) exit"
    ask c "请选择" "Choose" "" ""
    case "$c" in
      1) wizard_install 0; pause;;
      2) if installed; then cmd_update; else wizard_install 1; fi; pause;;
      3) cmd_ssl; pause;;
      4) cmd_config;;
      5) show_info; pause;;
      6) menu_service;;
      7) cmd_uninstall; pause;;
      l|L) if [ "$LANG_UI" = en ]; then LANG_UI=zh; else LANG_UI=en; fi;;
      0|q|Q) exit 0;;
      "") ;;
      *) warn "无效选择" "invalid choice";;
    esac
  done
}

# ------------------------------- 命令行 / CLI ------------------------------
usage() {
  cat <<EOF
snowlink-install $SCRIPT_VERSION  —  snowlink 服务端安装脚本 / server installer

用法 / Usage:  bash install.sh [命令/command] [选项/options]

命令 / Commands (省略则打开菜单 / none = open the menu):
  recommended|auto   一键推荐安装 / one-click recommended install
  install            自定义安装 / custom install
  update             更新二进制（保留配置）/ update the binary, keep the config
  ssl                配置证书 / configure the certificate
  config             修改配置（菜单）/ change settings (menu)
  info               显示节点信息、链接与订阅地址 / show node info, the link and the subscription URL
  start|stop|restart|status|logs
  uninstall          卸载 / uninstall   (--purge 同时删除配置与证书 / also delete config and certificates)

选项 / Options (也可用 --opt=value):
  -y, --yes, --non-interactive   不提问，按选项/默认值执行 / never ask, use options/defaults
  --lang zh|en                   界面语言 / UI language (default zh)
  --host ADDR                    链接里的服务器地址 / server address in the link
  --ports "443 8443 2053"        端口（第一个同时 TCP+UDP）/ ports (first = TCP+UDP)
  --udp-port N                   UDP 端口 / UDP port
  --domain D[,D2]                自动证书的域名 / domain(s) for the automatic certificate
  --email ADDR  --ca letsencrypt,zerossl  --staging
  --challenge auto|http|tls-alpn|dns
  --cf-token-file FILE           Cloudflare 令牌文件 / token file (or env CF_API_TOKEN; never printed)
  --acme-http-port N  --acme-alpn-port N   80/443 被转发到其他端口时 / when 80/443 are forwarded elsewhere
  --cert FILE --key FILE         使用已有证书 / use existing certificate files
  --self-signed NAME             自签名证书 / self-signed certificate
  --cover site|upstream|none  --cover-upstream HOST:PORT
  --transport tcp|udp|auto       传输模式：自动 / TCP 单模式 / UDP 单模式 / transport: auto, TCP only, UDP only
  --udpmode auto|off|force       同上，链接里的原始字段 / same, raw link field
  --up MBPS  --down MBPS  --cc stable|aggressive  --split  --max-udp MBPS
  --sub-port N|off               订阅链接端口（HTTPS，默认 2096 或随机；off 关闭）/ subscription URL port (HTTPS; default 2096 or random; off = disabled)
  --sub-name NAME                订阅里的节点名称 / node name in the subscription
  --udp-hop A-B                  UDP 端口跳跃范围，如 20000-20100（需要 iptables；要在防火墙放行该 UDP 范围；"" 关闭）/ UDP port hopping range (needs iptables; open the UDP range in your firewall)
  --binary FILE  --sha256 HEX    使用本地二进制 / 指定期望的哈希 / local binary / expected hash
  --base-url URL  --version V    下载位置与版本 / download location and version
  --swap | --no-swap             1 GB 机器上创建/不创建 swap / create or skip swap on 1 GB hosts
  --initcwnd                     默认路由初始窗口设为 20（重启失效）/ initcwnd 20 on the default route (not persistent)
  --dest DIR                     干跑：所有文件写到 DIR 下，不碰 systemd/sysctl / dry run: write under DIR only

兼容旧脚本的环境变量 / legacy env vars: CERT KEY NAME ACME_DOMAIN ACME_EMAIL ACME_CA ACME_STAGING CF_API_TOKEN COVER PORTS UDP_PORT INITCWND
EOF
}

legacy_env() {
  [ -z "$ENV_PORTS" ] || PORTS=$(norm_list "$ENV_PORTS")
  [ -z "$ENV_UDP_PORT" ] || UDP_PORT=$ENV_UDP_PORT
  [ -z "$ENV_ACME_EMAIL" ] || ACME_EMAIL=$ENV_ACME_EMAIL
  [ "$ENV_ACME_STAGING" != 1 ] || ACME_STAGING=1
  [ -z "$ENV_ACME_CA" ] || ACME_CAS=$ENV_ACME_CA
  [ -z "$ENV_ACME_DOMAIN" ] || { ACME_DOMAINS=$(norm_list "$ENV_ACME_DOMAIN"); TLS_MODE=acme; TLS_TOUCHED=1; }
  [ -z "$ENV_CERT" ] || [ -z "$ENV_KEY" ] || { IN_CERT=$ENV_CERT; IN_KEY=$ENV_KEY; TLS_MODE=manual; TLS_TOUCHED=1; }
  [ -z "$ENV_NAME" ] || [ -n "$TLS_MODE" ] || { SELF_NAME=$ENV_NAME; TLS_MODE=selfsigned; TLS_TOUCHED=1; }
  [ -z "$ENV_COVER" ] || { COVER_UPSTREAM=$ENV_COVER; COVER_MODE=upstream; }
  [ "$ENV_INITCWND" != 1 ] || INITCWND_REQ=1
  [ -z "$CF_TOKEN_IN" ] || ACME_CHALLENGE=dns
}

parse_args() {
  local a v
  while [ $# -gt 0 ]; do
    a=$1
    case "$a" in --*=*) v=${a#*=}; a=${a%%=*}; shift; set -- "$a" "$v" "$@";; esac
    case "$1" in
      menu|recommended|auto|install|update|ssl|config|info|link|start|stop|restart|status|logs|uninstall) CMD=$1;;
      -h|--help|help) usage; exit 0;;
      -y|--yes|--non-interactive) ASSUME_YES=1;;
      --lang) LANG_UI=${2:?}; shift;;
      --host) HOST=${2:?}; shift;;
      --ports) PORTS=$(norm_list "${2:?}"); shift;;
      --udp-port) UDP_PORT=${2:?}; shift;;
      --domain) ACME_DOMAINS=$(norm_list "${2:?}"); TLS_MODE=acme; TLS_TOUCHED=1; shift;;
      --email) ACME_EMAIL=${2:?}; shift;;
      --ca) ACME_CAS=${2:?}; shift;;
      --staging) ACME_STAGING=1;;
      --challenge) ACME_CHALLENGE=${2:?}; shift;;
      --cf-token-file) CF_TOKEN_FILE_IN=${2:?}; ACME_CHALLENGE=dns; shift;;
      --acme-http-port) ACME_HTTP_PORT=${2:?}; shift;;
      --acme-alpn-port) ACME_ALPN_PORT=${2:?}; shift;;
      --cert) IN_CERT=${2:?}; TLS_MODE=manual; TLS_TOUCHED=1; shift;;
      --key) IN_KEY=${2:?}; shift;;
      --self-signed) SELF_NAME=${2:?}; TLS_MODE=selfsigned; TLS_TOUCHED=1; shift;;
      --cover) COVER_MODE=${2:?}; shift;;
      --cover-upstream) COVER_UPSTREAM=${2:?}; COVER_MODE=upstream; shift;;
      --udpmode) UDPMODE=${2:?}; shift;;
      --transport) case "${2:?}" in tcp|off) UDPMODE=off;; udp|force) UDPMODE=force;; auto|multi) UDPMODE=auto;; *) err "--transport 只能是 tcp / udp / auto" "--transport must be tcp, udp or auto"; exit 2;; esac; shift;;
      --up) UP=${2:?}; shift;;
      --down) DOWN=${2:?}; shift;;
      --cc) CC=${2:?}; shift;;
      --split) SPLIT=1;;
      --max-udp) MAX_UDP=${2:?}; shift;;
      --udp-hop) HOP_PORTS=${2:?}; shift;;
      --sub-port) SUB_PORT=${2:?}; shift;;
      --sub-name) SUB_NAME=${2?}; shift;;
      --binary) LOCAL_BIN=${2:?}; shift;;
      --sha256) EXPECT_SHA=${2:?}; shift;;
      --base-url) SNOWLINK_BASE_URL=${2:?}; shift;;
      --version) SNOWLINK_VERSION=${2:?}; shift;;
      --swap) WANT_SWAP=1;;
      --no-swap) WANT_SWAP=0;;
      --initcwnd) INITCWND_REQ=1;;
      --purge) PURGE=1;;
      --dest) DEST=${2:?}; shift;;
      --no-systemd) NO_SYSTEMD=1;;
      *) err "未知参数：$1（--help 查看用法）" "unknown argument: $1 (see --help)"; exit 2;;
    esac
    shift
  done
}
validate_inputs() {
  local bad=0
  [ "$LANG_UI" = zh ] || [ "$LANG_UI" = en ] || LANG_UI=zh
  [ -z "$PORTS" ] || valid_ports "$PORTS" || { err "--ports 不合法" "invalid --ports"; bad=1; }
  [ -z "$UDP_PORT" ] || valid_port "$UDP_PORT" || { err "--udp-port 不合法" "invalid --udp-port"; bad=1; }
  [ -z "$HOST" ] || valid_host "$HOST" || { err "--host 不合法" "invalid --host"; bad=1; }
  [ -z "$ACME_DOMAINS" ] || valid_domains "$ACME_DOMAINS" || { err "域名不合法" "invalid domain"; bad=1; }
  valid_email "$ACME_EMAIL" || { err "邮箱不合法" "invalid email"; bad=1; }
  valid_ca "$ACME_CAS" || { err "--ca 不合法（letsencrypt、zerossl 或 https 目录地址）" "invalid --ca (letsencrypt, zerossl or an https directory URL)"; bad=1; }
  case "$ACME_CHALLENGE" in auto|http|tls-alpn|dns) ;; *) err "--challenge 不合法" "invalid --challenge"; bad=1;; esac
  [ -z "$ACME_HTTP_PORT" ] || valid_port "$ACME_HTTP_PORT" || { err "--acme-http-port 不合法" "invalid --acme-http-port"; bad=1; }
  [ -z "$ACME_ALPN_PORT" ] || valid_port "$ACME_ALPN_PORT" || { err "--acme-alpn-port 不合法" "invalid --acme-alpn-port"; bad=1; }
  valid_udpmode "$UDPMODE" || { err "--udpmode 不合法" "invalid --udpmode"; bad=1; }
  case "$CC" in stable|aggressive) ;; *) err "--cc 不合法" "invalid --cc"; bad=1;; esac
  if ! { valid_num "$UP" && valid_num "$DOWN" && valid_num "$MAX_UDP"; }; then err "带宽必须是整数 Mbps" "bandwidth must be an integer in Mbps"; bad=1; fi
  valid_hop "$HOP_PORTS" || { err "--udp-hop 要写成 20000-20100" "--udp-hop must look like 20000-20100"; bad=1; }
  case "$COVER_MODE" in ""|site|upstream|none) ;; *) err "--cover 不合法" "invalid --cover"; bad=1;; esac
  [ -z "$COVER_UPSTREAM" ] || valid_upstream "$COVER_UPSTREAM" || { err "--cover-upstream 不合法" "invalid --cover-upstream"; bad=1; }
  [ -z "$IN_CERT" ] || [ -n "$IN_KEY" ] || { err "--cert 需要 --key" "--cert needs --key"; bad=1; }
  [ -z "$SELF_NAME" ] || valid_host "$SELF_NAME" || { err "--self-signed 需要域名或 IP" "--self-signed needs a domain or an IP"; bad=1; }
  [ $bad = 0 ] || exit 2
}

main() {
  # 先看 --dest / --no-systemd / --lang，因为它们决定去哪里读已有设置 / peek at these first: they decide where saved settings live
  local i args=("$@")
  for ((i=0; i<${#args[@]}; i++)); do
    case "${args[$i]}" in
      --dest) DEST=${args[$((i+1))]:-};; --dest=*) DEST=${args[$i]#*=};;
      --no-systemd) NO_SYSTEMD=1;;
      --lang) LANG_UI=${args[$((i+1))]:-zh};; --lang=*) LANG_UI=${args[$i]#*=};;
    esac
  done
  DEST=${DEST%/}
  set_paths
  load_conf
  [ -z "${SNOWLINK_LANG:-}" ] || LANG_UI=$SNOWLINK_LANG
  legacy_env            # 环境变量盖过已保存的设置，命令行再盖过环境变量 / env beats saved settings, flags beat env
  parse_args "$@"
  set_paths
  validate_inputs
  init_input
  [ -n "$CMD" ] || { if interactive; then CMD=menu; else err "没有终端可交互；请给出命令，例如：recommended -y --domain example.com（--help）" "no terminal to interact with; give a command, e.g.: recommended -y --domain example.com (--help)"; exit 2; fi; }
  case "$CMD" in
    menu) preflight; main_menu;;
    recommended|auto) wizard_install 0;;
    install) if installed && [ "$ASSUME_YES" = 1 ] && [ -z "$TLS_MODE$PORTS" ]; then cmd_update; else wizard_install 1; fi;;
    update) cmd_update;;
    ssl) cmd_ssl;;
    config) cmd_config;;
    info|link) preflight; show_info;;
    start|stop|restart|status) cmd_service "$CMD";;
    logs) cmd_logs;;
    uninstall) cmd_uninstall;;
  esac
}
main "$@"
