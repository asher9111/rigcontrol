//go:build !windows

package desktop

import "context"

// Local is the in-process desktop; off Windows every Desktop method returns
// ErrUnsupported.
type Local struct{}

// NewLocal returns a Desktop whose methods all return ErrUnsupported.
func NewLocal() *Local { return &Local{} }

// Monitors implements Desktop.
func (*Local) Monitors(context.Context) ([]Monitor, error) { return nil, ErrUnsupported }

// Screenshot implements Desktop.
func (*Local) Screenshot(context.Context, int) ([]byte, Rect, error) {
	return nil, Rect{}, ErrUnsupported
}

// Thumbnail implements Desktop.
func (*Local) Thumbnail(context.Context, int, int) ([]byte, Rect, error) {
	return nil, Rect{}, ErrUnsupported
}

// Input implements Desktop.
func (*Local) Input(context.Context, InputEvent) error { return ErrUnsupported }
