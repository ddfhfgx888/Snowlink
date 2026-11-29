#!/bin/sh
# Runs TestACMEPebble against local Pebble instances.
#   go install github.com/letsencrypt/pebble/v2/cmd/pebble@v2.10.1 github.com/letsencrypt/pebble/v2/cmd/pebble-challtestsrv@v2.10.1
#   PEBBLE_SRC=$(go env GOMODCACHE)/github.com/letsencrypt/pebble/v2@v2.10.1 sh server/acme_pebble_test.sh
set -eu
SRC="${PEBBLE_SRC:?set PEBBLE_SRC to the pebble module directory}"
BIN="${PEBBLE_BIN:-$(go env GOPATH)/bin}"
W="$(mktemp -d)"
trap 'kill $(jobs -p) 2>/dev/null; rm -rf "$W"' EXIT
mk() { # port mgmt eab
  cat > "$W/p$1.json" <<J
{"pebble":{"listenAddress":"127.0.0.1:$1","managementListenAddress":"127.0.0.1:$2",
 "certificate":"$SRC/test/certs/localhost/cert.pem","privateKey":"$SRC/test/certs/localhost/key.pem",
 "httpPort":5002,"tlsPort":5001,"externalAccountBindingRequired":$3,
 "externalAccountMACKeys":{"kid-1":"zWNDZM6eQGHWpSRTPal5eIUYFTu7EajVIoguysqZ9wG44nMEtx3MUAsUDkMTQ12W"},
 "retryAfter":{"authz":1,"order":1},"keyAlgorithm":"ecdsa",
 "profiles":{"default":{"description":"short","validityPeriod":${PEBBLE_VALIDITY:-90}}}}}
J
}
mk 14000 15000 false; mk 14001 15001 true
"$BIN/pebble-challtestsrv" -defaultIPv4 127.0.0.1 -defaultIPv6 "" -dnsserver 127.0.0.1:8053 -http01 "" -https01 "" -tlsalpn01 "" -doh "" -management 127.0.0.1:8055 >"$W/chall.log" 2>&1 &
PEBBLE_VA_NOSLEEP=1 PEBBLE_WFE_NONCEREJECT=0 "$BIN/pebble" -config "$W/p14000.json" -dnsserver 127.0.0.1:8053 >"$W/p0.log" 2>&1 &
PEBBLE_VA_NOSLEEP=1 PEBBLE_WFE_NONCEREJECT=0 "$BIN/pebble" -config "$W/p14001.json" -dnsserver 127.0.0.1:8053 >"$W/p1.log" 2>&1 &
sleep 2
cd "$(dirname "$0")"
SNOWLINK_PEBBLE="$SRC/test/certs/pebble.minica.pem" go test -run TestACMEPebble -v -count=1 -timeout 10m . "$@"
