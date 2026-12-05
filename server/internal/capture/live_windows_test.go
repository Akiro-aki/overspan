package capture

import (
	"os"
	"testing"
	"time"

	"overspan/internal/vdisplay"
	"overspan/internal/win32"
)

// TestLiveCapture runs only on a Windows desktop with OVERSPAN_LIVE=1.
func TestLiveCapture(t *testing.T) {
	if os.Getenv("OVERSPAN_LIVE") == "" {
		t.Skip("set OVERSPAN_LIVE=1 on a Windows desktop")
	}
	win32.DPIAware()
	b, note := vdisplay.Detect()
	outs, err := b.Outputs()
	if err != nil || len(outs) == 0 {
		t.Fatalf("outputs: %v %v", outs, err)
	}
	t.Logf("%s; outputs: %+v", note, outs)
	for _, kind := range []string{"dxgi", "gdi"} {
		var c Capturer
		if kind == "dxgi" {
			c, err = Open(vdisplay.CaptureDXGI, outs[0], 30, true)
		} else {
			c, err = openGDI(outs[0], 30, true)
		}
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		start := time.Now()
		for i := 0; i < 10; i++ {
			f, err := c.Next(true)
			if err != nil {
				t.Fatalf("%s: %v", kind, err)
			}
			if i == 0 {
				lit := 0
				for p := 0; p < len(f.Data); p += 4 {
					if f.Data[p]|f.Data[p+1]|f.Data[p+2] != 0 {
						lit++
					}
				}
				t.Logf("%s (%T): %dx%d stride %d, %d of %d pixels not black", kind, c, f.Width, f.Height, f.Stride, lit, f.Width*f.Height)
				if f.Width != outs[0].PxW || f.Height != outs[0].PxH || lit == 0 {
					t.Errorf("%s: unexpected frame", kind)
				}
			}
		}
		t.Logf("%s: 10 frames in %v", kind, time.Since(start))
		c.Close()
	}
}
