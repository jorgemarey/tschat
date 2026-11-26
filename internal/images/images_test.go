package images

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"regexp"
	"strings"
	"testing"
)

func testImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), 128, 255})
		}
	}
	return img
}

func encode(t *testing.T, format string, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	var err error
	switch format {
	case "png":
		err = png.Encode(&b, img)
	case "jpeg":
		err = jpeg.Encode(&b, img, nil)
	case "gif":
		err = gif.Encode(&b, img, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestDecodeFormats(t *testing.T) {
	for _, f := range []string{"png", "jpeg", "gif"} {
		im, err := Decode(encode(t, f, testImage(40, 30)))
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if im.Format != f || im.Width != 40 || im.Height != 30 {
			t.Errorf("%s: got %s %dx%d", f, im.Format, im.Width, im.Height)
		}
	}
	if _, err := Decode([]byte("%PDF-1.7 not an image")); err != ErrNotImage {
		t.Errorf("pdf: err = %v", err)
	}
}

// bombPNG returns a valid PNG header claiming w×h pixels.
func bombPNG(t *testing.T, w, h uint32) []byte {
	data := encode(t, "png", testImage(1, 1))
	// IHDR data starts after the 8-byte signature, 4-byte length, 4-byte type.
	binary.BigEndian.PutUint32(data[16:], w)
	binary.BigEndian.PutUint32(data[20:], h)
	crc := crc32.ChecksumIEEE(data[12:29]) // type + 13 bytes of IHDR data
	binary.BigEndian.PutUint32(data[29:], crc)
	return data
}

func TestDecompressionBombRejected(t *testing.T) {
	_, err := Decode(bombPNG(t, 100000, 100000))
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("err = %v", err)
	}
}

func TestFit(t *testing.T) {
	tests := []struct {
		imgW, imgH, maxC, maxR, cw, ch int
		wantC, wantR                   int
	}{
		{4000, 3000, 100, 40, 10, 20, 100, 38}, // width-bound? 1000px wide → scale 0.25 → 750px tall = 37.5 rows
		{1000, 4000, 100, 40, 10, 20, 20, 40},  // height-bound: 800px tall → 200px wide = 20 cols
		{50, 40, 100, 40, 10, 20, 5, 2},        // never enlarged
		{800, 600, 100, 40, 0, 0, 100, 38},     // unknown cell size → 8×16
	}
	for _, tc := range tests {
		c, r := Fit(tc.imgW, tc.imgH, tc.maxC, tc.maxR, tc.cw, tc.ch)
		if c != tc.wantC || r != tc.wantR {
			t.Errorf("Fit(%d×%d in %d×%d cells of %d×%d) = %d×%d, want %d×%d",
				tc.imgW, tc.imgH, tc.maxC, tc.maxR, tc.cw, tc.ch, c, r, tc.wantC, tc.wantR)
		}
	}
}

func TestScaled(t *testing.T) {
	im, _ := Decode(encode(t, "png", testImage(400, 200)))
	if b := im.Scaled(100, 100).Bounds(); b.Dx() != 100 || b.Dy() != 50 {
		t.Errorf("scaled to %v", b)
	}
	if b := im.Scaled(1000, 1000).Bounds(); b.Dx() != 400 {
		t.Errorf("enlarged to %v", b)
	}
}

func TestKittyPlace(t *testing.T) {
	noisy := testImage(300, 300)
	x := uint32(1)
	for i := range noisy.Pix {
		x = x*1664525 + 1013904223 // LCG: incompressible enough to need many chunks
		noisy.Pix[i] = byte(x >> 24)
	}
	seq, err := KittyPlace(noisy, 30, 15)
	if err != nil {
		t.Fatal(err)
	}
	chunks := regexp.MustCompile("\x1b_G([^;]*);([^\x1b]*)\x1b\\\\").FindAllStringSubmatch(seq, -1)
	if len(chunks) < 2 {
		t.Fatalf("expected a chunked transfer, got %d chunks", len(chunks))
	}
	first := chunks[0][1]
	for _, want := range []string{"a=T", "f=100", "q=2", "C=1", "c=30", "r=15", "m=1"} {
		if !strings.Contains(first, want) {
			t.Errorf("first chunk %q lacks %s", first, want)
		}
	}
	var payload strings.Builder
	for i, c := range chunks {
		last := i == len(chunks)-1
		if strings.Contains(c[1], "m=0") != last {
			t.Errorf("chunk %d has wrong m flag: %q", i, c[1])
		}
		if len(c[2]) > chunk {
			t.Errorf("chunk %d too long: %d", i, len(c[2]))
		}
		payload.WriteString(c[2])
	}
	raw, err := base64.StdEncoding.DecodeString(payload.String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := png.Decode(bytes.NewReader(raw)); err != nil {
		t.Fatalf("payload is not a PNG: %v", err)
	}
	if got := At(2, 5, "X"); got != "\x1b7\x1b[2;5HX\x1b8" {
		t.Errorf("At = %q", got)
	}
}
