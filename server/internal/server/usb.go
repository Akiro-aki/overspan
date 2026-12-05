package server

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"overspan/internal/aoa"
)

// USB connections reach a loopback-only listener that serves the viewer and
// nothing else. Tunnelled connections arrive from 127.0.0.1, which the
// dashboard trusts, so they must never reach the main listener.
//
// Two ways lead there:
//   - The Overspan app (usb_app.go): the computer switches the phone into USB
//     accessory mode and carries the app's connections over the cable. Needs
//     nothing on the phone but the app, and no adb on the computer.
//   - adb (usb_adb.go): for devices with USB debugging on, `adb reverse`
//     makes the device's own localhost:7940 lead here, so its browser works.

// USBDevice is one Android device on a USB cable, as the dashboard shows it.
type USBDevice struct {
	ID     string `json:"id"`
	Serial string `json:"serial"`
	Model  string `json:"model"`
	Via    string `json:"via"`   // app | adb
	State  string `json:"state"` // app: skipped | noaccess | switching | waiting | ready | failed; adb: ready | unauthorized | offline | failed
	Detail string `json:"detail,omitempty"`
	Skip   bool   `json:"skip,omitempty"` // left alone: not switched to accessory mode
}

// USBState is the dashboard's view of USB connections.
type USBState struct {
	On      bool        `json:"on"`  // the setting
	Adb     bool        `json:"adb"` // adb is installed
	Devices []USBDevice `json:"devices"`
}

// usbLink is the USB state. Its maps are only written with s.mu held.
type usbLink struct {
	port int // the viewer listener the links end at
	srv  *http.Server
	stop chan struct{}
	done chan struct{}
	wg   sync.WaitGroup // app links and switches in flight

	adb      bool
	adbDevs  map[string]*USBDevice // by adb serial
	verified map[string]time.Time  // loop-only
	app      map[string]*appDev    // by aoa.Info.Key()
}

// ServeUSB starts the viewer listener for USB links and the loop that finds
// devices on the cable.
func (s *Server) ServeUSB() error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	u := &usbLink{
		port:     ln.Addr().(*net.TCPAddr).Port,
		srv:      &http.Server{Handler: s.ViewerHandler(), ReadHeaderTimeout: 10 * time.Second},
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
		adbDevs:  map[string]*USBDevice{},
		verified: map[string]time.Time{},
		app:      map[string]*appDev{},
	}
	s.mu.Lock()
	s.usb = u
	s.mu.Unlock()
	go u.srv.Serve(ln)
	if addr := os.Getenv("OVERSPAN_USB_TEST_LISTEN"); addr != "" {
		if err := s.serveTestLinks(u, addr); err != nil {
			return err
		}
	}
	go s.usbLoop(u)
	return nil
}

// isUSB reports whether a request came through a USB link.
func (s *Server) isUSB(r *http.Request) bool {
	s.mu.Lock()
	u := s.usb
	s.mu.Unlock()
	if u == nil {
		return false
	}
	la, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	return ok && la.Port == u.port && la.IP.IsLoopback()
}

func (s *Server) usbDial(u *usbLink) func() (net.Conn, error) {
	return func() (net.Conn, error) {
		return net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", u.port), 3*time.Second)
	}
}

func (s *Server) usbLoop(u *usbLink) {
	defer close(u.done)
	for {
		s.usbScan(u)
		select {
		case <-u.stop:
			return
		case <-time.After(1500 * time.Millisecond):
		}
	}
}

func (s *Server) usbScan(u *usbLink) {
	s.mu.Lock()
	on := s.settings.USB
	s.mu.Unlock()
	_, err := exec.LookPath("adb")
	hasADB := err == nil
	s.mu.Lock()
	if u.adb != hasADB {
		u.adb = hasADB
		defer s.notify()
	}
	s.mu.Unlock()
	if !on {
		s.usbDrop(u)
		return
	}
	if hasADB {
		s.adbScan(u)
	} else {
		s.adbDrop(u)
	}
	s.appScan(u)
}

// closeUSB ends every link, removes the adb tunnels and stops the listener.
func (s *Server) closeUSB() {
	s.mu.Lock()
	u := s.usb
	s.mu.Unlock()
	if u == nil {
		return
	}
	close(u.stop)
	<-u.done
	s.usbDrop(u)
	done := make(chan struct{})
	go func() { u.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
	u.srv.Close()
}

func (s *Server) usbDrop(u *usbLink) {
	s.adbDrop(u)
	s.appDrop(u)
}

// usbState is called with s.mu held.
func (s *Server) usbState() USBState {
	st := USBState{On: s.settings.USB, Devices: []USBDevice{}}
	u := s.usb
	if u == nil {
		return st
	}
	st.Adb = u.adb
	for _, d := range u.app {
		st.Devices = append(st.Devices, d.USBDevice)
	}
	for _, d := range u.adbDevs {
		st.Devices = append(st.Devices, *d)
	}
	slices.SortFunc(st.Devices, func(a, b USBDevice) int { return strings.Compare(a.ID, b.ID) })
	return st
}

// handleUSBAction serves the dashboard's buttons on a USB device.
func (s *Server) handleUSBAction(w http.ResponseWriter, r *http.Request) {
	var err error
	switch r.PathValue("action") {
	case "connect":
		err = s.appConnect(r.PathValue("id"))
	case "skip":
		err = s.appSkip(r.PathValue("id"))
	default:
		http.Error(w, "unknown action", 400)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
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
