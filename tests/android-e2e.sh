#!/bin/sh
# Boots a headless Android emulator, installs the viewer APK and runs
# tests/android_e2e.py against a throwaway Overspan server on this machine.
# Needs ANDROID_HOME with emulator + system-images;android-35;default;x86_64.
set -u
# The webcam-only pass runs on its own port with USB off, so it never touches
# a phone on the cable or an Overspan in use on 7940.
if [ "${OVERSPAN_E2E_ONLY:-}" = camera ]; then port=${OVERSPAN_PORT:-7960}; else port=7940; fi
# Never test against an Overspan someone is using: the checks change its settings.
if curl -s -m 1 -o /dev/null "http://localhost:$port/api/info"; then
  echo "an Overspan is already running on port $port: stop it first (these checks change a server's settings)" >&2
  exit 1
fi
here=$(cd "$(dirname "$0")/.." && pwd)
export ANDROID_HOME=${ANDROID_HOME:-$HOME/Android/Sdk}
export ANDROID_SDK_ROOT=$ANDROID_HOME
export ANDROID_AVD_HOME=${ANDROID_AVD_HOME:-$HOME/Android/avd}
avd=overspan_test
img=system-images/android-35/default/x86_64

if [ ! -f "$ANDROID_AVD_HOME/$avd.avd/config.ini" ]; then
  mkdir -p "$ANDROID_AVD_HOME/$avd.avd"
  printf 'avd.ini.encoding=UTF-8\npath=%s\ntarget=android-35\n' "$ANDROID_AVD_HOME/$avd.avd" > "$ANDROID_AVD_HOME/$avd.ini"
  cat > "$ANDROID_AVD_HOME/$avd.avd/config.ini" <<EOF
AvdId=$avd
avd.ini.displayname=Overspan test phone
abi.type=x86_64
hw.cpu.arch=x86_64
hw.cpu.ncore=2
image.sysdir.1=$img/
tag.id=default
hw.lcd.width=1080
hw.lcd.height=2400
hw.lcd.density=420
hw.ramSize=2048
hw.keyboard=yes
hw.gpu.enabled=yes
hw.gpu.mode=swiftshader_indirect
disk.dataPartition.size=2G
EOF
fi

if ! adb devices | grep -q "^emulator-.*device$"; then
  echo "booting emulator (headless)"
  "$ANDROID_HOME/emulator/emulator" -avd $avd -no-window -no-audio -no-boot-anim -no-snapshot \
    -gpu swiftshader_indirect -camera-back virtualscene -camera-front emulated >"${TMPDIR:-/tmp}/overspan-emulator.log" 2>&1 &
  emu=$!
  waited=0
  until [ "$(adb shell getprop sys.boot_completed 2>/dev/null | tr -d '\r')" = "1" ]; do
    if ! kill -0 $emu 2>/dev/null; then
      echo "emulator exited:"; tail -5 "${TMPDIR:-/tmp}/overspan-emulator.log"; exit 1
    fi
    waited=$((waited + 2))
    [ $waited -gt 300 ] && { echo "emulator did not boot in 5 minutes"; exit 1; }
    sleep 2
  done
  adb shell settings put global window_animation_scale 0
  adb shell settings put global transition_animation_scale 0
  adb shell settings put global animator_duration_scale 0
fi
# only ever drive the emulator, even with a real phone on the cable
ANDROID_SERIAL=$(adb devices | grep -o "^emulator-[0-9]*" | head -1)
export ANDROID_SERIAL
adb install -r "$here/android/build/overspan-viewer.apk" | tail -1

cfg=$(mktemp -d)
if [ "$port" != 7940 ]; then mkdir -p "$cfg/overspan" && echo '{"usb":false}' >"$cfg/overspan/config.json"; fi
XDG_CONFIG_HOME="$cfg" "$here/dist/overspan" serve --port "$port" >"$cfg/server.log" 2>&1 &
pid=$!
sleep 1
if ! kill -0 "$pid" 2>/dev/null; then echo "the test server did not start:" >&2; cat "$cfg/server.log" >&2; exit 1; fi
key=$(curl -s "localhost:$port/admin" | grep -o 'overspan-key" content="[0-9a-f]*' | grep -o '[0-9a-f]*$')
OVERSPAN_PORT=$port OVERSPAN_E2E_ONLY=${OVERSPAN_E2E_ONLY:-} python3 -I "$here/tests/android_e2e.py" "$key" "$here/replica/clone-screens"
rc=$?
kill $pid; wait $pid 2>/dev/null
echo "--- server log"; grep -E "connected|Created|Removed|webcam|warn|error" "$cfg/server.log"
exit $rc
