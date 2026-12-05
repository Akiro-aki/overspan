package server

import (
	"fmt"
	"sync"
	"time"

	"overspan/internal/tray"
	"overspan/internal/win32"
)

// The desktop integration on Windows: an icon in the tray with a menu for
// the common controls, and a notification when a device asks to connect.
// Clicking the notification opens the menu, where the request is answered.
// Notifications come from the icon, so --no-tray leaves both out.

type desktop struct {
	s    *Server
	item *tray.Item
	quit func()

	mu    sync.Mutex
	notes map[string]bool // waiting viewer ids already announced
}

// StartDesktop puts Overspan in the tray. quit runs when the person picks
// Quit. It returns what it managed to set up, for the log.
func (s *Server) StartDesktop(withTray bool, quit func()) (string, error) {
	if !withTray {
		return "", nil
	}
	item, err := tray.New("overspan", "Overspan")
	if err != nil {
		return "", err
	}
	d := &desktop{s: s, item: item, quit: quit, notes: map[string]bool{}}
	item.OnActivate = d.openDashboard
	item.OnBalloon = item.ShowMenu
	item.OnQuit = quit
	s.mu.Lock()
	s.desktop = item.Close
	s.mu.Unlock()
	go d.loop()
	return "tray icon and notifications", nil
}

func (d *desktop) dashboardURL() string { return fmt.Sprintf("http://localhost:%d/admin", d.s.Port) }

func (d *desktop) openDashboard(string) {
	if err := win32.Open(d.dashboardURL()); err != nil {
		d.s.logf("warn", "Could not open the dashboard: %v", err)
	}
}

func (d *desktop) loop() {
	ch, cancel := d.s.subscribe()
	defer cancel()
	d.refresh()
	for {
		select {
		case <-d.item.Done():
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

// syncNotes announces each new connection request once.
func (d *desktop) syncNotes(waiting []ViewerDTO) {
	want := map[string]bool{}
	var add []ViewerDTO
	d.mu.Lock()
	for _, v := range waiting {
		want[v.ID] = true
		if !d.notes[v.ID] {
			d.notes[v.ID] = true
			add = append(add, v)
		}
	}
	for id := range d.notes {
		if !want[id] {
			delete(d.notes, id)
		}
	}
	d.mu.Unlock()
	for _, v := range add {
		d.item.Notify("Connection request",
			fmt.Sprintf("%s wants to connect %s, from %s. Click to accept or decline.", v.Name, modeAsk(v.Mode), d.where(v)))
	}
}
