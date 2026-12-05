package vdisplay

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"overspan/internal/win32"
)

// Windows lays out monitors in physical pixels and has no API for adding
// one: that takes an Indirect Display driver. The backend drives the open
// source Virtual Display Driver (github.com/VirtualDrivers/Virtual-Display-Driver)
// when it is installed: its pipe sets how many virtual monitors exist, and
// its settings file lists the modes they offer. Without it, mirror mode
// still works on every monitor.
//
// VDD's monitors cannot be told apart by Windows' names (\\.\DISPLAYn is
// handed out again on every driver reload), so viewers get stable names,
// OVERSPAN-<id>, mapped onto VDD's connectors in order: the ones the person
// had before Overspan started come first and are left alone.
type Windows struct {
	mu    sync.Mutex
	base  int      // VDD monitors that were there before us
	slots []string // our monitor names, by connector after base
	specs map[string]Spec
}

// Detect returns the backend for this session.
func Detect() (Backend, string) {
	w := &Windows{specs: map[string]Spec{}}
	if !vddPresent() {
		return w, "same picture only: install the Virtual Display Driver for extra monitors"
	}
	if c, ok := vddCount(); ok {
		w.base = c
	} else {
		w.base = len(vddMonitors())
	}
	// A previous run that was killed may have left its monitors behind:
	// VDD keeps its count across reboots. Put back the person's own count.
	if st, ok := loadVDDState(); ok && st.Count == w.base && st.Base < st.Count {
		if vddCommand(fmt.Sprintf("SETDISPLAYCOUNT %d", st.Base)) == nil {
			w.base = st.Base
		}
	}
	saveVDDState(w.base, w.base)
	return w, "Virtual Display Driver found"
}

// ByName returns a backend by name, for the --backend override.
func ByName(name string) (Backend, error) {
	if name == "windows" {
		b, _ := Detect()
		return b, nil
	}
	return nil, fmt.Errorf("unknown backend %q (windows)", name)
}

func (w *Windows) Name() string         { return "windows" }
func (w *Windows) CanCreate() bool      { return vddPresent() }
func (w *Windows) Capture() CaptureKind { return CaptureDXGI }

// PixelLayout: Windows positions monitors in physical pixels and sets their
// scale on its own, so viewers' scales do not apply.
func (w *Windows) PixelLayout() bool { return true }

// ---------------------------------------------------------------- Win32

var (
	enumDisplayDevices  = win32.NewProc(win32.User32, "EnumDisplayDevicesW")
	enumDisplaySettings = win32.NewProc(win32.User32, "EnumDisplaySettingsExW")
	changeDisplay       = win32.NewProc(win32.User32, "ChangeDisplaySettingsExW")
	monitorFromPoint    = win32.NewProc(win32.User32, "MonitorFromPoint")
	getDpiForMonitor    = win32.NewProc(win32.Shcore, "GetDpiForMonitor")
)

const (
	ddAttached = 0x1
	ddPrimary  = 0x4

	eddInterfaceName = 0x1
	enumCurrent      = 0xffffffff // ENUM_CURRENT_SETTINGS
	enumRegistry     = 0xfffffffe // ENUM_REGISTRY_SETTINGS

	dmPosition  = 0x00000020
	dmWidth     = 0x00080000
	dmHeight    = 0x00100000
	dmFrequency = 0x00400000

	cdsUpdateRegistry = 0x00000001
	cdsNoReset        = 0x10000000
)

type displayDevice struct {
	cb    uint32
	name  [32]uint16
	str   [128]uint16
	flags uint32
	id    [128]uint16
	key   [128]uint16
}

// DEVMODEW, display variant.
type devMode struct {
	deviceName                                     [32]uint16
	specVersion, driverVersion, size, driverExtra  uint16
	fields                                         uint32
	x, y                                           int32
	orientation, fixedOutput                       uint32
	color, duplex, yResolution, ttOption, collate  int16
	formName                                       [32]uint16
	logPixels                                      uint16
	bitsPerPel, width, height, flags, frequency    uint32
	icm, intent, media, dither, r1, r2, panW, panH uint32
}

func init() {
	if unsafe.Sizeof(displayDevice{}) != 840 || unsafe.Sizeof(devMode{}) != 220 {
		panic("vdisplay: DISPLAY_DEVICEW or DEVMODEW layout")
	}
}

// adapter is one display source (\\.\DISPLAYn) and the monitor on it.
type adapter struct {
	device    string // \\.\DISPLAYn
	str       string // driver's name, e.g. "Virtual Display Driver"
	monitorID string // device interface path of the monitor; "" if none is connected
	attached  bool
	primary   bool
}

func adapters() []adapter {
	var out []adapter
	for i := uint32(0); ; i++ {
		d := displayDevice{cb: uint32(unsafe.Sizeof(displayDevice{}))}
		if enumDisplayDevices.Call(0, uintptr(i), win32.P(&d), 0) == 0 {
			return out
		}
		a := adapter{device: win32.UTF16(d.name[:]), str: win32.UTF16(d.str[:]),
			attached: d.flags&ddAttached != 0, primary: d.flags&ddPrimary != 0}
		m := displayDevice{cb: uint32(unsafe.Sizeof(displayDevice{}))}
		if enumDisplayDevices.Call(uintptr(unsafe.Pointer(&d.name[0])), 0, win32.P(&m), eddInterfaceName) != 0 {
			a.monitorID = win32.UTF16(m.id[:])
		}
		out = append(out, a)
	}
}

func isVDD(a adapter) bool {
	s := strings.ToLower(a.str)
	return strings.Contains(s, "virtual display driver") || strings.Contains(s, "iddsampledriver")
}

// vddMonitors are VDD's connected monitors in connector order.
func vddMonitors() []adapter {
	var out []adapter
	for _, a := range adapters() {
		if isVDD(a) && a.monitorID != "" {
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].monitorID < out[j].monitorID })
	return out
}

func currentMode(device string) (devMode, bool) {
	dm := devMode{size: uint16(unsafe.Sizeof(devMode{}))}
	ok := enumDisplaySettings.Call(win32.S(device), enumCurrent, win32.P(&dm), 0) != 0
	return dm, ok && dm.width > 0
}

func dpiAt(x, y int32) float64 {
	if !getDpiForMonitor.Available() {
		return 1
	}
	h := monitorFromPoint.Call(uintptr(uint32(x))|uintptr(uint32(y))<<32, 2) // MONITOR_DEFAULTTONEAREST
	var dx, dy uint32
	if getDpiForMonitor.Call(h, 0, win32.P(&dx), win32.P(&dy)) != 0 || dx == 0 {
		return 1
	}
	return float64(dx) / 96
}

// ---------------------------------------------------------------- outputs

func (w *Windows) Outputs() ([]Output, error) {
	w.mu.Lock()
	names := w.slotNames()
	w.mu.Unlock()
	var outs []Output
	for _, a := range adapters() {
		if !a.attached {
			continue
		}
		dm, ok := currentMode(a.device)
		if !ok {
			continue
		}
		o := Output{
			Name: strings.TrimPrefix(a.device, `\\.\`), Device: a.device,
			X: int(dm.x), Y: int(dm.y), W: int(dm.width), H: int(dm.height),
			PxW: int(dm.width), PxH: int(dm.height),
			Scale:   dpiAt(dm.x+int32(dm.width)/2, dm.y+int32(dm.height)/2),
			Virtual: isVDD(a), Primary: a.primary,
		}
		if n, ok := names[a.device]; ok {
			o.Name = n
		}
		outs = append(outs, o)
	}
	if len(outs) == 0 {
		return nil, errors.New("Windows reports no active monitors")
	}
	return outs, nil
}

// slotNames maps the \\.\DISPLAYn of each of our connectors to its stable
// name. Called with w.mu held.
func (w *Windows) slotNames() map[string]string {
	m := map[string]string{}
	if len(w.slots) == 0 {
		return m
	}
	mons := vddMonitors()
	for i, name := range w.slots {
		if k := w.base + i; k < len(mons) {
			m[mons[k].device] = name
		}
	}
	return m
}

// device finds the \\.\DISPLAYn behind one of our names.
func (w *Windows) device(name string) (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for dev, n := range w.slotNames() {
		if n == name {
			return dev, true
		}
	}
	return "", false
}

// ---------------------------------------------------------------- create

func (w *Windows) Create(id string, s Spec) (string, error) {
	if !vddPresent() {
		return "", ErrUnsupported
	}
	name := "OVERSPAN-" + id
	refresh := s.Refresh
	if refresh <= 0 {
		refresh = 60
	}
	if err := vddAddMode(s.Width, s.Height, refresh); err != nil && err != errModeKnown {
		// VDD's built-in modes may still fit; the mode check below tells.
		fmt.Fprintf(os.Stderr, "[warn] could not add %dx%d to the Virtual Display Driver's modes: %v\n", s.Width, s.Height, err)
	}
	w.mu.Lock()
	w.slots = append(w.slots, name)
	w.specs[name] = s
	want := w.base + len(w.slots)
	w.mu.Unlock()
	fail := func(err error) (string, error) {
		w.Remove(name)
		return "", err
	}
	if err := w.setCount(want); err != nil {
		return fail(fmt.Errorf("Virtual Display Driver: %w", err))
	}
	if !waitFor(15*time.Second, func() bool { return len(vddMonitors()) >= want }) {
		return fail(errors.New("the Virtual Display Driver did not add a monitor"))
	}
	if !waitFor(5*time.Second, func() bool { _, ok := w.device(name); return ok }) {
		return fail(errors.New("the new virtual monitor did not show up"))
	}
	settle(3 * time.Second)
	s.Place = w.placeKey(name, s)
	w.mu.Lock()
	w.specs[name] = s
	w.mu.Unlock()
	if err := w.apply(name, s); err != nil {
		return fail(err)
	}
	return name, nil
}

// settle waits until the monitor list stops changing after a driver reload.
func settle(max time.Duration) {
	snap := func() string { return fmt.Sprint(adapters()) }
	deadline := time.Now().Add(max)
	last, since := snap(), time.Now()
	for time.Now().Before(deadline) {
		time.Sleep(250 * time.Millisecond)
		if cur := snap(); cur != last {
			last, since = cur, time.Now()
		} else if time.Since(since) >= time.Second {
			return
		}
	}
}

// placeKey freezes the position into the spec so Enforce keeps it there.
func (w *Windows) placeKey(name string, s Spec) string {
	if strings.Contains(s.Place, ",") {
		return s.Place
	}
	outs, _ := w.Outputs()
	var others []Output
	for _, o := range outs {
		if o.Name != name {
			others = append(others, o)
		}
	}
	x, y := Place(others, s.Width, s.Height, s.Place)
	return fmt.Sprintf("%d,%d", x, y)
}

func (w *Windows) apply(name string, s Spec) error {
	dev, ok := w.device(name)
	if !ok {
		return fmt.Errorf("%s is gone", name)
	}
	var x, y int32
	fmt.Sscanf(s.Place, "%d,%d", &x, &y)
	refresh := s.Refresh
	if refresh <= 0 {
		refresh = 60
	}
	dm := devMode{size: uint16(unsafe.Sizeof(devMode{})), fields: dmPosition | dmWidth | dmHeight | dmFrequency,
		x: x, y: y, width: uint32(s.Width), height: uint32(s.Height), frequency: uint32(refresh)}
	if r := int32(changeDisplay.Call(win32.S(dev), win32.P(&dm), 0, cdsUpdateRegistry|cdsNoReset, 0)); r != 0 {
		return fmt.Errorf("Windows refused %dx%d for %s (code %d): add the mode to the Virtual Display Driver's settings", s.Width, s.Height, name, r)
	}
	if r := int32(changeDisplay.Call(0, 0, 0, 0, 0)); r != 0 {
		return fmt.Errorf("Windows could not apply the monitor layout (code %d)", r)
	}
	return nil
}

func (w *Windows) Enforce(name string, s Spec) error {
	dev, ok := w.device(name)
	if !ok {
		return fmt.Errorf("%s is gone", name)
	}
	w.mu.Lock()
	w.specs[name] = s
	w.mu.Unlock()
	var x, y int32
	fmt.Sscanf(s.Place, "%d,%d", &x, &y)
	if dm, ok := currentMode(dev); ok && int(dm.width) == s.Width && int(dm.height) == s.Height && dm.x == x && dm.y == y {
		return nil
	}
	if vddAddMode(s.Width, s.Height, max(s.Refresh, 60)) == nil {
		// a new mode needs a reload before Windows offers it
		if dm, ok := currentMode(dev); ok && (int(dm.width) != s.Width || int(dm.height) != s.Height) {
			w.mu.Lock()
			n := w.base + len(w.slots)
			w.mu.Unlock()
			w.setCount(n)
			settle(5 * time.Second)
		}
	}
	return w.apply(name, s)
}

// Remove drops one of our monitors. VDD can only change how many monitors
// it has, so the last connector goes; monitors after the removed one move
// down a connector and are put back to their own mode and place.
func (w *Windows) Remove(name string) error {
	w.mu.Lock()
	i := -1
	for k, n := range w.slots {
		if n == name {
			i = k
		}
	}
	if i < 0 {
		w.mu.Unlock()
		return nil
	}
	w.slots = append(w.slots[:i], w.slots[i+1:]...)
	delete(w.specs, name)
	n := w.base + len(w.slots)
	moved := map[string]Spec{}
	for _, m := range w.slots[i:] {
		moved[m] = w.specs[m]
	}
	w.mu.Unlock()
	err := w.setCount(n)
	if err == nil {
		waitFor(10*time.Second, func() bool { return len(vddMonitors()) <= n })
		if len(moved) > 0 {
			settle(3 * time.Second)
			for m, s := range moved {
				w.apply(m, s)
			}
		}
	}
	return err
}

// ---------------------------------------------------------------- VDD

const vddPipe = `\\.\pipe\MTTVirtualDisplayPipe`

// vddState remembers how many VDD monitors were the person's own, so the
// next run can remove what a killed run left behind.
type vddState struct {
	Base  int `json:"base"`
	Count int `json:"count"`
}

func vddStatePath() string {
	dir, _ := os.UserCacheDir() // %LOCALAPPDATA%
	return filepath.Join(dir, "Overspan", "vdd.json")
}

func loadVDDState() (vddState, bool) {
	var st vddState
	b, err := os.ReadFile(vddStatePath())
	return st, err == nil && json.Unmarshal(b, &st) == nil
}

func saveVDDState(base, count int) {
	p := vddStatePath()
	if count <= base {
		os.Remove(p)
		return
	}
	os.MkdirAll(filepath.Dir(p), 0o755)
	b, _ := json.Marshal(vddState{Base: base, Count: count})
	os.WriteFile(p, b, 0o644)
}

// setCount changes how many monitors VDD has and remembers it.
func (w *Windows) setCount(n int) error {
	saveVDDState(w.base, n)
	return vddCommand(fmt.Sprintf("SETDISPLAYCOUNT %d", n))
}

func vddPresent() bool {
	r, err := vddAsk("PING")
	return err == nil && strings.Contains(r, "PONG")
}

// vddCommand sends one command; VDD handles one message per connection.
func vddCommand(cmd string) error {
	_, err := vddTalk(cmd, false)
	return err
}

func vddAsk(cmd string) (string, error) { return vddTalk(cmd, true) }

func vddTalk(cmd string, reply bool) (string, error) {
	f, err := os.OpenFile(vddPipe, os.O_RDWR, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	u := utf16.Encode([]rune(cmd))
	b := make([]byte, 2*len(u))
	for i, c := range u {
		b[2*i], b[2*i+1] = byte(c), byte(c>>8)
	}
	if _, err := f.Write(b); err != nil {
		return "", err
	}
	if !reply {
		return "", nil
	}
	got := make(chan string, 1)
	go func() {
		buf := make([]byte, 512)
		n, _ := f.Read(buf)
		got <- string(buf[:n])
	}()
	select {
	case r := <-got:
		return r, nil
	case <-time.After(2 * time.Second):
		return "", errors.New("no answer from the Virtual Display Driver")
	}
}

// vddSettingsPath finds vdd_settings.xml the way the driver does.
func vddSettingsPath() string {
	dir := `C:\VirtualDisplayDriver`
	var k syscall.Handle
	if syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, win32.Str(`SOFTWARE\MikeTheTech\VirtualDisplayDriver`), 0, syscall.KEY_READ, &k) == nil {
		var buf [260]uint16
		n := uint32(len(buf) * 2)
		if syscall.RegQueryValueEx(k, win32.Str("VDDPATH"), nil, nil, (*byte)(unsafe.Pointer(&buf[0])), &n) == nil {
			if s := win32.UTF16(buf[:]); s != "" {
				dir = s
			}
		}
		syscall.RegCloseKey(k)
	}
	return filepath.Join(dir, "vdd_settings.xml")
}

func vddCount() (int, bool) {
	b, err := os.ReadFile(vddSettingsPath())
	if err != nil {
		return 0, false
	}
	return xmlCount(string(b))
}

// vddAddMode makes sure VDD offers w×h@refresh. It returns nil when the mode
// was added, errModeKnown when it was there already.
func vddAddMode(w, h, refresh int) error {
	path := vddSettingsPath()
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	out, added := xmlAddResolution(string(b), w, h, refresh)
	if !added {
		return errModeKnown
	}
	return os.WriteFile(path, []byte(out), 0o644)
}
