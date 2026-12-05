//go:build linux

package aoa

import (
	"bufio"
	"encoding/binary"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
	"unsafe"
)

// The struct layouts must match the kernel's, or every transfer fails.
func TestIoctlNumbers(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) == 8 {
		want := map[string][2]uintptr{
			"CONTROL": {ioctlControl, 0xc0185500}, "BULK": {ioctlBulk, 0xc0185502},
			"SUBMITURB": {ioctlSubmitURB, 0x8038550a}, "DISCARDURB": {ioctlDiscardURB, 0x550b},
			"REAPURB": {ioctlReapURB, 0x4008550c}, "CLAIMINTERFACE": {ioctlClaim, 0x8004550f},
			"RELEASEINTERFACE": {ioctlRelease, 0x80045510},
		}
		for name, v := range want {
			if v[0] != v[1] {
				t.Errorf("USBDEVFS_%s = %#x, want %#x", name, v[0], v[1])
			}
		}
	} else if runtime.GOARCH == "386" || runtime.GOARCH == "arm" {
		if ioctlControl != 0xc0105500 || ioctlSubmitURB != 0x802c550a || ioctlReapURB != 0x4004550c {
			t.Errorf("32-bit ioctl numbers: %#x %#x %#x", ioctlControl, ioctlSubmitURB, ioctlReapURB)
		}
	}
	if off := unsafe.Offsetof(urb{}.Buffer); unsafe.Sizeof(uintptr(0)) == 8 && off != 16 {
		t.Errorf("urb.buffer at %d, want 16", off)
	}
}

func TestChunkEndsShort(t *testing.T) {
	for n := 1; n < 70000; n++ {
		c := chunk(n)
		if c < 1 || c > n || c >= maxTransfer || c%packetAlign == 0 {
			t.Fatalf("chunk(%d) = %d", n, c)
		}
	}
}

func TestScan(t *testing.T) {
	root := t.TempDir()
	put := func(path, val string) {
		p := filepath.Join(root, path)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(val+"\n"), 0o644)
	}
	// a phone in accessory mode with adb, a phone in normal mode, a mouse, a root hub
	put("3-2/idVendor", "18d1")
	put("3-2/idProduct", "2d01")
	put("3-2/busnum", "3")
	put("3-2/devnum", "21")
	put("3-2/bDeviceClass", "00")
	put("3-2/manufacturer", "Google")
	put("3-2/product", "Pixel 8")
	put("3-2/serial", "39021FDH")
	put("3-2/3-2:1.0/bInterfaceNumber", "00")
	put("3-2/3-2:1.0/bInterfaceClass", "ff")
	put("3-2/3-2:1.0/bInterfaceSubClass", "ff")
	put("3-2/3-2:1.0/bInterfaceProtocol", "00")
	put("3-2/3-2:1.0/ep_81/type", "Bulk")
	put("3-2/3-2:1.0/ep_81/bEndpointAddress", "81")
	put("3-2/3-2:1.0/ep_01/type", "Bulk")
	put("3-2/3-2:1.0/ep_01/bEndpointAddress", "01")
	put("3-2/3-2:1.1/bInterfaceNumber", "01")
	put("3-2/3-2:1.1/bInterfaceClass", "ff")
	put("3-2/3-2:1.1/bInterfaceSubClass", "42")
	put("3-2/3-2:1.1/bInterfaceProtocol", "01")
	put("1-4/idVendor", "04e8")
	put("1-4/idProduct", "6860")
	put("1-4/busnum", "1")
	put("1-4/devnum", "5")
	put("1-4/product", "SAMSUNG_Android")
	put("3-1/idVendor", "04d9")
	put("3-1/idProduct", "fc30")
	put("3-1/busnum", "3")
	put("3-1/devnum", "12")
	put("3-1/3-1:1.0/bInterfaceNumber", "00")
	put("3-1/3-1:1.0/bInterfaceClass", "03")
	put("usb1/idVendor", "1d6b")

	got := map[string]Info{}
	for _, i := range Scan(root) {
		got[i.Name] = i
	}
	if len(got) != 3 {
		t.Fatalf("scanned %d devices, want 3: %+v", len(got), got)
	}
	acc := got["3-2"]
	if !acc.IsAccessory() || acc.LooksLikeAndroid() || acc.Path() != "/dev/bus/usb/003/021" || acc.Key() != "39021FDH" || acc.Model() != "Google Pixel 8" {
		t.Errorf("accessory: %+v", acc)
	}
	if len(acc.Ifaces) != 2 || acc.Ifaces[0].Number != 0 || acc.Ifaces[0].BulkIn != 0x81 || acc.Ifaces[0].BulkOut != 0x01 {
		t.Errorf("accessory interfaces: %+v", acc.Ifaces)
	}
	if p := got["1-4"]; p.IsAccessory() || !p.LooksLikeAndroid() || p.Key() != "port-1-4" {
		t.Errorf("samsung phone: %+v", p)
	}
	if m := got["3-1"]; m.LooksLikeAndroid() || m.IsAccessory() {
		t.Errorf("a mouse must not look like a phone: %+v", m)
	}
}

// fakePhone is the app's side of the link, written against the frame format
// independently of the server's code.
type fakePhone struct {
	c  net.Conn
	br *bufio.Reader
}

func (p *fakePhone) send(typ byte, id uint32, payload []byte) {
	b := make([]byte, headerLen+len(payload))
	b[0] = typ
	binary.BigEndian.PutUint32(b[1:], id)
	binary.BigEndian.PutUint16(b[5:], uint16(len(payload)))
	copy(b[headerLen:], payload)
	p.c.Write(b)
}

func (p *fakePhone) recv(t *testing.T) (byte, uint32, []byte) {
	for {
		var h [headerLen]byte
		if _, err := io.ReadFull(p.br, h[:]); err != nil {
			t.Fatalf("phone read: %v", err)
		}
		b := make([]byte, binary.BigEndian.Uint16(h[5:]))
		io.ReadFull(p.br, b)
		if h[0] != FramePing {
			return h[0], binary.BigEndian.Uint32(h[1:]), b
		}
	}
}

func TestMuxCarriesStreams(t *testing.T) {
	// a stand-in for the viewer server: echoes with a prefix, then closes
	srv, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	go func() {
		for {
			c, err := srv.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				buf := make([]byte, 64)
				n, _ := c.Read(buf)
				c.Write(append([]byte("echo:"), buf[:n]...))
			}()
		}
	}()

	computer, phoneEnd := net.Pipe()
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- Serve(computer, func() (net.Conn, error) { return net.Dial("tcp", srv.Addr().String()) }, func() { close(ready) })
	}()
	p := &fakePhone{c: phoneEnd, br: bufio.NewReader(phoneEnd)}
	go p.send(FrameHello, 0, []byte(Hello))
	if typ, _, b := p.recv(t); typ != FrameHello || string(b) != Hello {
		t.Fatalf("computer answered %d %q", typ, b)
	}
	select {
	case <-ready:
	case <-time.After(time.Second):
		t.Fatal("ready was not called")
	}

	// two streams at once
	go func() {
		p.send(FrameOpen, 1, nil)
		p.send(FrameOpen, 2, nil)
		p.send(FrameData, 2, []byte("two"))
		p.send(FrameData, 1, []byte("one"))
	}()
	got := map[uint32]string{}
	closed := map[uint32]bool{}
	for len(closed) < 2 {
		typ, id, b := p.recv(t)
		switch typ {
		case FrameData:
			got[id] += string(b)
		case FrameClose:
			closed[id] = true
		default:
			t.Fatalf("unexpected frame %d", typ)
		}
	}
	if got[1] != "echo:one" || got[2] != "echo:two" {
		t.Errorf("streams carried %q", got)
	}

	// the app restarts mid-session and says hello again: answered, old streams dropped
	go func() {
		p.send(FrameOpen, 9, nil)
		p.send(FrameHello, 0, []byte(Hello))
	}()
	if typ, _, b := p.recv(t); typ != FrameHello || string(b) != Hello {
		t.Fatalf("a second hello was answered with %d %q", typ, b)
	}

	phoneEnd.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not end when the link dropped")
	}
}

// A phone still linked to an earlier run of the server sends streams
// straight away: the server refuses them and asks it to say hello again.
func TestMuxAsksALeftoverLinkToStartOver(t *testing.T) {
	computer, phoneEnd := net.Pipe()
	ready := make(chan struct{})
	go Serve(computer, func() (net.Conn, error) { return nil, io.EOF }, func() { close(ready) })
	p := &fakePhone{c: phoneEnd, br: bufio.NewReader(phoneEnd)}
	go p.send(FrameOpen, 7, nil)
	typ1, id1, _ := p.recv(t)
	typ2, _, b2 := p.recv(t)
	if typ1 != FrameClose || id1 != 7 || typ2 != FrameHello || string(b2) != HelloAgain {
		t.Fatalf("got %d/%d then %d %q, want CLOSE 7 then HELLO %q", typ1, id1, typ2, b2, HelloAgain)
	}
	go p.send(FrameHello, 0, []byte(Hello))
	if typ, _, b := p.recv(t); typ != FrameHello || string(b) != Hello {
		t.Fatalf("after hello the computer answered %d %q", typ, b)
	}
	select {
	case <-ready:
	case <-time.After(time.Second):
		t.Fatal("the link did not come up after the second hello")
	}
	phoneEnd.Close()
}

func TestMuxRejectsStrangers(t *testing.T) {
	computer, phoneEnd := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- Serve(computer, nil, nil) }()
	p := &fakePhone{c: phoneEnd, br: bufio.NewReader(phoneEnd)}
	go p.send(FrameHello, 0, []byte("SOMETHING/9"))
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a link that says something else must fail")
		}
	case <-time.After(time.Second):
		t.Fatal("Serve accepted a stranger")
	}
}
