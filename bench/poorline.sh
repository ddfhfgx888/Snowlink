#!/bin/sh
# Poor-line matrix (simulated with tools/netsim): TCP carrier vs QUIC+BBR vs QUIC+Brutal.
# Usage: bench/env-up.sh; OUT=... VARIANTS="tcp bbr brutal" PROFILES="A B" bench/poorline.sh
BIN="${BIN:-/tmp/snowbin}"; WORK="${WORK:-/tmp/bench}"
OUT="${OUT:-$WORK/poorline.jsonl}"
URI="${URI:-$(cat "$WORK/uri.txt")}"; T=10.77.1.1:9000
DUR="${DUR:-15s}"; REP="${REP:-1}"
C="ip netns exec cli taskset -c 1 $BIN/snowlink-bench"
VARIANTS="${VARIANTS:-tcp bbr brutal}"
PROFILES="${PROFILES:-A B C D E F}"
# name|netsim params (both directions)|bottleneck Mbit/s (Brutal setting)
prof() {
  case "$1" in
  A) echo "delay=90ms&loss=0.01&rate=200&buf=2500000|200" ;;
  B) echo "delay=100ms&jitter=10ms&loss=0.03&rate=200&buf=2500000|200" ;;
  C) echo "delay=125ms&jitter=15ms&loss=0.05&rate=100&buf=1500000|100" ;;
  D) echo "delay=150ms&jitter=20ms&loss=0.10&rate=100&buf=1500000|100" ;;
  E) echo "delay=100ms&ge_p_gb=0.01&ge_p_bg=0.3&ge_loss_bad=0.5&rate=200&buf=2500000|200" ;;
  F) echo "delay=100ms&loss=0.005&rate=50&buf=150000|50" ;;
  esac
}
set_net() { curl -s "127.0.0.1:7070/reset" >/dev/null; curl -s "127.0.0.1:7070/set?dir=both&$1" >/dev/null; }
for p in $PROFILES; do
  x="$(prof $p)"; net="${x%|*}"; bw="${x#*|}"
  set_net "$net"
  for r in $(seq 1 $REP); do
  for v in $VARIANTS; do
    case $v in
      tcp) a="-udpmode off" ;;
      bbr) a="-udpmode force" ;;
      brutal) a="-udpmode force -down $bw -up $bw" ;;
      auto) a="-udpmode auto" ;;
    esac
    timeout 90 $C client -uri "$URI" -t $T -w down -dur $DUR -nohedge $a $EXTRA \
      | sed "s/^{/{\"prof\":\"$p\",\"variant\":\"$v\",\"tag\":\"${TAG:-}\",/" | tee -a "$OUT"
  done; done
done
curl -s "127.0.0.1:7070/reset" >/dev/null
