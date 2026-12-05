package clipboard

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
)

// These tests cover the text conversion only; nothing here touches the real
// clipboard.

func TestEncodeDecode_RoundTrip(t *testing.T) {
	for _, s := range []string{"", "hello", "héllo wörld", "emoji 😀 pair", "line1\r\nline2"} {
		u, err := encodeText(s)
		if err != nil {
			t.Fatal(err)
		}
		if u[len(u)-1] != 0 {
			t.Fatalf("encodeText(%q) is not NUL-terminated", s)
		}
		got, err := decodeText(u)
		if err != nil || got != s {
			t.Fatalf("round trip %q = %q, %v", s, got, err)
		}
	}
}

func TestEncodeText_CutsAtNUL(t *testing.T) {
	u, err := encodeText("ab\x00cd")
	if err != nil {
		t.Fatal(err)
	}
	if want := []uint16{'a', 'b', 0}; !slices.Equal(u, want) {
		t.Fatalf("encodeText = %v, want %v", u, want)
	}
}

func TestDecodeText_StopsAtNULOrEnd(t *testing.T) {
	if got, _ := decodeText([]uint16{'h', 'i', 0, 'x', 'y'}); got != "hi" {
		t.Fatalf("got %q, want %q", got, "hi")
	}
	if got, _ := decodeText([]uint16{'h', 'i'}); got != "hi" {
		t.Fatalf("unterminated: got %q", got)
	}
}

func TestLimits(t *testing.T) {
	max := strings.Repeat("a", MaxBytes)
	if _, err := encodeText(max); err != nil {
		t.Fatalf("encodeText(MaxBytes) = %v", err)
	}
	if _, err := encodeText(max + "a"); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("encodeText(MaxBytes+1) = %v, want ErrTooLarge", err)
	}
	if _, err := decodeText(utf16.Encode([]rune(max + "a"))); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("decodeText(MaxBytes+1 units) = %v, want ErrTooLarge", err)
	}
	// Fewer units than MaxBytes but more UTF-8 bytes: 'é' is 1 unit, 2 bytes.
	wide := strings.Repeat("é", MaxBytes/2+1)
	if _, err := decodeText(utf16.Encode([]rune(wide))); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("decodeText(wide) = %v, want ErrTooLarge", err)
	}
}
