#!/bin/sh
# Local smoke test: listener + sender on loopback, no multicast required.
set -eu
BIN=${BIN:-./lann}
STATE=${TMPDIR:-/tmp}/lann-smoke
rm -rf "$STATE"
mkdir -p "$STATE/a" "$STATE/b"

"$BIN" listen --interface lo --no-multicast --state-dir "$STATE/a" --port 47890 --count 1 \
	--log-level debug --log-file "$STATE/listen.log" &
pid=$!
sleep 1

"$BIN" send --to 127.0.0.1:47890 --state-dir "$STATE/b" --title smoke --body ok \
	--wait 3s --log-level error
echo "send ok"

wait "$pid"
grep -q 'title=smoke' "$STATE/listen.log" || { echo "listener log missing notification"; exit 1; }
echo "smoke test passed"
