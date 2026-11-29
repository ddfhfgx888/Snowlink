#!/bin/sh
# Evaluate "TCP long flow + UDP short burst": short fetches with/without a background bulk download,
# under clean link and UDP-only token-bucket policing. Needs env-up.sh running.
BIN="${BIN:?}"; WORK="${WORK:?}"; OUT="${OUT:-$WORK/burst.jsonl}"; : > "$OUT"
T=10.77.1.1:9000
CONDS="${CONDS:-B0| QOS|dir=both&police=30&police_udp=1&burst=2000000 QOSL|dir=both&police=30&police_udp=1&burst=2000000&loss=0.01}"
MODES="${MODES:-off force auto split}"
set_net() { curl -s "127.0.0.1:7070/reset" >/dev/null; [ -n "$1" ] && curl -s "127.0.0.1:7070/set?$1" >/dev/null; }
for cond in $CONDS; do
  name="${cond%%|*}"; set_net "${cond#*|}"
  for rep in ${REPS:-1}; do
  for m in $MODES; do
    for w in ${WORKS:-burst mixed}; do
      pkill -x snowlink-socks 2>/dev/null; sleep 0.3
      case $m in split) a="-udpmode auto -split";; *) a="-udpmode $m";; esac
      ip netns exec cli setsid nohup taskset -c 1 "$BIN/snowlink-socks" -v -listen 127.0.0.1:1080 -uri "$(cat "$WORK/uri.txt")" $a > "$WORK/socks-$name-$m-$w.log" 2>&1 &
      sleep 12
      ip netns exec cli taskset -c 2,3 timeout 300 "$BIN/snowlink-bench" socks -s 127.0.0.1:1080 -t $T -w "$w" -label "$m" \
        | sed "s/^{/{\"cond\":\"$name\",/" >> "$OUT"
    done
  done
  done
done
set_net ""; pkill -x snowlink-socks
echo done >> "$OUT"
