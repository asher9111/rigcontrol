//go:build !windows

package winsvc

import (
	"io"

	"rigcontrol/internal/config"
)

// System is not supported off Windows.
func System(config.Config, io.Writer, io.Writer) (Manager, Env, error) {
	return nil, nil, ErrUnsupported
}
