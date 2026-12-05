package vcam

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
)

// Decode reads one JPEG picture.
func Decode(data []byte) (*image.YCbCr, error) { return decodeJPEG(data) }

// decodeJPEG returns the picture as Y'CbCr, which is what JPEG holds anyway.
func decodeJPEG(data []byte) (*image.YCbCr, error) {
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	return toYCbCr(img)
}

func toYCbCr(img image.Image) (*image.YCbCr, error) {
	switch m := img.(type) {
	case *image.YCbCr:
		return m, nil
	case *image.Gray:
		b := m.Rect
		out := image.NewYCbCr(image.Rect(0, 0, b.Dx(), b.Dy()), image.YCbCrSubsampleRatio444)
		for y := 0; y < b.Dy(); y++ {
			copy(out.Y[y*out.YStride:y*out.YStride+b.Dx()], m.Pix[y*m.Stride:])
		}
		for i := range out.Cb {
			out.Cb[i], out.Cr[i] = 128, 128
		}
		return out, nil
	}
	b := img.Bounds()
	if b.Empty() {
		return nil, errors.New("empty picture")
	}
	out := image.NewYCbCr(image.Rect(0, 0, b.Dx(), b.Dy()), image.YCbCrSubsampleRatio444)
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			c := color.YCbCrModel.Convert(img.At(b.Min.X+x, b.Min.Y+y)).(color.YCbCr)
			out.Y[y*out.YStride+x] = c.Y
			out.Cb[y*out.CStride+x] = c.Cb
			out.Cr[y*out.CStride+x] = c.Cr
		}
	}
	return out, nil
}

// Limited-range black, the "video" levels webcams use.
const blackY, blackC = 16, 128

func fillBlack(buf []byte, w, h int) {
	n := w * h
	for i := range buf[:n] {
		buf[i] = blackY
	}
	for i := range buf[n:] {
		buf[n+i] = blackC
	}
}

// Full-range JPEG levels to limited-range video levels.
var lutY, lutC [256]byte

func init() {
	for i := range 256 {
		lutY[i] = byte(16 + (i*219+127)/255)
		c := (i - 128) * 224
		if c >= 0 {
			c = (c + 127) / 255
		} else {
			c = (c - 127) / 255
		}
		lutC[i] = byte(128 + c)
	}
}

// converter turns, mirrors, fits and converts pictures into an I420 frame.
// The index tables only change with the picture size, so they are built once
// and reused for every frame of a stream.
type converter struct {
	key                    [10]int
	ox, oy, dw, dh         int
	yRow, yCol, cRow, cCol []int
}

func chromaShift(r image.YCbCrSubsampleRatio) (sx, sy int) {
	switch r {
	case image.YCbCrSubsampleRatio422:
		return 1, 0
	case image.YCbCrSubsampleRatio420:
		return 1, 1
	case image.YCbCrSubsampleRatio440:
		return 0, 1
	case image.YCbCrSubsampleRatio411:
		return 2, 0
	case image.YCbCrSubsampleRatio410:
		return 2, 1
	}
	return 0, 0
}

func (cv *converter) setup(src *image.YCbCr, rot int, mirror bool, W, H int, buf []byte) {
	sw, sh := src.Rect.Dx(), src.Rect.Dy()
	m := 0
	if mirror {
		m = 1
	}
	key := [10]int{sw, sh, rot, m, W, H, src.YStride, src.CStride, int(src.SubsampleRatio), len(buf)}
	if key == cv.key && cv.yRow != nil {
		return
	}
	cv.key = key
	turned := rot == 90 || rot == 270
	rw, rh := sw, sh // size once turned
	if turned {
		rw, rh = sh, sw
	}
	// fit inside W×H, keeping the shape; centre it on black
	dw, dh := W, H
	if rw*H > rh*W {
		dh = rh * W / rw
	} else {
		dw = rw * H / rh
	}
	dw, dh = max(2, min(W, dw&^1)), max(2, min(H, dh&^1))
	cv.dw, cv.dh = dw, dh
	cv.ox, cv.oy = (W-dw)/2&^1, (H-dh)/2&^1
	fillBlack(buf, W, H)

	// u, v: position in the turned (and mirrored) picture
	u := func(dx int) int {
		x := min(rw-1, dx*rw/dw)
		if mirror {
			x = rw - 1 - x
		}
		return x
	}
	v := func(dy int) int { return min(rh-1, dy*rh/dh) }
	// source x from a turned position: depends on u when upright, on v when turned
	srcX := func(uu, vv int) int {
		switch rot {
		case 90:
			return vv
		case 180:
			return sw - 1 - uu
		case 270:
			return sw - 1 - vv
		}
		return uu
	}
	srcY := func(uu, vv int) int {
		switch rot {
		case 90:
			return sh - 1 - uu
		case 180:
			return sh - 1 - vv
		case 270:
			return uu
		}
		return vv
	}
	csx, csy := chromaShift(src.SubsampleRatio)
	cv.yRow, cv.yCol = make([]int, dh), make([]int, dw)
	cv.cRow, cv.cCol = make([]int, dh/2), make([]int, dw/2)
	// Each source index splits into a part from the row and a part from the
	// column: x and y each depend on only one of u and v.
	for dy := range dh {
		vv := v(dy)
		if turned {
			cv.yRow[dy] = srcX(0, vv)
		} else {
			cv.yRow[dy] = srcY(0, vv) * src.YStride
		}
	}
	for dx := range dw {
		uu := u(dx)
		if turned {
			cv.yCol[dx] = srcY(uu, 0) * src.YStride
		} else {
			cv.yCol[dx] = srcX(uu, 0)
		}
	}
	for cy := range dh / 2 {
		vv := v(cy * 2)
		if turned {
			cv.cRow[cy] = srcX(0, vv) >> csx
		} else {
			cv.cRow[cy] = (srcY(0, vv) >> csy) * src.CStride
		}
	}
	for cx := range dw / 2 {
		uu := u(cx * 2)
		if turned {
			cv.cCol[cx] = (srcY(uu, 0) >> csy) * src.CStride
		} else {
			cv.cCol[cx] = srcX(uu, 0) >> csx
		}
	}
}

// convert writes src into buf, an I420 frame of W×H (both even).
func (cv *converter) convert(src *image.YCbCr, rot int, mirror bool, W, H int, buf []byte) {
	rot = ((rot % 360) + 360) % 360 / 90 * 90
	cv.setup(src, rot, mirror, W, H, buf)
	Y, Cb, Cr := src.Y, src.Cb, src.Cr
	for dy, ro := range cv.yRow {
		row := buf[(cv.oy+dy)*W+cv.ox:]
		row = row[:len(cv.yCol)]
		for dx, co := range cv.yCol {
			row[dx] = lutY[Y[ro+co]]
		}
	}
	cw := W / 2
	uPlane := buf[W*H:]
	vPlane := buf[W*H+cw*(H/2):]
	for cy, ro := range cv.cRow {
		off := (cv.oy/2+cy)*cw + cv.ox/2
		ur := uPlane[off : off+len(cv.cCol)]
		vr := vPlane[off : off+len(cv.cCol)]
		for cx, co := range cv.cCol {
			ur[cx] = lutC[Cb[ro+co]]
			vr[cx] = lutC[Cr[ro+co]]
		}
	}
}
