// Package images decodes received images safely and renders them with the
// kitty terminal graphics protocol.
package images

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/png"
	"path/filepath"
	"strconv"
	"strings"

	// Registered decoders. GIFs show their first frame.
	_ "image/gif"
	_ "image/jpeg"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

// MaxPixels bounds the decoded size of an image, protecting against
// "decompression bombs": small files that claim huge dimensions.
const MaxPixels = 50_000_000

// ErrNotImage is returned for data that is not a supported image.
var ErrNotImage = errors.New("not a supported image (PNG, JPEG, GIF or WebP)")

// LooksLikeImage reports whether a file name suggests an image. It is only
// a hint for the UI; the content is checked when the image is decoded.
func LooksLikeImage(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return true
	}
	return false
}

// Image is a decoded image.
type Image struct {
	img    image.Image
	Format string // png, jpeg, gif, webp
	Width  int
	Height int
}

// Decode decodes data after checking, from the header alone, that the
// image is of a supported format and not too large.
func Decode(data []byte) (*Image, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, ErrNotImage
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, ErrNotImage
	}
	if int64(cfg.Width)*int64(cfg.Height) > MaxPixels {
		return nil, fmt.Errorf("image is too large to display (%d×%d)", cfg.Width, cfg.Height)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decoding %s: %w", format, err)
	}
	b := img.Bounds()
	return &Image{img: img, Format: format, Width: b.Dx(), Height: b.Dy()}, nil
}

// Fit returns the largest cell rectangle within maxCols×maxRows that shows
// an imgW×imgH image with its aspect ratio, given the pixel size of a cell.
// Images are never scaled up beyond their natural size.
func Fit(imgW, imgH, maxCols, maxRows, cellW, cellH int) (cols, rows int) {
	if cellW <= 0 || cellH <= 0 {
		cellW, cellH = 8, 16
	}
	maxW, maxH := maxCols*cellW, maxRows*cellH
	scale := min(float64(maxW)/float64(imgW), float64(maxH)/float64(imgH), 1)
	w, h := float64(imgW)*scale, float64(imgH)*scale
	cols = max(1, min(maxCols, int(w/float64(cellW)+0.5)))
	rows = max(1, min(maxRows, int(h/float64(cellH)+0.5)))
	return cols, rows
}

// Scaled returns the image resized to fit within w×h pixels, keeping its
// aspect ratio (never enlarged).
func (im *Image) Scaled(w, h int) image.Image {
	scale := min(float64(w)/float64(im.Width), float64(h)/float64(im.Height), 1)
	if scale >= 1 {
		return im.img
	}
	dw := max(1, int(float64(im.Width)*scale))
	dh := max(1, int(float64(im.Height)*scale))
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	draw.CatmullRom.Scale(dst, dst.Bounds(), im.img, im.img.Bounds(), draw.Over, nil)
	return dst
}

// --- kitty graphics protocol ---

// KittyID is the image ID tschat uses; transmitting it again replaces the
// previous image.
const KittyID = 7171

const chunk = 4096

// KittyPlace returns the escape sequence that transmits img and displays
// it at the current cursor position, scaled by the terminal into
// cols×rows cells. The image is re-encoded as PNG, so the received bytes
// never reach the terminal. Responses are suppressed (q=2) so the
// terminal writes nothing back to the program's input, and the cursor is
// left in place (C=1).
func KittyPlace(img image.Image, cols, rows int) (string, error) {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return "", err
	}
	data := base64.StdEncoding.EncodeToString(buf.Bytes())
	var b strings.Builder
	for i := 0; i < len(data); i += chunk {
		part := data[i:min(i+chunk, len(data))]
		more := "0"
		if i+chunk < len(data) {
			more = "1"
		}
		b.WriteString("\x1b_G")
		if i == 0 {
			b.WriteString("a=T,f=100,q=2,C=1,i=" + strconv.Itoa(KittyID) +
				",c=" + strconv.Itoa(cols) + ",r=" + strconv.Itoa(rows) + ",")
		} else {
			b.WriteString("q=2,")
		}
		b.WriteString("m=" + more + ";" + part + "\x1b\\")
	}
	return b.String(), nil
}

// KittyDelete returns the sequence that removes tschat's image and frees
// its data in the terminal.
func KittyDelete() string {
	return "\x1b_Ga=d,d=I,q=2,i=" + strconv.Itoa(KittyID) + "\x1b\\"
}

// At wraps seq so it is drawn with the cursor at the 1-based row and
// column, restoring the cursor afterwards.
func At(row, col int, seq string) string {
	return "\x1b7\x1b[" + strconv.Itoa(row) + ";" + strconv.Itoa(col) + "H" + seq + "\x1b8"
}
