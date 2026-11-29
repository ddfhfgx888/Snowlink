#!/bin/sh
# Check that a snowbox binary accepts the configs v2rayN generates for Snowlink profiles
# (clash_api, tun, dns, ... need the right build tags).
# 1) dump configs:  SNOWLINK_DUMP_DIR=/tmp/dump dotnet test --project v2rayn/src/v2rayN/ServiceLib.Tests/ServiceLib.Tests.csproj -c Release --treenode-filter '/*/*/CoreConfigSingboxServiceTests/*Snowlink*'
# 2) check:         sh verify-snowbox.sh <snowbox-linux-amd64> /tmp/dump
# Placeholder credentials in the dumps are replaced with random valid ones; any non-zero `check` is a failure.
set -u
bin="$1"; dir="$2"; rc=0
rnd() { python3 -c "import base64,os;print(base64.urlsafe_b64encode(os.urandom(32)).decode().rstrip('='))"; }
KEY=$(rnd); PIN=$(rnd)
for f in "$dir"/*.json; do
  sed "s/KEY@/$KEY@/; s/pin=P/pin=$PIN/" "$f" > /tmp/vs.$$.json
  out=$("$bin" check -c /tmp/vs.$$.json 2>&1); r=$?
  echo "$(basename "$f") rc=$r $(echo "$out" | grep -v stack | head -1)"
  [ $r -ne 0 ] && rc=1
done
rm -f /tmp/vs.$$.json; exit $rc
