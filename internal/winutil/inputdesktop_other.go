//go:build !windows

package winutil

// OnInputDesktop just runs f: there is no desktop switching off Windows.
func OnInputDesktop(f func() error) error { return f() }

// EnsureDPIAware is a no-op off Windows.
func EnsureDPIAware() {}
