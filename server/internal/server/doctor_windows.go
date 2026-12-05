package server

import (
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"unsafe"

	"overspan/internal/capture"
	"overspan/internal/input"
	"overspan/internal/vcam"
	"overspan/internal/vdisplay"
	"overspan/internal/win32"
)

// VDDURL is where the Virtual Display Driver, which adds extra monitors on
// Windows, comes from.
const VDDURL = "https://github.com/VirtualDrivers/Virtual-Display-Driver/releases"

// FirewallRule is the name of the rule `overspan install-firewall` adds.
const FirewallRule = "Overspan"

var (
	rtlGetVersion    = win32.NewProc(syscall.NewLazyDLL("ntdll.dll"), "RtlGetVersion")
	getSystemMetrics = win32.NewProc(win32.User32, "GetSystemMetrics")
)

// RunDoctor is shared by the dashboard and `overspan doctor`.
func RunDoctor(b vdisplay.Backend, note string, injErr error) []Check {
	var cs []Check
	sess := windowsVersion()
	remote := getSystemMetrics.Call(0x1000) != 0 // SM_REMOTESESSION
	if remote {
		sess += " / remote desktop session"
	}
	cs = append(cs, Check{Name: "Session", Status: "ok", Detail: sess})

	if b.CanCreate() {
		cs = append(cs, Check{Name: "Virtual monitors", Status: "ok", Detail: b.Name() + ": " + note})
	} else {
		cs = append(cs, Check{Name: "Virtual monitors", Status: "warn", Detail: b.Name() + ": " + note,
			Fix: "Install the Virtual Display Driver for extra monitors: " + VDDURL + ". Same picture works without it."})
	}

	outs, err := b.Outputs()
	switch {
	case err != nil:
		cs = append(cs, Check{Name: "Screen capture", Status: "fail", Detail: err.Error()})
	default:
		c, err := capture.Open(b.Capture(), outs[0], 30, false)
		if err != nil {
			cs = append(cs, Check{Name: "Screen capture", Status: "fail", Detail: err.Error()})
			break
		}
		method := capture.Method(c)
		c.Close()
		names := make([]string, 0, len(outs))
		for _, o := range outs {
			names = append(names, fmt.Sprintf("%s %d×%d", o.Name, o.PxW, o.PxH))
		}
		cs = append(cs, Check{Name: "Screen capture", Status: "ok", Detail: method + ", monitors: " + strings.Join(names, ", ")})
	}

	if injErr != nil {
		cs = append(cs, Check{Name: "Touch, mouse and keyboard", Status: "fail", Detail: injErr.Error()})
	} else {
		detail := "SendInput"
		if input.PenAvailable() {
			detail += ", and a synthetic pen with pressure and tilt"
		}
		cs = append(cs, Check{Name: "Touch, mouse and keyboard", Status: "ok", Detail: detail +
			". Windows of programs running as administrator ignore it unless Overspan runs as administrator too."})
	}

	cs = append(cs, Check{Name: "USB cable (Android)", Status: "ok",
		Detail: "on Windows, devices on a cable connect through adb: turn on USB debugging on the device"})
	cs = append(cs, adbCheck())
	cs = append(cs, cameraCheck())

	if exec.Command("netsh", "advfirewall", "firewall", "show", "rule", "name="+FirewallRule).Run() == nil {
		cs = append(cs, Check{Name: "Firewall", Status: "ok", Detail: "the “" + FirewallRule + "” rule lets viewers in"})
	} else {
		cs = append(cs, Check{Name: "Firewall", Status: "warn", Detail: "Windows Firewall may block viewers (unless you allowed Overspan when Windows asked)",
			Fix: "Run: overspan install-firewall   (asks for administrator; opens TCP 7940 and UDP 7941 on private networks)"})
	}
	return cs
}

// cameraCheck reports whether devices can be used as webcams.
func cameraCheck() Check {
	const name = "Webcam (Android camera)"
	devs := vcam.List()
	switch {
	case len(devs) == 0:
		return Check{Name: name, Status: "warn", Detail: "no virtual camera: devices cannot be used as webcams",
			Fix: "Install OBS Studio (obsproject.com): it brings the OBS Virtual Camera. OBS itself need not run."}
	case devs[0].Busy:
		return Check{Name: name, Status: "warn", Detail: "OBS is using its virtual camera now",
			Fix: "Stop the virtual camera in OBS, then connect the device as a webcam."}
	}
	return Check{Name: name, Status: "ok", Detail: "“" + devs[0].Label + "”: pick it as the camera in your apps"}
}

func windowsVersion() string {
	v := struct {
		size, major, minor, build, platform uint32
		csd                                 [128]uint16
	}{}
	v.size = uint32(unsafe.Sizeof(v))
	if rtlGetVersion.Call(win32.P(&v)) != 0 {
		return "Windows"
	}
	name := "Windows 10"
	if v.major == 10 && v.build >= 22000 {
		name = "Windows 11"
	} else if v.major != 10 {
		name = fmt.Sprintf("Windows %d.%d", v.major, v.minor)
	}
	return fmt.Sprintf("%s (build %d)", name, v.build)
}
