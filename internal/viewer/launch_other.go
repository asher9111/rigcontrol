//go:build !windows

package viewer

import (
	"errors"
	"os"
	"os/exec"
)

type execLauncher struct{}

// NewLauncher starts this executable without waiting for it.
func NewLauncher() Launcher { return execLauncher{} }

func (execLauncher) Open(args ...string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, args...)
	if err := cmd.Start(); err != nil {
		return errors.New("launch: " + err.Error())
	}
	return cmd.Process.Release()
}
