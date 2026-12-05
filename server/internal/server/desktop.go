package server

import (
	"fmt"
	"sort"
	"strings"

	"overspan/internal/tray"
)

// The tray's content, the same on every platform. The platform files hold
// the desktop type, StartDesktop, openDashboard and syncNotes.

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

func (d *desktop) where(v ViewerDTO) string {
	if v.Link == "usb" {
		return "the USB cable"
	}
	return hostOnly(v.Addr)
}
