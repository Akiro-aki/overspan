// Package aoa connects to Android phones over a USB cable without adb, using
// the Android Open Accessory protocol: the computer asks the phone to switch
// into accessory mode, Android offers to open the Overspan app, and the two
// then share a pair of USB bulk pipes. It talks to the kernel's usbfs
// (/dev/bus/usb) directly, so it needs no libusb and no cgo.
package aoa

import (
	"errors"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// usbfs ioctls, from <linux/usbdevice_fs.h>. The generic _IOC encoding holds
// on every architecture Overspan builds for (amd64, arm64, 386, arm, riscv64).
const (
	iocNone  = 0
	iocWrite = 1
	iocRead  = 2
)

func ioc(dir, nr, size uintptr) uintptr { return dir<<30 | size<<16 | uintptr('U')<<8 | nr }

// struct usbdevfs_ctrltransfer
type ctrlTransfer struct {
	RequestType uint8
	Request     uint8
	Value       uint16
	Index       uint16
	Length      uint16
	Timeout     uint32 // ms
	Data        uintptr
}

// struct usbdevfs_bulktransfer
type bulkTransfer struct {
	Ep      uint32
	Len     uint32
	Timeout uint32 // ms
	Data    uintptr
}

// struct usbdevfs_urb (without the trailing iso descriptors)
type urb struct {
	Type         uint8
	Endpoint     uint8
	Status       int32
	Flags        uint32
	Buffer       uintptr
	BufferLength int32
	ActualLength int32
	StartFrame   int32
	NumPackets   int32 // union with stream_id
	ErrorCount   int32
	Signr        uint32
	UserContext  uintptr
}

var (
	ioctlControl    = ioc(iocRead|iocWrite, 0, unsafe.Sizeof(ctrlTransfer{}))
	ioctlBulk       = ioc(iocRead|iocWrite, 2, unsafe.Sizeof(bulkTransfer{}))
	ioctlSubmitURB  = ioc(iocRead, 10, unsafe.Sizeof(urb{}))
	ioctlDiscardURB = ioc(iocNone, 11, 0)
	ioctlReapURB    = ioc(iocWrite, 12, unsafe.Sizeof(uintptr(0)))
	ioctlClaim      = ioc(iocRead, 15, 4)
	ioctlRelease    = ioc(iocRead, 16, 4)
)

const urbTypeBulk = 3

// Transfers stay at or below 16 KiB, the accessory driver's buffer on the
// phone. Every transfer must also end with a short packet, or the other side
// waits for more: a length that is a multiple of the packet size (64 at full
// speed, 512 at high, 1024 at super speed) is cut one byte short.
const (
	maxTransfer = 16384
	packetAlign = 64
)

// chunk returns how many of n bytes to send in the next transfer.
func chunk(n int) int {
	c := min(n, maxTransfer-1)
	if c%packetAlign == 0 {
		c--
	}
	return c
}

// Kernel-visible memory lives in an anonymous mapping, out of the Go heap, so
// the kernel can hold a pointer to it while a transfer is in flight.
const (
	memCtrl  = 0
	memURB   = 4096
	memReap  = memURB + 128
	memIn    = 8192
	memOut   = memIn + maxTransfer
	memTotal = memOut + maxTransfer
)

// Device is an open usbfs device node.
type Device struct {
	fd     int
	mem    []byte
	epIn   uint8
	epOut  uint8
	iface  int
	claimd bool

	rmu     sync.Mutex
	wmu     sync.Mutex
	pending []byte // received but not yet read
	closed  atomic.Bool
	once    sync.Once
}

// Open opens /dev/bus/usb/BBB/DDD for control transfers.
func Open(path string) (*Device, error) {
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	mem, err := syscall.Mmap(-1, 0, memTotal, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	if err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return &Device{fd: fd, mem: mem, iface: -1}, nil
}

func (d *Device) addr(off int) uintptr { return uintptr(unsafe.Pointer(&d.mem[off])) }

func (d *Device) ioctl(req, arg uintptr) (int, error) {
	for {
		r, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(d.fd), req, arg)
		if e == syscall.EINTR {
			continue
		}
		if e != 0 {
			return int(r), e
		}
		return int(r), nil
	}
}

// Control runs a control transfer. Bit 7 of reqType picks the direction:
// set, it reads into data; clear, it sends data.
func (d *Device) Control(reqType, req uint8, value, index uint16, data []byte, timeout time.Duration) (int, error) {
	if len(data) > memURB-memCtrl {
		return 0, errors.New("control transfer too long")
	}
	in := reqType&0x80 != 0
	if !in {
		copy(d.mem[memCtrl:], data)
	}
	ct := ctrlTransfer{RequestType: reqType, Request: req, Value: value, Index: index,
		Length: uint16(len(data)), Timeout: uint32(timeout.Milliseconds()), Data: d.addr(memCtrl)}
	n, err := d.ioctl(ioctlControl, uintptr(unsafe.Pointer(&ct)))
	if err != nil {
		return 0, err
	}
	if in {
		copy(data, d.mem[memCtrl:memCtrl+n])
	}
	return n, nil
}

// Claim takes an interface and sets the bulk endpoints Read and Write use.
func (d *Device) Claim(iface int, epIn, epOut uint8) error {
	n := uint32(iface)
	if _, err := d.ioctl(ioctlClaim, uintptr(unsafe.Pointer(&n))); err != nil {
		return err
	}
	d.iface, d.claimd, d.epIn, d.epOut = iface, true, epIn, epOut
	return nil
}

// Write sends p on the bulk OUT endpoint.
func (d *Device) Write(p []byte) (int, error) {
	d.wmu.Lock()
	defer d.wmu.Unlock()
	done := 0
	for done < len(p) {
		if d.closed.Load() {
			return done, errClosed
		}
		c := chunk(len(p) - done)
		copy(d.mem[memOut:], p[done:done+c])
		bt := bulkTransfer{Ep: uint32(d.epOut), Len: uint32(c), Timeout: 5000, Data: d.addr(memOut)}
		n, err := d.ioctl(ioctlBulk, uintptr(unsafe.Pointer(&bt)))
		done += n
		if err != nil {
			return done, err
		}
	}
	return done, nil
}

var errClosed = errors.New("usb device closed")

// Read receives from the bulk IN endpoint. It blocks until data arrives, the
// device goes away, or Close is called. It uses an asynchronous transfer so
// that Close can cancel it without losing data.
func (d *Device) Read(p []byte) (int, error) {
	d.rmu.Lock()
	defer d.rmu.Unlock()
	for len(d.pending) == 0 {
		if d.closed.Load() {
			return 0, errClosed
		}
		u := (*urb)(unsafe.Pointer(&d.mem[memURB]))
		*u = urb{Type: urbTypeBulk, Endpoint: d.epIn | 0x80, Buffer: d.addr(memIn), BufferLength: maxTransfer}
		if _, err := d.ioctl(ioctlSubmitURB, d.addr(memURB)); err != nil {
			return 0, err
		}
		if _, err := d.ioctl(ioctlReapURB, d.addr(memReap)); err != nil {
			return 0, err // the device is gone (ENODEV); usbfs drops its transfers
		}
		if u.Status != 0 {
			if d.closed.Load() {
				return 0, errClosed
			}
			return 0, syscall.Errno(-u.Status)
		}
		d.pending = d.mem[memIn : memIn+int(u.ActualLength)]
	}
	n := copy(p, d.pending)
	d.pending = d.pending[n:]
	return n, nil
}

// Close cancels a pending Read, releases the interface and closes the node.
func (d *Device) Close() error {
	d.once.Do(func() {
		d.closed.Store(true)
		// A Read may be waiting for the phone: cancel its transfer until it
		// lets go. It checks closed before each new transfer.
		idle := false
		for i := 0; i < 80 && !idle; i++ {
			d.ioctl(ioctlDiscardURB, d.addr(memURB))
			if idle = d.rmu.TryLock(); !idle {
				time.Sleep(25 * time.Millisecond)
			}
		}
		d.wmu.Lock()
		if d.claimd {
			n := uint32(d.iface)
			d.ioctl(ioctlRelease, uintptr(unsafe.Pointer(&n)))
		}
		syscall.Close(d.fd)
		if idle { // never unmap memory a stuck transfer may still write to
			syscall.Munmap(d.mem)
		}
	})
	return nil
}
