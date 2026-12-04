//go:build !windows

// Package lowio lowers the calling thread's I/O and CPU priority for bulk work.
package lowio

// Begin is a no-op on this platform.
func Begin() (end func()) { return func() {} }
