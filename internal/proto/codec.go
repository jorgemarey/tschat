package proto

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// ErrFrameTooLarge is returned by Decoder.Decode when a frame exceeds the
// decoder's size limit.
var ErrFrameTooLarge = errors.New("proto: frame too large")

// DefaultMaxFrame is the default maximum encoded frame size.
const DefaultMaxFrame = 1 << 20

// MaxFrameFor returns a frame size limit suitable for message bodies of up
// to maxBody bytes (allowing for JSON escaping and envelope fields).
func MaxFrameFor(maxBody int) int {
	return maxBody*6 + 4096
}

// Encoder writes frames as newline-delimited JSON. It is safe for
// concurrent use.
type Encoder struct {
	mu sync.Mutex
	w  io.Writer
}

// NewEncoder returns an Encoder writing to w.
func NewEncoder(w io.Writer) *Encoder { return &Encoder{w: w} }

// Encode writes f followed by a newline.
func (e *Encoder) Encode(f Frame) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	e.mu.Lock()
	defer e.mu.Unlock()
	_, err = e.w.Write(b)
	return err
}

// Decoder reads newline-delimited JSON frames with a size limit.
type Decoder struct {
	r   *bufio.Reader
	max int
}

// NewDecoder returns a Decoder reading from r, rejecting frames longer than
// max bytes (DefaultMaxFrame if max <= 0).
func NewDecoder(r io.Reader, max int) *Decoder {
	if max <= 0 {
		max = DefaultMaxFrame
	}
	return &Decoder{r: bufio.NewReaderSize(r, 4096), max: max}
}

// Reader returns the decoder's underlying buffered reader, for reading raw
// bytes that follow a frame (file transfers). Bytes already buffered after
// the last frame are not lost.
func (d *Decoder) Reader() io.Reader { return d.r }

// Decode reads the next frame. Blank lines are skipped.
func (d *Decoder) Decode() (Frame, error) {
	for {
		line, err := d.readLine()
		if err != nil {
			return Frame{}, err
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var f Frame
		if err := json.Unmarshal(line, &f); err != nil {
			return Frame{}, fmt.Errorf("proto: bad frame: %w", err)
		}
		if f.Type == "" {
			return Frame{}, errors.New("proto: frame without type")
		}
		return f, nil
	}
}

func (d *Decoder) readLine() ([]byte, error) {
	var buf []byte
	for {
		chunk, err := d.r.ReadSlice('\n')
		if len(buf)+len(chunk) > d.max {
			return nil, ErrFrameTooLarge
		}
		buf = append(buf, chunk...)
		switch {
		case err == nil:
			return buf, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && len(buf) > 0:
			return buf, nil
		default:
			return nil, err
		}
	}
}
