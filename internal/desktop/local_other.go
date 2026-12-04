//go:build !windows

package desktop

import "context"

type unsupported struct{}

// NewLocal returns a Desktop whose methods all return ErrUnsupported.
func NewLocal() Desktop { return unsupported{} }

func (unsupported) Monitors(context.Context) ([]Monitor, error) { return nil, ErrUnsupported }
func (unsupported) Screenshot(context.Context, int) ([]byte, Rect, error) {
	return nil, Rect{}, ErrUnsupported
}
func (unsupported) Input(context.Context, InputEvent) error { return ErrUnsupported }
