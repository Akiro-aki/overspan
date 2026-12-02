#!/usr/bin/env python3
"""Drives the Overspan Android app in an emulator against a server on this
machine (the emulator reaches the host at 10.0.2.2), through the real UI.
adb sees the emulator like a phone on a USB cable, so the USB link (adb
reverse) is tested against it too.

    python3 tests/android_e2e.py <adminKey> [outdir]
    OVERSPAN_E2E_ONLY=camera python3 tests/android_e2e.py ...   (webcam mode only:
                                       no virtual monitors on the desktop)

Needs: adb on PATH, one emulator booted, the APK installed, a server on 7940.
The webcam pass also needs ffmpeg and a free v4l2loopback device.
"""
import json
import os
import re
import subprocess
import sys
import time
import urllib.request
import xml.etree.ElementTree as ET

KEY = sys.argv[1]
PORT = os.environ.get("OVERSPAN_PORT", "7940")
OUT = sys.argv[2] if len(sys.argv) > 2 else "replica/clone-screens"
PKG = "app.overspan.viewer"
fails = 0


def ok(cond, msg):
    global fails
    print(("PASS  " if cond else "FAIL  ") + msg, flush=True)
    if not cond:
        fails += 1


def adb(*args, binary=False):
    r = subprocess.run(["adb", *args], capture_output=True, timeout=60)
    return r.stdout if binary else r.stdout.decode(errors="replace")


def api(method, path, body=None):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(f"http://localhost:{PORT}" + path, data=data, method=method,
                                 headers={"X-Overspan-Key": KEY, "Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=5) as r:
        return json.loads(r.read() or b"null")


def ui_nodes():
    adb("shell", "rm", "-f", "/sdcard/ui.xml")  # never read a stale dump
    res = adb("shell", "uiautomator", "dump", "/sdcard/ui.xml")
    if "ERROR" in res:
        print("   (ui dump: " + res.strip()[:80] + ")", flush=True)
        return []
    xml = adb("shell", "cat", "/sdcard/ui.xml")
    try:
        return list(ET.fromstring(xml[xml.index("<"):]).iter("node"))
    except Exception:
        return []


def find(text=None, desc=None, rid=None, timeout=15):
    end = time.time() + timeout
    while time.time() < end:
        for n in ui_nodes():
            if text and n.get("text", "").strip().casefold() != text.casefold():
                continue
            if desc and n.get("content-desc", "") != desc:
                continue
            if rid and not n.get("resource-id", "").endswith(":id/" + rid):
                continue
            return n
        time.sleep(0.7)
    return None


def center(n):
    x1, y1, x2, y2 = map(int, re.findall(r"\d+", n.get("bounds")))
    return (x1 + x2) // 2, (y1 + y2) // 2


def tap(n):
    x, y = center(n)
    adb("shell", "input", "tap", str(x), str(y))


def shot(name):
    png = adb("exec-out", "screencap", "-p", binary=True)
    with open(f"{OUT}/{name}.png", "wb") as f:
        f.write(png)
    print("saved", name, flush=True)


def hypr_cursor():
    return json.loads(subprocess.run(["hyprctl", "cursorpos", "-j"], capture_output=True, text=True).stdout)


def hypr_monitor(name):
    ms = json.loads(subprocess.run(["hyprctl", "monitors", "-j"], capture_output=True, text=True).stdout)
    return next((m for m in ms if m["name"] == name), None)


def set_usb(on):
    st = api("GET", "/api/state")["settings"]
    st["usb"] = on
    api("POST", "/api/settings", st)


def wait(cond, timeout=8):
    end = time.time() + timeout
    while time.time() < end:
        v = cond()
        if v:
            return v
        time.sleep(0.5)
    return None


def reverse_list():
    return adb("reverse", "--list")


def grab_luma(path, w, h):
    """One frame's luma from the loopback device, or None."""
    try:
        r = subprocess.run(["ffmpeg", "-v", "error", "-f", "v4l2", "-i", path, "-frames:v", "1",
                            "-f", "rawvideo", "-pix_fmt", "gray", "-"], capture_output=True, timeout=8)
    except subprocess.TimeoutExpired:
        return None
    return r.stdout if len(r.stdout) >= w * h else None


def finish():
    for t in api("GET", "/api/state")["settings"]["trusted"]:
        api("POST", f"/api/trusted/{t['deviceId']}/forget")
    print("\nall checks passed" if not fails else f"\n{fails} check(s) failed")
    sys.exit(1 if fails else 0)


def camera_viewer(cond=lambda v: True):
    return next((x for x in api("GET", "/api/state")["viewers"] if x["mode"] == "camera" and cond(x)), None)


def camera_pass():
    """C05: the device's camera as the computer's webcam (F36)."""
    adb("shell", "pm", "grant", PKG, "android.permission.CAMERA")
    row = find(text=f"10.0.2.2:{PORT}", timeout=6)
    if row is not None:
        tap(row)
    else:
        tap(find(text="Add by address"))
        tap(find(rid="a_addr"))
        adb("shell", "input", "text", f"10.0.2.2:{PORT}")
        tap(find(text="Add"))
    ok(find(text="Ready", timeout=8) is not None, "webcam: connect sheet reads the computer's status")
    cam = find(text="Webcam", timeout=4)
    ok(cam is not None and cam.get("enabled") == "true", "webcam: the connect sheet offers Webcam")
    tap(cam)
    hint = find(rid="c_mode_hint", timeout=3)
    ok(hint is not None and "install-camera" not in hint.get("text", ""), "webcam: the computer has a virtual camera")
    shot("C01-connect-webcam")
    tap(find(text="Connect"))
    w = wait(lambda: camera_viewer(lambda x: x["state"] == "waiting"), 6)
    if w:
        ok(find(text="Waiting for approval", timeout=5) is not None, "webcam: waits for approval")
        api("POST", f"/api/viewers/{w['id']}/approve?remember=1")
    live = wait(lambda: camera_viewer(lambda x: x["state"] == "live" and x["frames"] > 10), 25)
    ok(live is not None, f"C05 webcam streaming: {live and live['output']} {live and live['width']}x{live and live['height']} {live and live['fps']} fps")
    if not live:
        shot("C05-webcam-failed")
        return
    time.sleep(1.5)
    shot("C05-webcam")
    # what programs on the computer see, beside the phone's own screenshot
    subprocess.run(["ffmpeg", "-v", "error", "-y", "-f", "v4l2", "-i", live["output"], "-frames:v", "1",
                    f"{OUT}/C05-webcam-computer.png"], capture_output=True, timeout=10)
    luma = grab_luma(live["output"], live["width"], live["height"])
    ok(luma is not None, f"webcam: read a frame from {live['output']}")
    if luma:
        n = live["width"] * live["height"]
        px = luma[:n]
        mean = sum(px[::97]) / len(px[::97])
        spread = max(px[::97]) - min(px[::97])
        ok(spread > 40, f"webcam: the frame holds a picture, not a flat colour (mean {mean:.0f}, spread {spread})")
    stats = find(rid="stats", timeout=3)
    ok(stats is not None and "Live" in stats.get("text", ""), f"webcam: the app says it is live ({stats is not None and stats.get('text')})")

    switch = find(desc="Switch camera", timeout=3)
    if switch is not None:
        before = camera_viewer()["frames"]
        tap(switch)
        time.sleep(3)
        after = camera_viewer()
        ok(after is not None and after["frames"] > before + 10, f"webcam: still streaming after switching cameras ({before} -> {after and after['frames']})")
        shot("C05-webcam-front")

    tap(find(desc="Dim the screen", timeout=3))
    dim = find(rid="dim", timeout=4)
    ok(dim is not None, "webcam: Dim blacks the screen out")
    f0 = camera_viewer()["frames"]
    time.sleep(1.5)
    ok(camera_viewer()["frames"] > f0 + 5, "webcam: keeps streaming while dimmed")
    if dim is not None:
        tap(dim)
    ok(find(desc="Disconnect", timeout=4) is not None, "webcam: tapping lights the screen again")

    tap(find(desc="Disconnect", timeout=4))
    yes = find(text="Disconnect", timeout=5)
    if yes is not None:
        tap(yes)
    ok(find(text="Computers", timeout=8) is not None, "webcam: disconnect returns to the computer list")
    ok(wait(lambda: camera_viewer() is None, 5) is not None or camera_viewer() is None, "webcam: the session ended on the computer")
    dev = live["output"].split("/")[-1]
    time.sleep(0.5)
    with open(f"/sys/class/video4linux/{dev}/state") as fh:
        st = fh.read().strip()
    ok(st != "capture", f"webcam: the device is free again (state {st})")


ONLY = os.environ.get("OVERSPAN_E2E_ONLY", "")

if ONLY != "camera":
    set_usb(False)  # the first screens show the network flow only
adb("shell", "pm", "clear", PKG)
# Android shows a one-time "Viewing full screen" notice over immersive apps; a
# person taps "Got it" once. Acknowledge it up front so it cannot steal focus.
adb("shell", "settings", "put", "secure", "immersive_mode_confirmations", "confirmed")
adb("shell", "am", "start", "-n", f"{PKG}/.MainActivity")
if ONLY == "camera":
    ok(find(text="Computers") is not None, "C01 computer list opens")
    camera_pass()
    finish()
ok(find(text="Computers") is not None, "C01 computer list opens")
time.sleep(2)
shot("C01-computers-empty")

tap(find(text="Add by address"))
field = find(rid="a_addr")
ok(field is not None, "add-by-address dialog opens")
tap(field)
adb("shell", "input", "text", "not%san%saddress")
tap(find(text="Add"))
ok(find(rid="a_error", timeout=4) is not None, "invalid address shows an error")
adb("shell", "input", "keyevent", "KEYCODE_MOVE_END")
for _ in range(20):
    adb("shell", "input", "keyevent", "KEYCODE_DEL")
adb("shell", "input", "text", "10.0.2.2:7940")
tap(find(text="Add"))

status = find(rid="c_status")
ok(status is not None, "connect sheet opens")
ready = find(text="Ready", timeout=8)
ok(ready is not None, "connect sheet reads the computer's status (Ready)")
shot("C01-connect-sheet")
tap(find(text="Connect"))

ok(find(text="Waiting for approval", timeout=10) is not None, "C02 waiting for approval")
shot("C02-waiting")
st = api("GET", "/api/state")
v = next((x for x in st["viewers"] if x["state"] == "waiting"), None)
ok(v is not None and v["agent"] == "Android", "dashboard shows the request from an Android device")
api("POST", f"/api/viewers/{v['id']}/approve?remember=1")

live = None
for _ in range(40):
    st = api("GET", "/api/state")
    live = next((x for x in st["viewers"] if x["state"] == "live" and x["frames"] > 0), None)
    if live:
        break
    time.sleep(0.5)
ok(live is not None, f"C03 streaming: {live and live['output']} {live and live['width']}x{live and live['height']}")
time.sleep(2)
shot("C03-display")

if live:
    mon = hypr_monitor(live["output"])
    # the display fills the emulator screen; tap its centre
    size = re.findall(r"(\d+)x(\d+)", adb("shell", "wm", "size"))[-1]
    sw, sh = int(size[0]), int(size[1])
    adb("shell", "input", "tap", str(sw // 2), str(sh // 2))
    time.sleep(0.5)
    c = hypr_cursor()
    ex, ey = mon["x"] + mon["width"] / mon["scale"] / 2, mon["y"] + mon["height"] / mon["scale"] / 2
    ok(abs(c["x"] - ex) <= 6 and abs(c["y"] - ey) <= 6, f"tap on the phone moved the pointer to {c['x']},{c['y']} (expected ~{ex:.0f},{ey:.0f})")

adb("shell", "input", "keyevent", "KEYCODE_BACK")
settings = find(desc="Settings", timeout=5)
ok(settings is not None, "Back shows the toolbar")
shot("C03-toolbar")
tap(settings)  # tap right away: the toolbar hides itself after 6 s
ok(find(text="Picture and input", timeout=5) is not None, "C04 settings dialog opens")
shot("C04-settings")
tap(find(text="Done"))
time.sleep(0.5)

power = find(desc="Disconnect", timeout=4)  # the toolbar is still up after Settings
if power is None:
    adb("shell", "input", "keyevent", "KEYCODE_BACK")
    power = find(desc="Disconnect", timeout=4)
if power is not None:
    tap(power)
yes = find(text="Disconnect", timeout=5)
ok(yes is not None, "the toolbar's Disconnect button asks for confirmation")
if yes is not None:
    tap(yes)
ok(find(text="Computers", timeout=8) is not None, "disconnect returns to the computer list")
time.sleep(1.5)
saved = find(text="Saved", timeout=4)
ok(saved is not None or find(text="Ready", timeout=2) is not None, "the computer is now listed (saved)")
shot("C01-computers-saved")

# USB: the server links every device adb sees, the emulator included
set_usb(True)
dev = wait(lambda: next((d for d in api("GET", "/api/state")["usb"]["devices"] if d["state"] == "ready"), None))
ok(dev is not None, f"USB: the server linked the emulator over adb ({dev and dev['model']})")
m = re.search(r"tcp:7940 tcp:(\d+)", reverse_list())
ok(m is not None, "USB: adb reverse maps the device's port 7940 to the server")
if m:
    try:
        urllib.request.urlopen(f"http://127.0.0.1:{m.group(1)}/admin", timeout=3)
        ok(False, "USB: the tunnel must not serve the dashboard")
    except urllib.error.HTTPError as e:
        ok(e.code == 404, f"USB: the tunnel does not serve the dashboard ({e.code})")
row = find(text="Connected by USB cable", timeout=12)
ok(row is not None, "USB: the app lists the computer as connected by USB cable")
shot("C01-computers-usb")
if row is not None:
    tap(row)
    ok(find(text="Ready", timeout=8) is not None, "USB: connect sheet reads the computer's status")
    tap(find(text="Same picture"))
    tap(find(text="Connect"))
    usbv = wait(lambda: next((x for x in api("GET", "/api/state")["viewers"]
                              if x["link"] == "usb" and x["state"] == "live" and x["frames"] > 0), None), 20)
    ok(usbv is not None, "USB: the remembered device streams over the cable without asking again")
    if usbv:
        api("POST", f"/api/viewers/{usbv['id']}/disconnect")
    for _ in range(4):
        if find(text="Computers", timeout=3) is not None:
            break
        adb("shell", "input", "keyevent", "KEYCODE_BACK")
set_usb(False)
ok(wait(lambda: "tcp:7940" not in reverse_list()), "USB: turning USB off removes the tunnel")
set_usb(True)
ok(wait(lambda: "tcp:7940" in reverse_list()), "USB: turning it back on links the device again")

for _ in range(4):
    if find(text="Computers", timeout=3) is not None:
        break
    adb("shell", "input", "keyevent", "KEYCODE_BACK")
camera_pass()
finish()
