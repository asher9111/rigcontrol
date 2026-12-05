//go:build !windows

package viewer

// flashTaskbar does nothing off Windows.
func flashTaskbar() error { return nil }
