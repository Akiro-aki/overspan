package vcam

import (
	"testing"
	"unsafe"
)

// The queue must match OBS's, or its camera shows nothing.
func TestQueueLayout(t *testing.T) {
	if unsafe.Sizeof(queueHeader{}) != 80 {
		t.Fatalf("queue_header is %d bytes, OBS's is 80", unsafe.Sizeof(queueHeader{}))
	}
	offs, size := layout(1280, 720)
	frame := uint32(1280 * 720 * 3 / 2)
	if offs[0] != 96 || offs[1] != align32(96+frame+32) || offs[2] != align32(offs[1]+frame+32) || size != align32(offs[2]+frame+32) {
		t.Fatalf("offsets %v size %d", offs, size)
	}
}

func TestNV12(t *testing.T) {
	// 2x2: four Y, one U, one V
	i420 := []byte{1, 2, 3, 4, 10, 20}
	dst := make([]byte, 6)
	toNV12(dst, i420, 2, 2)
	if string(dst) != string([]byte{1, 2, 3, 4, 10, 20}) {
		t.Fatalf("%v", dst)
	}
	i420 = make([]byte, 4*4*3/2)
	for i := range i420 {
		i420[i] = byte(i)
	}
	dst = make([]byte, len(i420))
	toNV12(dst, i420, 4, 4)
	// U = 16..19, V = 20..23
	if want := []byte{16, 20, 17, 21, 18, 22, 19, 23}; string(dst[16:]) != string(want) {
		t.Fatalf("uv %v", dst[16:])
	}
}

func TestQueueRoundTrip(t *testing.T) {
	if queueExists() {
		t.Skip("the OBS Virtual Camera is in use")
	}
	w, err := Open(queueName, 320, 240)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(queueName, 320, 240); err != ErrBusy {
		t.Fatalf("second writer: %v", err)
	}
	fillBlack(w.buf, w.W, w.H)
	if err := w.write(); err != nil {
		t.Fatal(err)
	}
	if w.header.state != stateReady || w.header.readIdx != 1 || w.header.cx != 320 {
		t.Fatalf("header %+v", *w.header)
	}
	w.Close()
	if queueExists() {
		t.Fatal("queue left behind")
	}
	t.Logf("OBS Virtual Camera registered here: %v", registered())
}
