//go:build !windows

package fsops

const caseInsensitive = false

// LongPath is the identity on this platform.
func LongPath(p string) string { return p }
