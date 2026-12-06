#!/bin/sh
# snowlink server installer (Debian/Ubuntu/any systemd Linux).
#   sudo ./install.sh [path-to-snowlink-server-binary]
# Env: CERT=/path/fullchain.pem KEY=/path/privkey.pem   your domain's certificate (recommended)
#      NAME=example.com     without CERT/KEY: name for a self-signed certificate (clients pin it)
#      ACME_DOMAIN=example.com[,www.example.com]  free certificate issued and renewed automatically
#        ACME_EMAIL=me@example.com  ACME_CA=letsencrypt,zerossl  ACME_STAGING=1 (test CA)
#        CF_API_TOKEN=...  use the Cloudflare DNS challenge (no inbound port 80/443 needed);
#                          stored in /etc/snowlink/cf_api_token (0600), never in server.json
#      COVER=127.0.0.1:8080 optional plain-HTTP site shown to visitors without the key
#      PORTS="443 8443"  UDP_PORT=<first of PORTS>  INITCWND=1
set -eu
BIN="${1:-./snowlink-server}"
[ "$(id -u)" = 0 ] || { echo "run as root"; exit 1; }
[ -f "$BIN" ] || { echo "binary $BIN not found (build: GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' ./cmd/snowlink-server)"; exit 1; }
HERE="$(cd "$(dirname "$0")" && pwd)"
install -m 0755 "$BIN" /usr/local/bin/snowlink-server
install -d -m 0755 /etc/snowlink
if [ ! -f /etc/snowlink/server.json ]; then
  COVER="${COVER:-}"
  PORTS="${PORTS:-443 8443}"
  UDP_PORT="${UDP_PORT:-${PORTS%% *}}"   # same number as the first TCP port: one node, both carriers
  USER_KEY="$(/usr/local/bin/snowlink-server genkey)"
  # first port: TCP and UDP on the same number (one node, both carriers);
  # other ports: TCP only; a different UDP_PORT is added as UDP only
  FIRST="${PORTS%% *}"; LT=""; LU=""
  for p in $PORTS; do [ "$p" = "$FIRST" ] || LT="$LT\"0.0.0.0:$p\", \"[::]:$p\", "; done
  LT="${LT%, }"
  [ "$UDP_PORT" = "$FIRST" ] || LU="\"0.0.0.0:$UDP_PORT\", \"[::]:$UDP_PORT\""
  TLSJ='{"cert": "cert.pem", "key": "key.pem"}'
  if [ -n "${ACME_DOMAIN:-}" ]; then
    DOMS="$(printf '%s' "$ACME_DOMAIN" | sed 's/[ ]*,[ ]*/", "/g')"
    CAS="$(printf '%s' "${ACME_CA:-letsencrypt,zerossl}" | sed 's/[ ]*,[ ]*/", "/g')"
    EXTRA=""
    [ -n "${ACME_EMAIL:-}" ] && EXTRA="$EXTRA, \"email\": \"$ACME_EMAIL\""
    [ "${ACME_STAGING:-0}" = 1 ] && EXTRA="$EXTRA, \"staging\": true"
    [ -n "${CF_API_TOKEN:-}" ] && EXTRA="$EXTRA, \"dns\": {\"provider\": \"cloudflare\", \"api_token_file\": \"cf_api_token\"}"
    TLSJ="{\"acme\": {\"domains\": [\"$DOMS\"], \"ca\": [\"$CAS\"]$EXTRA}}"
  fi
  cat > /etc/snowlink/server.json <<JSON
{
  "listen": ["0.0.0.0:$FIRST", "[::]:$FIRST"],
  "listen_tcp": [$LT],
  "listen_udp": [$LU],
  "users": [{"name": "me", "key": "$USER_KEY"}],
  "tls": $TLSJ,
  "cover": {"upstream": "$COVER"},
  "dns": {"servers": ["1.1.1.1:53", "8.8.8.8:53"]},
  "log_level": "warn"
}
JSON
  chmod 0600 /etc/snowlink/server.json
  echo "wrote /etc/snowlink/server.json (key generated, keep it private)"
fi
# certificate: copied next to the config; after a renewal run this script again
# (or copy the new files and `systemctl restart snowlink`)
if [ -n "${CF_API_TOKEN:-}" ]; then
  umask 077; printf '%s\n' "$CF_API_TOKEN" > /etc/snowlink/cf_api_token; umask 022
  chmod 0600 /etc/snowlink/cf_api_token
fi
if [ -n "${ACME_DOMAIN:-}" ] || grep -q '"acme"' /etc/snowlink/server.json; then
  : # ACME: certificates live in /var/lib/snowlink/acme (StateDirectory)
elif [ -n "${CERT:-}" ] && [ -n "${KEY:-}" ]; then
  install -m 0644 "$CERT" /etc/snowlink/cert.pem
  install -m 0600 "$KEY" /etc/snowlink/key.pem
elif [ ! -f /etc/snowlink/cert.pem ]; then
  [ -n "${NAME:-}" ] || { echo "set CERT and KEY (your domain's certificate), or NAME for a self-signed one"; exit 1; }
  /usr/local/bin/snowlink-server selfsign -name "$NAME" -dir /etc/snowlink
fi
install -m 0644 "$HERE/99-snowlink.conf" /etc/sysctl.d/99-snowlink.conf
sysctl --system >/dev/null || true
if [ "${INITCWND:-0}" = 1 ]; then
  # spec §7.2: initial window 20 on the default route (not persistent across reboots)
  R="$(ip route show default | head -n1)"
  [ -n "$R" ] && ip route change $R initcwnd 20 initrwnd 20 || true
fi
install -m 0644 "$HERE/snowlink.service" /etc/systemd/system/snowlink.service
# credentials systemd must load: only the files that exist (a missing one stops the unit)
for f in cert.pem key.pem cf_api_token; do
  [ -f "/etc/snowlink/$f" ] || sed -i "/^LoadCredential=$f:/d" /etc/systemd/system/snowlink.service
done
systemctl daemon-reload
systemctl enable --now snowlink
systemctl --no-pager status snowlink | head -n 5
echo "share URI (replace with your public address):"
/usr/local/bin/snowlink-server uri -c /etc/snowlink/server.json -host YOUR.SERVER.IP
