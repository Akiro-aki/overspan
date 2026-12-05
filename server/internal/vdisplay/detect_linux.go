package vdisplay

import (
	"fmt"
	"os"
	"strings"

	"overspan/internal/wl"
)

// Detect returns the backend for the running session, plus a short note
// describing why it was picked (or what is missing).
func Detect() (Backend, string) {
	switch {
	case os.Getenv("HYPRLAND_INSTANCE_SIGNATURE") != "" && have("hyprctl"):
		return &Hyprland{}, "Hyprland session (hyprctl)"
	case os.Getenv("SWAYSOCK") != "" && have("swaymsg"):
		return &Sway{}, "Sway session (swaymsg)"
	case os.Getenv("WAYLAND_DISPLAY") != "":
		desk := strings.ToLower(os.Getenv("XDG_CURRENT_DESKTOP"))
		if strings.Contains(desk, "gnome") || strings.Contains(desk, "kde") {
			return &Unsupported{Desktop: os.Getenv("XDG_CURRENT_DESKTOP")},
				"GNOME and KDE Wayland need the screencast portal backend, which is not built yet"
		}
		return &Wlroots{}, "generic Wayland session: mirror only, through wlr-screencopy"
	case os.Getenv("DISPLAY") != "" && have("xrandr"):
		return &X11{}, "X11 session (xrandr)"
	}
	return &Unsupported{}, "no graphical session found (run inside your desktop session)"
}

// ByName returns a backend by name, for the --backend override.
func ByName(name string) (Backend, error) {
	switch name {
	case "hyprland":
		return &Hyprland{}, nil
	case "sway":
		return &Sway{}, nil
	case "x11":
		return &X11{}, nil
	case "wlroots":
		return &Wlroots{}, nil
	}
	return nil, fmt.Errorf("unknown backend %q (hyprland, sway, x11, wlroots)", name)
}

// Wlroots covers compositors that speak wlr-screencopy but have no command
// for adding outputs (river, labwc, wayfire, niri...). Mirror mode works;
// extend mode needs a dummy monitor configured by hand or the EVDI module.
type Wlroots struct{}

func (w *Wlroots) Name() string                        { return "wlroots" }
func (w *Wlroots) CanCreate() bool                     { return false }
func (w *Wlroots) Capture() CaptureKind                { return CaptureScreencopy }
func (w *Wlroots) Create(string, Spec) (string, error) { return "", ErrUnsupported }
func (w *Wlroots) Remove(string) error                 { return nil }
func (w *Wlroots) Enforce(string, Spec) error          { return nil }

// Outputs comes from the Wayland protocol itself; positions are unknown to
// wl_output v4 without xdg-output, so outputs are laid out left to right.
// Input mapping is approximate on multi-monitor setups.
func (w *Wlroots) Outputs() ([]Output, error) { return wlOutputs() }

// wlOutputs lists outputs over the Wayland protocol, laid out in a row.
func wlOutputs() ([]Output, error) {
	s, err := wl.NewScreencopy()
	if err != nil {
		return nil, err
	}
	defer s.Close()
	infos, err := s.Outputs()
	if err != nil {
		return nil, err
	}
	var outs []Output
	x := 0
	for i, o := range infos {
		outs = append(outs, Output{Name: o.Name, X: x, W: o.Width, H: o.Height, PxW: o.Width, PxH: o.Height, Scale: 1, Primary: i == 0})
		x += o.Width
	}
	return outs, nil
}
