#!/bin/sh
# A/B against upstream AnyTLS (anytls-go reference server/client) on the same
# simulated link, both driven through their SOCKS5 front with identical
# workloads. Needs env-up.sh running and anytls-server/anytls-client in $BIN.
# CPU: servers cpu0 (GOMAXPROCS=1), proxy clients cpu1, driver/netsim/targets cpu2,3.
BIN="${BIN:-/tmp/snowbin}"; WORK="${WORK:-/tmp/bench}"
OUT="${OUT:-$WORK/ab.jsonl}"; : > "$OUT"
T=10.77.1.1:9000
CONDS="${CONDS:-B0| R1|dir=both&rate=300&buf=5000000 L3|dir=both&loss=0.01}"
WORKS="${WORKS:-down,multi,loadlat,page,start}"
SNOW_ARGS="${SNOW_ARGS:--udpmode off}"
pkill -x anytls-server 2>/dev/null; pkill -x anytls-client 2>/dev/null; pkill -x snowlink-socks 2>/dev/null; sleep 0.3
ip netns exec srv env GOMAXPROCS=1 setsid nohup taskset -c 0 "$BIN/anytls-server" -l 10.77.0.2:9443 -p benchpw > "$WORK/anytls-server.log" 2>&1 &
set_net() { curl -s "127.0.0.1:7070/reset" >/dev/null; [ -n "$1" ] && curl -s "127.0.0.1:7070/set?$1" >/dev/null; }
start_client() { # name
  pkill -x anytls-client 2>/dev/null; pkill -x snowlink-socks 2>/dev/null; sleep 0.3
  if [ "$1" = anytls ]; then
    ip netns exec cli setsid nohup taskset -c 1 "$BIN/anytls-client" -l 127.0.0.1:1080 -s 10.77.0.2:9443 -p benchpw > "$WORK/anytls-client.log" 2>&1 &
  else
    ip netns exec cli setsid nohup taskset -c 1 "$BIN/snowlink-socks" -listen 127.0.0.1:1080 -uri "$(cat "$WORK/uri.txt")" $SNOW_ARGS > "$WORK/snowlink-socks.log" 2>&1 &
  fi
  sleep 1
}
for cond in $CONDS; do
  name="${cond%%|*}"; set_net "${cond#*|}"
  for rep in ${REPS:-1}; do
    for p in ${PROXIES:-anytls snowlink}; do
      for w in $(echo "$WORKS" | tr , ' '); do
        start_client "$p"   # fresh proxy client per workload: no state carried over
        ip netns exec cli taskset -c 2,3 timeout 150 "$BIN/snowlink-bench" socks -s 127.0.0.1:1080 -t $T -w "$w" -label "$p" -idle 30s -dur 12s \
          | sed "s/^{/{\"cond\":\"$name\",/" >> "$OUT"
      done
    done
  done
done
set_net ""
pkill -x anytls-client 2>/dev/null; pkill -x snowlink-socks 2>/dev/null; pkill -x anytls-server 2>/dev/null
echo done >> "$OUT"
