#!/bin/sh
# Starts a throwaway server and checks its tray icon, menu and notifications
# through the real session bus. An extra Overspan icon shows in the tray for a
# few seconds. Needs busctl (systemd) and a tray (StatusNotifierWatcher).
set -u
here=$(cd "$(dirname "$0")/.." && pwd)
port=${PORT:-7951}
# Never test against an Overspan someone is using: the checks change its settings.
if curl -s -m 1 -o /dev/null "http://localhost:$port/api/info"; then
  echo "an Overspan is already running on port $port: stop it first (these checks change a server's settings)" >&2
  exit 1
fi
tmp=$(mktemp -d)
mkdir -p "$tmp/overspan" && echo '{"usb":false}' >"$tmp/overspan/config.json" # leave phones on the cable alone
XDG_CONFIG_HOME="$tmp" "$here/dist/overspan" serve --port "$port" >"$tmp/server.log" 2>&1 &
pid=$!
sleep 1
if ! kill -0 "$pid" 2>/dev/null; then echo "the test server did not start:" >&2; cat "$tmp/server.log" >&2; exit 1; fi
timeout 90 node "$here/tests/tray.mjs" "$port" "$pid"
rc=$?
if kill -0 "$pid" 2>/dev/null; then kill "$pid"; fi
wait "$pid" 2>/dev/null
echo "--- server log"; sed -n '/desktop\|tray\|notification\|connected\|Declined\|paused\|accepting\|error\|warn\|DATA RACE\|panic/p' "$tmp/server.log"
rm -rf "$tmp"
exit $rc
