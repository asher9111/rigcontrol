//go:build !windows

package viewer

import (
	"errors"
	"fmt"
)

// ErrNoRuntime is returned where no window can be shown.
var ErrNoRuntime = fmt.Errorf("rc-viewer runs on Windows only: %w", errors.ErrUnsupported)

type noWindow struct{}

// NewWindow returns a window that cannot open.
func NewWindow() Window { return noWindow{} }

func (noWindow) Run(string, string, int, int) error { return ErrNoRuntime }

// ShowError prints nothing off Windows.
func ShowError(string, string) {}
