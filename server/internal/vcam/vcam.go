// Package vcam feeds pictures into a v4l2loopback device, so every program on
// the computer (browsers, OBS, video calls) sees them as an ordinary webcam.
// It talks to the kernel with plain ioctls and write(): no cgo, no libraries.
package vcam

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unsafe"
)

// ErrBusy means another program is already feeding the device.
var ErrBusy = errors.New("another program is already using this virtual camera")

// ErrNone means the computer has no v4l2loopback device.
var ErrNone = errors.New("this computer has no virtual camera (v4l2loopback)")

// Device is one v4l2loopback video device.
type Device struct {
	Path  string `json:"path"`  // /dev/videoN
	Label string `json:"label"` // card_label, e.g. "Overspan Camera"
	Busy  bool   `json:"busy"`  // some program is writing to it now
}

var sysRoot = "/sys/class/video4linux"

// List returns the v4l2loopback devices, the ones labelled for Overspan first.
func List() []Device {
	ents, _ := filepath.Glob(filepath.Join(sysRoot, "video*"))
	var out []Device
	for _, dir := range ents {
		// max_openers only exists on v4l2loopback devices, and reading sysfs
		// needs no permission on the device node itself.
		if _, err := os.Stat(filepath.Join(dir, "max_openers")); err != nil {
			continue
		}
		name, _ := os.ReadFile(filepath.Join(dir, "name"))
		state, _ := os.ReadFile(filepath.Join(dir, "state"))
		out = append(out, Device{
			Path:  "/dev/" + filepath.Base(dir),
			Label: strings.TrimSpace(string(name)),
			Busy:  strings.TrimSpace(string(state)) == "capture",
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		oi := strings.Contains(strings.ToLower(out[i].Label), "overspan")
		oj := strings.Contains(strings.ToLower(out[j].Label), "overspan")
		if oi != oj {
			return oi
		}
		return devNum(out[i].Path) < devNum(out[j].Path)
	})
	return out
}

func devNum(p string) int {
	var n int
	fmt.Sscanf(strings.TrimPrefix(p, "/dev/video"), "%d", &n)
	return n
}

// Writable reports whether this process may open the device for writing.
func Writable(path string) bool {
	return syscall.Access(path, 2) == nil
}

// ---------------------------------------------------------------- ioctls

const (
	iocWrite = 1
	iocRead  = 2

	bufTypeVideoOutput = 2
	fieldNone          = 1
	colorspaceSMPTE170 = 1
	quantLimRange      = 2
)

var pixYU12 = fourcc("YU12")

func fourcc(s string) uint32 {
	return uint32(s[0]) | uint32(s[1])<<8 | uint32(s[2])<<16 | uint32(s[3])<<24
}

func ioc(dir, nr, size uintptr) uintptr { return dir<<30 | size<<16 | uintptr('V')<<8 | nr }

// struct v4l2_capability
type capability struct {
	Driver       [16]byte
	Card         [32]byte
	BusInfo      [32]byte
	Version      uint32
	Capabilities uint32
	DeviceCaps   uint32
	Reserved     [3]uint32
}

// struct v4l2_pix_format
type pixFormat struct {
	Width, Height, PixelFormat, Field, BytesPerLine, SizeImage, Colorspace, Priv, Flags,
	YCbCrEnc, Quantization, XferFunc uint32
}

// struct v4l2_format. The kernel's union holds pointers, so it is aligned to
// a pointer: 208 bytes on 64-bit targets and 204 on 32-bit ones. The
// zero-length uintptr array gives this struct the same layout.
type format struct {
	Type uint32
	Fmt  struct {
		_   [0]uintptr
		Raw [200]byte
	}
}

func (f *format) pix() *pixFormat { return (*pixFormat)(unsafe.Pointer(&f.Fmt.Raw[0])) }

var (
	vidiocQueryCap = ioc(iocRead, 0, unsafe.Sizeof(capability{}))
	vidiocGFmt     = ioc(iocRead|iocWrite, 4, unsafe.Sizeof(format{}))
	vidiocSFmt     = ioc(iocRead|iocWrite, 5, unsafe.Sizeof(format{}))
)

func ioctl(fd int, req uintptr, arg unsafe.Pointer) error {
	for {
		_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, uintptr(arg))
		if e == syscall.EINTR {
			continue
		}
		if e != 0 {
			return e
		}
		return nil
	}
}

// ---------------------------------------------------------------- writer

// Writer feeds one loopback device with I420 frames of a fixed size.
type Writer struct {
	Path  string
	Label string
	W, H  int

	fd  int
	buf []byte
	cv  converter
}

// Open claims a loopback device and sets it to w×h I420. If programs are
// already reading the device at another size, it keeps their size and later
// frames are fitted into it.
func Open(path string, w, h int) (*Writer, error) {
	w, h = max(16, w&^1), max(16, h&^1)
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) {
			return nil, fmt.Errorf("no permission to open %s: add yourself to the video group", path)
		}
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	var c capability
	if err := ioctl(fd, vidiocQueryCap, unsafe.Pointer(&c)); err != nil || cstr(c.Driver[:]) != "v4l2 loopback" {
		syscall.Close(fd)
		return nil, fmt.Errorf("%s is not a v4l2loopback device", path)
	}
	var f format
	f.Type = bufTypeVideoOutput
	p := f.pix()
	*p = pixFormat{Width: uint32(w), Height: uint32(h), PixelFormat: pixYU12, Field: fieldNone,
		BytesPerLine: uint32(w), SizeImage: uint32(w * h * 3 / 2), Colorspace: colorspaceSMPTE170,
		Quantization: quantLimRange}
	if err := ioctl(fd, vidiocSFmt, unsafe.Pointer(&f)); err != nil {
		if !errors.Is(err, syscall.EBUSY) {
			syscall.Close(fd)
			return nil, fmt.Errorf("set format on %s: %w", path, err)
		}
		// Readers hold the format from an earlier session: keep it if we can write it.
		f = format{Type: bufTypeVideoOutput}
		if ioctl(fd, vidiocGFmt, unsafe.Pointer(&f)) != nil || f.pix().PixelFormat != pixYU12 {
			syscall.Close(fd)
			return nil, ErrBusy
		}
	}
	p = f.pix()
	if p.PixelFormat != pixYU12 || p.Width < 2 || p.Height < 2 || p.Width%2 != 0 || p.Height%2 != 0 ||
		(p.BytesPerLine != 0 && p.BytesPerLine != p.Width) {
		syscall.Close(fd)
		return nil, fmt.Errorf("%s refused the I420 picture format", path)
	}
	vw := &Writer{Path: path, W: int(p.Width), H: int(p.Height), fd: fd}
	vw.buf = make([]byte, vw.W*vw.H*3/2)
	vw.Label = cstr(c.Card[:])
	return vw, nil
}

func cstr(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

// Decode reads one JPEG picture.
func Decode(data []byte) (*image.YCbCr, error) { return decodeJPEG(data) }

// Write turns a picture clockwise by rot degrees (0, 90, 180 or 270), mirrors
// it if asked, fits it into the device's size and writes it as the next frame.
func (w *Writer) Write(img *image.YCbCr, rot int, mirror bool) error {
	w.cv.convert(img, rot, mirror, w.W, w.H, w.buf)
	return w.write()
}

// WriteJPEG is Decode followed by Write.
func (w *Writer) WriteJPEG(data []byte, rot int, mirror bool) error {
	img, err := decodeJPEG(data)
	if err != nil {
		return err
	}
	return w.Write(img, rot, mirror)
}

func (w *Writer) write() error {
	for {
		_, err := syscall.Write(w.fd, w.buf)
		if err == syscall.EINTR {
			continue
		}
		return err
	}
}

// Close shows a black picture, so programs do not freeze on the last frame,
// and releases the device.
func (w *Writer) Close() error {
	if w.fd < 0 {
		return nil
	}
	fillBlack(w.buf, w.W, w.H)
	w.write()
	err := syscall.Close(w.fd)
	w.fd = -1
	return err
}
