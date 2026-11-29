#!/bin/sh
# Third round: retest.sh again (after up-front windows / keepalive changes) plus
# throughput and server CPU regression checks. Output: $WORK/results3.jsonl
BIN="${BIN:-/tmp/snowbin}"; WORK="${WORK:-/tmp/bench}"
HERE="$(cd "$(dirname "$0")" && pwd)"
OUT="${OUT:-$WORK/results3.jsonl}"; export OUT
"$HERE/retest.sh"
URI="$(cat "$WORK/uri.txt")"; T=10.77.1.1:9000
C="ip netns exec cli taskset -c 1 $BIN/snowlink-bench"
SP="$(pgrep -x snowlink-server)"
set_net() { curl -s "127.0.0.1:7070/reset" >/dev/null; [ -n "$1" ] && curl -s "127.0.0.1:7070/set?$1" >/dev/null; }
tag() { sed "s/^{/{\"cond\":\"$1\",\"variant\":\"$2\",/" >> "$OUT"; }
cpu() { awk '{print $14+$15}' /proc/$SP/stat; }
run_down() {
  c0=$(cpu); s=$(date +%s.%N)
  timeout 90 $C client -uri "$URI" -t $T -w down -dur 12s $3 | tag "$1" "$2"
  c1=$(cpu); e=$(date +%s.%N)
  echo "{\"cond\":\"$1\",\"variant\":\"$2\",\"test\":\"server_cpu\",\"cpu_s\":$(echo "($c1-$c0)/100" | bc -l | cut -c1-6),\"wall_s\":$(echo "$e-$s" | bc | cut -c1-6),\"rss_kb\":$(grep VmRSS /proc/$SP/status | awk '{print $2}')}" >> "$OUT"
}
for cond in "B0|" "L3|dir=both&loss=0.01" "R1|dir=both&rate=300&buf=5000000"; do
  name="${cond%%|*}"; set_net "${cond#*|}"
  run_down "$name" tcp "-udpmode off"
  run_down "$name" udp_force "-udpmode force"
done
# Hysteria 2 rule: a configured bandwidth selects Brutal
for cond in "B0|" "L3|dir=both&loss=0.01" "L4|dir=both&loss=0.02"; do
  name="${cond%%|*}"; set_net "${cond#*|}"
  run_down "$name" udp_brutal_300 "-udpmode force -down 300"
done
set_net "dir=both&loss=0.02"; run_down L4 udp_force "-udpmode force"; run_down L4 tcp "-udpmode off"
set_net ""
timeout 120 $C client -uri "$URI" -t $T -w multi -dur 12s | tag B0 tcp
for i in 1 2 3; do timeout 60 $C raw -t $T -n 2M | tag B0 raw_bbr_2MB_cold; done
echo done3 >> "$OUT"
