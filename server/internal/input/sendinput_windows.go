// Package input injects pointer, keyboard and pen events. On Windows that is
// SendInput for the pointer and keyboard, and a synthetic pointer device for
// the pen (Windows 10 1809 and newer).
//
// Keys go in as scancodes: evdev codes 1 to 88 are the PC scancodes, so the
// computer's own keyboard layout decides what each key types, exactly like a
// real keyboard. The pointer is absolute over the whole virtual desktop.
package input

import (
	"errors"
	"sync"
	"unsafe"

	"overspan/internal/win32"
)

var (
	sendInput       = win32.NewProc(win32.User32, "SendInput")
	getSystemMetric = win32.NewProc(win32.User32, "GetSystemMetrics")
)

const (
	inputMouse    = 0
	inputKeyboard = 1

	mouseMove       = 0x0001
	mouseLeftDown   = 0x0002
	mouseLeftUp     = 0x0004
	mouseRightDown  = 0x0008
	mouseRightUp    = 0x0010
	mouseMiddleDown = 0x0020
	mouseMiddleUp   = 0x0040
	mouseXDown      = 0x0080
	mouseXUp        = 0x0100
	mouseWheel      = 0x0800
	mouseHWheel     = 0x1000
	mouseVirtual    = 0x4000
	mouseAbsolute   = 0x8000

	keyExtended = 0x0001
	keyUp       = 0x0002
	keyScancode = 0x0008

	xButton1 = 1
	xButton2 = 2
)

// INPUT is a type tag and a union; the union is aligned to a pointer.
type mouseInput struct {
	typ       uint32
	_         uint32
	dx, dy    int32
	mouseData uint32
	flags     uint32
	time      uint32
	extra     uintptr
}

type keyInput struct {
	typ   uint32
	_     uint32
	vk    uint16
	scan  uint16
	flags uint32
	time  uint32
	extra uintptr
	_     [8]byte // pads to the union's size (the mouse member)
}

func init() {
	if unsafe.Sizeof(mouseInput{}) != 40 || unsafe.Sizeof(keyInput{}) != 40 { // sizeof(INPUT) on 64-bit Windows
		panic("input: INPUT layout")
	}
}

// ErrNoAccess cannot happen on Windows: injection needs no permission. A
// window of an elevated program ignores it, though (UIPI).
var ErrNoAccess = errors.New("input is blocked")

// Injector sends input to the desktop. It is shared by every viewer.
type Injector struct {
	mu      sync.Mutex
	held    map[int]bool // keys and buttons currently down
	pen     *pen         // nil if this Windows has no synthetic pointers
	penPrev PenState
}

// Open prepares input injection.
func Open() (*Injector, error) {
	if !sendInput.Available() {
		return nil, errors.New("SendInput is missing")
	}
	return &Injector{held: map[int]bool{}, pen: openPen()}, nil
}

func send(in ...mouseInput) error {
	if len(in) == 0 {
		return nil
	}
	n, err := sendInput.Call2(uintptr(len(in)), uintptr(unsafe.Pointer(&in[0])), unsafe.Sizeof(in[0]))
	if int(n) != len(in) {
		return err
	}
	return nil
}

func sendKey(k keyInput) error {
	k.typ = inputKeyboard
	return send(*(*mouseInput)(unsafe.Pointer(&k)))
}

// MoveAbs moves the pointer; x and y are in 0..AbsMax over the whole desktop.
func (in *Injector) MoveAbs(x, y int32) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	return send(mouseInput{typ: inputMouse, dx: clamp(x), dy: clamp(y), flags: mouseMove | mouseAbsolute | mouseVirtual})
}

// Button presses or releases a mouse button (BtnLeft...).
func (in *Injector) Button(code int, down bool) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.held[code] == down {
		return nil
	}
	in.held[code] = down
	return send(buttonInput(code, down))
}

func buttonInput(code int, down bool) mouseInput {
	m := mouseInput{typ: inputMouse}
	pick := func(d, u uint32) uint32 {
		if down {
			return d
		}
		return u
	}
	switch code {
	case BtnRight:
		m.flags = pick(mouseRightDown, mouseRightUp)
	case BtnMiddle:
		m.flags = pick(mouseMiddleDown, mouseMiddleUp)
	case BtnSide:
		m.flags, m.mouseData = pick(mouseXDown, mouseXUp), xButton1
	case BtnExtra:
		m.flags, m.mouseData = pick(mouseXDown, mouseXUp), xButton2
	default:
		m.flags = pick(mouseLeftDown, mouseLeftUp)
	}
	return m
}

// Wheel scrolls; units are 1/120 of a detent, positive = down / right.
// Windows counts in the same units, with up as positive.
func (in *Injector) Wheel(dx, dy int32) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	var evs []mouseInput
	if dy != 0 {
		evs = append(evs, mouseInput{typ: inputMouse, flags: mouseWheel, mouseData: uint32(-dy)})
	}
	if dx != 0 {
		evs = append(evs, mouseInput{typ: inputMouse, flags: mouseHWheel, mouseData: uint32(dx)})
	}
	return send(evs...)
}

// Key presses or releases an evdev key code.
func (in *Injector) Key(code int, down bool) error {
	k, ok := keyFor(code)
	if !ok {
		return nil
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.held[code] == down && !down {
		return nil
	}
	in.held[code] = down
	return sendKey(k.input(down))
}

// ReleaseAll lifts every key and button still held, so a viewer that drops
// mid-drag cannot leave a stuck modifier behind.
func (in *Injector) ReleaseAll() {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.penOut()
	for code, down := range in.held {
		if !down {
			continue
		}
		if code >= BtnLeft {
			send(buttonInput(code, false))
		} else if k, ok := keyFor(code); ok {
			sendKey(k.input(false))
		}
		in.held[code] = false
	}
}

func (in *Injector) Close() {
	in.ReleaseAll()
	if in.pen != nil {
		in.pen.close()
	}
}

// ------------------------------------------------------------------ keys

// winKey is how one evdev key reaches Windows: a scancode (with the E0
// prefix when ext is set), or a virtual key for the few keys whose scancode
// Windows does not take back as the same key.
type winKey struct {
	scan uint16
	ext  bool
	vk   uint16
}

func (k winKey) input(down bool) keyInput {
	ki := keyInput{vk: k.vk, scan: k.scan}
	if k.vk == 0 {
		ki.flags = keyScancode
	}
	if k.ext {
		ki.flags |= keyExtended
	}
	if !down {
		ki.flags |= keyUp
	}
	return ki
}

func keyFor(code int) (winKey, bool) {
	if code >= 1 && code <= 83 && code != 69 {
		return winKey{scan: uint16(code)}, true
	}
	k, ok := extraKeys[code]
	return k, ok
}

// extraKeys are the evdev codes past the shared scancode range, and NumLock.
var extraKeys = map[int]winKey{
	69:  {vk: 0x90, scan: 0x45, ext: true},                                     // NumLock (0x45 alone would be Pause)
	86:  {scan: 0x56},                                                          // IntlBackslash
	87:  {scan: 0x57},                                                          // F11
	88:  {scan: 0x58},                                                          // F12
	89:  {scan: 0x73},                                                          // IntlRo
	96:  {scan: 0x1c, ext: true},                                               // NumpadEnter
	97:  {scan: 0x1d, ext: true},                                               // ControlRight
	98:  {scan: 0x35, ext: true},                                               // NumpadDivide
	99:  {scan: 0x37, ext: true},                                               // PrintScreen
	100: {scan: 0x38, ext: true},                                               // AltRight
	102: {scan: 0x47, ext: true},                                               // Home
	103: {scan: 0x48, ext: true},                                               // ArrowUp
	104: {scan: 0x49, ext: true},                                               // PageUp
	105: {scan: 0x4b, ext: true},                                               // ArrowLeft
	106: {scan: 0x4d, ext: true},                                               // ArrowRight
	107: {scan: 0x4f, ext: true},                                               // End
	108: {scan: 0x50, ext: true},                                               // ArrowDown
	109: {scan: 0x51, ext: true},                                               // PageDown
	110: {scan: 0x52, ext: true},                                               // Insert
	111: {scan: 0x53, ext: true},                                               // Delete
	113: {vk: 0xad, scan: 0x20, ext: true},                                     // AudioVolumeMute
	114: {vk: 0xae, scan: 0x2e, ext: true},                                     // AudioVolumeDown
	115: {vk: 0xaf, scan: 0x30, ext: true},                                     // AudioVolumeUp
	116: {scan: 0x5e, ext: true},                                               // Power
	117: {scan: 0x59},                                                          // NumpadEqual
	119: {vk: 0x13, scan: 0x45},                                                // Pause
	121: {scan: 0x7e},                                                          // NumpadComma
	124: {scan: 0x7d},                                                          // IntlYen
	125: {scan: 0x5b, ext: true},                                               // MetaLeft
	126: {scan: 0x5c, ext: true},                                               // MetaRight
	127: {scan: 0x5d, ext: true},                                               // ContextMenu
	163: {vk: 0xb0, scan: 0x19, ext: true},                                     // MediaTrackNext
	164: {vk: 0xb3, scan: 0x22, ext: true},                                     // MediaPlayPause
	165: {vk: 0xb1, scan: 0x10, ext: true},                                     // MediaTrackPrevious
	183: {scan: 0x64}, 184: {scan: 0x65}, 185: {scan: 0x66}, 186: {scan: 0x67}, // F13-F16
	187: {scan: 0x68}, 188: {scan: 0x69}, 189: {scan: 0x6a}, 190: {scan: 0x6b}, // F17-F20
	191: {scan: 0x6c}, 192: {scan: 0x6d}, 193: {scan: 0x6e}, 194: {scan: 0x76}, // F21-F24
}
