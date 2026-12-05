//go:build windows

package viewer

import (
	"os"
	"os/exec"
	"syscall"
)

type execLauncher struct{}

// NewLauncher starts this executable detached, without a console.
func NewLauncher() Launcher { return execLauncher{} }

func (execLauncher) Open(args ...string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | 0x00000008} // DETACHED_PROCESS
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
