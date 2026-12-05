package vdisplay

import (
	"strings"
	"testing"
)

const vddSample = `<?xml version='1.0' encoding='utf-8'?>
<vdd_settings>
    <monitors>
        <count>1</count>
    </monitors>
    <resolutions>
        <resolution>
            <width>1920</width>
            <height>1080</height>
            <refresh_rate>60</refresh_rate>
        </resolution>
    </resolutions>
</vdd_settings>
`

func TestVDDSettings(t *testing.T) {
	if n, ok := xmlCount(vddSample); !ok || n != 1 {
		t.Fatalf("count = %d %v", n, ok)
	}
	if _, added := xmlAddResolution(vddSample, 1920, 1080, 60); added {
		t.Fatal("added a mode that is listed")
	}
	out, added := xmlAddResolution(vddSample, 1080, 2400, 60)
	if !added {
		t.Fatal("mode not added")
	}
	want := "            <refresh_rate>60</refresh_rate>\n        </resolution>\n" +
		"        <resolution>\n            <width>1080</width>\n            <height>2400</height>\n            <refresh_rate>60</refresh_rate>\n        </resolution>\n" +
		"    </resolutions>\n</vdd_settings>\n"
	if !strings.HasSuffix(out, want) {
		t.Fatalf("got:\n%s", out)
	}
	if _, again := xmlAddResolution(out, 1080, 2400, 60); again {
		t.Fatal("added the new mode twice")
	}
	one, added := xmlAddResolution("<resolutions></resolutions>", 800, 600, 60)
	if !added || !strings.Contains(one, "<width>800</width>") || !strings.HasSuffix(one, "</resolutions>") {
		t.Fatalf("one-line list: %q", one)
	}
}
