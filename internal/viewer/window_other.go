//go:build !windows

package viewer

import "errors"

// ErrNoRuntime is returned where no window can be shown.
var ErrNoRuntime = errors.New("rc-viewer runs on Windows only")

type noWindow struct{}

// NewWindow returns a window that cannot open.
func NewWindow() Window { return noWindow{} }

func (noWindow) Run(string, string, int, int) error { return ErrNoRuntime }

// ShowError prints nothing off Windows.
func ShowError(string, string) {}
