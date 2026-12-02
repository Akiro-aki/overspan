package dbus

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRoundTrip(t *testing.T) {
	m := &Message{Type: typeCall, Serial: 7, Path: "/a/b", Interface: "x.y", Member: "Z", Destination: "org.d",
		Sig: "ybnqiuxtdsogvasaya(is)a{sv}ai",
		Body: []any{byte(3), true, int16(-2), uint16(9), int32(-5), uint32(6), int64(-7), uint64(8), 2.5, "héllo",
			ObjectPath("/p"), Signature("a{sv}"), Variant{"s", "in"}, []string{"a", "", "ccc"}, []byte{1, 2, 3},
			[]any{[]any{int32(1), "one"}, []any{int32(2), "two"}},
			map[string]Variant{"label": V("Quit"), "enabled": V(false)}, []int32{4, 5}}}
	b, err := m.marshal()
	if err != nil {
		t.Fatal(err)
	}
	n, err := headerLen(b[:16])
	if err != nil || n != len(b) {
		t.Fatalf("headerLen %d, message %d: %v", n, len(b), err)
	}
	got, err := unmarshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != m.Path || got.Interface != m.Interface || got.Member != m.Member || got.Sig != m.Sig || got.Serial != 7 {
		t.Fatalf("header: %+v", got)
	}
	want := []any{byte(3), true, int16(-2), uint16(9), int32(-5), uint32(6), int64(-7), uint64(8), 2.5, "héllo",
		ObjectPath("/p"), Signature("a{sv}"), Variant{"s", "in"}, []any{"a", "", "ccc"}, []byte{1, 2, 3},
		[]any{[]any{int32(1), "one"}, []any{int32(2), "two"}},
		[]any{[]any{"enabled", Variant{"b", false}}, []any{"label", Variant{"s", "Quit"}}}, []any{int32(4), int32(5)}}
	for i := range want {
		if !reflect.DeepEqual(got.Body[i], want[i]) {
			t.Errorf("value %d: got %#v want %#v", i, got.Body[i], want[i])
		}
	}
}

func TestEmptyArrayAlignment(t *testing.T) {
	// an empty array of 8-aligned elements still pads to 8 after its length
	var e encoder
	e.b = append(e.b, 1) // y
	if err := e.value("a(ii)", []any{}); err != nil {
		t.Fatal(err)
	}
	if len(e.b) != 8 {
		t.Fatalf("encoded %d bytes, want 8: % x", len(e.b), e.b)
	}
	d := &decoder{b: append(e.b, 0)}
	d.pos = 1
	v, err := d.value("a(ii)", 0)
	if err != nil || len(v.([]any)) != 0 || d.pos != 8 {
		t.Fatalf("decode: %v %v at %d", v, err, d.pos)
	}
}

func TestBadInput(t *testing.T) {
	for _, s := range []string{"a", "(i", "{s", "z"} {
		if _, err := splitSig(s); err == nil {
			t.Errorf("accepted signature %q", s)
		}
	}
	m := &Message{Type: typeCall, Serial: 1, Path: "/", Member: "M", Sig: "s", Body: []any{"x"}}
	b, _ := m.marshal()
	for cut := 16; cut < len(b); cut++ {
		unmarshal(b[:cut]) // must not panic
	}
	if _, err := (&Message{Sig: "i", Body: []any{"no"}}).marshal(); err == nil {
		t.Error("encoded a string as int32")
	}
}

func TestAddress(t *testing.T) {
	if _, err := dialAddress("tcp:host=x;unix:path=/nonexistent/bus"); err == nil {
		t.Error("dialled a missing socket")
	}
}

// TestSessionBus exports an object on one connection and calls it from another.
func TestSessionBus(t *testing.T) {
	a, err := SessionBus()
	if err != nil {
		t.Skip("no session bus:", err)
	}
	defer a.Close()
	b, err := SessionBus()
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if !strings.HasPrefix(a.Name(), ":") {
		t.Fatalf("unique name %q", a.Name())
	}
	a.Export("/test/obj", map[string]Handler{
		"x.overspan.Test.Echo": func(m *Message) (string, []any, error) {
			return "sa{sv}", []any{m.Body[0].(string) + "!", map[string]Variant{"n": V(int32(len(m.Body[0].(string))))}}, nil
		},
		"x.overspan.Test.Fail": func(m *Message) (string, []any, error) {
			return "", nil, &Error{Name: "x.overspan.Error.Nope", Text: "no"}
		},
	})
	r, err := b.Call(a.Name(), "/test/obj", "x.overspan.Test", "Echo", "s", "hi")
	if err != nil || r[0] != "hi!" {
		t.Fatalf("Echo: %v %v", r, err)
	}
	if _, err := b.Call(a.Name(), "/test/obj", "x.overspan.Test", "Fail", ""); err == nil || !strings.Contains(err.Error(), "Nope") {
		t.Fatalf("Fail: %v", err)
	}
	if _, err := b.Call(a.Name(), "/test/obj", "x.overspan.Test", "Missing", ""); err == nil {
		t.Fatal("unknown method answered")
	}
	r, err = b.Call(a.Name(), "/test", "org.freedesktop.DBus.Introspectable", "Introspect", "")
	if err != nil || !strings.Contains(r[0].(string), `<node name="obj"/>`) {
		t.Fatalf("Introspect: %v %v", r, err)
	}

	got := make(chan string, 1)
	b.OnSignal("x.overspan.Test", "Ping", func(m *Message) { got <- m.Body[0].(string) })
	if err := b.AddMatch("type='signal',interface='x.overspan.Test',sender='" + a.Name() + "'"); err != nil {
		t.Fatal(err)
	}
	a.Emit("/test/obj", "x.overspan.Test", "Ping", "s", "pong")
	select {
	case s := <-got:
		if s != "pong" {
			t.Fatal(s)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("signal never arrived")
	}
}
