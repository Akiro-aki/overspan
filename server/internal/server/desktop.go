package server

import (
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"overspan/internal/dbus"
	"overspan/internal/tray"
)

// The desktop integration: an icon in the tray with a menu for the common
// controls, and a notification with Accept/Decline buttons when a device asks
// to connect. Both run over the session bus; without one Overspan works as
// before, through the dashboard.

type desktop struct {
	s    *Server
	bus  *dbus.Conn
	item *tray.Item
	quit func()

	mu      sync.Mutex
	notes   map[string]uint32 // waiting viewer id -> notification id
	byNote  map[uint32]string
	actions bool // the notification server shows buttons
}

const notifyIface = "org.freedesktop.Notifications"

// StartDesktop puts Overspan in the desktop's tray and shows connection
// requests as notifications. quit runs when the person picks Quit. It
// returns what it managed to set up, for the log.
func (s *Server) StartDesktop(withTray bool, quit func()) (string, error) {
	bus, err := dbus.SessionBus()
	if err != nil {
		return "", err
	}
	d := &desktop{s: s, bus: bus, quit: quit, notes: map[string]uint32{}, byNote: map[uint32]string{}}
	var parts []string
	if withTray {
		item, err := tray.New(bus, "overspan", "Overspan")
		if err != nil {
			bus.Close()
			return "", err
		}
		item.OnActivate = d.openDashboard
		item.OnSecondary = d.openDashboard
		d.item = item
		if item.Hosted() {
			parts = append(parts, "tray icon")
		} else {
			parts = append(parts, "tray icon (waiting for a tray to show it)")
		}
	}
	if bus.NameHasOwner(notifyIface) {
		if r, err := bus.Call(notifyIface, "/org/freedesktop/Notifications", notifyIface, "GetCapabilities", ""); err == nil {
			for _, c := range r[0].([]any) {
				d.actions = d.actions || c == "actions"
			}
		}
		bus.OnSignal(notifyIface, "ActionInvoked", d.onAction)
		bus.OnSignal(notifyIface, "NotificationClosed", d.onClosed)
		bus.AddMatch("type='signal',interface='" + notifyIface + "'")
		parts = append(parts, "notifications")
	}
	go d.loop()
	return strings.Join(parts, " and "), nil
}

func (d *desktop) dashboardURL() string { return fmt.Sprintf("http://localhost:%d/admin", d.s.Port) }

func (d *desktop) openDashboard(token string) {
	cmd := exec.Command("xdg-open", d.dashboardURL())
	if token != "" {
		cmd.Env = append(os.Environ(), "XDG_ACTIVATION_TOKEN="+token) // lets the browser come to the front
	}
	if cmd.Start() == nil {
		go cmd.Wait()
	}
}

func (d *desktop) loop() {
	ch, cancel := d.s.subscribe()
	defer cancel()
	d.refresh()
	for {
		select {
		case <-d.bus.Done():
			return
		case <-ch:
		}
		// a burst of changes (a log line per step of a connection) becomes one update
		time.Sleep(150 * time.Millisecond)
		select {
		case <-ch:
		default:
		}
		d.refresh()
	}
}

// snapshot is what the tray shows, read under the server's lock.
type snapshot struct {
	settings Settings
	viewers  []ViewerDTO
	input    bool
}

func (s *Server) snapshot() snapshot {
	s.mu.Lock()
	sn := snapshot{settings: s.settings, input: s.inj != nil}
	vs := s.viewerList()
	s.mu.Unlock()
	for _, v := range vs {
		sn.viewers = append(sn.viewers, v.dto())
	}
	sort.Slice(sn.viewers, func(i, j int) bool { return sn.viewers[i].Since.Before(sn.viewers[j].Since) })
	return sn
}

func modeName(m string) string {
	switch m {
	case "extend":
		return "Extra monitor"
	case "mirror":
		return "Same picture"
	case "camera":
		return "Webcam"
	}
	return m
}

func modeAsk(m string) string {
	switch m {
	case "extend":
		return "as an extra monitor"
	case "mirror":
		return "to show the same picture"
	case "camera":
		return "to use its camera as a webcam"
	}
	return ""
}

func (d *desktop) refresh() {
	sn := d.s.snapshot()
	var waiting, connected []ViewerDTO
	for _, v := range sn.viewers {
		if v.State == "waiting" {
			waiting = append(waiting, v)
		} else {
			connected = append(connected, v)
		}
	}
	if d.item != nil {
		d.item.Set(d.trayState(sn, waiting, connected))
	}
	d.syncNotes(waiting)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return fmt.Sprintf(many, n)
}

func (d *desktop) trayState(sn snapshot, waiting, connected []ViewerDTO) tray.State {
	s := d.s
	st := sn.settings
	var head string
	badge := tray.BadgeNone
	switch {
	case !st.Enabled:
		head, badge = "Paused: not accepting devices", tray.BadgePaused
	case len(waiting) > 0:
		head, badge = plural(len(waiting), "A device wants to connect", "%d devices want to connect"), tray.BadgeAttention
	case len(connected) > 0:
		head, badge = plural(len(connected), "1 device connected", "%d devices connected"), tray.BadgeLive
	default:
		head = "Ready for devices"
	}
	tip := []string{"Overspan", head}
	for _, v := range connected {
		tip = append(tip, v.Name+" · "+modeName(v.Mode))
	}

	menu := []tray.MenuItem{{Key: "head", Label: head, Disabled: true}}
	if addrs := s.Addresses(); len(addrs) > 0 && st.Enabled {
		menu = append(menu, tray.MenuItem{Key: "addr", Label: "On other devices: " + strings.TrimSuffix(strings.TrimPrefix(addrs[0], "http://"), "/"), Disabled: true})
	}
	for _, v := range waiting {
		id := v.ID
		menu = append(menu,
			tray.MenuItem{Separator: true, Key: "req-sep:" + id},
			tray.MenuItem{Key: "req:" + id, Label: v.Name + " wants to connect " + modeAsk(v.Mode), Disabled: true},
			tray.MenuItem{Key: "req-remember:" + id, Label: "Accept and remember", OnClick: func() { s.ViewerAction(id, "approve", true) }},
			tray.MenuItem{Key: "req-once:" + id, Label: "Accept once", OnClick: func() { s.ViewerAction(id, "approve", false) }},
			tray.MenuItem{Key: "req-deny:" + id, Label: "Decline", OnClick: func() { s.ViewerAction(id, "deny", false) }},
		)
	}
	if len(connected) > 0 {
		menu = append(menu, tray.MenuItem{Separator: true, Key: "dev-sep"})
		for _, v := range connected {
			id := v.ID
			where := v.Link
			if where == "usb" {
				where = "USB cable"
			} else {
				where = hostOnly(v.Addr)
			}
			detail := where
			if v.Width > 0 {
				detail += fmt.Sprintf(" · %d×%d", v.Width, v.Height)
			}
			if v.State == "starting" {
				detail += " · setting up"
			}
			menu = append(menu, tray.MenuItem{Key: "dev:" + id, Label: v.Name + " · " + modeName(v.Mode), Children: []tray.MenuItem{
				{Key: "dev-info:" + id, Label: detail, Disabled: true},
				{Key: "dev-off:" + id, Label: "Disconnect", OnClick: func() { s.ViewerAction(id, "disconnect", false) }},
			}})
		}
	}
	check := func(on bool) int {
		if on {
			return 2
		}
		return 1
	}
	menu = append(menu,
		tray.MenuItem{Separator: true, Key: "ctl-sep"},
		tray.MenuItem{Key: "open", Label: "Open dashboard", OnClick: func() { d.openDashboard("") }},
		tray.MenuItem{Key: "enabled", Label: "Accept new devices", Check: check(st.Enabled),
			OnClick: func() { s.ChangeSettings(func(n *Settings) { n.Enabled = !n.Enabled }) }},
		tray.MenuItem{Key: "input", Label: "Allow touch, mouse and keyboard", Check: check(st.AllowInput && sn.input), Disabled: !sn.input,
			OnClick: func() { s.ChangeSettings(func(n *Settings) { n.AllowInput = !n.AllowInput }) }},
		tray.MenuItem{Key: "usb", Label: "Connect Android devices over USB", Check: check(st.USB),
			OnClick: func() { s.ChangeSettings(func(n *Settings) { n.USB = !n.USB }) }},
		tray.MenuItem{Separator: true, Key: "quit-sep"},
		tray.MenuItem{Key: "quit", Label: "Quit Overspan", OnClick: func() {
			if d.quit != nil {
				d.quit()
			}
		}},
	)
	return tray.State{Badge: badge, Tooltip: strings.Join(tip, "\n"), Menu: menu}
}

// ------------------------------------------------------------ notifications

func markupEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// notifyImage is the "image-data" hint: (iiibiiay) RGBA.
func notifyImage() dbus.Variant {
	const n = 64
	argb := tray.Icon(n, tray.BadgeNone)
	rgba := make([]byte, len(argb))
	for i := 0; i < len(argb); i += 4 {
		rgba[i], rgba[i+1], rgba[i+2], rgba[i+3] = argb[i+1], argb[i+2], argb[i+3], argb[i]
	}
	return dbus.Variant{Sig: "(iiibiiay)", Value: []any{int32(n), int32(n), int32(n * 4), true, int32(8), int32(4), rgba}}
}

func (d *desktop) syncNotes(waiting []ViewerDTO) {
	if !d.bus.NameHasOwner(notifyIface) {
		return
	}
	want := map[string]ViewerDTO{}
	for _, v := range waiting {
		want[v.ID] = v
	}
	d.mu.Lock()
	var add []ViewerDTO
	var drop []uint32
	for _, v := range waiting {
		if _, ok := d.notes[v.ID]; !ok {
			add = append(add, v)
			d.notes[v.ID] = 0 // reserved while Notify runs
		}
	}
	for id, n := range d.notes {
		if _, ok := want[id]; !ok {
			delete(d.notes, id)
			delete(d.byNote, n)
			if n != 0 {
				drop = append(drop, n)
			}
		}
	}
	actions := d.actions
	d.mu.Unlock()

	for _, n := range drop {
		d.bus.Call(notifyIface, "/org/freedesktop/Notifications", notifyIface, "CloseNotification", "u", n)
	}
	for _, v := range add {
		body := markupEscape(fmt.Sprintf("%s wants to connect %s, from %s.", v.Name, modeAsk(v.Mode), d.where(v)))
		acts := []string{}
		if actions {
			acts = []string{"default", "Open dashboard", "remember", "Always accept", "once", "Accept once", "deny", "Decline"}
		}
		hints := map[string]dbus.Variant{
			"urgency":       {Sig: "y", Value: byte(2)}, // stays until answered
			"category":      dbus.V("device"),
			"desktop-entry": dbus.V("overspan"),
			"image-data":    notifyImage(),
		}
		r, err := d.bus.Call(notifyIface, "/org/freedesktop/Notifications", notifyIface, "Notify", "susssasa{sv}i",
			"Overspan", uint32(0), "", "Connection request", body, acts, hints, int32(0))
		d.mu.Lock()
		if _, still := d.notes[v.ID]; !still { // answered meanwhile
			d.mu.Unlock()
			if err == nil {
				d.bus.Call(notifyIface, "/org/freedesktop/Notifications", notifyIface, "CloseNotification", "u", r[0])
			}
			continue
		}
		if err != nil {
			d.mu.Unlock()
			d.s.logf("warn", "Could not show a notification: %v", err)
			continue
		}
		n, _ := r[0].(uint32)
		d.notes[v.ID] = n
		d.byNote[n] = v.ID
		d.mu.Unlock()
	}
}

func (d *desktop) where(v ViewerDTO) string {
	if v.Link == "usb" {
		return "the USB cable"
	}
	return hostOnly(v.Addr)
}

func (d *desktop) onAction(m *dbus.Message) {
	if len(m.Body) != 2 {
		return
	}
	n, _ := m.Body[0].(uint32)
	key, _ := m.Body[1].(string)
	d.mu.Lock()
	id, ok := d.byNote[n]
	d.mu.Unlock()
	if !ok {
		return // not one of ours
	}
	switch key {
	case "remember":
		d.s.ViewerAction(id, "approve", true)
	case "once":
		d.s.ViewerAction(id, "approve", false)
	case "deny":
		d.s.ViewerAction(id, "deny", false)
	case "default":
		d.openDashboard("")
	}
}

func (d *desktop) onClosed(m *dbus.Message) {
	if len(m.Body) != 2 {
		return
	}
	n, _ := m.Body[0].(uint32)
	d.mu.Lock()
	if id, ok := d.byNote[n]; ok {
		delete(d.byNote, n)
		d.notes[id] = 0 // dismissed: do not show it again for this request
	}
	d.mu.Unlock()
}
