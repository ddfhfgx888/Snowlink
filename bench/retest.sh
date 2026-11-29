#!/bin/sh
# Second round: start-up, latency under load and hedging, with the new mechanisms on and off.
BIN="${BIN:-/tmp/snowbin}"; WORK="${WORK:-/tmp/bench}"
OUT="${OUT:-$WORK/results2.jsonl}"; : > "$OUT"
URI="$(cat "$WORK/uri.txt")"; T=10.77.1.1:9000
C="ip netns exec cli taskset -c 1 $BIN/snowlink-bench"
set_net() { curl -s "127.0.0.1:7070/reset" >/dev/null; [ -n "$1" ] && curl -s "127.0.0.1:7070/set?$1" >/dev/null; }
tag() { sed "s/^{/{\"cond\":\"$1\",\"variant\":\"$2\",/" >> "$OUT"; }
set_net ""
for i in 1 2 3; do
  timeout 120 $C client -uri "$URI" -t $T -w start -idle 30s | tag B0 warmup_on
  timeout 120 $C client -uri "$URI" -t $T -w start -idle 30s -nowarm | tag B0 warmup_off
done
timeout 120 $C client -uri "$URI" -t $T -w loadlat_pool | tag B0 pool_default
timeout 120 $C client -uri "$URI" -t $T -w loadlat | tag B0 one_conn
timeout 120 $C client -uri "$URI" -t $T -w page | tag B0 default
timeout 120 $C client -uri "$URI" -t $T -w page -nowarm -nohedge | tag B0 nowarm_nohedge
set_net "dir=both&rate=300&buf=5000000"
timeout 120 $C client -uri "$URI" -t $T -w loadlat_pool | tag R1 pool_default
for l in "L3|0.01" "L4|0.02"; do
  set_net "dir=both&loss=${l#*|}"
  timeout 120 $C client -uri "$URI" -t $T -w page | tag "${l%%|*}" hedge_on
  timeout 120 $C client -uri "$URI" -t $T -w page -nohedge | tag "${l%%|*}" hedge_off
  timeout 120 $C client -uri "$URI" -t $T -w loadlat_pool | tag "${l%%|*}" pool_default
done
set_net ""
echo done >> "$OUT"
