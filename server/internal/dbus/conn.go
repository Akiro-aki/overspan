package dbus

import (
	"bufio"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Error is a D-Bus error reply.
type Error struct {
	Name string
	Text string
}

func (e *Error) Error() string {
	if e.Text != "" {
		return e.Name + ": " + e.Text
	}
	return e.Name
}

// ErrUnknownMethod answers a call nobody handles.
var ErrUnknownMethod = &Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}

// Handler answers one incoming method call: the reply's signature and values.
type Handler func(m *Message) (sig string, body []any, err error)

// Conn is a connection to a message bus.
type Conn struct {
	c      net.Conn
	r      *bufio.Reader
	wmu    sync.Mutex
	mu     sync.Mutex
	serial uint32
	calls  map[uint32]chan *Message
	objs   map[ObjectPath]map[string]Handler // path -> "iface.Member" -> handler
	sigs   []sigHandler
	closed chan struct{}
	err    error
	name   string // our unique name
}

type sigHandler struct {
	iface, member string
	fn            func(*Message)
}

// SessionBusAddress finds the session bus: $DBUS_SESSION_BUS_ADDRESS, else
// $XDG_RUNTIME_DIR/bus.
func SessionBusAddress() string {
	if a := os.Getenv("DBUS_SESSION_BUS_ADDRESS"); a != "" {
		return a
	}
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return "unix:path=" + dir + "/bus"
	}
	return ""
}

// dialAddress connects to the first unix address in a D-Bus address list.
func dialAddress(addr string) (net.Conn, error) {
	var last error = errors.New("no session bus address")
	for _, a := range strings.Split(addr, ";") {
		kind, rest, ok := strings.Cut(a, ":")
		if !ok || kind != "unix" {
			continue
		}
		kv := map[string]string{}
		for _, p := range strings.Split(rest, ",") {
			k, v, _ := strings.Cut(p, "=")
			if uv, err := url.PathUnescape(v); err == nil {
				v = uv
			}
			kv[k] = v
		}
		var path string
		switch {
		case kv["path"] != "":
			path = kv["path"]
		case kv["abstract"] != "":
			path = "@" + kv["abstract"]
		default:
			continue
		}
		c, err := net.DialTimeout("unix", path, 3*time.Second)
		if err == nil {
			return c, nil
		}
		last = err
	}
	return nil, last
}

// SessionBus connects to the session bus and says hello.
func SessionBus() (*Conn, error) { return Dial(SessionBusAddress()) }

// Dial connects to a bus address, authenticates and says hello.
func Dial(addr string) (*Conn, error) {
	c, err := dialAddress(addr)
	if err != nil {
		return nil, err
	}
	conn := &Conn{c: c, r: bufio.NewReaderSize(c, 64<<10), calls: map[uint32]chan *Message{},
		objs: map[ObjectPath]map[string]Handler{}, closed: make(chan struct{})}
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if err := conn.auth(); err != nil {
		c.Close()
		return nil, fmt.Errorf("dbus auth: %w", err)
	}
	c.SetDeadline(time.Time{})
	go conn.readLoop()
	r, err := conn.Call("org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "Hello", "")
	if err != nil {
		conn.Close()
		return nil, err
	}
	if len(r) > 0 {
		conn.name, _ = r[0].(string)
	}
	return conn, nil
}

func (c *Conn) auth() error {
	uid := strconv.Itoa(os.Getuid())
	if _, err := fmt.Fprintf(c.c, "\x00AUTH EXTERNAL %s\r\n", hex.EncodeToString([]byte(uid))); err != nil {
		return err
	}
	line, err := c.r.ReadString('\n')
	if err != nil {
		return err
	}
	if !strings.HasPrefix(line, "OK ") {
		return errors.New(strings.TrimSpace(line))
	}
	_, err = io.WriteString(c.c, "BEGIN\r\n")
	return err
}

// Name is the connection's unique bus name.
func (c *Conn) Name() string { return c.name }

// Done is closed when the connection drops.
func (c *Conn) Done() <-chan struct{} { return c.closed }

// Close drops the connection.
func (c *Conn) Close() error {
	err := c.c.Close()
	<-c.closed
	return err
}

func (c *Conn) send(m *Message) (uint32, error) {
	c.mu.Lock()
	c.serial++
	if c.serial == 0 {
		c.serial = 1
	}
	m.Serial = c.serial
	c.mu.Unlock()
	b, err := m.marshal()
	if err != nil {
		return 0, err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err = c.c.Write(b)
	return m.Serial, err
}

// Call invokes a method and waits for the reply's values.
func (c *Conn) Call(dest string, path ObjectPath, iface, member, sig string, args ...any) ([]any, error) {
	ch := make(chan *Message, 1)
	m := &Message{Type: typeCall, Destination: dest, Path: path, Interface: iface, Member: member, Sig: sig, Body: args}
	c.mu.Lock()
	c.serial++
	m.Serial = c.serial
	c.calls[m.Serial] = ch
	c.mu.Unlock()
	b, err := m.marshal()
	if err == nil {
		c.wmu.Lock()
		c.c.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_, err = c.c.Write(b)
		c.wmu.Unlock()
	}
	if err != nil {
		c.mu.Lock()
		delete(c.calls, m.Serial)
		c.mu.Unlock()
		return nil, err
	}
	select {
	case r := <-ch:
		if r.Type == typeError {
			e := &Error{Name: r.ErrorName}
			if len(r.Body) > 0 {
				e.Text, _ = r.Body[0].(string)
			}
			return nil, e
		}
		return r.Body, nil
	case <-c.closed:
		return nil, c.closeErr()
	case <-time.After(10 * time.Second):
		c.mu.Lock()
		delete(c.calls, m.Serial)
		c.mu.Unlock()
		return nil, fmt.Errorf("dbus: %s.%s timed out", iface, member)
	}
}

func (c *Conn) closeErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	return errors.New("dbus: connection closed")
}

// Emit sends a signal from one of our objects.
func (c *Conn) Emit(path ObjectPath, iface, member, sig string, args ...any) error {
	_, err := c.send(&Message{Type: typeSignal, Path: path, Interface: iface, Member: member, Sig: sig, Body: args})
	return err
}

// Export answers calls to path: methods maps "interface.Member" to handlers.
// Introspect and Ping are answered for every exported path.
func (c *Conn) Export(path ObjectPath, methods map[string]Handler) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.objs[path]
	if m == nil {
		m = map[string]Handler{}
		c.objs[path] = m
	}
	for k, h := range methods {
		m[k] = h
	}
}

// OnSignal calls fn for every signal of iface.member that reaches us (add a
// match rule with AddMatch for signals not sent to us directly).
func (c *Conn) OnSignal(iface, member string, fn func(*Message)) {
	c.mu.Lock()
	c.sigs = append(c.sigs, sigHandler{iface, member, fn})
	c.mu.Unlock()
}

// AddMatch asks the bus to route matching signals to us.
func (c *Conn) AddMatch(rule string) error {
	_, err := c.Call("org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "AddMatch", "s", rule)
	return err
}

// RequestName asks for a well-known name; true if we now own it.
func (c *Conn) RequestName(name string) (bool, error) {
	r, err := c.Call("org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "RequestName", "su", name, uint32(4)) // DO_NOT_QUEUE
	if err != nil {
		return false, err
	}
	code, _ := r[0].(uint32)
	return code == 1 || code == 4, nil // primary owner, or already owner
}

// NameHasOwner reports whether some connection owns name.
func (c *Conn) NameHasOwner(name string) bool {
	r, err := c.Call("org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "NameHasOwner", "s", name)
	if err != nil || len(r) == 0 {
		return false
	}
	ok, _ := r[0].(bool)
	return ok
}

func (c *Conn) readLoop() {
	defer close(c.closed)
	var first [16]byte
	for {
		if _, err := io.ReadFull(c.r, first[:]); err != nil {
			c.mu.Lock()
			c.err = err
			c.mu.Unlock()
			return
		}
		n, err := headerLen(first[:])
		if err != nil {
			c.mu.Lock()
			c.err = err
			c.mu.Unlock()
			c.c.Close()
			return
		}
		buf := make([]byte, n)
		copy(buf, first[:])
		if _, err := io.ReadFull(c.r, buf[16:]); err != nil {
			c.mu.Lock()
			c.err = err
			c.mu.Unlock()
			return
		}
		m, err := unmarshal(buf)
		if err != nil {
			continue // a message we cannot read is not worth the connection
		}
		switch m.Type {
		case typeReturn, typeError:
			c.mu.Lock()
			ch := c.calls[m.ReplySerial]
			delete(c.calls, m.ReplySerial)
			c.mu.Unlock()
			if ch != nil {
				ch <- m
			}
		case typeSignal:
			c.mu.Lock()
			var fns []func(*Message)
			for _, h := range c.sigs {
				if h.iface == m.Interface && h.member == m.Member {
					fns = append(fns, h.fn)
				}
			}
			c.mu.Unlock()
			for _, fn := range fns {
				go fn(m)
			}
		case typeCall:
			go c.dispatch(m)
		}
	}
}

func (c *Conn) dispatch(m *Message) {
	defer func() {
		if r := recover(); r != nil { // a malformed call must not take the program down
			if m.Flags&flagNoReply == 0 {
				c.send(&Message{Type: typeError, ReplySerial: m.Serial, Destination: m.Sender,
					ErrorName: "org.freedesktop.DBus.Error.InvalidArgs", Sig: "s", Body: []any{fmt.Sprint(r)}})
			}
		}
	}()
	c.mu.Lock()
	obj := c.objs[m.Path]
	h := obj[m.Interface+"."+m.Member]
	if h == nil && m.Interface == "" { // the interface is optional in calls
		for k, fn := range obj {
			if strings.HasSuffix(k, "."+m.Member) {
				h = fn
				break
			}
		}
	}
	c.mu.Unlock()
	var sig string
	var body []any
	var err error
	switch {
	case h != nil:
		sig, body, err = h(m)
	case m.Interface == "org.freedesktop.DBus.Peer" && m.Member == "Ping":
	case m.Interface == "org.freedesktop.DBus.Introspectable" && m.Member == "Introspect":
		sig, body = "s", []any{c.introspect(m.Path)}
	default:
		err = &Error{Name: ErrUnknownMethod.Name, Text: fmt.Sprintf("no method %s.%s on %s", m.Interface, m.Member, m.Path)}
	}
	if m.Flags&flagNoReply != 0 {
		return
	}
	reply := &Message{Type: typeReturn, ReplySerial: m.Serial, Destination: m.Sender, Sig: sig, Body: body}
	if err != nil {
		var de *Error
		if !errors.As(err, &de) {
			de = &Error{Name: "org.freedesktop.DBus.Error.Failed", Text: err.Error()}
		}
		reply = &Message{Type: typeError, ReplySerial: m.Serial, Destination: m.Sender, ErrorName: de.Name}
		if de.Text != "" {
			reply.Sig, reply.Body = "s", []any{de.Text}
		}
	}
	if _, err := c.send(reply); err != nil && sig != "" {
		// a reply that cannot be encoded is a bug in a handler: say so instead
		c.send(&Message{Type: typeError, ReplySerial: m.Serial, Destination: m.Sender,
			ErrorName: "org.freedesktop.DBus.Error.Failed", Sig: "s", Body: []any{err.Error()}})
	}
}

// introspect lists child nodes; objects add their own XML through an
// "org.freedesktop.DBus.Introspectable.Introspect" handler.
func (c *Conn) introspect(path ObjectPath) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var b strings.Builder
	b.WriteString(`<!DOCTYPE node PUBLIC "-//freedesktop//DTD D-BUS Object Introspection 1.0//EN" "http://www.freedesktop.org/standards/dbus/1.0/introspect.dtd"><node>`)
	prefix := strings.TrimSuffix(string(path), "/") + "/"
	seen := map[string]bool{}
	for p := range c.objs {
		if rest, ok := strings.CutPrefix(string(p), prefix); ok && rest != "" {
			child, _, _ := strings.Cut(rest, "/")
			if !seen[child] {
				seen[child] = true
				b.WriteString(`<node name="` + child + `"/>`)
			}
		}
	}
	b.WriteString("</node>")
	return b.String()
}
