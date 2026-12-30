#!/bin/sh
# Each invocation runs in a new process so no balance can survive in memory.
set -eu
umask 077
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
go build -trimpath -o "$tmp/sz" ./cmd/sz
head -c 32 /dev/urandom | od -An -tx1 | tr -d " \n" > "$tmp/secret"
node() { "$tmp/sz" -pass-file "$tmp/secret" -home "$tmp/chain" "$@"; }
node init
node pay alice bob 250
node sign bob alice 40 >"$tmp/payment"
node submit <"$tmp/payment"
tip=$(node status | awk '$1 == "Tip" {print $2}')
test -n "$tip"
if node submit <"$tmp/payment" 2>"$tmp/error"; then exit 1; fi
grep -q 'nonce' "$tmp/error"
node balance alice | grep -Fx 'alice  999790 SVRZ  nonce 1'
node balance bob | grep -Fx 'bob  210 SVRZ  nonce 1'
node verify "$tip"
echo 'PASS  Restart, transfer, replay rejection and checkpoint'
