package server

import (
	"bufio"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// usbDevicePort is the port the adb tunnel opens on the device. It stays
// 7940 whatever --port says, because that is where the app and the
// dashboard's instructions look.
const usbDevicePort = 7940

// usbVerifyEvery is how often a working tunnel is checked again, so one lost
// to an adb server restart comes back by itself.
const usbVerifyEvery = 10 * time.Second

func adb(timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "adb", args...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if i := strings.LastIndexByte(msg, '\n'); i >= 0 {
			msg = msg[i+1:]
		}
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("%s", strings.TrimPrefix(msg, "adb: error: "))
	}
	return string(out), nil
}

// parseADBDevices reads `adb devices -l`.
func parseADBDevices(out string) []USBDevice {
	var list []USBDevice
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 || strings.HasPrefix(f[0], "*") || f[0] == "List" {
			continue
		}
		d := USBDevice{ID: "adb-" + f[0], Serial: f[0], Via: "adb", State: f[1]}
		for _, kv := range f[2:] {
			if m, ok := strings.CutPrefix(kv, "model:"); ok {
				d.Model = strings.ReplaceAll(m, "_", " ")
			}
		}
		if d.Model == "" {
			d.Model = d.Serial
		}
		switch d.State {
		case "device":
			d.State = "ready"
		case "unauthorized":
			d.Detail = "Allow USB debugging on the device."
		default:
			d.Detail = "adb reports it as " + d.State + "."
			d.State = "offline"
		}
		list = append(list, d)
	}
	return list
}

func (s *Server) adbScan(u *usbLink) {
	out, err := adb(5*time.Second, "devices", "-l")
	var seen []USBDevice
	if err == nil {
		seen = parseADBDevices(out)
	}
	tunnel := fmt.Sprintf("tcp:%d", usbDevicePort)
	target := fmt.Sprintf("tcp:%d", u.port)
	changed := false
	now := time.Now()
	s.mu.Lock()
	gone := map[string]bool{}
	old := map[string]USBDevice{}
	for k, d := range u.adbDevs {
		gone[k] = true
		old[k] = *d
	}
	s.mu.Unlock()
	for i := range seen {
		d := &seen[i]
		delete(gone, d.Serial)
		o, had := old[d.Serial]
		if d.State == "ready" {
			wasReady := had && o.State == "ready"
			if wasReady && now.Sub(u.verified[d.Serial]) < usbVerifyEvery {
				continue // still good: nothing to do
			}
			if wasReady {
				if list, err := adb(5*time.Second, "-s", d.Serial, "reverse", "--list"); err == nil && strings.Contains(list, tunnel+" "+target) {
					u.verified[d.Serial] = now
					continue
				}
			}
			if _, err := adb(5*time.Second, "-s", d.Serial, "reverse", tunnel, target); err != nil {
				d.State, d.Detail = "failed", "Could not link the device: "+err.Error()
			} else {
				u.verified[d.Serial] = now
				if !wasReady {
					s.logf("info", "%s linked over USB through adb", d.Model)
				}
			}
		}
		if !had || o != *d {
			changed = true
			if d.State != "ready" && (!had || o.State != d.State) {
				s.logf("warn", "USB device %s: %s", d.Model, d.Detail)
			}
		}
		dc := *d
		s.mu.Lock()
		u.adbDevs[d.Serial] = &dc
		s.mu.Unlock()
	}
	for k := range gone {
		if old[k].State == "ready" {
			s.logf("info", "%s unplugged from USB", old[k].Model)
		}
		s.mu.Lock()
		delete(u.adbDevs, k)
		s.mu.Unlock()
		delete(u.verified, k)
		changed = true
	}
	if changed {
		s.notify()
	}
}

// adbReady lists serials adb has a working tunnel for. Called with s.mu held.
func (u *usbLink) adbReady() map[string]bool {
	m := map[string]bool{}
	for k, d := range u.adbDevs {
		if d.State == "ready" {
			m[k] = true
		}
	}
	return m
}

// adbDrop removes the tunnels and forgets the devices.
func (s *Server) adbDrop(u *usbLink) {
	s.mu.Lock()
	devs := u.adbDevs
	u.adbDevs = map[string]*USBDevice{}
	s.mu.Unlock()
	tunnel := fmt.Sprintf("tcp:%d", usbDevicePort)
	for serial, d := range devs {
		if d.State == "ready" {
			adb(3*time.Second, "-s", serial, "reverse", "--remove", tunnel)
		}
	}
	u.verified = map[string]time.Time{}
	if len(devs) > 0 {
		s.notify()
	}
}
