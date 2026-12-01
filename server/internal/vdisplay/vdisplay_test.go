package vdisplay

import "testing"

func TestPlace(t *testing.T) {
	outs := []Output{{X: 0, Y: 0, W: 1920, H: 1080}, {X: 1920, Y: 0, W: 1536, H: 864}}
	cases := map[string][2]int{"right": {3456, 0}, "left": {-800, 0}, "above": {0, -1280}, "below": {0, 1080}}
	for side, want := range cases {
		x, y := Place(outs, 800, 1280, side)
		if x != want[0] || y != want[1] {
			t.Errorf("%s: got %d,%d want %v", side, x, y, want)
		}
	}
	if x, y, w, h := Bounds(outs); x != 0 || y != 0 || w != 3456 || h != 1080 {
		t.Errorf("bounds %d %d %d %d", x, y, w, h)
	}
}

func TestLogicalSize(t *testing.T) {
	if w, h := LogicalSize(2560, 1600, 2); w != 1280 || h != 800 {
		t.Fatalf("%d %d", w, h)
	}
}

func TestModeline(t *testing.T) {
	clock, tm := Modeline(1920, 1080, 60)
	// CVT reduced blanking for 1080p60 is about 138.5 MHz, 2080 x 1111
	if clock < 135 || clock > 142 || tm[3] != 2080 || tm[7] < 1105 || tm[7] > 1115 {
		t.Fatalf("clock %.2f timings %v", clock, tm)
	}
}

func TestAttached(t *testing.T) {
	hdmi := Output{Name: "HDMI-A-1", X: 0, Y: 0, W: 1920, H: 1080}
	edp := Output{Name: "eDP-1", X: 1920, Y: 0, W: 1536, H: 864}
	cases := []struct {
		name       string
		x, y, w, h int
		others     []Output
		want       bool
	}{
		{"right of the laptop panel", 3456, 0, 1280, 800, []Output{hdmi, edp}, true},
		{"panel turned off: a gap is left", 3456, 0, 1280, 800, []Output{hdmi}, false},
		{"moved left of HDMI", -1280, 0, 1280, 800, []Output{hdmi}, true},
		{"below, partly overlapping in x", 600, 1080, 1280, 800, []Output{hdmi}, true},
		{"corner to corner only", 1920, 1080, 1280, 800, []Output{hdmi}, false},
		{"dropped on top of HDMI", 400, 100, 1280, 800, []Output{hdmi}, false},
		{"rounding gap of one unit", 1921, 0, 1280, 800, []Output{hdmi}, true},
	}
	for _, c := range cases {
		if got := Attached(c.x, c.y, c.w, c.h, c.others); got != c.want {
			t.Errorf("%s: Attached = %v, want %v", c.name, got, c.want)
		}
	}
}
