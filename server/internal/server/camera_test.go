package server

import "testing"

func TestParseCamFrame(t *testing.T) {
	pic, rot, mirror, err := parseCamFrame([]byte{'O', 'C', 3, 1, 0xff, 0xd8})
	if err != nil || rot != 270 || !mirror || len(pic) != 2 {
		t.Fatalf("got %v %d %v %v", pic, rot, mirror, err)
	}
	for _, bad := range [][]byte{nil, {'O', 'C', 0, 0}, {'X', 'C', 0, 0, 1, 2}, {'O', 'C', 4, 0, 1, 2}} {
		if _, _, _, err := parseCamFrame(bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}

func TestCamSize(t *testing.T) {
	for _, c := range [][4]int{{0, 0, 1280, 720}, {1920, 1080, 1920, 1080}, {4000, 3000, 1920, 1920}, {641, 481, 640, 480}, {10, 10, 160, 120}} {
		if w, h := camSize(c[0], c[1]); w != c[2] || h != c[3] {
			t.Errorf("camSize(%d,%d) = %d,%d", c[0], c[1], w, h)
		}
	}
}
