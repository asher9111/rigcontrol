//go:build !windows

// Package winsvc runs the node under the Windows service control manager.
package winsvc

import (
	"context"
	"errors"
)

// ErrUnsupported is returned by Run off Windows.
var ErrUnsupported = errors.New("winsvc: Windows services are not supported on this platform")

// IsService is always false off Windows.
func IsService() bool { return false }

// Run is not supported off Windows.
func Run(string, func(context.Context) (func() error, error), func(uint32, uint32)) error {
	return ErrUnsupported
}
