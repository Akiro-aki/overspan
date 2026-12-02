// Package tray puts an icon with a menu in the desktop's system tray, using
// the StatusNotifierItem protocol (KDE Plasma, Waybar, Quickshell bars,
// GNOME with the AppIndicator extension, and most other desktops) and the
// com.canonical.dbusmenu menu protocol.
package tray

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"

	"overspan/internal/dbus"
)

const (
	itemPath    = dbus.ObjectPath("/StatusNotifierItem")
	menuPath    = dbus.ObjectPath("/MenuBar")
	itemIface   = "org.kde.StatusNotifierItem"
	menuIface   = "com.canonical.dbusmenu"
	watcherName = "org.kde.StatusNotifierWatcher"
	propsIface  = "org.freedesktop.DBus.Properties"
)

// MenuItem is one entry of the tray menu.
type MenuItem struct {
	Key       string // stable across updates, so a click always reaches the item it was meant for
	Label     string
	Disabled  bool
	Separator bool
	Check     int // 0: plain item, 1: unchecked checkbox, 2: checked checkbox
	Children  []MenuItem
	OnClick   func()
}

// State is everything the tray shows.
type State struct {
	Badge   Badge
	Tooltip string // first line is the title, the rest the body
	Menu    []MenuItem
}

// Item is our icon in the tray.
type Item struct {
	conn  *dbus.Conn
	name  string
	id    string
	title string

	// OnActivate runs on a left click, OnSecondary on a middle click. The
	// token, when the tray gives one, lets a window it opens take focus.
	OnActivate  func(activationToken string)
	OnSecondary func(activationToken string)

	mu       sync.Mutex
	state    State
	pix      map[Badge][]any
	revision uint32
	ids      map[string]int32 // menu key -> dbusmenu id
	nextID   int32
	nodes    map[int32]*node
	token    string
	hosted   bool
}

type node struct {
	props    map[string]dbus.Variant
	children []int32
	onClick  func()
}

// New exports the item on conn and registers it with the tray. A desktop
// without a tray yet is fine: the item registers when one appears.
func New(conn *dbus.Conn, id, title string) (*Item, error) {
	it := newItem(conn, id, title)
	it.name = fmt.Sprintf("org.kde.StatusNotifierItem-%d-1", os.Getpid())
	if ok, err := conn.RequestName(it.name); err != nil || !ok {
		it.name = conn.Name() // the unique name works with every watcher too
	}
	conn.OnSignal("org.freedesktop.DBus", "NameOwnerChanged", func(m *dbus.Message) {
		if len(m.Body) == 3 && m.Body[0] == watcherName && m.Body[2] != "" {
			it.register() // the tray (re)started: say hello again
		}
	})
	if err := conn.AddMatch("type='signal',sender='org.freedesktop.DBus',interface='org.freedesktop.DBus',member='NameOwnerChanged',arg0='" + watcherName + "'"); err != nil {
		return nil, err
	}
	it.register()
	return it, nil
}

// newItem exports the item's objects without telling any tray about them.
func newItem(conn *dbus.Conn, id, title string) *Item {
	it := &Item{conn: conn, id: id, title: title, pix: map[Badge][]any{}, ids: map[string]int32{},
		nextID: 1, nodes: map[int32]*node{0: {props: map[string]dbus.Variant{"children-display": dbus.V("submenu")}}}}
	it.export()
	return it
}

// Hosted reports whether a tray accepted the item.
func (it *Item) Hosted() bool {
	it.mu.Lock()
	defer it.mu.Unlock()
	return it.hosted
}

func (it *Item) register() {
	_, err := it.conn.Call(watcherName, "/StatusNotifierWatcher", watcherName, "RegisterStatusNotifierItem", "s", it.name)
	it.mu.Lock()
	it.hosted = err == nil
	it.mu.Unlock()
}

// Set changes what the tray shows; only what changed is announced.
func (it *Item) Set(st State) {
	it.mu.Lock()
	old := it.state
	it.state = st
	menuChanged := it.buildMenu(st.Menu)
	if menuChanged {
		it.revision++
	}
	rev := it.revision
	it.mu.Unlock()

	if old.Badge != st.Badge {
		it.conn.Emit(itemPath, itemIface, "NewIcon", "")
		it.conn.Emit(itemPath, itemIface, "NewAttentionIcon", "")
		it.conn.Emit(itemPath, itemIface, "NewStatus", "s", status(st.Badge))
	}
	if old.Tooltip != st.Tooltip {
		it.conn.Emit(itemPath, itemIface, "NewToolTip", "")
	}
	if menuChanged {
		it.conn.Emit(menuPath, menuIface, "LayoutUpdated", "ui", rev, int32(0))
	}
}

func status(b Badge) string {
	if b == BadgeAttention {
		return "NeedsAttention"
	}
	return "Active" // never Passive: some trays hide passive items entirely
}

func (it *Item) icon(b Badge) []any {
	if p, ok := it.pix[b]; ok {
		return p
	}
	p := pixmaps(b)
	it.pix[b] = p
	return p
}

// ------------------------------------------------------------ the item

func (it *Item) itemProps() map[string]dbus.Variant {
	it.mu.Lock()
	defer it.mu.Unlock()
	st := it.state
	title, body, _ := strings.Cut(st.Tooltip, "\n")
	if title == "" {
		title = it.title
	}
	pix := it.icon(st.Badge)
	return map[string]dbus.Variant{
		"Category":            dbus.V("ApplicationStatus"),
		"Id":                  dbus.V(it.id),
		"Title":               dbus.V(it.title),
		"Status":              dbus.V(status(st.Badge)),
		"WindowId":            dbus.V(int32(0)),
		"IconName":            dbus.V(""),
		"IconPixmap":          {Sig: "a(iiay)", Value: pix},
		"AttentionIconName":   dbus.V(""),
		"AttentionIconPixmap": {Sig: "a(iiay)", Value: pix},
		"AttentionMovieName":  dbus.V(""),
		"OverlayIconName":     dbus.V(""),
		"OverlayIconPixmap":   {Sig: "a(iiay)", Value: []any{}},
		"IconThemePath":       dbus.V(""),
		"ItemIsMenu":          dbus.V(false),
		"Menu":                dbus.V(menuPath),
		"ToolTip":             {Sig: "(sa(iiay)ss)", Value: []any{"", []any{}, title, body}},
	}
}

func (it *Item) menuProps() map[string]dbus.Variant {
	return map[string]dbus.Variant{
		"Version":       dbus.V(uint32(3)),
		"TextDirection": dbus.V("ltr"),
		"Status":        dbus.V("normal"),
		"IconThemePath": {Sig: "as", Value: []string{}},
	}
}

func propHandlers(iface string, all func() map[string]dbus.Variant) map[string]dbus.Handler {
	return map[string]dbus.Handler{
		propsIface + ".Get": func(m *dbus.Message) (string, []any, error) {
			if len(m.Body) < 2 || m.Body[0] != iface {
				return "", nil, &dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownInterface"}
			}
			v, ok := all()[fmt.Sprint(m.Body[1])]
			if !ok {
				return "", nil, &dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownProperty"}
			}
			return "v", []any{v}, nil
		},
		propsIface + ".GetAll": func(m *dbus.Message) (string, []any, error) {
			if len(m.Body) < 1 || m.Body[0] != iface {
				return "a{sv}", []any{map[string]dbus.Variant{}}, nil
			}
			return "a{sv}", []any{all()}, nil
		},
		propsIface + ".Set": func(m *dbus.Message) (string, []any, error) {
			return "", nil, &dbus.Error{Name: "org.freedesktop.DBus.Error.PropertyReadOnly"}
		},
	}
}

func (it *Item) export() {
	h := propHandlers(itemIface, it.itemProps)
	click := func(fn func() func(string)) dbus.Handler {
		return func(m *dbus.Message) (string, []any, error) {
			it.mu.Lock()
			tok := it.token
			it.token = ""
			it.mu.Unlock()
			if f := fn(); f != nil {
				go f(tok)
			}
			return "", nil, nil
		}
	}
	h[itemIface+".Activate"] = click(func() func(string) { return it.OnActivate })
	h[itemIface+".SecondaryActivate"] = click(func() func(string) { return it.OnSecondary })
	h[itemIface+".ContextMenu"] = click(func() func(string) { return it.OnActivate }) // trays without menu support
	h[itemIface+".Scroll"] = func(m *dbus.Message) (string, []any, error) { return "", nil, nil }
	h[itemIface+".ProvideXdgActivationToken"] = func(m *dbus.Message) (string, []any, error) {
		if len(m.Body) == 1 {
			it.mu.Lock()
			it.token, _ = m.Body[0].(string)
			it.mu.Unlock()
		}
		return "", nil, nil
	}
	h["org.freedesktop.DBus.Introspectable.Introspect"] = func(m *dbus.Message) (string, []any, error) {
		return "s", []any{itemXML}, nil
	}
	it.conn.Export(itemPath, h)

	mh := propHandlers(menuIface, it.menuProps)
	mh[menuIface+".GetLayout"] = it.getLayout
	mh[menuIface+".GetGroupProperties"] = it.getGroupProperties
	mh[menuIface+".GetProperty"] = func(m *dbus.Message) (string, []any, error) {
		id, _ := m.Body[0].(int32)
		name, _ := m.Body[1].(string)
		it.mu.Lock()
		defer it.mu.Unlock()
		n := it.nodes[id]
		if n == nil {
			return "", nil, &dbus.Error{Name: "org.freedesktop.DBus.Error.InvalidArgs", Text: "unknown menu item"}
		}
		v, ok := n.props[name]
		if !ok {
			return "", nil, &dbus.Error{Name: "org.freedesktop.DBus.Error.InvalidArgs", Text: "unknown property"}
		}
		return "v", []any{v}, nil
	}
	mh[menuIface+".Event"] = func(m *dbus.Message) (string, []any, error) {
		id, _ := m.Body[0].(int32)
		ev, _ := m.Body[1].(string)
		it.event(id, ev)
		return "", nil, nil
	}
	mh[menuIface+".EventGroup"] = func(m *dbus.Message) (string, []any, error) {
		var bad []int32
		for _, e := range m.Body[0].([]any) {
			f := e.([]any)
			id, _ := f[0].(int32)
			ev, _ := f[1].(string)
			if !it.event(id, ev) {
				bad = append(bad, id)
			}
		}
		return "ai", []any{bad}, nil
	}
	mh[menuIface+".AboutToShow"] = func(m *dbus.Message) (string, []any, error) { return "b", []any{false}, nil }
	mh[menuIface+".AboutToShowGroup"] = func(m *dbus.Message) (string, []any, error) {
		return "aiai", []any{[]int32{}, []int32{}}, nil
	}
	mh["org.freedesktop.DBus.Introspectable.Introspect"] = func(m *dbus.Message) (string, []any, error) {
		return "s", []any{menuXML}, nil
	}
	it.conn.Export(menuPath, mh)
}

// ------------------------------------------------------------ the menu

// buildMenu turns the menu into dbusmenu nodes; true if anything changed.
// Called with it.mu held.
func (it *Item) buildMenu(items []MenuItem) bool {
	nodes := map[int32]*node{}
	var add func(items []MenuItem, prefix string) []int32
	add = func(items []MenuItem, prefix string) []int32 {
		var ids []int32
		for i, mi := range items {
			key := mi.Key
			if key == "" {
				key = fmt.Sprintf("%s#%d", prefix, i)
			}
			id, ok := it.ids[key]
			if !ok {
				id = it.nextID
				it.nextID++
				it.ids[key] = id
			}
			n := &node{props: map[string]dbus.Variant{}, onClick: mi.OnClick}
			if mi.Separator {
				n.props["type"] = dbus.V("separator")
			} else {
				n.props["label"] = dbus.V(strings.ReplaceAll(mi.Label, "_", "__"))
				if mi.Disabled {
					n.props["enabled"] = dbus.V(false)
				}
				if mi.Check > 0 {
					n.props["toggle-type"] = dbus.V("checkmark")
					n.props["toggle-state"] = dbus.V(int32(mi.Check - 1))
				}
			}
			if len(mi.Children) > 0 {
				n.props["children-display"] = dbus.V("submenu")
				n.children = add(mi.Children, key)
			}
			nodes[id] = n
			ids = append(ids, id)
		}
		return ids
	}
	root := &node{props: map[string]dbus.Variant{"children-display": dbus.V("submenu")}}
	root.children = add(items, "")
	nodes[0] = root
	changed := !sameNodes(it.nodes, nodes)
	it.nodes = nodes
	return changed
}

func sameNodes(a, b map[int32]*node) bool {
	if len(a) != len(b) {
		return false
	}
	for id, n := range a {
		m := b[id]
		if m == nil || !reflect.DeepEqual(n.props, m.props) || !reflect.DeepEqual(n.children, m.children) {
			return false
		}
	}
	return true
}

func (it *Item) event(id int32, ev string) bool {
	it.mu.Lock()
	n := it.nodes[id]
	it.mu.Unlock()
	if n == nil {
		return false
	}
	if ev == "clicked" && n.onClick != nil {
		go n.onClick()
	}
	return true
}

func filterProps(p map[string]dbus.Variant, want []any) map[string]dbus.Variant {
	if len(want) == 0 {
		return p
	}
	out := map[string]dbus.Variant{}
	for _, w := range want {
		if v, ok := p[fmt.Sprint(w)]; ok {
			out[fmt.Sprint(w)] = v
		}
	}
	return out
}

// layout is the (ia{sv}av) value of a node and its children down to depth.
func (it *Item) layout(id int32, depth int32, want []any) []any {
	n := it.nodes[id]
	children := []any{}
	if depth != 0 {
		for _, c := range n.children {
			children = append(children, dbus.Variant{Sig: "(ia{sv}av)", Value: it.layout(c, depth-1, want)})
		}
	}
	return []any{id, filterProps(n.props, want), children}
}

func (it *Item) getLayout(m *dbus.Message) (string, []any, error) {
	parent, _ := m.Body[0].(int32)
	depth, _ := m.Body[1].(int32)
	want, _ := m.Body[2].([]any)
	it.mu.Lock()
	defer it.mu.Unlock()
	if it.nodes[parent] == nil {
		return "", nil, &dbus.Error{Name: "org.freedesktop.DBus.Error.InvalidArgs", Text: "unknown menu item"}
	}
	return "u(ia{sv}av)", []any{it.revision, it.layout(parent, depth, want)}, nil
}

func (it *Item) getGroupProperties(m *dbus.Message) (string, []any, error) {
	ids, _ := m.Body[0].([]any)
	want, _ := m.Body[1].([]any)
	it.mu.Lock()
	defer it.mu.Unlock()
	var out []any
	add := func(id int32) {
		if n := it.nodes[id]; n != nil {
			out = append(out, []any{id, filterProps(n.props, want)})
		}
	}
	if len(ids) == 0 {
		for id := range it.nodes {
			add(id)
		}
	}
	for _, v := range ids {
		id, _ := v.(int32)
		add(id)
	}
	return "a(ia{sv})", []any{out}, nil
}

const itemXML = `<!DOCTYPE node PUBLIC "-//freedesktop//DTD D-BUS Object Introspection 1.0//EN" "http://www.freedesktop.org/standards/dbus/1.0/introspect.dtd">
<node>
 <interface name="org.kde.StatusNotifierItem">
  <property name="Category" type="s" access="read"/>
  <property name="Id" type="s" access="read"/>
  <property name="Title" type="s" access="read"/>
  <property name="Status" type="s" access="read"/>
  <property name="WindowId" type="i" access="read"/>
  <property name="IconName" type="s" access="read"/>
  <property name="IconPixmap" type="a(iiay)" access="read"/>
  <property name="AttentionIconName" type="s" access="read"/>
  <property name="AttentionIconPixmap" type="a(iiay)" access="read"/>
  <property name="AttentionMovieName" type="s" access="read"/>
  <property name="OverlayIconName" type="s" access="read"/>
  <property name="OverlayIconPixmap" type="a(iiay)" access="read"/>
  <property name="IconThemePath" type="s" access="read"/>
  <property name="ItemIsMenu" type="b" access="read"/>
  <property name="Menu" type="o" access="read"/>
  <property name="ToolTip" type="(sa(iiay)ss)" access="read"/>
  <method name="Activate"><arg name="x" type="i" direction="in"/><arg name="y" type="i" direction="in"/></method>
  <method name="SecondaryActivate"><arg name="x" type="i" direction="in"/><arg name="y" type="i" direction="in"/></method>
  <method name="ContextMenu"><arg name="x" type="i" direction="in"/><arg name="y" type="i" direction="in"/></method>
  <method name="Scroll"><arg name="delta" type="i" direction="in"/><arg name="orientation" type="s" direction="in"/></method>
  <method name="ProvideXdgActivationToken"><arg name="token" type="s" direction="in"/></method>
  <signal name="NewTitle"/>
  <signal name="NewIcon"/>
  <signal name="NewAttentionIcon"/>
  <signal name="NewOverlayIcon"/>
  <signal name="NewToolTip"/>
  <signal name="NewStatus"><arg name="status" type="s"/></signal>
 </interface>
 <interface name="org.freedesktop.DBus.Properties">
  <method name="Get"><arg type="s" direction="in"/><arg type="s" direction="in"/><arg type="v" direction="out"/></method>
  <method name="GetAll"><arg type="s" direction="in"/><arg type="a{sv}" direction="out"/></method>
 </interface>
</node>`

const menuXML = `<!DOCTYPE node PUBLIC "-//freedesktop//DTD D-BUS Object Introspection 1.0//EN" "http://www.freedesktop.org/standards/dbus/1.0/introspect.dtd">
<node>
 <interface name="com.canonical.dbusmenu">
  <property name="Version" type="u" access="read"/>
  <property name="TextDirection" type="s" access="read"/>
  <property name="Status" type="s" access="read"/>
  <property name="IconThemePath" type="as" access="read"/>
  <method name="GetLayout"><arg type="i" direction="in"/><arg type="i" direction="in"/><arg type="as" direction="in"/><arg type="u" direction="out"/><arg type="(ia{sv}av)" direction="out"/></method>
  <method name="GetGroupProperties"><arg type="ai" direction="in"/><arg type="as" direction="in"/><arg type="a(ia{sv})" direction="out"/></method>
  <method name="GetProperty"><arg type="i" direction="in"/><arg type="s" direction="in"/><arg type="v" direction="out"/></method>
  <method name="Event"><arg type="i" direction="in"/><arg type="s" direction="in"/><arg type="v" direction="in"/><arg type="u" direction="in"/></method>
  <method name="EventGroup"><arg type="a(isvu)" direction="in"/><arg type="ai" direction="out"/></method>
  <method name="AboutToShow"><arg type="i" direction="in"/><arg type="b" direction="out"/></method>
  <method name="AboutToShowGroup"><arg type="ai" direction="in"/><arg type="ai" direction="out"/><arg type="ai" direction="out"/></method>
  <signal name="LayoutUpdated"><arg type="u"/><arg type="i"/></signal>
  <signal name="ItemsPropertiesUpdated"><arg type="a(ia{sv})"/><arg type="a(ia{sv})"/></signal>
 </interface>
 <interface name="org.freedesktop.DBus.Properties">
  <method name="Get"><arg type="s" direction="in"/><arg type="s" direction="in"/><arg type="v" direction="out"/></method>
  <method name="GetAll"><arg type="s" direction="in"/><arg type="a{sv}" direction="out"/></method>
 </interface>
</node>`
