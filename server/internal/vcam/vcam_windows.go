// Package vcam feeds pictures into a virtual camera, so every program on the
// computer (browsers, video calls, OBS) sees them as an ordinary webcam.
//
// On Windows the camera is OBS Studio's "OBS Virtual Camera", which comes
// with OBS. Its DirectShow filter reads frames from a shared memory queue
// named OBSVirtualCamVideo; Overspan writes that queue the way OBS does
// (plugins/win-dshow/shared-memory-queue.c), so OBS itself need not run.
package vcam

import (
	"errors"
	"image"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"overspan/internal/win32"
)

// ErrBusy means another program is already feeding the camera.
var ErrBusy = errors.New("another program (OBS?) is already using the OBS Virtual Camera")

// ErrNone means the computer has no virtual camera.
var ErrNone = errors.New("this computer has no virtual camera: install OBS Studio, which brings the OBS Virtual Camera")

// Device is one virtual camera.
type Device struct {
	Path  string `json:"path"`  // the shared memory queue's name
	Label string `json:"label"` // what programs list it as
	Busy  bool   `json:"busy"`  // some program is writing to it now
}

const (
	queueName   = "OBSVirtualCamVideo"
	cameraLabel = "OBS Virtual Camera"

	// DirectShow's video input device category, where the filter registers
	videoInputCategory = `CLSID\{860BB310-5D01-11d0-BD3B-00A0C911CE86}\Instance`
)

var (
	openFileMapping   = win32.NewProc(win32.Kernel32, "OpenFileMappingW")
	createFileMapping = win32.NewProc(win32.Kernel32, "CreateFileMappingW")
	mapViewOfFile     = win32.NewProc(win32.Kernel32, "MapViewOfFile")
	unmapViewOfFile   = win32.NewProc(win32.Kernel32, "UnmapViewOfFile")
)

// List returns the OBS Virtual Camera if its filter is registered.
func List() []Device {
	if !registered() {
		return nil
	}
	return []Device{{Path: queueName, Label: cameraLabel, Busy: queueExists()}}
}

func registered() bool {
	var k syscall.Handle
	if syscall.RegOpenKeyEx(syscall.HKEY_CLASSES_ROOT, win32.Str(videoInputCategory), 0, syscall.KEY_READ, &k) != nil {
		return false
	}
	defer syscall.RegCloseKey(k)
	for i := uint32(0); ; i++ {
		var name [64]uint16
		n := uint32(len(name))
		if syscall.RegEnumKeyEx(k, i, &name[0], &n, nil, nil, nil, nil) != nil {
			return false
		}
		var sub syscall.Handle
		if syscall.RegOpenKeyEx(k, &name[0], 0, syscall.KEY_READ, &sub) != nil {
			continue
		}
		var buf [128]uint16
		size := uint32(len(buf) * 2)
		err := syscall.RegQueryValueEx(sub, win32.Str("FriendlyName"), nil, nil, (*byte)(unsafe.Pointer(&buf[0])), &size)
		syscall.RegCloseKey(sub)
		if err == nil && strings.Contains(win32.UTF16(buf[:]), cameraLabel) {
			return true
		}
	}
}

func queueExists() bool {
	const fileMapRead = 0x0004
	h := openFileMapping.Call(fileMapRead, 0, win32.S(queueName))
	if h == 0 {
		return false
	}
	syscall.CloseHandle(syscall.Handle(h))
	return true
}

// Writable: the queue is created by whoever writes it, so it always is.
func Writable(string) bool { return true }

// ---------------------------------------------------------------- queue

// queue_header; frames follow at the offsets, each after a 32-byte header
// whose first 8 bytes are the timestamp.
type queueHeader struct {
	writeIdx, readIdx, state uint32
	offsets                  [3]uint32
	typ                      uint32
	cx, cy                   uint32
	_                        uint32
	interval                 uint64
	reserved                 [8]uint32
}

const (
	stateStarting = 1
	stateReady    = 2
	stateStopping = 3

	frameHeaderSize = 32
)

func align32(n uint32) uint32 { return (n + 31) &^ 31 }

// layout returns the frame offsets and total size of a queue for w×h NV12.
func layout(w, h int) (offsets [3]uint32, size uint32) {
	frame := uint32(w * h * 3 / 2)
	size = align32(uint32(unsafe.Sizeof(queueHeader{})))
	for i := range offsets {
		offsets[i] = size
		size = align32(size + frame + frameHeaderSize)
	}
	return offsets, size
}

// Writer feeds the OBS Virtual Camera with frames of a fixed size. The
// camera scales them to whatever size the program asked it for.
type Writer struct {
	Path  string
	Label string
	W, H  int

	h      syscall.Handle
	view   uintptr
	header *queueHeader
	mem    []byte
	offs   [3]uint32
	start  time.Time
	closed atomic.Bool
	buf    []byte // I420, as the converter writes it
	cv     converter
}

// Open creates the queue at w×h.
func Open(path string, w, h int) (*Writer, error) {
	if path != queueName {
		return nil, ErrNone
	}
	if queueExists() {
		return nil, ErrBusy
	}
	w, h = max(16, w&^1), max(16, h&^1)
	offs, size := layout(w, h)
	const pageReadWrite, fileMapAll = 0x04, 0xf001f
	invalid := ^uintptr(0)
	hm, err := createFileMapping.Call2(invalid, 0, pageReadWrite, 0, uintptr(size), win32.S(queueName))
	if hm == 0 {
		return nil, err
	}
	if err == syscall.ERROR_ALREADY_EXISTS { // lost a race with another writer
		syscall.CloseHandle(syscall.Handle(hm))
		return nil, ErrBusy
	}
	view := mapViewOfFile.Call(hm, fileMapAll, 0, 0, 0)
	if view == 0 {
		syscall.CloseHandle(syscall.Handle(hm))
		return nil, errors.New("could not map the virtual camera's memory")
	}
	vw := &Writer{Path: path, Label: cameraLabel, W: w, H: h, h: syscall.Handle(hm), view: view, offs: offs,
		start: time.Now(), buf: make([]byte, w*h*3/2)}
	vw.mem = unsafe.Slice((*byte)(unsafe.Pointer(view)), size)
	vw.header = (*queueHeader)(unsafe.Pointer(view))
	*vw.header = queueHeader{state: stateStarting, offsets: offs, cx: uint32(w), cy: uint32(h), interval: 10_000_000 / 30}
	return vw, nil
}

// Write turns a picture clockwise by rot degrees (0, 90, 180 or 270), mirrors
// it if asked, fits it into the camera's size and writes it as the next frame.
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

// write publishes w.buf as NV12 in the next slot, like video_queue_write.
func (w *Writer) write() error {
	if w.closed.Load() {
		return errors.New("virtual camera closed")
	}
	hd := w.header
	inc := atomic.AddUint32(&hd.writeIdx, 1)
	off := w.offs[inc%3]
	*(*uint64)(unsafe.Pointer(&w.mem[off])) = uint64(time.Since(w.start) / 100) // 100 ns units
	toNV12(w.mem[off+frameHeaderSize:], w.buf, w.W, w.H)
	atomic.StoreUint32(&hd.readIdx, inc)
	atomic.StoreUint32(&hd.state, stateReady)
	return nil
}

// toNV12 copies an I420 picture as NV12: the same Y plane, then U and V
// interleaved.
func toNV12(dst, i420 []byte, w, h int) {
	n := w * h
	copy(dst[:n], i420[:n])
	q := n / 4
	u, v := i420[n:n+q], i420[n+q:n+2*q]
	uv := dst[n : n+2*q]
	for i := 0; i < q; i++ {
		uv[2*i], uv[2*i+1] = u[i], v[i]
	}
}

// Close shows a black picture, so programs do not freeze on the last frame,
// and releases the camera.
func (w *Writer) Close() error {
	if w.closed.Load() {
		return nil
	}
	fillBlack(w.buf, w.W, w.H)
	w.write()
	w.closed.Store(true)
	atomic.StoreUint32(&w.header.state, stateStopping)
	unmapViewOfFile.Call(w.view)
	return syscall.CloseHandle(w.h)
}
