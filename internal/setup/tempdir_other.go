//go:build !windows

package setup

import "os"

// mkdirTempAdminOnly is os.MkdirTemp (0700) off Windows.
func mkdirTempAdminOnly(pattern string) (string, error) { return os.MkdirTemp("", pattern) }
