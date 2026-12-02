package tray

import (
	"math"
)

// Badge is the dot drawn on the tray icon.
type Badge int

const (
	BadgeNone      Badge = iota
	BadgeLive            // devices connected: green
	BadgeAttention       // a device waits for approval: amber
	BadgePaused          // not accepting devices: the whole icon greys out
)

type rgba struct{ r, g, b, a float64 } // premultiplied, 0..1

func hexColor(c uint32) rgba {
	return rgba{float64(c>>16&255) / 255, float64(c>>8&255) / 255, float64(c&255) / 255, 1}
}

// shape is a signed distance function in the logo's 64-unit space.
type shape func(x, y float64) float64

func roundRect(x0, y0, x1, y1, r float64) shape {
	cx, cy, hx, hy := (x0+x1)/2, (y0+y1)/2, (x1-x0)/2, (y1-y0)/2
	return func(x, y float64) float64 {
		qx := math.Abs(x-cx) - (hx - r)
		qy := math.Abs(y-cy) - (hy - r)
		return math.Hypot(math.Max(qx, 0), math.Max(qy, 0)) + math.Min(math.Max(qx, qy), 0) - r
	}
}

func circle(cx, cy, r float64) shape {
	return func(x, y float64) float64 { return math.Hypot(x-cx, y-cy) - r }
}

func capsule(x0, y0, x1, y1, r float64) shape {
	return func(x, y float64) float64 {
		dx, dy := x1-x0, y1-y0
		t := math.Max(0, math.Min(1, ((x-x0)*dx+(y-y0)*dy)/(dx*dx+dy*dy)))
		return math.Hypot(x-(x0+t*dx), y-(y0+t*dy)) - r
	}
}

func stroke(s shape, w float64) shape {
	return func(x, y float64) float64 { return math.Abs(s(x, y)) - w/2 }
}

type layer struct {
	s shape
	c rgba
}

// Icon draws the Overspan logo (two overlapping screens) at size×size pixels,
// as ARGB32 in network byte order: what StatusNotifierItem pixmaps carry.
func Icon(size int, badge Badge) []byte {
	bg, fg := hexColor(0x2f55e4), hexColor(0xffffff)
	if badge == BadgePaused {
		bg = hexColor(0x6b7280)
	}
	layers := []layer{
		{roundRect(0, 0, 64, 64, 14), bg},
		{stroke(roundRect(10, 17, 38, 37, 3), 4), fg},
		{roundRect(30, 27, 54, 47, 3), bg},
		{stroke(roundRect(30, 27, 54, 47, 3), 4), fg},
		{capsule(18, 46, 30, 46, 2), fg},
	}
	switch badge {
	case BadgeLive:
		layers = append(layers, layer{circle(52, 12, 12), fg}, layer{circle(52, 12, 9), hexColor(0x16a34a)})
	case BadgeAttention:
		layers = append(layers, layer{circle(52, 12, 12), fg}, layer{circle(52, 12, 9), hexColor(0xf59e0b)})
	}
	const ss = 4 // samples per axis
	out := make([]byte, 0, size*size*4)
	scale := 64 / float64(size)
	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var acc rgba
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					x := (float64(px) + (float64(sx)+0.5)/ss) * scale
					y := (float64(py) + (float64(sy)+0.5)/ss) * scale
					var c rgba
					for _, l := range layers {
						if l.s(x, y) <= 0 { // source over
							k := 1 - l.c.a
							c = rgba{l.c.r + c.r*k, l.c.g + c.g*k, l.c.b + c.b*k, l.c.a + c.a*k}
						}
					}
					acc.r += c.r
					acc.g += c.g
					acc.b += c.b
					acc.a += c.a
				}
			}
			n := float64(ss * ss)
			a := acc.a / n
			var r, g, b float64
			if a > 0 { // un-premultiply
				r, g, b = acc.r/n/a, acc.g/n/a, acc.b/n/a
			}
			out = append(out, byte(a*255+0.5), byte(r*255+0.5), byte(g*255+0.5), byte(b*255+0.5))
		}
	}
	return out
}

// pixmaps is the a(iiay) value for a set of icon sizes.
func pixmaps(badge Badge) []any {
	var out []any
	for _, n := range []int{16, 22, 24, 32, 48, 64} {
		out = append(out, []any{int32(n), int32(n), Icon(n, badge)})
	}
	return out
}
