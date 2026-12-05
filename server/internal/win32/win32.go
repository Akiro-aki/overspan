//go:build windows

// Package win32 is the little the Windows host needs from Win32 and COM,
// through syscall: no cgo, no modules. Each package declares the procs it
// uses with the DLL handles here.
package win32

import (
	"syscall"
	"unsafe"
)

var (
	User32   = syscall.NewLazyDLL("user32.dll")
	Kernel32 = syscall.NewLazyDLL("kernel32.dll")
	Gdi32    = syscall.NewLazyDLL("gdi32.dll")
	Shell32  = syscall.NewLazyDLL("shell32.dll")
	Shcore   = syscall.NewLazyDLL("shcore.dll")
	D3D11    = syscall.NewLazyDLL("d3d11.dll")
	DXGI     = syscall.NewLazyDLL("dxgi.dll")
	Advapi32 = syscall.NewLazyDLL("advapi32.dll")
)

// Proc is a lazily resolved function. Call ignores the error that syscall
// always fills in; Call2 returns it for the calls whose failure matters.
type Proc struct{ p *syscall.LazyProc }

func NewProc(dll *syscall.LazyDLL, name string) Proc { return Proc{dll.NewProc(name)} }

func (p Proc) Call(a ...uintptr) uintptr           { r, _, _ := p.p.Call(a...); return r }
func (p Proc) Call2(a ...uintptr) (uintptr, error) { r, _, e := p.p.Call(a...); return r, e }

// Available reports whether this Windows has the function at all.
func (p Proc) Available() bool { return p.p.Find() == nil }

func Str(s string) *uint16  { p, _ := syscall.UTF16PtrFromString(s); return p }
func S(s string) uintptr    { return uintptr(unsafe.Pointer(Str(s))) }
func P[T any](p *T) uintptr { return uintptr(unsafe.Pointer(p)) }

// UTF16 reads a NUL-terminated string from a fixed buffer.
func UTF16(b []uint16) string { return syscall.UTF16ToString(b) }

// RECT and POINT as Win32 lays them out.
type RECT struct{ Left, Top, Right, Bottom int32 }
type POINT struct{ X, Y int32 }

// COM: an interface pointer points at a pointer to its vtable.

// Method calls slot n of obj's vtable with obj as the first argument and
// returns the HRESULT.
func Method(obj uintptr, n int, args ...uintptr) uint32 {
	vtbl := *(*uintptr)(unsafe.Pointer(obj))
	fn := *(*uintptr)(unsafe.Pointer(vtbl + uintptr(n)*unsafe.Sizeof(uintptr(0))))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{obj}, args...)...)
	return uint32(r)
}

// Release calls IUnknown::Release on a non-nil pointer.
func Release(obj uintptr) {
	if obj != 0 {
		Method(obj, 2)
	}
}

// GUID is a COM interface or class id.
type GUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

func NewGUID(d1 uint32, d2, d3 uint16, d4 [8]byte) GUID {
	return GUID{Data1: d1, Data2: d2, Data3: d3, Data4: d4}
}

// Failed reports whether an HRESULT is an error.
func Failed(hr uint32) bool { return int32(hr) < 0 }

// HRError makes an HRESULT readable in logs.
type HRError struct {
	Op string
	HR uint32
}

func (e *HRError) Error() string { return e.Op + ": HRESULT 0x" + hex32(e.HR) }

func hex32(v uint32) string {
	const digits = "0123456789ABCDEF"
	var b [8]byte
	for i := 7; i >= 0; i-- {
		b[i] = digits[v&15]
		v >>= 4
	}
	return string(b[:])
}

var setProcessDpiAwarenessContext = NewProc(User32, "SetProcessDpiAwarenessContext")
var setProcessDpiAwareness = NewProc(Shcore, "SetProcessDpiAwareness")

// DPIAware makes every coordinate this process sees physical pixels, so the
// layout, capture and input agree on every monitor whatever its scale.
func DPIAware() {
	const perMonitorV2 = ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = -4
	if setProcessDpiAwarenessContext.Available() && setProcessDpiAwarenessContext.Call(perMonitorV2) != 0 {
		return
	}
	if setProcessDpiAwareness.Available() {
		setProcessDpiAwareness.Call(2) // PROCESS_PER_MONITOR_DPI_AWARE
	}
}

var shellExecute = NewProc(Shell32, "ShellExecuteW")

// Open opens a URL or file with its default program.
func Open(target string) error {
	if r := shellExecute.Call(0, S("open"), S(target), 0, 0, 1); r <= 32 {
		return syscall.Errno(r)
	}
	return nil
}

var shellExecuteEx = NewProc(Shell32, "ShellExecuteExW")

// RunAsWait runs a program elevated (Windows asks through UAC), hidden, and
// returns its exit code. Declining the prompt gives ERROR_CANCELLED.
func RunAsWait(exe, args string) (uint32, error) {
	sei := struct {
		size, mask                   uint32
		hwnd                         uintptr
		verb, file, params, dir      *uint16
		show                         int32
		instApp, idList, class, hkey uintptr
		hotKey                       uint32
		icon, process                uintptr
	}{mask: 0x40 | 0x100, verb: Str("runas"), file: Str(exe), params: Str(args)} // NOCLOSEPROCESS | NOASYNC
	sei.size = uint32(unsafe.Sizeof(sei))
	if r, err := shellExecuteEx.Call2(P(&sei)); r == 0 {
		return 0, err
	}
	if sei.process == 0 {
		return 0, nil
	}
	h := syscall.Handle(sei.process)
	defer syscall.CloseHandle(h)
	syscall.WaitForSingleObject(h, syscall.INFINITE)
	var code uint32
	err := syscall.GetExitCodeProcess(h, &code)
	return code, err
}
