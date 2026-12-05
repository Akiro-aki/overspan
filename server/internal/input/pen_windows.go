package input

import (
	"unsafe"

	"overspan/internal/win32"
)

// Pen events go to a synthetic pen device, so Windows Ink and drawing
// programs receive real pressure, tilt, the barrel button and the eraser.

var (
	createSyntheticPointer  = win32.NewProc(win32.User32, "CreateSyntheticPointerDevice")
	injectSyntheticPointer  = win32.NewProc(win32.User32, "InjectSyntheticPointerInput")
	destroySyntheticPointer = win32.NewProc(win32.User32, "DestroySyntheticPointerDevice")
)

const (
	ptPen = 3

	pointerNew       = 0x00001
	pointerInRange   = 0x00002
	pointerInContact = 0x00004
	pointerFirstBtn  = 0x00010
	pointerSecondBtn = 0x00020
	pointerPrimary   = 0x02000
	pointerDown      = 0x10000
	pointerUpdate    = 0x20000
	pointerUp        = 0x40000

	changeFirstDown = 1
	changeFirstUp   = 2

	penBarrel   = 1
	penInverted = 2
	penEraser   = 4

	penMaskPressure = 1
	penMaskTiltX    = 4
	penMaskTiltY    = 8

	winPressureMax = 1024

	smXVirtual  = 76
	smYVirtual  = 77
	smCXVirtual = 78
	smCYVirtual = 79
)

// POINTER_INFO, POINTER_PEN_INFO and POINTER_TYPE_INFO as laid out on
// 64-bit Windows.
type pointerInfo struct {
	typ, id, frame, flags uint32
	source, hwnd          uintptr
	pixel, himetric       win32.POINT
	pixelRaw, himetricRaw win32.POINT
	time, history         uint32
	inputData             int32
	keyStates             uint32
	perfCount             uint64
	change                uint32
	_                     uint32
}

type penInfo struct {
	pointer      pointerInfo
	flags, mask  uint32
	pressure     uint32
	rotation     uint32
	tiltX, tiltY int32
}

type pointerTypeInfo struct {
	typ uint32
	_   uint32
	pen penInfo
	_   [24]byte // the touch member of the union is larger
}

func init() {
	if unsafe.Sizeof(pointerInfo{}) != 96 || unsafe.Sizeof(penInfo{}) != 120 || unsafe.Sizeof(pointerTypeInfo{}) != 152 {
		panic("input: POINTER_TYPE_INFO layout")
	}
}

// PenAvailable reports whether this Windows takes synthetic pen input
// (Windows 10 1809 and newer).
func PenAvailable() bool { return createSyntheticPointer.Available() }

type pen struct {
	dev uintptr
}

func openPen() *pen {
	if !createSyntheticPointer.Available() {
		return nil // older than Windows 10 1809
	}
	h := createSyntheticPointer.Call(ptPen, 1, 1) // POINTER_FEEDBACK_DEFAULT
	if h == 0 {
		return nil
	}
	return &pen{dev: h}
}

func (p *pen) close() { destroySyntheticPointer.Call(p.dev) }

func (p *pen) inject(flags, change uint32, s PenState) error {
	var t pointerTypeInfo
	t.typ = ptPen
	pi := &t.pen.pointer
	pi.typ = ptPen
	pi.flags = flags
	pi.change = change
	pi.pixel = toScreen(s.X, s.Y)
	t.pen.mask = penMaskPressure | penMaskTiltX | penMaskTiltY
	t.pen.pressure = uint32(max(0, min(PressureMax, s.Pressure))) * winPressureMax / PressureMax
	t.pen.tiltX = max(-90, min(90, s.TiltX))
	t.pen.tiltY = max(-90, min(90, s.TiltY))
	if s.Barrel {
		t.pen.flags |= penBarrel
	}
	if s.Eraser {
		t.pen.flags |= penInverted | penEraser
	}
	if r, err := injectSyntheticPointer.Call2(p.dev, uintptr(unsafe.Pointer(&t)), 1); r == 0 {
		return err
	}
	return nil
}

// toScreen maps 0..AbsMax onto the virtual desktop in physical pixels.
func toScreen(x, y int32) win32.POINT {
	vx, vy := int32(getSystemMetric.Call(smXVirtual)), int32(getSystemMetric.Call(smYVirtual))
	vw, vh := int32(getSystemMetric.Call(smCXVirtual)), int32(getSystemMetric.Call(smCYVirtual))
	return win32.POINT{
		X: vx + int32(int64(clamp(x))*int64(max(vw-1, 0))/AbsMax),
		Y: vy + int32(int64(clamp(y))*int64(max(vh-1, 0))/AbsMax),
	}
}

// Pen sends one pen sample. Proximity, contact and buttons are diffed
// against the previous sample, so callers just report the current state.
func (in *Injector) Pen(s PenState) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.pen == nil {
		return nil
	}
	prev := in.penPrev
	if !s.InRange {
		if !prev.InRange {
			return nil
		}
		in.penOut()
		return nil
	}
	in.penPrev = s
	flags := uint32(pointerInRange | pointerPrimary)
	if s.Touching {
		flags |= pointerInContact | pointerFirstBtn
	}
	if s.Barrel {
		flags |= pointerSecondBtn
	}
	switch {
	case s.Touching && !prev.Touching:
		if !prev.InRange {
			flags |= pointerNew
		}
		return in.pen.inject(flags|pointerDown, changeFirstDown, s)
	case !s.Touching && prev.Touching:
		return in.pen.inject(flags|pointerUp, changeFirstUp, s)
	case !prev.InRange:
		return in.pen.inject(flags|pointerNew|pointerUpdate, 0, s)
	}
	return in.pen.inject(flags|pointerUpdate, 0, s)
}

// penOut lifts the pen and takes it out of range (viewer dropped or the pen
// left). Called with in.mu held.
func (in *Injector) penOut() {
	if in.pen == nil || !in.penPrev.InRange {
		return
	}
	last := in.penPrev
	if last.Touching {
		in.pen.inject(pointerInRange|pointerPrimary|pointerUp, changeFirstUp, last)
	}
	in.pen.inject(pointerPrimary|pointerUpdate, 0, last)
	in.penPrev = PenState{}
}
