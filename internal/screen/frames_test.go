package screen

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"image"
	"io"
	"reflect"
	"testing"
)

type flushBuf struct {
	bytes.Buffer
	flushes int
}

func (f *flushBuf) Flush() { f.flushes++ }

func TestFrames_RoundTrip(t *testing.T) {
	var buf flushBuf
	w := NewWriter(&buf)
	hdr := Header{Rect: image.Rect(-1920, 0, 0, 1080), Monitor: 2}
	frame := Frame{Seq: 7, Tiles: []Tile{
		{X: 0, Y: 0, W: 64, H: 64, Format: FormatJPEG, Data: []byte{1, 2, 3}},
		{X: 64, Y: 0, W: 64, H: 32, Format: FormatPNG, Data: []byte{4}},
		{X: 128, Y: 64, W: 8, H: 8, Format: FormatJPEG, Data: []byte{5, 6}},
	}}
	if err := w.Header(hdr); err != nil {
		t.Fatal(err)
	}
	if err := w.Frame(frame); err != nil {
		t.Fatal(err)
	}
	if err := w.Keepalive(); err != nil {
		t.Fatal(err)
	}
	if err := w.Error("capture_failed", "boom"); err != nil {
		t.Fatal(err)
	}
	if buf.flushes != 4 {
		t.Fatalf("flushes = %d, want 4", buf.flushes)
	}

	r := NewReader(&buf)
	m, err := r.Next()
	if err != nil || m.Type != 'H' || !reflect.DeepEqual(*m.Header, hdr) {
		t.Fatalf("H: %+v %v", m, err)
	}
	m, err = r.Next()
	if err != nil || m.Type != 'F' || !reflect.DeepEqual(*m.Frame, frame) {
		t.Fatalf("F: %+v %v", m, err)
	}
	m, err = r.Next()
	if err != nil || m.Type != 'K' || m.Header != nil || m.Frame != nil || m.Err != nil {
		t.Fatalf("K: %+v %v", m, err)
	}
	m, err = r.Next()
	if err != nil || m.Type != 'E' || *m.Err != (ErrMsg{"capture_failed", "boom"}) {
		t.Fatalf("E: %+v %v", m, err)
	}
	if _, err = r.Next(); err != io.EOF {
		t.Fatalf("want EOF, got %v", err)
	}
}

func TestHeader_JSONShape(t *testing.T) {
	b, _ := json.Marshal(Header{Rect: image.Rect(10, 20, 110, 220), Monitor: 1})
	want := `{"rect":{"x":10,"y":20,"w":100,"h":200},"monitor":1}`
	if string(b) != want {
		t.Fatalf("got %s want %s", b, want)
	}
}

func TestFrames_WireLayout(t *testing.T) {
	var buf bytes.Buffer
	NewWriter(&buf).Frame(Frame{Seq: 1, Tiles: []Tile{{X: 2, Y: 3, W: 4, H: 5, Format: FormatPNG, Data: []byte{9}}}})
	want := []byte{'F', 0, 0, 0, 20, 0, 0, 0, 1, 0, 1, 0, 2, 0, 3, 0, 4, 0, 5, 2, 0, 0, 0, 1, 9}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("got %v want %v", buf.Bytes(), want)
	}
}

func TestFrames_RejectsOversize(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteByte('F')
	buf.Write(binary.BigEndian.AppendUint32(nil, 64<<20+1))
	if _, err := NewReader(&buf).Next(); err == nil {
		t.Fatal("expected error for oversize payload")
	}
}

func TestFrames_RejectsTruncated(t *testing.T) {
	var buf bytes.Buffer
	buf.Write([]byte{'F', 0, 0, 0, 10, 1, 2})
	if _, err := NewReader(&buf).Next(); err == nil || err == io.EOF {
		t.Fatalf("expected unexpected-EOF error, got %v", err)
	}
}
