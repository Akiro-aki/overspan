// Package vdisplay creates and removes virtual monitors. Linux has no single
// API for this, so each desktop gets a backend and Detect picks the one that
// matches the running session:
//
//	hyprland  hyprctl output create headless        (Wayland)
//	sway      swaymsg create_output                 (Wayland, wlroots)
//	x11       xrandr VIRTUAL outputs or --setmonitor (any X11 desktop)
//	wlroots   no virtual outputs, mirror only        (river, labwc, niri, wayfire...)
//	windows   the Virtual Display Driver, if installed; else mirror only
//
// Every backend reports the global layout so input can be mapped onto it.
package vdisplay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"strings"
	"time"
)

// Output is one monitor in global layout (logical) coordinates.
type Output struct {
	Name    string  `json:"name"`
	X       int     `json:"x"`
	Y       int     `json:"y"`
	W       int     `json:"w"` // logical size
	H       int     `json:"h"`
	PxW     int     `json:"pxW"` // framebuffer size
	PxH     int     `json:"pxH"`
	Scale   float64 `json:"scale"`
	Virtual bool    `json:"virtual"`
	Primary bool    `json:"primary"`
	Device  string  `json:"-"` // the system's own name, where Name is not it (Windows: \\.\DISPLAYn)
}

// Spec is what a viewer asks for.
type Spec struct {
	Width, Height int     // physical pixels
	Refresh       int     // Hz
	Scale         float64 // desktop scale on the virtual monitor
	Place         string  // right, left, above, below
}

// CaptureKind tells the server which capturer works with a backend.
type CaptureKind string

const (
	CaptureScreencopy CaptureKind = "screencopy"
	CaptureX11        CaptureKind = "x11grab"
	CaptureDXGI       CaptureKind = "dxgi"
	CaptureNone       CaptureKind = "none"
)

// Backend is one way of making virtual monitors.
type Backend interface {
	Name() string
	CanCreate() bool
	Capture() CaptureKind
	Outputs() ([]Output, error)
	// Create adds a monitor named after id and returns its output name.
	Create(id string, s Spec) (string, error)
	Remove(name string) error
	// Enforce re-applies the mode and position if something reset them.
	Enforce(name string, s Spec) error
}

// PixelLayout is implemented by backends whose layout is in physical pixels
// and that set each monitor's scale on their own (Windows): a viewer's scale
// does not apply there.
type PixelLayout interface{ PixelLayout() bool }

// ErrUnsupported is returned by backends that cannot create monitors.
var ErrUnsupported = errors.New("this desktop cannot create virtual monitors; mirror mode still works")

// Place computes where a new monitor of logical size w×h goes.
func Place(outs []Output, w, h int, side string) (int, int) {
	if len(outs) == 0 {
		return 0, 0
	}
	minX, minY, maxX, maxY := math.MaxInt, math.MaxInt, math.MinInt, math.MinInt
	for _, o := range outs {
		minX, minY = min(minX, o.X), min(minY, o.Y)
		maxX, maxY = max(maxX, o.X+o.W), max(maxY, o.Y+o.H)
	}
	switch side {
	case "left":
		return minX - w, minY
	case "above":
		return minX, minY - h
	case "below":
		return minX, maxY
	}
	return maxX, minY
}

// Bounds is the bounding box of the layout, used to map the absolute pointer.
func Bounds(outs []Output) (x, y, w, h int) {
	if len(outs) == 0 {
		return 0, 0, 1, 1
	}
	minX, minY, maxX, maxY := math.MaxInt, math.MaxInt, math.MinInt, math.MinInt
	for _, o := range outs {
		minX, minY = min(minX, o.X), min(minY, o.Y)
		maxX, maxY = max(maxX, o.X+o.W), max(maxY, o.Y+o.H)
	}
	return minX, minY, maxX - minX, maxY - minY
}

// LogicalSize converts a physical size and scale to layout units.
func LogicalSize(w, h int, scale float64) (int, int) {
	if scale <= 0 {
		scale = 1
	}
	return int(math.Round(float64(w) / scale)), int(math.Round(float64(h) / scale))
}

func have(bin string) bool {
	_, err := exec.LookPath(bin)
	return err == nil
}

func run(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

// waitFor polls until cond returns true or the timeout passes.
func waitFor(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return cond()
}

// Unsupported is the backend for sessions with nothing to offer.
type Unsupported struct{ Desktop string }

func (u *Unsupported) Name() string                        { return "none" }
func (u *Unsupported) CanCreate() bool                     { return false }
func (u *Unsupported) Capture() CaptureKind                { return CaptureNone }
func (u *Unsupported) Outputs() ([]Output, error)          { return nil, nil }
func (u *Unsupported) Create(string, Spec) (string, error) { return "", ErrUnsupported }
func (u *Unsupported) Remove(string) error                 { return nil }
func (u *Unsupported) Enforce(string, Spec) error          { return nil }

// Attached reports whether a w×h monitor at x,y shares part of an edge with
// another output, so the pointer can cross onto it, and overlaps none. A
// couple of units of slack absorb rounding from fractional scales.
func Attached(x, y, w, h int, others []Output) bool {
	const slack = 2
	touch := false
	for _, o := range others {
		ox := min(x+w, o.X+o.W) - max(x, o.X) // overlap along x; negative is a gap
		oy := min(y+h, o.Y+o.H) - max(y, o.Y)
		if ox > slack && oy > slack {
			return false
		}
		if (ox >= -slack && oy > slack) || (oy >= -slack && ox > slack) {
			touch = true
		}
	}
	return touch
}
