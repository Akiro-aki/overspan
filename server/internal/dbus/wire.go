// Package dbus is a small D-Bus client: enough to put an icon in the
// desktop's tray (StatusNotifierItem), give it a menu and show notifications,
// with no cgo and no third-party modules. It speaks the wire protocol in
// little-endian over the session bus's unix socket.
package dbus

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// ObjectPath is a value of D-Bus type 'o'.
type ObjectPath string

// Signature is a value of D-Bus type 'g'.
type Signature string

// Variant is a value of D-Bus type 'v': a value with its own signature.
type Variant struct {
	Sig   string
	Value any
}

// V makes a variant, guessing the signature of simple values.
func V(v any) Variant {
	switch x := v.(type) {
	case bool:
		return Variant{"b", x}
	case byte:
		return Variant{"y", x}
	case int32:
		return Variant{"i", x}
	case int:
		return Variant{"i", int32(x)}
	case uint32:
		return Variant{"u", x}
	case int64:
		return Variant{"x", x}
	case uint64:
		return Variant{"t", x}
	case float64:
		return Variant{"d", x}
	case string:
		return Variant{"s", x}
	case ObjectPath:
		return Variant{"o", x}
	case []string:
		return Variant{"as", x}
	case Variant:
		return Variant{"v", x}
	}
	panic(fmt.Sprintf("dbus.V: give the signature for %T", v))
}

// ---------------------------------------------------------------- encoding

type encoder struct {
	b []byte
}

func (e *encoder) pad(n int) {
	for len(e.b)%n != 0 {
		e.b = append(e.b, 0)
	}
}

func (e *encoder) u32(v uint32) { e.pad(4); e.b = binary.LittleEndian.AppendUint32(e.b, v) }

// sigLen returns the length of the first complete type in sig.
func sigLen(sig string) (int, error) {
	if sig == "" {
		return 0, errors.New("empty signature")
	}
	switch sig[0] {
	case 'a':
		n, err := sigLen(sig[1:])
		return n + 1, err
	case '(', '{':
		end := byte(')')
		if sig[0] == '{' {
			end = '}'
		}
		i := 1
		for i < len(sig) && sig[i] != end {
			n, err := sigLen(sig[i:])
			if err != nil {
				return 0, err
			}
			i += n
		}
		if i >= len(sig) {
			return 0, errors.New("unclosed signature " + sig)
		}
		return i + 1, nil
	}
	if alignOf(sig[0]) == 0 {
		return 0, fmt.Errorf("unknown type %q", sig[0])
	}
	return 1, nil
}

// splitSig splits a signature into its complete types.
func splitSig(sig string) ([]string, error) {
	var out []string
	for sig != "" {
		n, err := sigLen(sig)
		if err != nil {
			return nil, err
		}
		out = append(out, sig[:n])
		sig = sig[n:]
	}
	return out, nil
}

func alignOf(c byte) int {
	switch c {
	case 'y', 'g', 'v':
		return 1
	case 'n', 'q':
		return 2
	case 'b', 'i', 'u', 's', 'o', 'a', 'h':
		return 4
	case 'x', 't', 'd', '(', '{':
		return 8
	}
	return 0
}

func (e *encoder) value(sig string, v any) error {
	bad := func() error { return fmt.Errorf("dbus: cannot encode %T as %q", v, sig) }
	switch sig[0] {
	case 'y':
		x, ok := v.(byte)
		if !ok {
			return bad()
		}
		e.b = append(e.b, x)
	case 'b':
		x, ok := v.(bool)
		if !ok {
			return bad()
		}
		var n uint32
		if x {
			n = 1
		}
		e.u32(n)
	case 'n', 'q':
		var n uint16
		switch x := v.(type) {
		case int16:
			n = uint16(x)
		case uint16:
			n = x
		default:
			return bad()
		}
		e.pad(2)
		e.b = binary.LittleEndian.AppendUint16(e.b, n)
	case 'i', 'u':
		var n uint32
		switch x := v.(type) {
		case int32:
			n = uint32(x)
		case uint32:
			n = x
		case int:
			n = uint32(x)
		default:
			return bad()
		}
		e.u32(n)
	case 'x', 't', 'd':
		var n uint64
		switch x := v.(type) {
		case int64:
			n = uint64(x)
		case uint64:
			n = x
		case float64:
			n = math.Float64bits(x)
		default:
			return bad()
		}
		e.pad(8)
		e.b = binary.LittleEndian.AppendUint64(e.b, n)
	case 's', 'o':
		var s string
		switch x := v.(type) {
		case string:
			s = x
		case ObjectPath:
			s = string(x)
		default:
			return bad()
		}
		e.u32(uint32(len(s)))
		e.b = append(e.b, s...)
		e.b = append(e.b, 0)
	case 'g':
		var s string
		switch x := v.(type) {
		case string:
			s = x
		case Signature:
			s = string(x)
		default:
			return bad()
		}
		e.b = append(e.b, byte(len(s)))
		e.b = append(e.b, s...)
		e.b = append(e.b, 0)
	case 'v':
		x, ok := v.(Variant)
		if !ok {
			return bad()
		}
		if _, err := sigLen(x.Sig); err != nil {
			return err
		}
		e.b = append(e.b, byte(len(x.Sig)))
		e.b = append(e.b, x.Sig...)
		e.b = append(e.b, 0)
		return e.value(x.Sig, x.Value)
	case 'a':
		elem := sig[1:]
		e.u32(0)
		lenAt := len(e.b) - 4
		e.pad(alignOf(elem[0])) // padding to the first element is not counted
		start := len(e.b)
		var err error
		switch x := v.(type) {
		case []byte:
			if elem != "y" {
				return bad()
			}
			e.b = append(e.b, x...)
		case []string:
			for _, s := range x {
				if err = e.value(elem, s); err != nil {
					return err
				}
			}
		case []int32:
			for _, n := range x {
				e.u32(uint32(n))
			}
		case []any:
			for _, it := range x {
				if err = e.value(elem, it); err != nil {
					return err
				}
			}
		case map[string]Variant:
			if elem != "{sv}" {
				return bad()
			}
			for _, k := range sortedKeys(x) {
				e.pad(8)
				e.value("s", k)
				if err = e.value("v", x[k]); err != nil {
					return err
				}
			}
		case nil:
		default:
			return bad()
		}
		binary.LittleEndian.PutUint32(e.b[lenAt:], uint32(len(e.b)-start))
	case '(', '{':
		fields, ok := v.([]any)
		if !ok {
			return bad()
		}
		types, err := splitSig(sig[1 : len(sig)-1])
		if err != nil {
			return err
		}
		if len(types) != len(fields) {
			return fmt.Errorf("dbus: %d values for %q", len(fields), sig)
		}
		e.pad(8)
		for i, t := range types {
			if err := e.value(t, fields[i]); err != nil {
				return err
			}
		}
	default:
		return bad()
	}
	return nil
}

func sortedKeys(m map[string]Variant) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	for i := 1; i < len(keys); i++ { // tiny maps: insertion sort keeps output stable
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

// ---------------------------------------------------------------- decoding

type decoder struct {
	b   []byte
	pos int
}

var errShort = errors.New("dbus: message too short")

func (d *decoder) align(n int) error {
	for d.pos%n != 0 {
		if d.pos >= len(d.b) {
			return errShort
		}
		d.pos++
	}
	return nil
}

func (d *decoder) take(n int) ([]byte, error) {
	if n < 0 || d.pos+n > len(d.b) {
		return nil, errShort
	}
	p := d.b[d.pos : d.pos+n]
	d.pos += n
	return p, nil
}

func (d *decoder) u32() (uint32, error) {
	if err := d.align(4); err != nil {
		return 0, err
	}
	p, err := d.take(4)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(p), nil
}

// value decodes one value. Arrays become []any ([]byte for "ay"), structs
// and dict entries []any, variants Variant.
func (d *decoder) value(sig string, depth int) (any, error) {
	if depth > 32 {
		return nil, errors.New("dbus: nested too deeply")
	}
	switch sig[0] {
	case 'y':
		p, err := d.take(1)
		if err != nil {
			return nil, err
		}
		return p[0], nil
	case 'b':
		n, err := d.u32()
		return n != 0, err
	case 'n', 'q':
		if err := d.align(2); err != nil {
			return nil, err
		}
		p, err := d.take(2)
		if err != nil {
			return nil, err
		}
		n := binary.LittleEndian.Uint16(p)
		if sig[0] == 'n' {
			return int16(n), nil
		}
		return n, nil
	case 'i':
		n, err := d.u32()
		return int32(n), err
	case 'u', 'h':
		return d.u32()
	case 'x', 't', 'd':
		if err := d.align(8); err != nil {
			return nil, err
		}
		p, err := d.take(8)
		if err != nil {
			return nil, err
		}
		n := binary.LittleEndian.Uint64(p)
		switch sig[0] {
		case 'x':
			return int64(n), nil
		case 'd':
			return math.Float64frombits(n), nil
		}
		return n, nil
	case 's', 'o':
		n, err := d.u32()
		if err != nil {
			return nil, err
		}
		p, err := d.take(int(n) + 1)
		if err != nil {
			return nil, err
		}
		if sig[0] == 'o' {
			return ObjectPath(p[:n]), nil
		}
		return string(p[:n]), nil
	case 'g':
		p, err := d.take(1)
		if err != nil {
			return nil, err
		}
		s, err := d.take(int(p[0]) + 1)
		if err != nil {
			return nil, err
		}
		return Signature(s[:p[0]]), nil
	case 'v':
		g, err := d.value("g", depth+1)
		if err != nil {
			return nil, err
		}
		s := string(g.(Signature))
		if n, err := sigLen(s); err != nil || n != len(s) {
			return nil, errors.New("dbus: bad variant signature")
		}
		val, err := d.value(s, depth+1)
		return Variant{s, val}, err
	case 'a':
		n, err := d.u32()
		if err != nil {
			return nil, err
		}
		elem := sig[1:]
		if err := d.align(alignOf(elem[0])); err != nil {
			return nil, err
		}
		if n > 1<<26 || d.pos+int(n) > len(d.b) {
			return nil, errShort
		}
		if elem == "y" {
			p, _ := d.take(int(n))
			return append([]byte(nil), p...), nil
		}
		end := d.pos + int(n)
		out := []any{}
		for d.pos < end {
			it, err := d.value(elem, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, it)
		}
		return out, nil
	case '(', '{':
		if err := d.align(8); err != nil {
			return nil, err
		}
		types, err := splitSig(sig[1 : len(sig)-1])
		if err != nil {
			return nil, err
		}
		out := make([]any, len(types))
		for i, t := range types {
			if out[i], err = d.value(t, depth+1); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	return nil, fmt.Errorf("dbus: cannot decode %q", sig)
}

// ---------------------------------------------------------------- messages

const (
	typeCall   = 1
	typeReturn = 2
	typeError  = 3
	typeSignal = 4

	flagNoReply = 1
)

// Message is one D-Bus message.
type Message struct {
	Type        byte
	Flags       byte
	Serial      uint32
	ReplySerial uint32
	Path        ObjectPath
	Interface   string
	Member      string
	ErrorName   string
	Destination string
	Sender      string
	Sig         string
	Body        []any
}

func (m *Message) marshal() ([]byte, error) {
	var body encoder
	types, err := splitSig(m.Sig)
	if err != nil {
		return nil, err
	}
	if len(types) != len(m.Body) {
		return nil, fmt.Errorf("dbus: %d values for signature %q", len(m.Body), m.Sig)
	}
	for i, t := range types {
		if err := body.value(t, m.Body[i]); err != nil {
			return nil, err
		}
	}
	var fields []any
	add := func(code byte, sig string, v any) { fields = append(fields, []any{code, Variant{sig, v}}) }
	if m.Path != "" {
		add(1, "o", m.Path)
	}
	if m.Interface != "" {
		add(2, "s", m.Interface)
	}
	if m.Member != "" {
		add(3, "s", m.Member)
	}
	if m.ErrorName != "" {
		add(4, "s", m.ErrorName)
	}
	if m.ReplySerial != 0 {
		add(5, "u", m.ReplySerial)
	}
	if m.Destination != "" {
		add(6, "s", m.Destination)
	}
	if m.Sig != "" {
		add(8, "g", Signature(m.Sig))
	}
	var h encoder
	h.b = append(h.b, 'l', m.Type, m.Flags, 1)
	h.u32(uint32(len(body.b)))
	h.u32(m.Serial)
	if err := h.value("a(yv)", fields); err != nil {
		return nil, err
	}
	h.pad(8)
	return append(h.b, body.b...), nil
}

// headerLen returns the full length of a message from its first 16 bytes.
func headerLen(first []byte) (int, error) {
	if first[0] != 'l' {
		return 0, errors.New("dbus: big-endian messages are not supported")
	}
	body := binary.LittleEndian.Uint32(first[4:])
	fields := binary.LittleEndian.Uint32(first[12:])
	if body > 1<<26 || fields > 1<<20 {
		return 0, errors.New("dbus: message too large")
	}
	n := 16 + int(fields)
	n = (n + 7) &^ 7
	return n + int(body), nil
}

func unmarshal(b []byte) (*Message, error) {
	d := &decoder{b: b}
	m := &Message{Type: b[1], Flags: b[2]}
	d.pos = 4
	bodyLen, _ := d.u32()
	m.Serial, _ = d.u32()
	fv, err := d.value("a(yv)", 0)
	if err != nil {
		return nil, err
	}
	for _, f := range fv.([]any) {
		kv := f.([]any)
		v := kv[1].(Variant).Value
		switch kv[0].(byte) {
		case 1:
			m.Path, _ = v.(ObjectPath)
		case 2:
			m.Interface, _ = v.(string)
		case 3:
			m.Member, _ = v.(string)
		case 4:
			m.ErrorName, _ = v.(string)
		case 5:
			m.ReplySerial, _ = v.(uint32)
		case 6:
			m.Destination, _ = v.(string)
		case 7:
			m.Sender, _ = v.(string)
		case 8:
			s, _ := v.(Signature)
			m.Sig = string(s)
		}
	}
	if err := d.align(8); err != nil {
		return nil, err
	}
	if d.pos+int(bodyLen) != len(b) {
		return nil, errors.New("dbus: bad body length")
	}
	types, err := splitSig(m.Sig)
	if err != nil {
		return nil, err
	}
	// the body aligns as if it started at offset 0
	bd := &decoder{b: b[d.pos:]}
	for _, t := range types {
		v, err := bd.value(t, 0)
		if err != nil {
			return nil, err
		}
		m.Body = append(m.Body, v)
	}
	return m, nil
}
