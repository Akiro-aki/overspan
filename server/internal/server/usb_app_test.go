package server

import (
	"os"
	"path/filepath"
	"testing"

	"overspan/internal/aoa"
)

// Every phone is switched by itself, except one left alone; other devices
// are never touched, and a phone is not asked twice on one plug-in.
func TestEveryPhoneSwitchesByItself(t *testing.T) {
	sys, dev := t.TempDir(), t.TempDir()
	oldSys, oldDev := aoa.SysfsRoot, aoa.DevRoot
	aoa.SysfsRoot, aoa.DevRoot = sys, dev
	defer func() { aoa.SysfsRoot, aoa.DevRoot = oldSys, oldDev }()
	put := func(path, val string) {
		p := filepath.Join(sys, path)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(val+"\n"), 0o644)
	}
	device := func(name, vid, pid, devnum, serial string) {
		put(name+"/idVendor", vid)
		put(name+"/idProduct", pid)
		put(name+"/busnum", "1")
		put(name+"/devnum", devnum)
		put(name+"/serial", serial)
		// a writable node; it is a plain file, so the switch itself fails
		os.MkdirAll(filepath.Join(dev, "001"), 0o755)
		os.WriteFile(filepath.Join(dev, "001", "00"+devnum), nil, 0o600)
	}
	device("1-1", "04e8", "6860", "5", "PHONEA") // Samsung
	device("1-2", "18d1", "4ee1", "6", "PHONEB") // Pixel, left alone
	device("1-3", "04d9", "fc30", "7", "")       // a mouse

	s := &Server{settings: defaultSettings(), subs: map[chan struct{}]bool{}, cfgPath: filepath.Join(t.TempDir(), "c.json")}
	s.settings.USBSkip = []string{"PHONEB"}
	u := &usbLink{app: map[string]*appDev{}, adbDevs: map[string]*USBDevice{}}
	s.usb = u

	s.appScan(u)
	u.wg.Wait()
	s.mu.Lock()
	a, b := u.app["PHONEA"], u.app["PHONEB"]
	n := len(u.app)
	s.mu.Unlock()
	if n != 2 {
		t.Fatalf("listed %d devices, want the 2 phones", n)
	}
	if a.tried != "1-5" || a.State != "failed" || a.Detail != "This device does not support USB accessory mode." {
		t.Errorf("phone A was not switched by itself: tried %q, %s: %s", a.tried, a.State, a.Detail)
	}
	if b.tried != "" || b.State != "skipped" || !b.Skip {
		t.Errorf("phone B was left alone? tried %q, %s", b.tried, b.State)
	}

	// next scans: no second attempt on the same plug-in
	at := a.switchedAt
	s.appScan(u)
	u.wg.Wait()
	if a.State != "failed" || a.switchedAt != at {
		t.Errorf("phone A was asked again: %s", a.State)
	}

	// Connect on the left-alone phone takes it off the list and switches it
	if err := s.appConnect(b.ID); err != nil {
		t.Fatal(err)
	}
	u.wg.Wait()
	if b.Skip || len(s.settings.USBSkip) != 0 || b.tried != "1-6" {
		t.Errorf("Connect did not switch phone B: skip %v, list %v, tried %q", b.Skip, s.settings.USBSkip, b.tried)
	}
	// Leave alone puts it back
	if err := s.appSkip(a.ID); err != nil {
		t.Fatal(err)
	}
	s.appScan(u)
	if a.State != "skipped" || len(s.settings.USBSkip) != 1 {
		t.Errorf("Leave alone: %s, list %v", a.State, s.settings.USBSkip)
	}
}
