package vcam

import (
	"os"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestFormatSize(t *testing.T) {
	want := uintptr(204)
	if unsafe.Sizeof(uintptr(0)) == 8 {
		want = 208
	}
	if got := unsafe.Sizeof(format{}); got != want {
		t.Fatalf("v4l2_format is %d bytes, the kernel's is %d", got, want)
	}
	if unsafe.Sizeof(capability{}) != 104 {
		t.Fatal("v4l2_capability size")
	}
	if vidiocSFmt != 0xc0d05605 && unsafe.Sizeof(uintptr(0)) == 8 {
		t.Fatalf("VIDIOC_S_FMT = %#x", vidiocSFmt)
	}
}

// TestLive feeds a real loopback device and reads the frame back:
//
//	OVERSPAN_VCAM_TEST=/dev/video10 go test ./internal/vcam -run Live
func TestLive(t *testing.T) {
	path := os.Getenv("OVERSPAN_VCAM_TEST")
	if path == "" {
		t.Skip("set OVERSPAN_VCAM_TEST=/dev/videoN to test a v4l2loopback device")
	}
	found := false
	for _, d := range List() {
		found = found || d.Path == path
	}
	if !found {
		t.Fatalf("%s is not in List(): %v", path, List())
	}
	w, err := Open(path, 320, 240)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if w.W != 320 || w.H != 240 {
		t.Fatalf("device kept %dx%d", w.W, w.H)
	}
	data := jpegOf(t, quad(320, 240))
	// keep writing while the reader opens: v4l2loopback only offers capture
	// once a producer is streaming
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			w.WriteJPEG(data, 180, false)
			time.Sleep(30 * time.Millisecond)
		}
	}()
	time.Sleep(100 * time.Millisecond)
	fd, err := syscall.Open(path, syscall.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	got := make([]byte, 320*240*3/2)
	n, err := syscall.Read(fd, got)
	if err != nil || n != len(got) {
		t.Fatalf("read %d bytes: %v", n, err)
	}
	if c := corners(got, 320, 240, 4); c != [4]int{3, 2, 1, 0} {
		t.Fatalf("read back corners %v, want the picture turned 180°", c)
	}
}
