package jobs

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"testing"
	"unicode/utf8"
)

type outRec struct {
	Stream  string  `json:"stream"`
	Data    *string `json:"data"`
	DataB64 string  `json:"data_b64"`
}

// outputRecords runs one job whose runner calls write, and returns the
// stdout records and their bytes joined back together.
func outputRecords(t *testing.T, write func(w io.Writer)) ([]outRec, []byte) {
	t.Helper()
	r := newFake(func(ctx context.Context, j *Job, out *Output) (int, any, error) {
		write(out.Stdout())
		return 0, nil, nil
	})
	m := newMgr(t, t.TempDir(), map[string]Runner{"pull": r})
	j, err := m.Submit(pullSpec(), "t")
	if err != nil {
		t.Fatal(err)
	}
	wait(t, m, j.ID)
	rc, err := m.OpenOutput(j.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	var recs []outRec
	var all []byte
	sc := bufio.NewScanner(rc)
	for sc.Scan() {
		var rec outRec
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatalf("bad line %s: %v", sc.Bytes(), err)
		}
		if rec.Data != nil && rec.DataB64 != "" {
			t.Fatalf("record has both data and data_b64: %s", sc.Bytes())
		}
		recs = append(recs, rec)
		if rec.Data != nil {
			all = append(all, *rec.Data...)
		} else {
			b, err := base64.StdEncoding.DecodeString(rec.DataB64)
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, b...)
		}
	}
	return recs, all
}

// A UTF-8 rune split across two pipe reads is stored whole, as text.
func TestOutput_RuneSplitAcrossWrites(t *testing.T) {
	recs, all := outputRecords(t, func(w io.Writer) {
		w.Write([]byte("caf\xc3"))
		w.Write([]byte("\xa9 \xe2\x9c"))
		w.Write([]byte("\x93 ok"))
	})
	if string(all) != "café ✓ ok" {
		t.Fatalf("joined = %q", all)
	}
	for _, r := range recs {
		if r.Data == nil || !utf8.ValidString(*r.Data) {
			t.Fatalf("want valid text records, got %+v", recs)
		}
	}
}

// Output in an OEM code page (cmd on non-English Windows) is not UTF-8: it is
// stored as base64 and comes back byte for byte.
func TestOutput_NonUTF8StoredExactly(t *testing.T) {
	cp866 := []byte("\x8f\xe0\xa8\xa2\xa5\xe2\r\n") // "Привет" in CP866
	cp437 := []byte("caf\x82 \xe1\r\n")             // "café ß" in CP437
	recs, all := outputRecords(t, func(w io.Writer) {
		w.Write(cp866)
		w.Write(cp437[:4])
		w.Write(cp437[4:])
		w.Write([]byte("\xe2")) // a dangling lead byte at the end is flushed
	})
	want := append(append(append([]byte{}, cp866...), cp437...), 0xe2)
	if string(all) != string(want) {
		t.Fatalf("joined = %q, want %q", all, want)
	}
	b64 := false
	for _, r := range recs {
		if r.DataB64 != "" {
			b64 = true
		}
		if r.Data != nil && !utf8.ValidString(*r.Data) {
			t.Fatalf("invalid UTF-8 stored as text: %q", *r.Data)
		}
	}
	if !b64 {
		t.Fatal("no data_b64 record")
	}
}
