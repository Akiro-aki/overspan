# Overspan

Use a phone, tablet or second laptop as an extra monitor for your Linux or
Windows desktop, over Wi-Fi or a USB cable. The other device needs only a web
browser.

- **Extra monitor**: a real new output appears in your layout, beside your others.
- **Same picture**: share a monitor you already have.
- Touch, mouse and keyboard on the device control the computer.
- One static binary per CPU architecture: no libraries, any distribution, and
  one exe for Windows 10 and 11.

## Install

```sh
make all                       # builds dist/overspan-linux-{amd64,arm64,386,arm,riscv64}
./packaging/install.sh         # installs to ~/.local, sets up input permission (asks for sudo once)
overspan serve --open          # starts the server and opens the dashboard
```

On the other device, scan the QR code on the dashboard (or open the address
it shows), tap **Connect**, then accept the device on the computer.

`overspan doctor` tells you what works in your session and how to fix what
does not.

### In the tray

While it runs, Overspan sits in your desktop's tray. Click the icon for the
dashboard; right-click it for the menu, which shows what is connected and lets
you:

- accept or decline a device that asks to connect, without opening the dashboard
- disconnect a device
- stop or start accepting new devices, turn input from devices off or on, and
  turn USB connections off or on
- quit Overspan

The icon turns amber while a device waits, green while devices are connected,
and grey while Overspan is paused. A device asking to connect also brings up a
notification with **Always accept**, **Accept once** and **Decline** buttons.
The tray works on KDE Plasma, Hyprland and Sway bars (Waybar, Quickshell),
Xfce, Cinnamon and most others. GNOME needs the AppIndicator extension.
`--no-tray` leaves the icon out; the notifications stay.

### AppImage

Prefer one file and no install? Download `Overspan-<version>-<arch>.AppImage`
(x86_64, aarch64, i686 or armhf), make it executable and double-click it: it
starts Overspan and opens the dashboard. From a terminal it takes the same
commands as `overspan`:

```sh
chmod +x Overspan-0.4.0-x86_64.AppImage
./Overspan-0.4.0-x86_64.AppImage install-udev   # once: lets the device's touch, mouse and keyboard work (asks for sudo)
./Overspan-0.4.0-x86_64.AppImage                # serve and open the dashboard
```

Without FUSE, add `--appimage-extract-and-run`. `make appimage` builds them.

## Windows host

The same server runs on Windows 10 and 11 (x64 and Arm64), so a Windows PC can
be extended or mirrored to phones, tablets and other computers, with the same
viewer page, apps and dashboard.

```sh
make windows-host              # cross-compiles dist/overspan-windows-{amd64,arm64}.exe from any OS
```

Double-click the exe: it starts Overspan, puts it in the tray and opens the
dashboard. From a terminal it takes the same commands as on Linux
(`overspan doctor`, `overspan outputs`, `overspan serve --port …`), plus
`overspan install-firewall`, which lets viewers through Windows Firewall on
private networks (it asks for administrator once). When Windows asks whether
to allow Overspan on the network the first time, allowing it does the same.

- **Same picture** works out of the box, on any monitor. Frames come from DXGI
  desktop duplication (GDI where that is unavailable), with the pointer drawn in.
- **Extra monitor** needs the free, signed [Virtual Display Driver](https://github.com/VirtualDrivers/Virtual-Display-Driver/releases).
  Install it once; Overspan then adds a monitor for each device, sized to it,
  beside your others, and removes it when the device leaves. Monitors you set
  up in the driver yourself are left alone. A new size is added to the
  driver's mode list (`vdd_settings.xml`) when its folder is writable. Windows
  sets each monitor's scale itself: change it in **Settings → Display** and
  Windows remembers it for that device.
- **Touch, mouse, keyboard and pen** go in through SendInput and a synthetic pen
  (pressure, tilt, barrel button, eraser). Keys go in as scancodes, so your
  keyboard layout applies. Windows ignores injected input on windows of
  programs running as administrator unless Overspan runs as administrator too,
  and Ctrl+Alt+Del cannot be sent.
- **Webcam**: install [OBS Studio](https://obsproject.com). Its *OBS Virtual
  Camera* receives the device's camera; OBS itself need not run. Browsers,
  Zoom, Teams, Meet and OBS see it like a USB webcam.
- **USB cable**: Android devices connect through adb (turn on USB debugging,
  and have `adb.exe` on PATH). The driverless accessory mode is Linux only.
- The tray works as on Linux; a connection request shows as a notification,
  and clicking it opens the menu with **Accept** and **Decline**.

Settings live in `%APPDATA%\Overspan\config.json`; when started from Explorer
the log goes to `%LOCALAPPDATA%\Overspan\overspan.log`. The exe is not
code-signed, so SmartScreen warns on first run.

## Android app

The other device can also use the native Android app (Android 8 or newer). It
finds Overspan computers on the network by itself, remembers them, runs truly
full screen, keeps the screen awake and sends stylus pressure and tilt.

```sh
cd android && ./build.sh       # needs a JDK and the Android SDK (platform 35, build-tools 35.0.0)
adb install build/overspan-viewer.apk
```

The build uses the SDK tools directly (aapt2, javac, d8, apksigner): no Gradle
and no third-party libraries. The APK is about 85 KB and debug-signed. Set
`OVERSPAN_KEYSTORE` and `OVERSPAN_KS_PASS` to sign with your own key.

### Over a USB cable

An Android device with the Overspan app can connect over its USB cable
instead of Wi-Fi: steadier, and it charges while you work. No adb, no USB
debugging and no network needed.

1. Once, on the computer: `overspan install-udev` (the installer does it too).
   It lets Overspan open Android devices on the cable.
2. Plug the device in. It asks to open Overspan for the USB connection: allow
   it (tick *Always* to skip this next time).
3. The computer shows up with a **USB** badge; tap it and connect.

It works like spacedesk's USB mode: while Overspan runs, every Android device
plugged in is switched into Android's USB accessory mode, and the app's
connections travel over the cable. A switched device cannot transfer files
until it is unplugged, so to keep one for that, click **Leave alone** next to
it on the dashboard (**Connect** undoes it). Devices still need accepting,
like on the network.

Devices with USB debugging on also work through adb, if it is installed: then
the device's browser can open `http://localhost:7940` too. USB tethering
works as well: it is just another network address on the dashboard.
**Security → Connect Android devices over USB** turns all of this off.

### As a webcam

The Android app can also send its camera to the computer, where any program
(browsers, OBS, Zoom, Meet, Teams) can pick it like a USB webcam. It works over
Wi-Fi and over the USB cable.

1. Once, on the computer: `overspan install-camera`. It adds a virtual camera
   called **Overspan Camera** (a [v4l2loopback](https://github.com/v4l2loopback/v4l2loopback)
   device) and asks for sudo. If the v4l2loopback module is missing, it says
   which package to install for your distribution. A v4l2loopback device you
   already have works too: then there is nothing to install.
2. On the device, open the computer, choose **Webcam** and connect. Accept
   the device on the computer, like any other.
3. In your program, pick the virtual camera as the camera.

The webcam screen can switch between front and back cameras, turn on the
torch, and dim the screen to save battery while the camera keeps running. The
camera sends only while that screen is open. **Settings** sets the resolution
(480p, 720p or 1080p), frame rate and image quality. Pictures travel as JPEG
and are turned upright on the computer, so the device can lie either way up in
landscape. `overspan doctor` checks the setup.

## Windows app

A Windows PC can be the extra screen too: `overspan-viewer.exe` (64-bit
Windows 10 or 11; Windows on Arm runs it through x64 emulation). It finds
computers on the network, remembers them, opens the picture full screen or in
a window (the extra monitor follows the window's size), and sends mouse,
keyboard, wheel and pen input with pressure and tilt. The Windows key goes to
the computer while the picture has focus. Ctrl+Alt+Del and Win+L stay with
Windows. Move the pointer to the top edge, or press Alt+Shift+O, for the
toolbar.

```sh
make windows                   # cross-compiles dist/overspan-viewer.exe from any OS; needs Go only
overspan-viewer.exe 192.168.1.20   # optional: open the connect sheet for an address
```

It is a single static exe with no installer and no runtime. It is written in
Go against the Win32 API through the standard library: no cgo and no
third-party modules. Settings live in `%APPDATA%\Overspan\viewer.json`. The
exe is not code-signed, so SmartScreen warns on first run.

## What works where

| Desktop | Extra monitor | Same picture | Input |
|---------|---------------|--------------|-------|
| Hyprland | yes (tested) | yes (tested) | yes (tested) |
| Sway | yes (not run live yet) | yes | yes |
| river, labwc, Wayfire, niri | no | yes | yes |
| Any X11 desktop | yes, via xrandr (not run live yet) | yes, needs ffmpeg | yes |
| GNOME / KDE on Wayland | not yet | not yet | yes |
| Windows 10 / 11 | yes, with the Virtual Display Driver (not run live yet) | yes (tested) | yes (not run live yet) |

On Linux, input goes through the kernel's `/dev/uinput`, so it works
everywhere. The installer adds a `uaccess` udev rule; without udev, add
yourself to the `input` group.

## Ports

- TCP 7940: viewer page and stream (`--port` changes it)
- UDP 7941: discovery replies for native viewers

Open TCP 7940 (and UDP 7941 for discovery by the Android and Windows apps) in your firewall if devices cannot connect or find the computer.

## Security

The dashboard only opens on the computer itself (`http://localhost:7940/admin`).
Devices on the network can only reach the viewer. New devices must be
accepted, and you can add a PIN. Traffic is not encrypted, so use it on
networks you trust.

## Development

```sh
make test     # unit tests (QR codes are decoded with zbarimg when it is installed)
make e2e      # full session against the running Hyprland/Sway (creates and removes a monitor)
make camera-e2e  # webcam mode against a free v4l2loopback device, no phone (needs ffmpeg)
make tray-e2e    # the tray icon, menu and notifications through the session bus (an extra icon shows for a few seconds)
make shots    # screenshots of every screen through headless Chromium
tests/android-e2e.sh   # the Android app in a headless emulator, driven through its UI
OVERSPAN_E2E_ONLY=camera tests/android-e2e.sh   # only its webcam pass (emulated cameras)
tests/usb-link.sh      # the app's USB link code against a real server, on a desktop JVM (no cable)
make windows-e2e       # the Windows app under Wine (null display driver: nothing shows), driven through its UI
```

Design notes, the protocol and the feature matrix are in `replica/`.
