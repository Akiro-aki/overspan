package server

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"time"

	"overspan/internal/aoa"
)

// appDev is an Android device the Overspan app can use over the cable,
// before or after its switch into accessory mode (the key, its USB serial,
// stays the same across the switch).
type appDev struct {
	USBDevice
	info       aoa.Info
	tried      string    // the enumeration (bus-dev) a switch was already tried on
	switchedAt time.Time // when the last switch was sent
	retryAt    time.Time // earliest time to open the accessory again
	busy       bool      // a switch or a link goroutine owns the device
	dev        *aoa.Device
}

const (
	appSwitchGrace = 10 * time.Second // the phone leaves the bus and returns as an accessory
	noAccessFix    = "Run “overspan install-udev” once on this computer, then plug the device in again."
)

func enumKey(i aoa.Info) string { return fmt.Sprintf("%d-%d", i.Bus, i.Dev) }

// appScan finds phones on the cable: it switches every one into accessory
// mode, except those left alone from the dashboard, and starts a link for
// every phone already in accessory mode.
func (s *Server) appScan(u *usbLink) {
	infos := aoa.Scan(aoa.SysfsRoot)
	changed := false
	var unplugged []string
	s.mu.Lock()
	defer func() {
		s.mu.Unlock()
		for _, m := range unplugged {
			s.logf("info", "%s unplugged from USB", m)
		}
		if changed {
			s.notify()
		}
	}()
	skip := s.settings.USBSkip
	viaADB := u.adbReady()
	seen := map[string]bool{}
	for _, in := range infos {
		acc := in.IsAccessory()
		if !acc && !in.LooksLikeAndroid() {
			continue
		}
		key := in.Key()
		if !acc && viaADB[in.Serial] {
			continue // adb links this one already
		}
		seen[key] = true
		d := u.app[key]
		if d == nil {
			d = &appDev{USBDevice: USBDevice{ID: "app-" + key, Serial: in.Serial, Via: "app", Model: in.Model()}}
			u.app[key] = d
			changed = true
		}
		before := d.USBDevice
		if !acc || d.Model == "" {
			d.Model = in.Model() // in accessory mode some phones report generic names
		}
		d.Skip = slices.Contains(skip, key)
		d.info = in
		switch {
		case d.busy:
		case d.Skip:
			d.State, d.Detail = "skipped", "Left alone, so it stays free for file transfer. Click Connect to use it as a screen."
			if acc {
				d.Detail = "Left alone. Unplug it to use it for file transfer, or click Connect to use it as a screen."
			}
		case acc:
			if !in.Writable() {
				d.State, d.Detail = "noaccess", "Overspan may not use this USB device yet. "+noAccessFix
			} else if time.Now().After(d.retryAt) {
				d.busy = true
				u.wg.Add(1)
				go s.appLink(u, d, in)
			}
		case d.State == "switching" && time.Since(d.switchedAt) < appSwitchGrace:
		case !in.Writable():
			d.State, d.Detail = "noaccess", "Overspan may not switch this device to USB mode yet. "+noAccessFix
		case d.tried == enumKey(in):
			if d.State == "switching" { // never came back as an accessory
				d.State, d.Detail = "failed", "The device did not switch to USB accessory mode. Unplug it and try again."
			}
		default:
			s.appSwitchLocked(u, d)
		}
		if d.USBDevice != before {
			changed = true
		}
	}
	for k, d := range u.app {
		if seen[k] || d.busy || (d.State == "switching" && time.Since(d.switchedAt) < appSwitchGrace) {
			continue
		}
		if d.State == "ready" || d.State == "waiting" {
			unplugged = append(unplugged, d.Model)
		}
		delete(u.app, k)
		changed = true
	}
}

// appSwitchLocked asks a phone to switch into accessory mode, in the
// background. Called with s.mu held.
func (s *Server) appSwitchLocked(u *usbLink, d *appDev) {
	in := d.info
	d.tried = enumKey(in)
	d.busy = true
	d.State, d.Detail = "switching", "Switching to USB accessory mode…"
	u.wg.Add(1)
	go func() {
		defer u.wg.Done()
		err := aoa.Switch(in, aoa.Overspan)
		s.mu.Lock()
		d.busy = false
		if err != nil {
			d.State, d.Detail = "failed", err.Error()
			if errors.Is(err, aoa.ErrNotAccessory) {
				d.Detail = "This device does not support USB accessory mode."
			}
		} else {
			d.switchedAt = time.Now()
		}
		s.mu.Unlock()
		if err != nil {
			s.logf("warn", "USB: could not switch %s: %v", d.Model, err)
		}
		s.notify()
	}()
}

// appLink runs one phone in accessory mode until it is unplugged, the app
// lets go, or USB is turned off.
func (s *Server) appLink(u *usbLink, d *appDev, in aoa.Info) {
	defer u.wg.Done()
	dev, err := aoa.OpenAccessory(in)
	s.mu.Lock()
	if err != nil {
		d.busy, d.retryAt = false, time.Now().Add(3*time.Second)
		d.State, d.Detail = "failed", err.Error()
		s.mu.Unlock()
		s.notify()
		return
	}
	d.dev = dev
	d.State, d.Detail = "waiting", "Open the Overspan app on the device and let it use this USB connection."
	s.mu.Unlock()
	s.notify()

	linked := false
	err = aoa.Serve(dev, s.usbDial(u), func() {
		linked = true
		s.mu.Lock()
		d.State, d.Detail = "ready", ""
		s.mu.Unlock()
		s.logf("info", "%s linked over USB: open Overspan on it", d.Model)
	})
	dev.Close()
	s.mu.Lock()
	d.dev, d.busy, d.retryAt = nil, false, time.Now().Add(2*time.Second)
	if d.State == "ready" || d.State == "waiting" {
		d.State, d.Detail = "waiting", "Open the Overspan app on the device and let it use this USB connection."
	}
	s.mu.Unlock()
	if linked {
		s.logf("info", "USB link to %s ended: %v", d.Model, err)
	}
	s.notify()
}

// appDrop ends every link. The phones stay in accessory mode until they are
// unplugged.
func (s *Server) appDrop(u *usbLink) {
	s.mu.Lock()
	devs := u.app
	u.app = map[string]*appDev{}
	s.mu.Unlock()
	for _, d := range devs {
		s.mu.Lock()
		dev := d.dev
		s.mu.Unlock()
		if dev != nil {
			dev.Close()
		}
	}
	if len(devs) > 0 {
		s.notify()
	}
}

func (s *Server) appByID(id string) *appDev {
	if s.usb == nil {
		return nil
	}
	for _, d := range s.usb.app {
		if d.ID == id {
			return d
		}
	}
	return nil
}

// appConnect is the dashboard's Connect button on a phone left alone, or
// one whose switch failed: it takes the phone off the left-alone list and
// switches it now.
func (s *Server) appConnect(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.appByID(id)
	switch {
	case d == nil:
		return errors.New("that device is no longer plugged in")
	case !s.settings.USB:
		return errors.New("USB connections are turned off")
	}
	if d.Skip {
		key := d.info.Key()
		s.settings.USBSkip = slices.DeleteFunc(s.settings.USBSkip, func(v string) bool { return v == key })
		saveSettings(s.cfgPath, s.settings)
		d.Skip = false
	}
	switch {
	case d.busy || d.State == "switching" || d.State == "waiting" || d.State == "ready":
		return nil // already on its way
	case !d.info.Writable():
		return errors.New(noAccessFix)
	case d.info.IsAccessory():
		d.State, d.retryAt = "", time.Time{} // the next scan opens it
		return nil
	}
	s.appSwitchLocked(s.usb, d)
	return nil
}

// appSkip is the dashboard's Leave alone button: the phone is not switched
// to accessory mode any more (so it stays free for file transfer), and an
// open link to it ends.
func (s *Server) appSkip(id string) error {
	s.mu.Lock()
	d := s.appByID(id)
	if d == nil {
		s.mu.Unlock()
		return errors.New("that device is no longer plugged in")
	}
	key := d.info.Key()
	if !slices.Contains(s.settings.USBSkip, key) {
		s.settings.USBSkip = append(s.settings.USBSkip, key)
	}
	err := saveSettings(s.cfgPath, s.settings)
	d.Skip = true
	dev := d.dev
	s.mu.Unlock()
	if dev != nil {
		dev.Close()
	}
	s.notify()
	return err
}

// serveTestLinks accepts TCP connections on a loopback address and treats
// each as a phone in accessory mode, so the app's link code can be tested
// without a USB cable (OVERSPAN_USB_TEST_LISTEN).
func (s *Server) serveTestLinks(u *usbLink, addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	if !ln.Addr().(*net.TCPAddr).IP.IsLoopback() {
		ln.Close()
		return errors.New("OVERSPAN_USB_TEST_LISTEN must be a loopback address")
	}
	s.logf("warn", "USB test links accepted on %s", ln.Addr())
	go func() {
		<-u.stop
		ln.Close()
	}()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				d := &appDev{USBDevice: USBDevice{ID: "app-test-" + c.RemoteAddr().String(), Via: "app", Model: "Test link", State: "waiting"}, busy: true}
				s.mu.Lock()
				u.app[d.ID] = d
				s.mu.Unlock()
				err := aoa.Serve(c, s.usbDial(u), func() {
					s.mu.Lock()
					d.State = "ready"
					s.mu.Unlock()
					s.logf("info", "USB test link ready")
					s.notify()
				})
				c.Close()
				s.mu.Lock()
				delete(u.app, d.ID)
				s.mu.Unlock()
				s.logf("info", "USB test link ended: %v", err)
				s.notify()
			}()
		}
	}()
	return nil
}
