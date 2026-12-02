package server

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"overspan/internal/aoa"
	"overspan/internal/vcam"
	"overspan/internal/vdisplay"
	"overspan/internal/wl"
)

// Check is one line of the system check.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ok | warn | fail
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

// Doctor inspects the session and reports what works.
func (s *Server) Doctor() []Check {
	return RunDoctor(s.backend, s.note, s.injErr)
}

// RunDoctor is shared by the dashboard and `overspan doctor`.
func RunDoctor(b vdisplay.Backend, note string, injErr error) []Check {
	var cs []Check
	sess := os.Getenv("XDG_SESSION_TYPE")
	desk := os.Getenv("XDG_CURRENT_DESKTOP")
	if sess == "" {
		sess = "unknown"
	}
	cs = append(cs, Check{Name: "Session", Status: "ok", Detail: sess + " / " + orDash(desk)})

	st := "ok"
	fix := ""
	if !b.CanCreate() {
		st = "warn"
		fix = "Extend mode needs Hyprland, Sway or X11 today. Mirror mode works where screen capture does."
	}
	if b.Name() == "none" {
		st = "fail"
	}
	cs = append(cs, Check{Name: "Virtual monitors", Status: st, Detail: b.Name() + ": " + note, Fix: fix})

	switch b.Capture() {
	case vdisplay.CaptureScreencopy:
		if sc, err := wl.NewScreencopy(); err != nil {
			cs = append(cs, Check{Name: "Screen capture", Status: "fail", Detail: err.Error(),
				Fix: "The compositor must offer wlr-screencopy (Hyprland, Sway, river, labwc, niri, Wayfire do)."})
		} else {
			outs, _ := sc.Outputs()
			sc.Close()
			names := make([]string, 0, len(outs))
			for _, o := range outs {
				names = append(names, o.Name)
			}
			cs = append(cs, Check{Name: "Screen capture", Status: "ok", Detail: "wlr-screencopy, outputs: " + strings.Join(names, ", ")})
		}
	case vdisplay.CaptureX11:
		if _, err := exec.LookPath("ffmpeg"); err != nil {
			cs = append(cs, Check{Name: "Screen capture", Status: "fail", Detail: "ffmpeg not found", Fix: "Install ffmpeg from your distribution's packages."})
		} else {
			cs = append(cs, Check{Name: "Screen capture", Status: "ok", Detail: "ffmpeg x11grab"})
		}
	default:
		cs = append(cs, Check{Name: "Screen capture", Status: "fail", Detail: "no capture method for this session"})
	}

	if injErr != nil {
		cs = append(cs, Check{Name: "Touch, mouse and keyboard", Status: "warn", Detail: injErr.Error(),
			Fix: "Run: overspan install-udev   (or: sudo usermod -aG input $USER, then log out and in)"})
	} else {
		cs = append(cs, Check{Name: "Touch, mouse and keyboard", Status: "ok", Detail: "/dev/uinput is writable"})
	}

	cs = append(cs, usbCheck())
	cs = append(cs, cameraCheck())
	if _, err := exec.LookPath("adb"); err != nil {
		cs = append(cs, Check{Name: "USB through adb", Status: "ok", Detail: "optional, not installed: only needed to open the viewer in a phone's browser over USB"})
	} else {
		cs = append(cs, Check{Name: "USB through adb", Status: "ok", Detail: "adb found: devices with USB debugging on can also use their browser over the cable"})
	}

	if fw := firewallHint(); fw != "" {
		cs = append(cs, Check{Name: "Firewall", Status: "warn", Detail: "a firewall is active and may block viewers", Fix: fw})
	} else {
		cs = append(cs, Check{Name: "Firewall", Status: "ok", Detail: "no active firewall detected"})
	}
	return cs
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func firewallHint() string {
	if out, err := exec.Command("systemctl", "is-active", "firewalld").Output(); err == nil && strings.TrimSpace(string(out)) == "active" {
		return "sudo firewall-cmd --permanent --add-port=7940/tcp --add-port=7941/udp && sudo firewall-cmd --reload"
	}
	if out, err := exec.Command("systemctl", "is-active", "ufw").Output(); err == nil && strings.TrimSpace(string(out)) == "active" {
		return "sudo ufw allow 7940/tcp && sudo ufw allow 7941/udp   (7941/udp lets the Android app find this computer)"
	}
	return ""
}

// UdevUSBPath is where `overspan install-udev` puts UdevUSBRule.
const UdevUSBPath = "/etc/udev/rules.d/70-overspan-usb.rules"

// UdevUSBRule lets the logged-in user open Android devices, so Overspan can
// switch them into USB accessory mode and use them as screens. It matches
// known makers and the interfaces phones expose (MTP, PTP, adb, tethering);
// phones in accessory mode use Google's vendor ID, which is in the list.
func UdevUSBRule() string {
	ids := make([]string, len(aoa.AndroidVendors))
	for i, v := range aoa.AndroidVendors {
		ids[i] = fmt.Sprintf("%04x", v)
	}
	return "# Overspan: let the logged-in user use Android devices as screens over USB\n" +
		`SUBSYSTEM=="usb", ENV{DEVTYPE}=="usb_device", ATTR{idVendor}=="` + strings.Join(ids, "|") + `", TAG+="uaccess"` + "\n" +
		`SUBSYSTEM=="usb", ENV{DEVTYPE}=="usb_device", ENV{ID_USB_INTERFACES}=="*:060101:*|*:ffff00:*|*:ff4201:*|*:e00103:*", TAG+="uaccess"` + "\n"
}

// usbCheck reports whether phones on a cable can be used without adb.
func usbCheck() Check {
	const name = "USB cable (Android)"
	plugged, blocked := 0, ""
	for _, in := range aoa.Scan(aoa.SysfsRoot) {
		if !in.IsAccessory() && !in.LooksLikeAndroid() {
			continue
		}
		plugged++
		if !in.Writable() && blocked == "" {
			blocked = in.Model()
		}
	}
	_, ruleErr := os.Stat(UdevUSBPath)
	switch {
	case blocked != "":
		return Check{Name: name, Status: "warn", Detail: blocked + " is plugged in, but Overspan may not use it",
			Fix: "Run: overspan install-udev   (then plug the device in again)"}
	case plugged > 0:
		return Check{Name: name, Status: "ok", Detail: "Overspan can use the Android device on the cable: open the Overspan app on it"}
	case ruleErr == nil:
		return Check{Name: name, Status: "ok", Detail: "plug in an Android device that has the Overspan app"}
	default:
		return Check{Name: name, Status: "warn", Detail: "Overspan is not allowed to use Android devices on a cable yet",
			Fix: "Run: overspan install-udev   (once; also allows touch, mouse and keyboard)"}
	}
}

// cameraCheck reports whether devices can be used as webcams.
func cameraCheck() Check {
	const name = "Webcam (Android camera)"
	devs := vcam.List()
	if len(devs) == 0 {
		return Check{Name: name, Status: "warn", Detail: "no virtual camera (v4l2loopback): devices cannot be used as webcams",
			Fix: "Run: overspan install-camera"}
	}
	for _, d := range devs {
		if d.Busy {
			continue
		}
		if !vcam.Writable(d.Path) {
			return Check{Name: name, Status: "warn", Detail: "Overspan may not write to " + d.Path,
				Fix: "sudo usermod -aG video $USER, then log out and back in"}
		}
		return Check{Name: name, Status: "ok", Detail: fmt.Sprintf("“%s” (%s): pick it as the camera in your apps", d.Label, d.Path)}
	}
	return Check{Name: name, Status: "warn", Detail: "every virtual camera is in use by another program",
		Fix: "Close the other program, or add a device: options v4l2loopback devices=2"}
}

// Files `overspan install-camera` writes.
const (
	CameraModulesPath = "/etc/modules-load.d/overspan-camera.conf"
	CameraOptionsPath = "/etc/modprobe.d/overspan-camera.conf"
	CameraOptions     = `options v4l2loopback devices=1 card_label="Overspan Camera" exclusive_caps=1` + "\n"
)

// HasLoopbackOptions reports whether modprobe.d already configures
// v4l2loopback, set up by the person or another program: then
// install-camera leaves the options alone.
func HasLoopbackOptions() bool {
	for _, dir := range []string{"/etc/modprobe.d", "/usr/lib/modprobe.d", "/lib/modprobe.d"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.conf"))
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				continue
			}
			for _, line := range strings.Split(string(b), "\n") {
				if fs := strings.Fields(line); len(fs) >= 2 && fs[0] == "options" && fs[1] == "v4l2loopback" {
					return true
				}
			}
		}
	}
	return false
}

// LoopbackPackageHint names the package that provides v4l2loopback here.
func LoopbackPackageHint() string {
	b, _ := os.ReadFile("/etc/os-release")
	rel := strings.ToLower(string(b))
	has := func(id string) bool {
		for _, line := range strings.Split(rel, "\n") {
			if (strings.HasPrefix(line, "id=") || strings.HasPrefix(line, "id_like=")) && strings.Contains(line, id) {
				return true
			}
		}
		return false
	}
	switch {
	case has("arch"):
		return "sudo pacman -S v4l2loopback-dkms linux-headers   (or the v4l2loopback module built for your kernel)"
	case has("debian"), has("ubuntu"):
		return "sudo apt install v4l2loopback-dkms"
	case has("fedora"), has("rhel"):
		return "enable RPM Fusion, then: sudo dnf install akmod-v4l2loopback"
	case has("suse"):
		return "sudo zypper install v4l2loopback-kmp-default"
	case has("gentoo"):
		return "sudo emerge media-video/v4l2loopback"
	case has("nixos"):
		return "add boot.extraModulePackages = [ config.boot.kernelPackages.v4l2loopback ];"
	}
	return "install the v4l2loopback kernel module from your distribution's packages"
}
