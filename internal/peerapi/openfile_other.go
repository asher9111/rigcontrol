//go:build !windows

package peerapi

import (
	"os"

	"rigcontrol/internal/fsops"
)

// openShared opens path for reading.
func openShared(path string) (*os.File, error) { return os.Open(fsops.LongPath(path)) }

// isSharingViolation reports whether err means another process holds the file
// exclusively; it never happens on this platform.
func isSharingViolation(error) bool { return false }
