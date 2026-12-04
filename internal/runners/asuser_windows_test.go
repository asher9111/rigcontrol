//go:build windows

package runners_test

import (
	"os/exec"
	"syscall"
)

// noWindow keeps test children from opening a console window.
func noWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}
