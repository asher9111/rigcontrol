// Package clipboard reads and writes the text clipboard of the current
// window station (CF_UNICODETEXT on Windows).
package clipboard

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf16"
)

// MaxBytes is the largest clipboard text (UTF-8 bytes) Get returns and Set
// accepts.
const MaxBytes = 1 << 20

// MaxJSONBody bounds a JSON body carrying one clipboard text: MaxBytes of
// text, each byte JSON-escaped to at most 6 (a control character), plus the
// envelope.
const MaxJSONBody = 6*MaxBytes + 1024

// Text is a text clipboard: System in production, a fake in tests.
type Text interface {
	Get() (string, error)
	Set(text string) error
}

// System is this window station's clipboard (Get and Set) as a Text.
type System struct{}

func (System) Get() (string, error)  { return Get() }
func (System) Set(text string) error { return Set(text) }

var (
	// ErrTooLarge is returned for clipboard text over MaxBytes.
	ErrTooLarge = fmt.Errorf("clipboard: text is over the %d byte limit", MaxBytes)
	// ErrUnsupported is returned on platforms without a clipboard backend.
	ErrUnsupported = errors.New("clipboard: not supported on this platform")
)

// decodeText converts clipboard UTF-16 (up to the first NUL, or all of
// units) to UTF-8, failing with ErrTooLarge over MaxBytes. Every UTF-16 unit
// is at least one UTF-8 byte, so an oversized text is refused before it is
// converted.
func decodeText(units []uint16) (string, error) {
	n := len(units)
	for i, u := range units {
		if u == 0 {
			n = i
			break
		}
	}
	if n > MaxBytes {
		return "", ErrTooLarge
	}
	s := string(utf16.Decode(units[:n]))
	if len(s) > MaxBytes {
		return "", ErrTooLarge
	}
	return s, nil
}

// encodeText converts text to NUL-terminated UTF-16. The clipboard ends text
// at a NUL, so text after an embedded NUL is dropped.
func encodeText(text string) ([]uint16, error) {
	if len(text) > MaxBytes {
		return nil, ErrTooLarge
	}
	if i := strings.IndexByte(text, 0); i >= 0 {
		text = text[:i]
	}
	return append(utf16.Encode([]rune(text)), 0), nil
}
