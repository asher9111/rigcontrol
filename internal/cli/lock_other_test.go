//go:build !windows

package cli_test

import "testing"

func lockFile(t *testing.T, _ string) {
	t.Skip("exclusive file locks are a Windows behavior")
}
