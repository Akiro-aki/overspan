package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func TestParseADBDevices(t *testing.T) {
	out := `* daemon not running; starting now at tcp:5037
* daemon started successfully
List of devices attached
R58M12ABCDE            device usb:1-2 product:a51 model:SM_A515F device:a51 transport_id:3
emulator-5554          device product:sdk_gphone64_x86_64 model:sdk_gphone64_x86_64 device:emu64xa transport_id:1
0123456789ABCDEF       unauthorized usb:1-3 transport_id:4
ZY22GXYZ               offline

`
	got := parseADBDevices(out)
	want := []USBDevice{
		{ID: "adb-R58M12ABCDE", Serial: "R58M12ABCDE", Via: "adb", Model: "SM A515F", State: "ready"},
		{ID: "adb-emulator-5554", Serial: "emulator-5554", Via: "adb", Model: "sdk gphone64 x86 64", State: "ready"},
		{ID: "adb-0123456789ABCDEF", Serial: "0123456789ABCDEF", Via: "adb", Model: "0123456789ABCDEF", State: "unauthorized", Detail: "Allow USB debugging on the device."},
		{ID: "adb-ZY22GXYZ", Serial: "ZY22GXYZ", Via: "adb", Model: "ZY22GXYZ", State: "offline", Detail: "adb reports it as offline."},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d devices, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("device %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
	if n := len(parseADBDevices("List of devices attached\n\n")); n != 0 {
		t.Errorf("empty list parsed as %d devices", n)
	}
}

// The USB tunnel arrives from 127.0.0.1, so its handler must not serve the
// dashboard, which trusts loopback callers.
func TestViewerHandlerHasNoDashboard(t *testing.T) {
	s := &Server{Port: 7940, Web: fstest.MapFS{
		"viewer.html": {Data: []byte("viewer")},
		"admin.html":  {Data: []byte("admin __ADMIN_KEY__")},
	}, adminKey: "k"}
	h := s.ViewerHandler()
	for _, path := range []string{"/admin", "/api/state", "/api/doctor"} {
		req := httptest.NewRequest("GET", "http://localhost:7940"+path, nil)
		req.RemoteAddr = "127.0.0.1:50000"
		req.Header.Set("X-Overspan-Key", "k")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s through the USB handler: status %d, want 404", path, rec.Code)
		}
	}
	req := httptest.NewRequest("GET", "http://localhost:7940/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Body.String() != "viewer" {
		t.Errorf("viewer page through the USB handler: %d %q", rec.Code, rec.Body.String())
	}
}
