//go:build linux

package aoa

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// SysfsRoot is where the kernel lists USB devices, and DevRoot holds their
// usbfs nodes. Tests point them at fake trees.
var (
	SysfsRoot = "/sys/bus/usb/devices"
	DevRoot   = "/dev/bus/usb"
)

// Info describes one USB device, read from sysfs.
type Info struct {
	Name         string // sysfs name, like 3-2.1
	Bus, Dev     int
	Vendor       uint16
	Product      uint16
	Class        uint8
	Manufacturer string
	ProductName  string
	Serial       string
	Ifaces       []Iface
}

// Iface is one interface of the active configuration.
type Iface struct {
	Number           int
	Class, Sub, Prot uint8
	BulkIn, BulkOut  uint8 // endpoint addresses, 0 when absent
}

// Path is the usbfs node.
func (i Info) Path() string { return fmt.Sprintf("%s/%03d/%03d", DevRoot, i.Bus, i.Dev) }

// Key is stable across the switch into accessory mode: Android keeps its USB
// serial number. Devices without one fall back to their port.
func (i Info) Key() string {
	if i.Serial != "" {
		return i.Serial
	}
	return "port-" + i.Name
}

// Model is a name to show people.
func (i Info) Model() string {
	m := strings.TrimSpace(i.Manufacturer + " " + i.ProductName)
	if m == "" {
		return fmt.Sprintf("USB device %04x:%04x", i.Vendor, i.Product)
	}
	return m
}

// Writable reports whether this user may open the node for transfers.
func (i Info) Writable() bool { return syscall.Access(i.Path(), 2 /* W_OK */) == nil }

// GoogleVendor is the vendor ID every phone uses in accessory mode.
const GoogleVendor = 0x18d1

// IsAccessory reports a phone already in accessory mode (with or without
// adb, audio).
func (i Info) IsAccessory() bool {
	return i.Vendor == GoogleVendor && i.Product >= 0x2d00 && i.Product <= 0x2d05
}

// AndroidVendors are USB vendor IDs of Android phone and tablet makers. The
// udev rule written by `overspan install-udev` lists the same IDs.
var AndroidVendors = []uint16{
	0x18d1, // Google
	0x04e8, // Samsung
	0x2717, // Xiaomi
	0x2a70, // OnePlus
	0x22b8, // Motorola
	0x12d1, // Huawei
	0x339b, // Honor
	0x22d9, // OPPO, realme
	0x2d95, // vivo
	0x0fce, // Sony
	0x1004, // LG
	0x0bb4, // HTC
	0x2e04, // HMD (Nokia)
	0x0b05, // ASUS
	0x17ef, // Lenovo
	0x19d2, // ZTE
	0x2ae5, // Fairphone
	0x1949, // Amazon
	0x0e8d, // MediaTek reference devices
	0x05c6, // Qualcomm reference devices
}

// LooksLikeAndroid guesses whether a device is an Android phone or tablet
// that is not in accessory mode yet: a known maker, or an interface phones
// expose (MTP, PTP, adb, USB tethering). A guess is enough: the switch asks
// the device first and stops if it does not speak the accessory protocol.
func (i Info) LooksLikeAndroid() bool {
	if i.IsAccessory() || i.Class == 0x09 /* hub */ {
		return false
	}
	for _, v := range AndroidVendors {
		if i.Vendor == v {
			return true
		}
	}
	for _, f := range i.Ifaces {
		switch [3]uint8{f.Class, f.Sub, f.Prot} {
		case [3]uint8{0x06, 0x01, 0x01}, // still image: PTP / MTP
			[3]uint8{0xff, 0xff, 0x00}, // MTP as Android reports it
			[3]uint8{0xff, 0x42, 0x01}, // adb
			[3]uint8{0xe0, 0x01, 0x03}: // RNDIS tethering
			return true
		}
	}
	return false
}

// Scan lists the USB devices under root (normally SysfsRoot).
func Scan(root string) []Info {
	ents, _ := os.ReadDir(root)
	var out []Info
	for _, e := range ents {
		name := e.Name()
		if strings.Contains(name, ":") || strings.HasPrefix(name, "usb") {
			continue // interfaces and root hubs
		}
		dir := filepath.Join(root, name)
		vid, err1 := strconv.ParseUint(read(dir, "idVendor"), 16, 16)
		pid, err2 := strconv.ParseUint(read(dir, "idProduct"), 16, 16)
		bus, err3 := strconv.Atoi(read(dir, "busnum"))
		dev, err4 := strconv.Atoi(read(dir, "devnum"))
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			continue
		}
		cls, _ := strconv.ParseUint(read(dir, "bDeviceClass"), 16, 8)
		info := Info{Name: name, Bus: bus, Dev: dev, Vendor: uint16(vid), Product: uint16(pid), Class: uint8(cls),
			Manufacturer: read(dir, "manufacturer"), ProductName: read(dir, "product"), Serial: read(dir, "serial")}
		subs, _ := os.ReadDir(dir)
		for _, s := range subs {
			if !strings.HasPrefix(s.Name(), name+":") {
				continue
			}
			idir := filepath.Join(dir, s.Name())
			num, err := strconv.ParseUint(read(idir, "bInterfaceNumber"), 16, 8)
			if err != nil {
				continue
			}
			c, _ := strconv.ParseUint(read(idir, "bInterfaceClass"), 16, 8)
			sc, _ := strconv.ParseUint(read(idir, "bInterfaceSubClass"), 16, 8)
			p, _ := strconv.ParseUint(read(idir, "bInterfaceProtocol"), 16, 8)
			f := Iface{Number: int(num), Class: uint8(c), Sub: uint8(sc), Prot: uint8(p)}
			eps, _ := filepath.Glob(filepath.Join(idir, "ep_*"))
			for _, ep := range eps {
				if read(ep, "type") != "Bulk" {
					continue
				}
				a, err := strconv.ParseUint(read(ep, "bEndpointAddress"), 16, 8)
				if err != nil {
					continue
				}
				if a&0x80 != 0 {
					f.BulkIn = uint8(a)
				} else {
					f.BulkOut = uint8(a)
				}
			}
			info.Ifaces = append(info.Ifaces, f)
		}
		out = append(out, info)
	}
	return out
}

func read(dir, file string) string {
	b, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// Strings identify the accessory to the phone. Android matches Manufacturer
// and Model against the app's accessory filter, shows Description in its
// prompt and offers URI when no app matches.
type Strings struct {
	Manufacturer, Model, Description, Version, URI, Serial string
}

// Overspan is what the Overspan app's accessory filter expects.
var Overspan = Strings{
	Manufacturer: "Overspan",
	Model:        "Overspan Viewer",
	Description:  "Use this device as a screen for your computer",
	Version:      "1",
	URI:          "https://github.com/Akiro-aki/overspan",
	Serial:       "1",
}

// ErrNotAccessory means the device does not speak the accessory protocol.
var ErrNotAccessory = errors.New("not an Android device, or it cannot use USB accessory mode")

// Switch asks a phone to re-enumerate in accessory mode. It disappears from
// the bus and comes back as a Google 2d00/2d01 device a moment later.
func Switch(info Info, s Strings) error {
	d, err := Open(info.Path())
	if err != nil {
		return err
	}
	defer d.Close()
	const timeout = time.Second
	var ver [2]byte
	if n, err := d.Control(0xc0, 51, 0, 0, ver[:], timeout); err != nil || n != 2 || ver[0]|ver[1] == 0 {
		return ErrNotAccessory
	}
	for i, str := range []string{s.Manufacturer, s.Model, s.Description, s.Version, s.URI, s.Serial} {
		if _, err := d.Control(0x40, 52, 0, uint16(i), append([]byte(str), 0), timeout); err != nil {
			return fmt.Errorf("sending accessory details: %w", err)
		}
	}
	if _, err := d.Control(0x40, 53, 0, 0, nil, timeout); err != nil {
		return fmt.Errorf("starting accessory mode: %w", err)
	}
	return nil
}

// OpenAccessory opens a phone in accessory mode and claims its accessory
// interface (always interface 0).
func OpenAccessory(info Info) (*Device, error) {
	var f *Iface
	for i := range info.Ifaces {
		if info.Ifaces[i].Number == 0 {
			f = &info.Ifaces[i]
		}
	}
	if f == nil || f.BulkIn == 0 || f.BulkOut == 0 {
		return nil, errors.New("the accessory interface has no bulk endpoints")
	}
	d, err := Open(info.Path())
	if err != nil {
		return nil, err
	}
	if err := d.Claim(0, f.BulkIn&0x7f, f.BulkOut); err != nil {
		d.Close()
		return nil, fmt.Errorf("claiming the accessory interface: %w", err)
	}
	return d, nil
}
