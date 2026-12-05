package aoa

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"
)

// Transfers stay at or below 16 KiB, the accessory driver's buffer on the
// phone. Every transfer must also end with a short packet, or the other side
// waits for more: a length that is a multiple of the packet size (64 at full
// speed, 512 at high, 1024 at super speed) is cut one byte short.
const (
	maxTransfer = 16384
	packetAlign = 64
)

// The link carries many TCP-like streams over one USB pipe. The phone opens
// a stream for each connection the app (or its browser) makes to its local
// port; the computer joins each stream to the Overspan viewer server.
//
// Frame: type (1 byte), stream id (4 bytes, big endian), payload length
// (2 bytes, big endian), payload. The app's UsbMux.java speaks the same.
const (
	FrameHello = 1 // payload "OVERSPAN/1"; the phone sends it first, the computer answers. "OVERSPAN/1?" from the computer asks the phone to start over
	FrameOpen  = 2 // phone → computer: a new stream
	FrameData  = 3
	FrameClose = 4 // either way: the stream is finished
	FramePing  = 5 // computer → phone every few seconds; a write that stalls means the app is gone

	MaxPayload = 16000
	Hello      = "OVERSPAN/1"
	HelloAgain = Hello + "?"
	headerLen  = 7
)

// Serve runs the computer's end of a link until the transport fails. dial
// opens a connection to the viewer server for each stream; ready is called
// once the phone has said hello. Serve closes t when a ping cannot be sent,
// so a blocked read ends too.
func Serve(t io.ReadWriteCloser, dial func() (net.Conn, error), ready func()) error {
	l := &link{t: t, dial: dial, conns: map[uint32]net.Conn{}}
	defer l.closeAll()
	br := bufio.NewReaderSize(t, 2*maxTransfer)

	typ, id, p, err := readFrame(br)
	// A phone still linked to an earlier run of this server (it stays in
	// accessory mode across restarts) carries on mid-conversation: ask it to
	// start over, and refuse the streams it opens until it does.
	for asked := false; err == nil && typ != FrameHello; typ, id, p, err = readFrame(br) {
		if typ == FrameOpen {
			if err = l.send(FrameClose, id, nil); err != nil {
				return err
			}
		}
		if !asked {
			if err = l.send(FrameHello, 0, []byte(HelloAgain)); err != nil {
				return err
			}
			asked = true
		}
	}
	if err != nil {
		return err
	}
	if !strings.HasPrefix(string(p), "OVERSPAN/") {
		return errors.New("the phone did not say hello: is this the Overspan app?")
	}
	if string(p) != Hello {
		return fmt.Errorf("the app speaks %q, this computer %q: update both", p, Hello)
	}
	if err := l.send(FrameHello, 0, []byte(Hello)); err != nil {
		return err
	}
	if ready != nil {
		ready()
	}

	stop := make(chan struct{})
	defer close(stop)
	go func() {
		tick := time.NewTicker(3 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				if err := l.send(FramePing, 0, nil); err != nil {
					t.Close()
					return
				}
			}
		}
	}()

	for {
		typ, id, p, err := readFrame(br)
		if err != nil {
			return err
		}
		switch typ {
		case FrameOpen:
			if old := l.take(id); old != nil {
				old.Close()
			}
			c, err := l.dial()
			if err != nil {
				l.send(FrameClose, id, nil)
				continue
			}
			l.mu.Lock()
			l.conns[id] = c
			l.mu.Unlock()
			go l.pump(id, c)
		case FrameData:
			l.mu.Lock()
			c := l.conns[id]
			l.mu.Unlock()
			if c == nil {
				continue // already closed on this side
			}
			c.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := c.Write(p); err != nil {
				if l.take(id) != nil {
					c.Close()
					l.send(FrameClose, id, nil)
				}
			}
		case FrameClose:
			if c := l.take(id); c != nil {
				c.Close()
			}
		case FrameHello:
			// The app started over (it was restarted or reinstalled while the
			// phone stayed in accessory mode): its old streams are gone.
			l.closeAll()
			if err := l.send(FrameHello, 0, []byte(Hello)); err != nil {
				return err
			}
		case FramePing:
		default:
			return fmt.Errorf("unknown frame type %d", typ)
		}
	}
}

type link struct {
	t     io.ReadWriter
	dial  func() (net.Conn, error)
	wmu   sync.Mutex
	mu    sync.Mutex
	conns map[uint32]net.Conn
	buf   [headerLen + MaxPayload]byte
}

func readFrame(r io.Reader) (typ byte, id uint32, p []byte, err error) {
	var h [headerLen]byte
	if _, err = io.ReadFull(r, h[:]); err != nil {
		return
	}
	typ, id = h[0], binary.BigEndian.Uint32(h[1:5])
	n := int(binary.BigEndian.Uint16(h[5:7]))
	if n > MaxPayload {
		return 0, 0, nil, fmt.Errorf("frame of %d bytes is too long", n)
	}
	p = make([]byte, n)
	_, err = io.ReadFull(r, p)
	return
}

// send writes one frame; the header and payload go out in a single write.
func (l *link) send(typ byte, id uint32, p []byte) error {
	l.wmu.Lock()
	defer l.wmu.Unlock()
	l.buf[0] = typ
	binary.BigEndian.PutUint32(l.buf[1:5], id)
	binary.BigEndian.PutUint16(l.buf[5:7], uint16(len(p)))
	n := copy(l.buf[headerLen:], p)
	_, err := l.t.Write(l.buf[:headerLen+n])
	return err
}

func (l *link) take(id uint32) net.Conn {
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.conns[id]
	delete(l.conns, id)
	return c
}

// pump copies what the viewer server sends on one stream to the phone.
func (l *link) pump(id uint32, c net.Conn) {
	buf := make([]byte, MaxPayload)
	for {
		n, err := c.Read(buf)
		if n > 0 {
			if l.send(FrameData, id, buf[:n]) != nil {
				c.Close()
				return
			}
		}
		if err != nil {
			if l.take(id) != nil {
				l.send(FrameClose, id, nil)
			}
			c.Close()
			return
		}
	}
}

func (l *link) closeAll() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, c := range l.conns {
		c.Close()
		delete(l.conns, id)
	}
}
