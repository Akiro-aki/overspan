package tray

import (
	"fmt"
	"image"
	"image/png"
	"os"
	"strings"
	"testing"
	"time"

	"overspan/internal/dbus"
)

func TestIcon(t *testing.T) {
	for _, n := range []int{16, 22, 64} {
		px := Icon(n, BadgeNone)
		if len(px) != n*n*4 {
			t.Fatalf("%d: %d bytes", n, len(px))
		}
		at := func(x, y int) []byte { i := (y*n + x) * 4; return px[i : i+4] }
		if at(0, 0)[0] > 40 {
			t.Errorf("%d: the rounded corner is not transparent: %v", n, at(0, 0))
		}
		if c := at(n/2, n/20+1); c[0] != 255 || c[3] < 200 || c[1] > 80 { // ARGB: opaque blue
			t.Errorf("%d: top middle is %v, want the blue background", n, c)
		}
	}
	live, att := Icon(32, BadgeLive), Icon(32, BadgeAttention)
	i := (6*32 + 26) * 4 // inside the badge
	if !(live[i+2] > live[i+1] && live[i+2] > live[i+3]) || !(att[i+1] > att[i+3]) {
		t.Errorf("badges: live %v attention %v", live[i:i+4], att[i:i+4])
	}
	paused := Icon(32, BadgePaused)
	j := (32*2 + 16) * 4
	if paused[j+3] > 200 {
		t.Errorf("paused icon is still blue: %v", paused[j:j+4])
	}
}

func testItem(t *testing.T) (*Item, *dbus.Conn, string) {
	a, err := dbus.SessionBus()
	if err != nil {
		t.Skip("no session bus:", err)
	}
	t.Cleanup(func() { a.Close() })
	b, err := dbus.SessionBus()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	return newItem(a, "overspan-test", "Overspan test"), b, a.Name()
}

func props(v any) map[string]any {
	out := map[string]any{}
	for _, e := range v.([]any) {
		kv := e.([]any)
		out[kv[0].(string)] = kv[1].(dbus.Variant).Value
	}
	return out
}

func TestMenuOverBus(t *testing.T) {
	it, b, name := testItem(t)
	clicked := make(chan string, 4)
	menu := []MenuItem{
		{Key: "head", Label: "Overspan · ready", Disabled: true},
		{Separator: true},
		{Key: "dev", Label: "Tab_A", Children: []MenuItem{
			{Key: "dev:disconnect", Label: "Disconnect", OnClick: func() { clicked <- "disconnect" }},
		}},
		{Key: "pause", Label: "Accept new devices", Check: 2, OnClick: func() { clicked <- "pause" }},
	}
	it.Set(State{Badge: BadgeLive, Tooltip: "Overspan\n1 device", Menu: menu})

	r, err := b.Call(name, menuPath, menuIface, "GetLayout", "iias", int32(0), int32(-1), []string{})
	if err != nil {
		t.Fatal(err)
	}
	rev := r[0].(uint32)
	root := r[1].([]any)
	kids := root[2].([]any)
	if len(kids) != 4 {
		t.Fatalf("root has %d children", len(kids))
	}
	item := func(i int) []any { return kids[i].(dbus.Variant).Value.([]any) }
	if p := props(item(0)[1]); p["label"] != "Overspan · ready" || p["enabled"] != false {
		t.Errorf("header props %v", p)
	}
	if p := props(item(1)[1]); p["type"] != "separator" {
		t.Errorf("separator props %v", p)
	}
	dev := item(2)
	if p := props(dev[1]); p["label"] != "Tab__A" || p["children-display"] != "submenu" {
		t.Errorf("device props %v (underscores must be doubled)", p)
	}
	if p := props(item(3)[1]); p["toggle-type"] != "checkmark" || p["toggle-state"] != int32(1) {
		t.Errorf("checkbox props %v", p)
	}
	disc := dev[2].([]any)[0].(dbus.Variant).Value.([]any)
	discID := disc[0].(int32)
	if _, err := b.Call(name, menuPath, menuIface, "Event", "isvu", discID, "clicked", dbus.V(""), uint32(0)); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-clicked:
		if c != "disconnect" {
			t.Fatal(c)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("click never arrived")
	}

	// depth 0 gives the node alone; GetGroupProperties and GetProperty agree
	r, _ = b.Call(name, menuPath, menuIface, "GetLayout", "iias", dev[0].(int32), int32(0), []string{"label"})
	if n := r[1].([]any); len(n[2].([]any)) != 0 || len(props(n[1])) != 1 {
		t.Errorf("depth 0 layout %v", n)
	}
	r, err = b.Call(name, menuPath, menuIface, "GetProperty", "is", discID, "label")
	if err != nil || r[0].(dbus.Variant).Value != "Disconnect" {
		t.Errorf("GetProperty %v %v", r, err)
	}
	r, err = b.Call(name, menuPath, menuIface, "GetGroupProperties", "aias", []int32{discID}, []string{})
	if err != nil || len(r[0].([]any)) != 1 {
		t.Errorf("GetGroupProperties %v %v", r, err)
	}

	// the same menu again changes nothing; a changed label bumps the revision
	// and keeps every id, so a click on a stale menu still finds its item
	it.Set(State{Badge: BadgeLive, Tooltip: "Overspan\n1 device", Menu: menu})
	r, _ = b.Call(name, menuPath, menuIface, "GetLayout", "iias", int32(0), int32(-1), []string{})
	if r[0].(uint32) != rev {
		t.Errorf("revision moved without a change")
	}
	menu[0].Label = "Overspan · 2 devices"
	it.Set(State{Badge: BadgeLive, Menu: menu})
	r, _ = b.Call(name, menuPath, menuIface, "GetLayout", "iias", int32(0), int32(-1), []string{})
	if r[0].(uint32) == rev {
		t.Errorf("revision did not move")
	}
	if id := r[1].([]any)[2].([]any)[2].(dbus.Variant).Value.([]any)[2].([]any)[0].(dbus.Variant).Value.([]any)[0]; id != discID {
		t.Errorf("the disconnect item changed id: %v -> %v", discID, id)
	}

	// a malformed call is an error, not a crash
	if _, err := b.Call(name, menuPath, menuIface, "Event", "i", int32(1)); err == nil {
		t.Error("Event with missing arguments succeeded")
	}
}

func TestItemProps(t *testing.T) {
	it, b, name := testItem(t)
	activated := make(chan string, 1)
	it.OnActivate = func(tok string) { activated <- tok }
	it.Set(State{Badge: BadgeAttention, Tooltip: "Overspan\nTab A wants to connect"})
	r, err := b.Call(name, itemPath, "org.freedesktop.DBus.Properties", "GetAll", "s", itemIface)
	if err != nil {
		t.Fatal(err)
	}
	p := props(r[0])
	if p["Status"] != "NeedsAttention" || p["Id"] != "overspan-test" || p["ItemIsMenu"] != false || p["Menu"] != menuPath {
		t.Errorf("props %v", p)
	}
	if tt := p["ToolTip"].([]any); tt[2] != "Overspan" || tt[3] != "Tab A wants to connect" {
		t.Errorf("tooltip %v", tt)
	}
	if pix := p["IconPixmap"].([]any); len(pix) < 3 {
		t.Errorf("only %d icon sizes", len(pix))
	}
	b.Call(name, itemPath, itemIface, "ProvideXdgActivationToken", "s", "tok123")
	b.Call(name, itemPath, itemIface, "Activate", "ii", int32(0), int32(0))
	select {
	case tok := <-activated:
		if tok != "tok123" {
			t.Errorf("activation token %q", tok)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Activate never arrived")
	}
	r, err = b.Call(name, itemPath, "org.freedesktop.DBus.Introspectable", "Introspect", "")
	if err != nil || !strings.Contains(r[0].(string), "StatusNotifierItem") {
		t.Errorf("Introspect %v", err)
	}
}

// TestDumpIcons writes the icons as PNGs to look at:
//
//	OVERSPAN_ICON_DUMP=/tmp/icons go test ./internal/tray -run DumpIcons
func TestDumpIcons(t *testing.T) {
	dir := os.Getenv("OVERSPAN_ICON_DUMP")
	if dir == "" {
		t.Skip("set OVERSPAN_ICON_DUMP to a directory")
	}
	names := map[Badge]string{BadgeNone: "idle", BadgeLive: "live", BadgeAttention: "request", BadgePaused: "paused"}
	for b, name := range names {
		for _, n := range []int{22, 64} {
			px := Icon(n, b)
			img := image.NewNRGBA(image.Rect(0, 0, n, n))
			for i := 0; i < len(px); i += 4 {
				img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = px[i+1], px[i+2], px[i+3], px[i]
			}
			f, err := os.Create(fmt.Sprintf("%s/%s-%d.png", dir, name, n))
			if err != nil {
				t.Fatal(err)
			}
			png.Encode(f, img)
			f.Close()
		}
	}
}
