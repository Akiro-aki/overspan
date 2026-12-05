package capture

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"overspan/internal/encode"
	"overspan/internal/vdisplay"
	"overspan/internal/win32"
)

// Open picks the capturer that fits the backend. On Windows that is DXGI
// Desktop Duplication, which sees every monitor including virtual ones and
// only hands out frames when something changed. Where duplication is not
// available (some remote sessions and old drivers) GDI copies the screen
// at the frame rate.
func Open(kind vdisplay.CaptureKind, out vdisplay.Output, fps int, cursor bool) (Capturer, error) {
	if kind != vdisplay.CaptureDXGI {
		return nil, errors.New("no capture method for this desktop")
	}
	dev := out.Device
	if dev == "" {
		dev = `\\.\` + out.Name
	}
	d := &dxgi{device: dev, cursor: cursor}
	err := d.open()
	if err == nil {
		return d, nil
	}
	d.release()
	g, gerr := openGDI(out, fps, cursor)
	if gerr != nil {
		return nil, fmt.Errorf("%v; GDI: %v", err, gerr)
	}
	return g, nil
}

var (
	createDXGIFactory1 = win32.NewProc(win32.DXGI, "CreateDXGIFactory1")
	d3d11CreateDevice  = win32.NewProc(win32.D3D11, "D3D11CreateDevice")
)

var (
	iidFactory1  = win32.NewGUID(0x770aae78, 0xf26f, 0x4dba, [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87})
	iidOutput1   = win32.NewGUID(0x00cddea8, 0x939b, 0x4b83, [8]byte{0xa3, 0x40, 0xa6, 0x85, 0x22, 0x66, 0x66, 0xcc})
	iidTexture2D = win32.NewGUID(0x6f15aaf2, 0xd208, 0x4e89, [8]byte{0x9a, 0xb4, 0x48, 0x95, 0x35, 0xd3, 0x4f, 0x9c})
)

// vtable slots
const (
	mQueryInterface = 0

	mFactoryEnumAdapters1 = 12
	mAdapterEnumOutputs   = 7
	mOutputGetDesc        = 7
	mOutput1Duplicate     = 22

	mDupAcquireNextFrame = 8
	mDupGetPointerShape  = 11
	mDupReleaseFrame     = 14
	mDeviceCreateTexture = 5
	mTextureGetDesc      = 10
	mContextMap          = 14
	mContextUnmap        = 15
	mContextCopyResource = 47
)

const (
	hrWaitTimeout = 0x887A0027
	hrAccessLost  = 0x887A0026

	pointerMonochrome  = 1
	pointerColor       = 2
	pointerMaskedColor = 4
)

type outputDesc struct {
	name     [32]uint16
	coords   win32.RECT
	attached int32
	rotation uint32
	monitor  uintptr
}

type frameInfo struct {
	lastPresent    int64
	lastMouse      int64
	accumulated    uint32
	coalesced      int32
	masked         int32
	pointer        win32.POINT
	pointerVisible int32
	metadataSize   uint32
	shapeSize      uint32
}

type texDesc struct {
	width, height, mips, arraySize, format uint32
	sampleCount, sampleQuality             uint32
	usage, bind, cpuAccess, misc           uint32
}

type mapped struct {
	data       uintptr
	rowPitch   uint32
	depthPitch uint32
}

type shapeInfo struct {
	typ, width, height, pitch uint32
	hotspot                   win32.POINT
}

func init() {
	if unsafe.Sizeof(outputDesc{}) != 96 || unsafe.Sizeof(frameInfo{}) != 48 || unsafe.Sizeof(texDesc{}) != 44 {
		panic("capture: DXGI struct layout")
	}
}

// dxgi duplicates one output.
type dxgi struct {
	device string
	cursor bool
	closed atomic.Bool
	busy   sync.Mutex // held by Next, so Close never frees what it uses

	dev, ctx, dup, staging uintptr
	w, h                   int
	origin                 win32.POINT // the output's top left on the desktop
	buf, frame             []byte
	stride                 int
	have                   bool // buf holds a desktop picture

	ptr      win32.POINT
	ptrShown bool
	shape    []byte
	shapeInf shapeInfo
}

// Method names the way frames are taken, for the system check.
func Method(c Capturer) string {
	switch c.(type) {
	case *dxgi:
		return "DXGI desktop duplication"
	case *gdi:
		return "GDI screen copy (slower; desktop duplication is unavailable here)"
	}
	return "unknown"
}

func (d *dxgi) open() error {
	var factory uintptr
	if hr, _ := createDXGIFactory1.Call2(win32.P(&iidFactory1), win32.P(&factory)); win32.Failed(uint32(hr)) {
		return &win32.HRError{Op: "CreateDXGIFactory1", HR: uint32(hr)}
	}
	defer win32.Release(factory)
	var adapter, output uintptr
	var desc outputDesc
	for i := 0; output == 0; i++ {
		var a uintptr
		if win32.Failed(win32.Method(factory, mFactoryEnumAdapters1, uintptr(i), win32.P(&a))) {
			break
		}
		for j := 0; ; j++ {
			var o uintptr
			if win32.Failed(win32.Method(a, mAdapterEnumOutputs, uintptr(j), win32.P(&o))) {
				break
			}
			win32.Method(o, mOutputGetDesc, win32.P(&desc))
			if win32.UTF16(desc.name[:]) == d.device {
				adapter, output = a, o
				break
			}
			win32.Release(o)
		}
		if output == 0 {
			win32.Release(a)
		}
	}
	if output == 0 {
		return fmt.Errorf("%s is not a monitor DXGI can see", d.device)
	}
	defer win32.Release(adapter)
	defer win32.Release(output)
	d.origin = win32.POINT{X: desc.coords.Left, Y: desc.coords.Top}

	var level uint32
	// D3D_DRIVER_TYPE_UNKNOWN with an explicit adapter, BGRA support, SDK version 7
	if hr := d3d11CreateDevice.Call(adapter, 0, 0, 0x20, 0, 0, 7, win32.P(&d.dev), win32.P(&level), win32.P(&d.ctx)); win32.Failed(uint32(hr)) {
		return &win32.HRError{Op: "D3D11CreateDevice", HR: uint32(hr)}
	}
	var out1 uintptr
	if hr := win32.Method(output, mQueryInterface, win32.P(&iidOutput1), win32.P(&out1)); win32.Failed(hr) {
		return &win32.HRError{Op: "IDXGIOutput1", HR: hr}
	}
	defer win32.Release(out1)
	if hr := win32.Method(out1, mOutput1Duplicate, d.dev, win32.P(&d.dup)); win32.Failed(hr) {
		return &win32.HRError{Op: "DuplicateOutput", HR: hr}
	}
	return nil
}

func (d *dxgi) release() {
	for _, p := range []*uintptr{&d.staging, &d.dup, &d.ctx, &d.dev} {
		win32.Release(*p)
		*p = 0
	}
}

// reopen recovers from a lost duplication: a mode change, the lock screen,
// a UAC prompt or a driver reload. It keeps trying while the session lasts.
func (d *dxgi) reopen() error {
	d.release()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if d.closed.Load() {
			return errors.New("capture closed")
		}
		err := d.open()
		if err == nil {
			return nil
		}
		d.release()
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func (d *dxgi) Next(full bool) (*encode.Raw, error) {
	d.busy.Lock()
	defer d.busy.Unlock()
	wait := d.have && !full
	for {
		if d.closed.Load() {
			return nil, errors.New("capture closed")
		}
		timeout := uintptr(100)
		if !wait && d.have {
			timeout = 0
		}
		var fi frameInfo
		var res uintptr
		hr := win32.Method(d.dup, mDupAcquireNextFrame, timeout, win32.P(&fi), win32.P(&res))
		switch {
		case hr == hrWaitTimeout:
			if !wait && d.have {
				return d.raw(), nil
			}
			continue
		case hr == hrAccessLost:
			if err := d.reopen(); err != nil {
				return nil, err
			}
			continue
		case win32.Failed(hr):
			return nil, &win32.HRError{Op: "AcquireNextFrame", HR: hr}
		}
		changed, err := d.take(&fi, res)
		win32.Release(res)
		win32.Method(d.dup, mDupReleaseFrame)
		if err != nil {
			return nil, err
		}
		if changed || !wait {
			return d.raw(), nil
		}
	}
}

// take copies a new desktop picture and pointer state out of one frame.
func (d *dxgi) take(fi *frameInfo, res uintptr) (bool, error) {
	changed := false
	if fi.lastMouse != 0 && d.cursor {
		pos := win32.POINT{X: fi.pointer.X, Y: fi.pointer.Y}
		vis := fi.pointerVisible != 0
		if pos != d.ptr || vis != d.ptrShown {
			d.ptr, d.ptrShown, changed = pos, vis, true
		}
		if fi.shapeSize > 0 {
			if cap(d.shape) < int(fi.shapeSize) {
				d.shape = make([]byte, fi.shapeSize)
			}
			d.shape = d.shape[:fi.shapeSize]
			var need uint32
			if !win32.Failed(win32.Method(d.dup, mDupGetPointerShape, uintptr(fi.shapeSize), uintptr(unsafe.Pointer(&d.shape[0])), win32.P(&need), win32.P(&d.shapeInf))) {
				changed = true
			}
		}
	}
	if fi.lastPresent == 0 && d.have {
		return changed, nil // only the pointer moved
	}
	var tex uintptr
	if hr := win32.Method(res, mQueryInterface, win32.P(&iidTexture2D), win32.P(&tex)); win32.Failed(hr) {
		return false, &win32.HRError{Op: "ID3D11Texture2D", HR: hr}
	}
	defer win32.Release(tex)
	var td texDesc
	win32.Method(tex, mTextureGetDesc, win32.P(&td))
	if d.staging == 0 || int(td.width) != d.w || int(td.height) != d.h {
		win32.Release(d.staging)
		d.staging = 0
		sd := td
		sd.mips, sd.arraySize, sd.sampleCount, sd.sampleQuality = 1, 1, 1, 0
		sd.usage, sd.bind, sd.cpuAccess, sd.misc = 3, 0, 0x20000, 0 // STAGING, CPU read
		if hr := win32.Method(d.dev, mDeviceCreateTexture, win32.P(&sd), 0, win32.P(&d.staging)); win32.Failed(hr) {
			return false, &win32.HRError{Op: "CreateTexture2D", HR: hr}
		}
		d.w, d.h = int(td.width), int(td.height)
	}
	win32.Method(d.ctx, mContextCopyResource, d.staging, tex)
	var m mapped
	if hr := win32.Method(d.ctx, mContextMap, d.staging, 0, 1, 0, win32.P(&m)); win32.Failed(hr) {
		return false, &win32.HRError{Op: "Map", HR: hr}
	}
	n := int(m.rowPitch) * d.h
	if len(d.buf) != n {
		d.buf = make([]byte, n)
		d.frame = make([]byte, n)
	}
	copy(d.buf, unsafe.Slice((*byte)(unsafe.Pointer(m.data)), n))
	d.stride = int(m.rowPitch)
	win32.Method(d.ctx, mContextUnmap, d.staging, 0)
	d.have = true
	return true, nil
}

// raw is the last desktop picture with the pointer drawn on it.
func (d *dxgi) raw() *encode.Raw {
	pic := d.buf
	if d.cursor && d.ptrShown && len(d.shape) > 0 {
		copy(d.frame, d.buf)
		pic = d.frame
		drawPointer(pic, d.stride, d.w, d.h, int(d.ptr.X), int(d.ptr.Y), d.shapeInf, d.shape)
	}
	return &encode.Raw{Width: d.w, Height: d.h, Stride: d.stride, Layout: encode.LayoutBGRX, Data: pic}
}

func (d *dxgi) Close() {
	if d.closed.Swap(true) {
		return
	}
	// Next notices within one acquire timeout
	d.busy.Lock()
	d.release()
	d.busy.Unlock()
}

// drawPointer blends a DXGI pointer shape onto a BGRX picture at x, y (the
// shape's top left, relative to the output).
func drawPointer(pic []byte, stride, w, h, x, y int, si shapeInfo, shape []byte) {
	sh := int(si.height)
	if si.typ == pointerMonochrome {
		sh /= 2 // AND mask above XOR mask
	}
	for r := 0; r < sh; r++ {
		py := y + r
		if py < 0 || py >= h {
			continue
		}
		for c := 0; c < int(si.width); c++ {
			px := x + c
			if px < 0 || px >= w {
				continue
			}
			o := py*stride + px*4
			switch si.typ {
			case pointerMonochrome:
				bit := byte(0x80 >> (c % 8))
				and := shape[r*int(si.pitch)+c/8]&bit != 0
				xor := shape[(r+sh)*int(si.pitch)+c/8]&bit != 0
				for k := 0; k < 3; k++ {
					v := pic[o+k]
					if !and {
						v = 0
					}
					if xor {
						v ^= 0xff
					}
					pic[o+k] = v
				}
			case pointerColor:
				s := shape[r*int(si.pitch)+c*4:]
				a := int(s[3])
				for k := 0; k < 3; k++ {
					pic[o+k] = byte((int(s[k])*a + int(pic[o+k])*(255-a)) / 255)
				}
			case pointerMaskedColor:
				s := shape[r*int(si.pitch)+c*4:]
				if s[3] == 0 {
					copy(pic[o:o+3], s[:3])
				} else {
					for k := 0; k < 3; k++ {
						pic[o+k] ^= s[k]
					}
				}
			}
		}
	}
}

// ---------------------------------------------------------------- GDI

var (
	getDC              = win32.NewProc(win32.User32, "GetDC")
	releaseDC          = win32.NewProc(win32.User32, "ReleaseDC")
	getCursorInfo      = win32.NewProc(win32.User32, "GetCursorInfo")
	getIconInfo        = win32.NewProc(win32.User32, "GetIconInfo")
	drawIconEx         = win32.NewProc(win32.User32, "DrawIconEx")
	createCompatibleDC = win32.NewProc(win32.Gdi32, "CreateCompatibleDC")
	createDIBSection   = win32.NewProc(win32.Gdi32, "CreateDIBSection")
	selectObject       = win32.NewProc(win32.Gdi32, "SelectObject")
	bitBlt             = win32.NewProc(win32.Gdi32, "BitBlt")
	deleteObject       = win32.NewProc(win32.Gdi32, "DeleteObject")
	deleteDC           = win32.NewProc(win32.Gdi32, "DeleteDC")
	gdiFlush           = win32.NewProc(win32.Gdi32, "GdiFlush")
)

type gdi struct {
	mu       sync.Mutex
	closed   bool
	x, y     int
	w, h     int
	screen   uintptr
	mem, bmp uintptr
	old      uintptr
	bits     []byte
	cursor   bool
	every    time.Duration
	last     time.Time
}

func openGDI(out vdisplay.Output, fps int, cursor bool) (Capturer, error) {
	g := &gdi{x: out.X, y: out.Y, w: out.PxW, h: out.PxH, cursor: cursor, every: time.Second / time.Duration(max(fps, 1))}
	g.screen = getDC.Call(0)
	if g.screen == 0 {
		return nil, errors.New("GetDC failed")
	}
	g.mem = createCompatibleDC.Call(g.screen)
	// BITMAPINFOHEADER, top-down 32 bpp
	bih := struct {
		size                 uint32
		width, height        int32
		planes, bitCount     uint16
		compression, sizeImg uint32
		xppm, yppm           int32
		used, important      uint32
	}{size: 40, width: int32(g.w), height: -int32(g.h), planes: 1, bitCount: 32}
	var p uintptr
	g.bmp = createDIBSection.Call(g.mem, win32.P(&bih), 0, win32.P(&p), 0, 0)
	if g.bmp == 0 {
		g.Close()
		return nil, errors.New("CreateDIBSection failed")
	}
	g.old = selectObject.Call(g.mem, g.bmp)
	g.bits = unsafe.Slice((*byte)(unsafe.Pointer(p)), g.w*g.h*4)
	return g, nil
}

func (g *gdi) Next(bool) (*encode.Raw, error) {
	if wait := g.every - time.Since(g.last); wait > 0 {
		time.Sleep(wait)
	}
	g.last = time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return nil, errors.New("capture closed")
	}
	const srcCopy, captureBlt = 0x00CC0020, 0x40000000
	if bitBlt.Call(g.mem, 0, 0, uintptr(g.w), uintptr(g.h), g.screen, uintptr(g.x), uintptr(g.y), srcCopy|captureBlt) == 0 {
		return nil, errors.New("BitBlt failed (the desktop is locked or switched?)")
	}
	if g.cursor {
		g.drawCursor()
	}
	gdiFlush.Call()
	return &encode.Raw{Width: g.w, Height: g.h, Stride: g.w * 4, Layout: encode.LayoutBGRX, Data: g.bits}, nil
}

func (g *gdi) drawCursor() {
	ci := struct {
		size, flags uint32
		cursor      uintptr
		pos         win32.POINT
	}{size: uint32(unsafe.Sizeof(uintptr(0))*2 + 16)}
	if getCursorInfo.Call(win32.P(&ci)) == 0 || ci.flags&1 == 0 {
		return
	}
	ii := struct {
		icon        int32
		hotX, hotY  uint32
		mask, color uintptr
	}{}
	if getIconInfo.Call(ci.cursor, win32.P(&ii)) != 0 {
		deleteObject.Call(ii.mask)
		deleteObject.Call(ii.color)
	}
	x := int(ci.pos.X) - g.x - int(ii.hotX)
	y := int(ci.pos.Y) - g.y - int(ii.hotY)
	drawIconEx.Call(g.mem, uintptr(x), uintptr(y), ci.cursor, 0, 0, 0, 0, 3) // DI_NORMAL
}

func (g *gdi) Close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return
	}
	g.closed = true
	if g.old != 0 {
		selectObject.Call(g.mem, g.old)
	}
	deleteObject.Call(g.bmp)
	deleteDC.Call(g.mem)
	releaseDC.Call(0, g.screen)
}
