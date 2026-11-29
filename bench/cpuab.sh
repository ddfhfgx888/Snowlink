#!/bin/sh
# usage: cpuab.sh anytls|snowlink workload  -> throughput plus CPU seconds of the proxy server and client
BIN=/tmp/snowbin; WORK=/tmp/bench; T=10.77.1.1:9000
pkill -x anytls-client 2>/dev/null; pkill -x snowlink-socks 2>/dev/null; pkill -x anytls-server 2>/dev/null; sleep 0.3
ip netns exec srv env GOMAXPROCS=1 setsid nohup taskset -c 0 $BIN/anytls-server -l 10.77.0.2:9443 -p benchpw > $WORK/anytls-server.log 2>&1 &
if [ "$1" = anytls ]; then
  ip netns exec cli setsid nohup taskset -c 1 $BIN/anytls-client -l 127.0.0.1:1080 -s 10.77.0.2:9443 -p benchpw > $WORK/anytls-client.log 2>&1 &
  SN=anytls-server; CN=anytls-client
else
  ip netns exec cli setsid nohup taskset -c 1 $BIN/snowlink-socks -listen 127.0.0.1:1080 -uri "$(cat $WORK/uri.txt)" ${SNOW_ARGS:--udpmode off} > $WORK/snowlink-socks.log 2>&1 &
  SN=snowlink-server; CN=snowlink-socks
fi
sleep 1
cpu() { awk '{print $14+$15}' /proc/$(pgrep -x $1)/stat; }
s0=$(cpu $SN); c0=$(cpu $CN)
ip netns exec cli taskset -c 2,3 $BIN/snowlink-bench socks -s 127.0.0.1:1080 -t $T -w "$2" -label "$1" -dur 10s
s1=$(cpu $SN); c1=$(cpu $CN)
echo "server_cpu_s=$(( (s1-s0) ))e-2 client_cpu_s=$(( (c1-c0) ))e-2 (of ~10 s)"
pkill -x anytls-client 2>/dev/null; pkill -x snowlink-socks 2>/dev/null; pkill -x anytls-server 2>/dev/null
