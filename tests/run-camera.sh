#!/bin/sh
# Starts a throwaway server (separate config dir) and runs the webcam checks.
# Needs ffmpeg and a free v4l2loopback device. Does not touch the desktop.
set -u
here=$(cd "$(dirname "$0")/.." && pwd)
port=${PORT:-7950}
# Never test against an Overspan someone is using: the checks change its settings.
if curl -s -m 1 -o /dev/null "http://localhost:$port/api/info"; then
  echo "an Overspan is already running on port $port: stop it first (these checks change a server's settings)" >&2
  exit 1
fi
tmp=$(mktemp -d)
XDG_CONFIG_HOME="$tmp" "$here/dist/overspan" serve --port "$port" >"$tmp/server.log" 2>&1 &
pid=$!
sleep 1
if ! kill -0 "$pid" 2>/dev/null; then echo "the test server did not start:" >&2; cat "$tmp/server.log" >&2; exit 1; fi
timeout 90 node "$here/tests/camera.mjs" "$port"
rc=$?
kill "$pid"; wait "$pid" 2>/dev/null
echo "--- server log"; sed -n '/connected\|webcam\|camera\|error\|warn\|DATA RACE/p' "$tmp/server.log"
rm -rf "$tmp"
exit $rc
