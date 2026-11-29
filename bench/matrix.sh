#!/bin/sh
# Runs the reduced §11.4 matrix against the bench from env-up.sh. Output: $WORK/results.jsonl
BIN="${BIN:-/tmp/snowbin}"; WORK="${WORK:-/tmp/bench}"
OUT="$WORK/results.jsonl"; : > "$OUT"
URI="$(cat "$WORK/uri.txt")"; T=10.77.1.1:9000
C="ip netns exec cli taskset -c 1 $BIN/snowlink-bench"
SP="$(pgrep -f 'snowlink-server run')"
set_net() { curl -s "127.0.0.1:7070/reset" >/dev/null; [ -n "$1" ] && curl -s "127.0.0.1:7070/set?$1" >/dev/null; }
tag() { sed "s/^{/{\"cond\":\"$1\",\"variant\":\"$2\",/" >> "$OUT"; }
cpu() { awk '{print $14+$15}' /proc/$SP/stat; }
run_down() { # cond variant extra-args
  c0=$(cpu); s=$(date +%s.%N)
  timeout 90 $C client -uri "$URI" -t $T -w down -dur 12s $3 | tag "$1" "$2"
  c1=$(cpu); e=$(date +%s.%N)
  echo "{\"cond\":\"$1\",\"variant\":\"$2\",\"test\":\"server_cpu\",\"cpu_s\":$(echo "($c1-$c0)/100" | bc -l | cut -c1-6),\"wall_s\":$(echo "$e-$s" | bc | cut -c1-6),\"rss_kb\":$(grep VmRSS /proc/$SP/status | awk '{print $2}')}" >> "$OUT"
}
raw() { timeout 90 $C raw -t $T -n "$2" | tag "$1" "raw_$3"; }

for cond in "B0|" "L1|dir=both&loss=0.001" "L3|dir=both&loss=0.01" "L4|dir=both&loss=0.02" \
            "G1|dir=both&ge_p_gb=0.0025&ge_p_bg=0.25&ge_loss_bad=1" \
            "R1|dir=both&rate=300&buf=5000000" "R2|dir=both&rate=300&buf=1250000"; do
  name="${cond%%|*}"; q="${cond#*|}"
  echo "== $name"; set_net "$q"
  size=300M; case "$name" in L3|L4|G1) size=60M;; esac
  ip netns exec srv sysctl -qw net.ipv4.tcp_congestion_control=bbr;   raw "$name" $size bbr
  ip netns exec srv sysctl -qw net.ipv4.tcp_congestion_control=cubic; raw "$name" $size cubic
  ip netns exec srv sysctl -qw net.ipv4.tcp_congestion_control=bbr
  run_down "$name" tcp "-udpmode off"
  run_down "$name" udp_force "-udpmode force"
done

echo "== B0 extras"; set_net ""
timeout 120 $C client -uri "$URI" -t $T -w multi -dur 12s | tag B0 tcp
timeout 120 $C client -uri "$URI" -t $T -w loadlat | tag B0 tcp
timeout 120 $C client -uri "$URI" -t $T -w page | tag B0 tcp
timeout 120 $C client -uri "$URI" -t $T -w start -idle 30s | tag B0 tcp
timeout 120 $C client -uri "$URI" -t $T -w start -idle 30s -udpmode force | tag B0 udp_force
timeout 60 $C raw -t $T -n 2M | tag B0 raw_bbr_2MB_cold
echo "== R1 loadlat"; set_net "dir=both&rate=300&buf=5000000"
timeout 120 $C client -uri "$URI" -t $T -w loadlat | tag R1 tcp
echo "== L4 aggressive"; set_net "dir=both&loss=0.02"
run_down L4 udp_brutal_300 "-udpmode force -cc aggressive -up 20 -down 300"
echo "== P2 UDP policed 10 Mbit/s"; set_net "dir=both&police=10&police_udp=1"
BENCH_LOG=1 timeout 120 $C client -uri "$URI" -t $T -w down -dur 20s -udpmode auto 2> "$WORK/p2_auto.log" | tag P2 udp_auto
BENCH_LOG=1 timeout 120 $C client -uri "$URI" -t $T -w down -dur 30s -udpmode force -cc aggressive -up 20 -down 300 2> "$WORK/p2_brutal.log" | tag P2 udp_force_brutal
set_net ""
echo done >> "$OUT"
