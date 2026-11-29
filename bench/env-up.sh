#!/bin/sh
# Bring up the whole 133 ms test bench. Needs root. BIN=/tmp/snowbin WORK=/tmp/bench
# CPU pinning: server -> cpu0 (GOMAXPROCS=1), client -> cpu1, netsim+targets -> cpu2,3.
set -eu
BIN="${BIN:-/tmp/snowbin}"; WORK="${WORK:-/tmp/bench}"
HERE="$(cd "$(dirname "$0")" && pwd)"
for n in netsim snowlink-server snowlink-bench; do # (the built-in 404 site answers unauthenticated clients)
  pkill -x "$n" 2>/dev/null || true; done
sleep 0.3
mkdir -p "$WORK"
"$HERE/netns-up.sh"
setsid nohup taskset -c 2,3 "$BIN/netsim" -delay "${DELAY:-66.5ms}" > "$WORK/netsim.log" 2>&1 &
if [ ! -f "$WORK/server.json" ]; then
  KEY="$("$BIN/snowlink-server" genkey)"
  "$BIN/snowlink-server" selfsign -name bench.test -dir "$WORK" >/dev/null
  cat > "$WORK/server.json" <<JSON
{"listen_tcp": ["10.77.0.2:443", "10.77.0.2:8443"], "listen_udp": ["10.77.0.2:8443"],
 "users": [{"name": "bench", "key": "$KEY"}],
 "tls": {"cert": "$WORK/cert.pem", "key": "$WORK/key.pem"},
 "outbound": {"allow_private": true}, "log_level": "warn"}
JSON
fi
ip netns exec srv setsid nohup taskset -c 2,3 "$BIN/snowlink-bench" source -l 10.77.1.1:9000 > "$WORK/source.log" 2>&1 &
ip netns exec srv env GOMAXPROCS=1 setsid nohup taskset -c 0 "$BIN/snowlink-server" run -c "$WORK/server.json" > "$WORK/server.log" 2>&1 &
sleep 1
"$BIN/snowlink-server" uri -c "$WORK/server.json" -host 10.77.0.2 > "$WORK/uri.txt"
echo "bench up: $(cat "$WORK/uri.txt" | sed 's#//[^@]*@#//<key>@#')"
