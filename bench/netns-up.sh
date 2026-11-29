#!/bin/sh
# Create two namespaces joined by user-space netsim (no sch_netem needed).
# cli 10.77.0.1 <-> srv 10.77.0.2 ; srv also has 10.77.1.1 for "internet" targets on lo.
set -eu
for ns in cli srv; do
  ip netns del $ns 2>/dev/null || true
  ip netns add $ns
  ip netns exec $ns ip link set lo up
  ip netns exec $ns ip tuntap add dev tun0 mode tun
  ip netns exec $ns ip link set tun0 mtu 1500 up
  ip netns exec $ns ip link set tun0 txqueuelen 10000
done
ip netns exec cli ip addr add 10.77.0.1 peer 10.77.0.2 dev tun0
ip netns exec srv ip addr add 10.77.0.2 peer 10.77.0.1 dev tun0
ip netns exec srv ip addr add 10.77.1.1/32 dev lo
ip netns exec cli ip route add 10.77.1.0/24 via 10.77.0.2 2>/dev/null || ip netns exec cli ip route add 10.77.1.0/24 dev tun0
# server-side tuning per spec §7.2 (per-netns sysctls)
ip netns exec srv sysctl -qw net.ipv4.tcp_congestion_control=bbr net.ipv4.tcp_slow_start_after_idle=0 \
  net.ipv4.tcp_rmem="4096 131072 33554432" net.ipv4.tcp_wmem="4096 65536 33554432" net.ipv4.tcp_notsent_lowat=131072
ip netns exec cli sysctl -qw net.ipv4.tcp_rmem="4096 131072 33554432" net.ipv4.tcp_wmem="4096 65536 33554432"
sysctl -qw net.core.rmem_max=33554432 net.core.wmem_max=33554432
echo "namespaces ready"
