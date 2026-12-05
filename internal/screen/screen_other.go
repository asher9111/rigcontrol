//go:build !windows

package screen

import (
	"errors"
	"image"
	"time"
)

var errUnsupported = errors.New("screen: capture is only supported on Windows")

// CaptureGDI is unsupported off Windows.
func CaptureGDI(image.Rectangle) (*image.RGBA, error) { return nil, errUnsupported }

type unsupportedCapturer struct{ rect image.Rectangle }

// NewDXGICapturer is unsupported off Windows.
func NewDXGICapturer(int, image.Rectangle) (Capturer, error) { return nil, errUnsupported }

// NewGDICapturer returns a Capturer whose Next always fails off Windows.
func NewGDICapturer(_ int, rect image.Rectangle) Capturer { return unsupportedCapturer{rect} }

func (c unsupportedCapturer) Rect() image.Rectangle { return c.rect }
func (unsupportedCapturer) Next(time.Duration) (*image.RGBA, []image.Rectangle, error) {
	return nil, nil, errUnsupported
}
func (unsupportedCapturer) Close() error { return nil }
