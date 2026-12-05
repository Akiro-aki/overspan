// Package tray puts an icon with a menu in the system tray. On Windows that
// is Shell_NotifyIcon on a hidden window, with a popup menu built from the
// current State on every right click, and balloon notifications.
package tray

import (
	"errors"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"overspan/internal/win32"
)

var (
	shellNotifyIcon    = win32.NewProc(win32.Shell32, "Shell_NotifyIconW")
	registerClassEx    = win32.NewProc(win32.User32, "RegisterClassExW")
	createWindowEx     = win32.NewProc(win32.User32, "CreateWindowExW")
	defWindowProc      = win32.NewProc(win32.User32, "DefWindowProcW")
	destroyWindow      = win32.NewProc(win32.User32, "DestroyWindow")
	getMessage         = win32.NewProc(win32.User32, "GetMessageW")
	translateMessage   = win32.NewProc(win32.User32, "TranslateMessage")
	dispatchMessage    = win32.NewProc(win32.User32, "DispatchMessageW")
	postMessage        = win32.NewProc(win32.User32, "PostMessageW")
	postQuitMessage    = win32.NewProc(win32.User32, "PostQuitMessage")
	registerWindowMsg  = win32.NewProc(win32.User32, "RegisterWindowMessageW")
	createPopupMenu    = win32.NewProc(win32.User32, "CreatePopupMenu")
	appendMenu         = win32.NewProc(win32.User32, "AppendMenuW")
	destroyMenu        = win32.NewProc(win32.User32, "DestroyMenu")
	trackPopupMenu     = win32.NewProc(win32.User32, "TrackPopupMenu")
	setForeground      = win32.NewProc(win32.User32, "SetForegroundWindow")
	getCursorPos       = win32.NewProc(win32.User32, "GetCursorPos")
	createIconIndirect = win32.NewProc(win32.User32, "CreateIconIndirect")
	destroyIcon        = win32.NewProc(win32.User32, "DestroyIcon")
	getSystemMetrics   = win32.NewProc(win32.User32, "GetSystemMetrics")
	createDIBSection   = win32.NewProc(win32.Gdi32, "CreateDIBSection")
	createBitmap       = win32.NewProc(win32.Gdi32, "CreateBitmap")
	deleteObject       = win32.NewProc(win32.Gdi32, "DeleteObject")
)

const (
	wmDestroy     = 0x0002
	wmClose       = 0x0010
	wmNull        = 0x0000
	wmContextMenu = 0x007B
	wmLButtonUp   = 0x0202
	wmApp         = 0x8000
	wmTray        = wmApp + 1 // the icon's callback
	wmShowMenu    = wmApp + 2 // show the menu from another thread

	ninSelect           = 0x0400
	ninKeySelect        = 0x0401
	ninBalloonUserClick = 0x0405

	nimAdd        = 0
	nimModify     = 1
	nimDelete     = 2
	nimSetVersion = 4

	nifMessage  = 0x01
	nifIcon     = 0x02
	nifTip      = 0x04
	nifInfo     = 0x10
	nifShowTip  = 0x80
	niifInfo    = 0x01
	niifNoSound = 0x10

	mfString    = 0x0000
	mfGrayed    = 0x0001
	mfChecked   = 0x0008
	mfPopup     = 0x0010
	mfSeparator = 0x0800

	tpmRightButton = 0x0002
	tpmReturnCmd   = 0x0100
	tpmNoNotify    = 0x0080
)

// NOTIFYICONDATAW, the Vista and newer layout.
type notifyIconData struct {
	size        uint32
	hwnd        uintptr
	id          uint32
	flags       uint32
	callback    uint32
	icon        uintptr
	tip         [128]uint16
	state       uint32
	stateMask   uint32
	info        [256]uint16
	version     uint32
	infoTitle   [64]uint16
	infoFlags   uint32
	guid        win32.GUID
	balloonIcon uintptr
}

func init() {
	if unsafe.Sizeof(notifyIconData{}) != 976 {
		panic("tray: NOTIFYICONDATAW layout")
	}
}

// Item is our icon in the tray.
type Item struct {
	// OnActivate runs on a left click; OnBalloon when a notification is
	// clicked; OnQuit when Windows asks the program to close (taskkill, or
	// the session ending). All run on their own goroutine.
	OnActivate func(activationToken string)
	OnBalloon  func()
	OnQuit     func()

	mu       sync.Mutex
	hwnd     uintptr
	title    string
	state    State
	icons    map[Badge]uintptr
	created  uint32 // TaskbarCreated: Explorer restarted, add the icon again
	done     chan struct{}
	callback uintptr
	closing  bool // Close was called: WM_CLOSE is ours
}

var items sync.Map // hwnd -> *Item

// New adds the icon to the tray.
func New(id, title string) (*Item, error) {
	it := &Item{title: title, icons: map[Badge]uintptr{}, done: make(chan struct{})}
	ready := make(chan error, 1)
	go it.run(id, ready)
	if err := <-ready; err != nil {
		return nil, err
	}
	return it, nil
}

// Hosted: Windows always has a tray.
func (it *Item) Hosted() bool { return true }

// Done is closed when the icon is gone.
func (it *Item) Done() <-chan struct{} { return it.done }

// The window and its messages live on one locked OS thread.
func (it *Item) run(id string, ready chan<- error) {
	runtime.LockOSThread()
	defer close(it.done)
	class := win32.Str("Overspan." + id)
	it.callback = syscall.NewCallback(wndProc)
	wc := struct {
		size, style                  uint32
		proc                         uintptr
		clsExtra, wndExtra           int32
		instance, icon, cursor, back uintptr
		menuName, className          *uint16
		iconSm                       uintptr
	}{proc: it.callback, className: class}
	wc.size = uint32(unsafe.Sizeof(wc))
	registerClassEx.Call(win32.P(&wc)) // fails harmlessly if registered already
	hwnd, err := createWindowEx.Call2(0, uintptr(unsafe.Pointer(class)), win32.S(it.title), 0, 0, 0, 0, 0, 0, 0, 0, 0)
	if hwnd == 0 {
		ready <- err
		return
	}
	it.mu.Lock()
	it.hwnd = hwnd
	it.created = uint32(registerWindowMsg.Call(win32.S("TaskbarCreated")))
	it.mu.Unlock()
	items.Store(hwnd, it)
	defer items.Delete(hwnd)
	if !it.add() {
		destroyWindow.Call(hwnd)
		ready <- errors.New("Shell_NotifyIcon refused the icon")
		return
	}
	ready <- nil
	var msg struct {
		hwnd    uintptr
		message uint32
		wParam  uintptr
		lParam  uintptr
		time    uint32
		pt      win32.POINT
		private uint32
	}
	for int32(getMessage.Call(win32.P(&msg), 0, 0, 0)) > 0 {
		translateMessage.Call(win32.P(&msg))
		dispatchMessage.Call(win32.P(&msg))
	}
}

func wndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	v, ok := items.Load(hwnd)
	if !ok {
		return defWindowProc.Call(hwnd, uintptr(msg), wParam, lParam)
	}
	it := v.(*Item)
	switch msg {
	case wmTray:
		switch uint32(lParam & 0xffff) {
		case wmLButtonUp, ninSelect, ninKeySelect:
			if f := it.OnActivate; f != nil {
				go f("")
			}
		case wmContextMenu:
			it.showMenu(int32(int16(wParam)), int32(int16(wParam>>16)))
		case ninBalloonUserClick:
			if f := it.OnBalloon; f != nil {
				go f()
			}
		}
		return 0
	case wmShowMenu:
		var p win32.POINT
		getCursorPos.Call(win32.P(&p))
		it.showMenu(p.X, p.Y)
		return 0
	case wmClose:
		it.mu.Lock()
		ours := it.closing
		it.mu.Unlock()
		if !ours {
			if f := it.OnQuit; f != nil {
				go f() // the program's shutdown calls Close, which comes back here
				return 0
			}
		}
		it.remove()
		it.mu.Lock()
		for b, h := range it.icons {
			destroyIcon.Call(h)
			delete(it.icons, b)
		}
		it.mu.Unlock()
		destroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		postQuitMessage.Call(0)
		return 0
	}
	if it.created != 0 && msg == it.created {
		it.add()
		return 0
	}
	return defWindowProc.Call(hwnd, uintptr(msg), wParam, lParam)
}

func (it *Item) data(flags uint32) notifyIconData {
	nd := notifyIconData{hwnd: it.hwnd, id: 1, flags: flags | nifMessage, callback: wmTray}
	nd.size = uint32(unsafe.Sizeof(nd))
	return nd
}

// add puts the icon in the tray. Called on the window's thread.
func (it *Item) add() bool {
	it.mu.Lock()
	nd := it.data(nifIcon | nifTip | nifShowTip)
	nd.icon = it.icon(it.state.Badge)
	copyUTF16(nd.tip[:], it.tooltip())
	it.mu.Unlock()
	shellNotifyIcon.Call(nimDelete, win32.P(&nd))
	if shellNotifyIcon.Call(nimAdd, win32.P(&nd)) == 0 {
		return false
	}
	nd.version = 4 // NOTIFYICON_VERSION_4: richer callbacks
	shellNotifyIcon.Call(nimSetVersion, win32.P(&nd))
	return true
}

func (it *Item) remove() {
	it.mu.Lock()
	nd := it.data(0)
	it.mu.Unlock()
	shellNotifyIcon.Call(nimDelete, win32.P(&nd))
}

// tooltip is the title and status, as long as the tray shows. Called with
// it.mu held.
func (it *Item) tooltip() string {
	tip := it.state.Tooltip
	if tip == "" {
		tip = it.title
	}
	return tip
}

// Set updates the icon and tooltip; the menu is built from it on demand.
func (it *Item) Set(st State) {
	it.mu.Lock()
	old := it.state
	it.state = st
	nd := it.data(0)
	if old.Badge != st.Badge || it.icons[st.Badge] == 0 {
		nd.flags |= nifIcon
		nd.icon = it.icon(st.Badge)
	}
	if old.Tooltip != st.Tooltip {
		nd.flags |= nifTip | nifShowTip
		copyUTF16(nd.tip[:], it.tooltip())
	}
	it.mu.Unlock()
	if nd.flags != nifMessage {
		shellNotifyIcon.Call(nimModify, win32.P(&nd))
	}
}

// Notify shows a balloon (a toast on Windows 10 and 11) from the icon.
func (it *Item) Notify(title, body string) {
	it.mu.Lock()
	nd := it.data(nifInfo)
	it.mu.Unlock()
	copyUTF16(nd.infoTitle[:], title)
	copyUTF16(nd.info[:], body)
	nd.infoFlags = niifInfo
	shellNotifyIcon.Call(nimModify, win32.P(&nd))
}

// ShowMenu opens the menu at the pointer, as a right click would.
func (it *Item) ShowMenu() {
	it.mu.Lock()
	h := it.hwnd
	it.mu.Unlock()
	postMessage.Call(h, wmShowMenu, 0, 0)
}

// Close removes the icon.
func (it *Item) Close() {
	it.mu.Lock()
	h := it.hwnd
	it.closing = true
	it.mu.Unlock()
	postMessage.Call(h, wmClose, 0, 0)
	<-it.done
}

// showMenu builds the menu from the current state and runs the picked item.
// Called on the window's thread.
func (it *Item) showMenu(x, y int32) {
	it.mu.Lock()
	items := it.state.Menu
	h := it.hwnd
	it.mu.Unlock()
	var clicks []func()
	var build func([]MenuItem) uintptr
	build = func(ms []MenuItem) uintptr {
		menu := createPopupMenu.Call()
		for _, m := range ms {
			switch {
			case m.Separator:
				appendMenu.Call(menu, mfSeparator, 0, 0)
			case len(m.Children) > 0:
				appendMenu.Call(menu, mfPopup, build(m.Children), win32.S(menuLabel(m.Label)))
			default:
				flags := uintptr(mfString)
				if m.Disabled {
					flags |= mfGrayed
				}
				if m.Check == 2 {
					flags |= mfChecked
				}
				clicks = append(clicks, m.OnClick)
				appendMenu.Call(menu, flags, uintptr(len(clicks)), win32.S(menuLabel(m.Label)))
			}
		}
		return menu
	}
	menu := build(items)
	defer destroyMenu.Call(menu) // destroys the submenus too
	setForeground.Call(h)        // or the menu would not close on an outside click
	cmd := trackPopupMenu.Call(menu, tpmRightButton|tpmReturnCmd|tpmNoNotify, uintptr(x), uintptr(y), 0, h, 0)
	postMessage.Call(h, wmNull, 0, 0)
	if cmd > 0 && int(cmd) <= len(clicks) && clicks[cmd-1] != nil {
		go clicks[cmd-1]()
	}
}

// menuLabel keeps & literal (Win32 menus use it for the access key).
func menuLabel(s string) string { return strings.ReplaceAll(s, "&", "&&") }

func copyUTF16(dst []uint16, s string) {
	u, _ := syscall.UTF16FromString(s)
	if len(u) > len(dst) {
		u = u[:len(dst)]
		u[len(u)-1] = 0
	}
	copy(dst, u)
}

// icon makes (once per badge) an HICON from the shared artwork, at the
// tray's size. Called with it.mu held.
func (it *Item) icon(b Badge) uintptr {
	if h := it.icons[b]; h != 0 {
		return h
	}
	n := int(getSystemMetrics.Call(49)) // SM_CXSMICON, in physical pixels when DPI aware
	if n <= 0 {
		n = 16
	}
	argb := Icon(n, b)
	bih := struct {
		size                 uint32
		width, height        int32
		planes, bitCount     uint16
		compression, sizeImg uint32
		xppm, yppm           int32
		used, important      uint32
	}{size: 40, width: int32(n), height: -int32(n), planes: 1, bitCount: 32}
	var bits uintptr
	color := createDIBSection.Call(0, win32.P(&bih), 0, win32.P(&bits), 0, 0)
	if color == 0 {
		return 0
	}
	px := unsafe.Slice((*byte)(unsafe.Pointer(bits)), n*n*4)
	for i := 0; i < len(argb); i += 4 { // A R G B -> B G R A
		px[i], px[i+1], px[i+2], px[i+3] = argb[i+3], argb[i+2], argb[i+1], argb[i]
	}
	mask := createBitmap.Call(uintptr(n), uintptr(n), 1, 1, 0)
	ii := struct {
		icon        int32
		hotX, hotY  uint32
		mask, color uintptr
	}{icon: 1, mask: mask, color: color}
	h := createIconIndirect.Call(win32.P(&ii))
	deleteObject.Call(mask)
	deleteObject.Call(color)
	it.icons[b] = h
	return h
}
