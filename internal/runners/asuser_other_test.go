//go:build !windows

package runners_test

import "os/exec"

func noWindow(*exec.Cmd) {}
