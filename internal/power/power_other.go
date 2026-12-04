//go:build !windows

package power

import "time"

type unsupported struct{}

// New returns a Power whose methods all return ErrUnsupported.
func New() Power { return unsupported{} }

func (unsupported) Reboot(time.Duration, string) error   { return ErrUnsupported }
func (unsupported) Shutdown(time.Duration, string) error { return ErrUnsupported }
func (unsupported) Logoff() error                        { return ErrUnsupported }
