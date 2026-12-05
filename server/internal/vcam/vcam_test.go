package vcam

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

func TestLevels(t *testing.T) {
	if lutY[0] != 16 || lutY[255] != 235 || lutC[128] != 128 || lutC[0] != 16 || lutC[255] != 240 {
		t.Fatalf("lut: %d %d %d %d %d", lutY[0], lutY[255], lutC[128], lutC[0], lutC[255])
	}
}

// quad is a 4:4:4 picture whose top-left, top-right, bottom-left and
// bottom-right quarters have luma 0, 80, 160 and 240.
func quad(w, h int) *image.YCbCr {
	m := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio444)
	for y := range h {
		for x := range w {
			q := 0
			if x >= w/2 {
				q++
			}
			if y >= h/2 {
				q += 2
			}
			m.Y[y*m.YStride+x] = byte(q * 80)
			m.Cb[y*m.CStride+x] = byte(q * 80)
			m.Cr[y*m.CStride+x] = 128
		}
	}
	return m
}

// corners reads the luma near each corner of an I420 frame, as quarter numbers.
func corners(buf []byte, W, H, inset int) [4]int {
	at := func(x, y int) int {
		return int((float64(buf[y*W+x])-16)*255/219+0.5) / 80
	}
	return [4]int{at(inset, inset), at(W-1-inset, inset), at(inset, H-1-inset), at(W-1-inset, H-1-inset)}
}

func TestTurnAndMirror(t *testing.T) {
	cases := []struct {
		rot    int
		mirror bool
		want   [4]int // quarter seen at TL, TR, BL, BR
	}{
		{0, false, [4]int{0, 1, 2, 3}},
		{90, false, [4]int{2, 0, 3, 1}},
		{180, false, [4]int{3, 2, 1, 0}},
		{270, false, [4]int{1, 3, 0, 2}},
		{0, true, [4]int{1, 0, 3, 2}},
		{-90, false, [4]int{1, 3, 0, 2}},
	}
	for _, c := range cases {
		var cv converter
		const W, H = 64, 64
		buf := make([]byte, W*H*3/2)
		cv.convert(quad(64, 64), c.rot, c.mirror, W, H, buf)
		if got := corners(buf, W, H, 2); got != c.want {
			t.Errorf("rot %d mirror %v: corners %v, want %v", c.rot, c.mirror, got, c.want)
		}
		// chroma follows luma: the U sample at the top-left matches its quarter
		u := buf[W*H+1*(W/2)+1]
		if wantU := lutC[byte(c.want[0]*80)]; u != wantU {
			t.Errorf("rot %d: U %d want %d", c.rot, u, wantU)
		}
	}
}

func TestLetterbox(t *testing.T) {
	var cv converter
	const W, H = 160, 90
	buf := make([]byte, W*H*3/2)
	// a portrait 90×160 picture is fitted into the middle of a landscape frame
	cv.convert(quad(90, 160), 0, false, W, H, buf)
	if cv.dh != H || cv.dw >= W/2 {
		t.Fatalf("fitted to %dx%d", cv.dw, cv.dh)
	}
	if buf[0] != blackY || buf[W-1] != blackY || buf[W*H] != blackC {
		t.Fatal("bars are not black")
	}
	mid := W / 2
	if buf[2*W+mid-4] != lutY[0] || buf[2*W+mid+4] != lutY[80] {
		t.Fatalf("picture not centred: %d %d", buf[2*W+mid-4], buf[2*W+mid+4])
	}
	// a turned landscape picture fills the same frame exactly
	cv.convert(quad(90, 160), 90, false, W, H, buf)
	if cv.dw != W || cv.dh != H || cv.ox != 0 {
		t.Fatalf("turned fit %dx%d at %d", cv.dw, cv.dh, cv.ox)
	}
}

func TestSubsampled(t *testing.T) {
	for _, r := range []image.YCbCrSubsampleRatio{image.YCbCrSubsampleRatio420, image.YCbCrSubsampleRatio422} {
		m := image.NewYCbCr(image.Rect(0, 0, 32, 16), r)
		for i := range m.Cb {
			m.Cb[i] = 200
		}
		var cv converter
		buf := make([]byte, 32*16*3/2)
		for _, rot := range []int{0, 90, 180, 270} {
			cv.convert(m, rot, false, 32, 16, buf)
		}
		for _, b := range buf[32*16 : 32*16+8*8] {
			if b != lutC[200] && b != blackC {
				t.Fatalf("ratio %v: chroma %d", r, b)
			}
		}
	}
}

func jpegOf(t testing.TB, img image.Image) []byte {
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestDecodeKinds(t *testing.T) {
	g := image.NewGray(image.Rect(0, 0, 16, 8))
	for i := range g.Pix {
		g.Pix[i] = 255
	}
	m, err := decodeJPEG(jpegOf(t, g))
	if err != nil || m.Rect.Dx() != 16 || m.Y[0] < 250 || m.Cb[0] != 128 {
		t.Fatalf("gray: %v", err)
	}
	rgba := image.NewRGBA(image.Rect(0, 0, 4, 4))
	rgba.Set(0, 0, color.RGBA{255, 0, 0, 255})
	if y, err := toYCbCr(rgba); err != nil || y.Cr[0] < 200 {
		t.Fatalf("rgba: %v", err)
	}
	if _, err := decodeJPEG([]byte("not a picture")); err == nil {
		t.Fatal("garbage decoded")
	}
}

func BenchmarkConvert720p(b *testing.B) {
	img, _ := decodeJPEG(jpegOf(b, image.NewYCbCr(image.Rect(0, 0, 1280, 720), image.YCbCrSubsampleRatio420)))
	var cv converter
	buf := make([]byte, 1280*720*3/2)
	b.ResetTimer()
	for range b.N {
		cv.convert(img, 180, false, 1280, 720, buf)
	}
}
