// Package screen implements the portable parts of the live screen stream:
// the application/x-rc-frames wire format, tile diffing and tile encoding.
package screen

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
)

// Tile formats.
const (
	FormatJPEG byte = 1
	FormatPNG  byte = 2
)

// Message types.
const (
	TypeHeader    byte = 'H'
	TypeFrame     byte = 'F'
	TypeKeepalive byte = 'K'
	TypeError     byte = 'E'
)

// MaxPayload is the largest accepted message payload.
const MaxPayload = 64 << 20

const maxSmallPayload = 64 << 10

// Tile is one encoded region, positioned relative to the monitor.
type Tile struct {
	X, Y, W, H int
	Format     byte
	Data       []byte
}

// Frame is a set of changed tiles.
type Frame struct {
	Seq   uint32
	Tiles []Tile
}

// Header is the first message of a stream.
type Header struct {
	Rect    image.Rectangle
	Monitor int
}

type jsonRect struct {
	X int `json:"x"`
	Y int `json:"y"`
	W int `json:"w"`
	H int `json:"h"`
}

type jsonHeader struct {
	Rect    jsonRect `json:"rect"`
	Monitor int      `json:"monitor"`
}

// MarshalJSON encodes the rectangle as {"x","y","w","h"}.
func (h Header) MarshalJSON() ([]byte, error) {
	return json.Marshal(jsonHeader{
		Rect:    jsonRect{h.Rect.Min.X, h.Rect.Min.Y, h.Rect.Dx(), h.Rect.Dy()},
		Monitor: h.Monitor,
	})
}

// UnmarshalJSON decodes the {"x","y","w","h"} form.
func (h *Header) UnmarshalJSON(b []byte) error {
	var j jsonHeader
	if err := json.Unmarshal(b, &j); err != nil {
		return err
	}
	if j.Rect.W <= 0 || j.Rect.H <= 0 {
		return errors.New("screen: header rect must have positive size")
	}
	h.Rect = image.Rect(j.Rect.X, j.Rect.Y, j.Rect.X+j.Rect.W, j.Rect.Y+j.Rect.H)
	h.Monitor = j.Monitor
	return nil
}

// ErrMsg is the payload of an 'E' message.
type ErrMsg struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Writer writes stream messages, flushing after each one when the
// underlying writer supports it. It is not safe for concurrent use: call it
// from a single goroutine.
type Writer struct {
	w io.Writer
}

// NewWriter wraps w.
func NewWriter(w io.Writer) *Writer { return &Writer{w: w} }

func (w *Writer) send(typ byte, payload []byte) error {
	if len(payload) > MaxPayload {
		return fmt.Errorf("screen: payload of %d bytes exceeds limit", len(payload))
	}
	buf := make([]byte, 5+len(payload))
	buf[0] = typ
	binary.BigEndian.PutUint32(buf[1:5], uint32(len(payload)))
	copy(buf[5:], payload)
	if _, err := w.w.Write(buf); err != nil {
		return err
	}
	if f, ok := w.w.(interface{ Flush() }); ok {
		f.Flush()
	}
	return nil
}

// Header sends the 'H' message.
func (w *Writer) Header(h Header) error {
	b, err := json.Marshal(h)
	if err != nil {
		return err
	}
	return w.send(TypeHeader, b)
}

// Frame sends an 'F' message.
func (w *Writer) Frame(f Frame) error {
	if len(f.Tiles) > 0xFFFF {
		return errors.New("screen: too many tiles in frame")
	}
	size := 6
	for _, t := range f.Tiles {
		size += 13 + len(t.Data)
	}
	p := make([]byte, 0, size)
	p = binary.BigEndian.AppendUint32(p, f.Seq)
	p = binary.BigEndian.AppendUint16(p, uint16(len(f.Tiles)))
	for _, t := range f.Tiles {
		for _, v := range [4]int{t.X, t.Y, t.W, t.H} {
			if v < 0 || v > 0xFFFF {
				return fmt.Errorf("screen: tile coordinate %d out of range", v)
			}
			p = binary.BigEndian.AppendUint16(p, uint16(v))
		}
		p = append(p, t.Format)
		p = binary.BigEndian.AppendUint32(p, uint32(len(t.Data)))
		p = append(p, t.Data...)
	}
	return w.send(TypeFrame, p)
}

// Keepalive sends an empty 'K' message.
func (w *Writer) Keepalive() error { return w.send(TypeKeepalive, nil) }

// Error sends the terminal 'E' message.
func (w *Writer) Error(code, msg string) error {
	b, err := json.Marshal(ErrMsg{Code: code, Message: msg})
	if err != nil {
		return err
	}
	return w.send(TypeError, b)
}

// Msg is one decoded stream message; exactly one payload field is set
// for H, F and E; K has none.
type Msg struct {
	Type   byte
	Header *Header
	Frame  *Frame
	Err    *ErrMsg
}

// Reader decodes stream messages.
type Reader struct {
	r io.Reader
}

// NewReader wraps r.
func NewReader(r io.Reader) *Reader { return &Reader{r: r} }

// Next reads the next message. It returns io.EOF at a clean end of stream.
func (r *Reader) Next() (Msg, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r.r, hdr[:]); err != nil {
		return Msg{}, err
	}
	n := binary.BigEndian.Uint32(hdr[1:5])
	limit := uint32(MaxPayload)
	switch hdr[0] {
	case TypeKeepalive:
		limit = 0
	case TypeHeader, TypeError:
		limit = maxSmallPayload
	}
	if n > limit {
		return Msg{}, fmt.Errorf("screen: payload of %d bytes exceeds limit for message %q", n, hdr[0])
	}
	p, err := readN(r.r, n)
	if err != nil {
		return Msg{}, err
	}
	m := Msg{Type: hdr[0]}
	switch m.Type {
	case TypeHeader:
		var h Header
		if err := json.Unmarshal(p, &h); err != nil {
			return Msg{}, fmt.Errorf("screen: bad header: %w", err)
		}
		m.Header = &h
	case TypeFrame:
		f, err := parseFrame(p)
		if err != nil {
			return Msg{}, err
		}
		m.Frame = f
	case TypeKeepalive:
	case TypeError:
		var e ErrMsg
		if err := json.Unmarshal(p, &e); err != nil {
			return Msg{}, fmt.Errorf("screen: bad error message: %w", err)
		}
		m.Err = &e
	default:
		return Msg{}, fmt.Errorf("screen: unknown message type %q", hdr[0])
	}
	return m, nil
}

// readN reads exactly n bytes, growing the buffer in bounded steps so a
// bogus declared length cannot force a huge allocation before data arrives.
func readN(r io.Reader, n uint32) ([]byte, error) {
	const step = 1 << 20
	p := make([]byte, 0, min(n, step))
	for uint32(len(p)) < n {
		chunk := min(n-uint32(len(p)), step)
		old := len(p)
		p = append(p, make([]byte, chunk)...)
		if _, err := io.ReadFull(r, p[old:]); err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
	}
	return p, nil
}

func parseFrame(p []byte) (*Frame, error) {
	if len(p) < 6 {
		return nil, errors.New("screen: short frame")
	}
	f := &Frame{Seq: binary.BigEndian.Uint32(p[0:4])}
	n := int(binary.BigEndian.Uint16(p[4:6]))
	p = p[6:]
	for i := 0; i < n; i++ {
		if len(p) < 13 {
			return nil, errors.New("screen: truncated tile header")
		}
		t := Tile{
			X:      int(binary.BigEndian.Uint16(p[0:2])),
			Y:      int(binary.BigEndian.Uint16(p[2:4])),
			W:      int(binary.BigEndian.Uint16(p[4:6])),
			H:      int(binary.BigEndian.Uint16(p[6:8])),
			Format: p[8],
		}
		l := binary.BigEndian.Uint32(p[9:13])
		p = p[13:]
		if t.W == 0 || t.H == 0 {
			return nil, errors.New("screen: empty tile")
		}
		if t.Format != FormatJPEG && t.Format != FormatPNG {
			return nil, fmt.Errorf("screen: unknown tile format %d", t.Format)
		}
		if uint64(l) > uint64(len(p)) {
			return nil, errors.New("screen: truncated tile data")
		}
		t.Data = p[:l:l]
		p = p[l:]
		f.Tiles = append(f.Tiles, t)
	}
	if len(p) != 0 {
		return nil, errors.New("screen: trailing bytes in frame")
	}
	return f, nil
}
