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

func rawMsg(typ byte, payload []byte) *bytes.Reader {
	b := append([]byte{typ}, binary.BigEndian.AppendUint32(nil, uint32(len(payload)))...)
	return bytes.NewReader(append(b, payload...))
}

func TestReader_RejectsMalformed(t *testing.T) {
	tile := func(w, h uint16, format byte, l uint32, data int) []byte {
		b := []byte{0, 0, 0, 0}
		b = binary.BigEndian.AppendUint16(b, w)
		b = binary.BigEndian.AppendUint16(b, h)
		b = append(b, format)
		b = binary.BigEndian.AppendUint32(b, l)
		return append(b, make([]byte, data)...)
	}
	fhdr := func(n uint16) []byte { return append([]byte{0, 0, 0, 1}, byte(n>>8), byte(n)) }
	cat := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	cases := map[string]*bytes.Reader{
		"count larger than data": rawMsg('F', cat(fhdr(2), tile(8, 8, 1, 1, 1))),
		"trailing bytes":         rawMsg('F', cat(fhdr(1), tile(8, 8, 1, 1, 1), []byte{0})),
		"overshooting length":    rawMsg('F', cat(fhdr(1), tile(8, 8, 1, 1<<31, 4))),
		"huge length 0xffffffff": rawMsg('F', cat(fhdr(1), tile(8, 8, 1, 0xFFFFFFFF, 4))),
		"zero width":             rawMsg('F', cat(fhdr(1), tile(0, 8, 1, 0, 0))),
		"zero height":            rawMsg('F', cat(fhdr(1), tile(8, 0, 1, 0, 0))),
		"bad format":             rawMsg('F', cat(fhdr(1), tile(8, 8, 3, 0, 0))),
		"unknown type":           rawMsg('Z', nil),
		"bad header json":        rawMsg('H', []byte("{nope")),
		"zero size header":       rawMsg('H', []byte(`{"rect":{"x":0,"y":0,"w":0,"h":5},"monitor":0}`)),
		"keepalive payload":      rawMsg('K', []byte{1}),
		"header over 64KiB":      rawMsg('H', make([]byte, 64<<10+1)),
		"error over 64KiB":       rawMsg('E', make([]byte, 64<<10+1)),
		"short frame":            rawMsg('F', []byte{1, 2}),
	}
	for name, r := range cases {
		if _, err := NewReader(r).Next(); err == nil || err == io.EOF {
			t.Errorf("%s: expected error, got %v", name, err)
		}
	}
}

func TestReader_LargeDeclaredLengthShortData(t *testing.T) {
	r := rawMsg('F', nil)
	b := []byte{'F', 0x03, 0xFF, 0xFF, 0xFF, 1, 2, 3}
	_ = r
	if _, err := NewReader(bytes.NewReader(b)).Next(); err != io.ErrUnexpectedEOF {
		t.Fatalf("got %v", err)
	}
}
