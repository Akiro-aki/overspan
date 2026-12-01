#!/bin/sh
# Tests the USB cable link without a cable: a throwaway server treats a TCP
# connection as a phone in accessory mode, and the Android app's real link,
# discovery and viewer classes run against it on a desktop JVM. Shows the
# screen in mirror mode only: no monitor is created.
set -u
here=$(cd "$(dirname "$0")/.." && pwd)
port=7960 link=7961
work=$(mktemp -d)
trap 'kill $pid 2>/dev/null; wait $pid 2>/dev/null; rm -rf "$work"' EXIT
XDG_CONFIG_HOME="$work" OVERSPAN_USB_TEST_LISTEN=127.0.0.1:$link "$here/dist/overspan" serve --port $port >"$work/server.log" 2>&1 &
pid=$!
for _ in 1 2 3 4 5 6 7 8 9 10; do curl -s "localhost:$port/api/info" >/dev/null && break; sleep 0.5; done
key=$(curl -s "localhost:$port/admin" | grep -o 'overspan-key" content="[0-9a-f]*' | grep -o '[0-9a-f]*$')
src="$here/android/app/src/main/java/app/overspan/viewer"
javac -d "$work/classes" "$here/android/jvmtest/UsbCheck.java" "$here/android/jvmtest/org/json/JSONObject.java" \
  "$here/android/jvmtest/android/util/Base64.java" "$src/UsbMux.java" "$src/Discovery.java" "$src/Computer.java" "$src/WsClient.java" || exit 1
java -cp "$work/classes" app.overspan.viewer.UsbCheck "$key" $port $link
rc=$?
echo "--- server log"; grep -E "USB|connected|warn|error" "$work/server.log"
exit $rc
