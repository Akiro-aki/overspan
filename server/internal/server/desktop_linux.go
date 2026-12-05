package server

import (
	"fmt"
	"os"
	"os/exec"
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
