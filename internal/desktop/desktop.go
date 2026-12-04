// Package desktop defines the remote-desktop types shared by the peer API,
// CLI and the Windows implementation: monitors, screenshots and input.
//
// All coordinates are physical pixels of the virtual desktop (all monitors),
// which may have a negative origin when a monitor sits left of or above the
// primary one.
package desktop

import (
	"context"
	"errors"
)

// Rect is a rectangle in virtual-desktop pixels.
type Rect struct {
	X int `json:"x"`
	Y int `json:"y"`
	W int `json:"w"`
	H int `json:"h"`
}

// Monitor describes one display.
type Monitor struct {
	Index   int    `json:"index"`
	Rect    Rect   `json:"rect"`
	Primary bool   `json:"primary"`
	Name    string `json:"name"`
}

// InputEvent is one synthetic input action.
type InputEvent struct {
	Kind   string `json:"kind"` // move|click|scroll|type|key
	X      int    `json:"x"`
	Y      int    `json:"y"`
	Button string `json:"button,omitempty"` // left|right|middle
	Double bool   `json:"double,omitempty"`
	Delta  int    `json:"delta,omitempty"` // wheel notches, + = up
	Text   string `json:"text,omitempty"`
	Keys   string `json:"keys,omitempty"`
}

// Desktop is the interactive-desktop backend.
type Desktop interface {
	Monitors(ctx context.Context) ([]Monitor, error)
	// Screenshot returns a PNG and the rectangle it covers. monitor = -1 means
	// the whole virtual desktop.
	Screenshot(ctx context.Context, monitor int) ([]byte, Rect, error)
	Input(ctx context.Context, ev InputEvent) error
}

var (
	// ErrUnsupported is returned on platforms without a desktop backend.
	ErrUnsupported = errors.New("desktop: not supported on this platform")
	// ErrNoDesktop is returned when no interactive desktop is available.
	ErrNoDesktop = errors.New("desktop: no interactive desktop available")
)

type unavailable struct{}

// Unavailable returns a Desktop whose methods all return ErrNoDesktop. The
// Windows service uses it where the in-process desktop cannot work (session 0
// cannot see the user's screen) until a session agent backs the desktop.
func Unavailable() Desktop { return unavailable{} }

func (unavailable) Monitors(context.Context) ([]Monitor, error) { return nil, ErrNoDesktop }
func (unavailable) Screenshot(context.Context, int) ([]byte, Rect, error) {
	return nil, Rect{}, ErrNoDesktop
}
func (unavailable) Input(context.Context, InputEvent) error { return ErrNoDesktop }
