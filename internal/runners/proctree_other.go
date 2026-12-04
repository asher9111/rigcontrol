//go:build !windows

package runners

import (
	"os/exec"
	"syscall"
)

// prepare puts the command in its own process group so the whole group can be
// signalled.
func prepare(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

type tree struct{ pgid int }

func attach(cmd *exec.Cmd) *tree { return &tree{pgid: cmd.Process.Pid} }

// kill terminates the whole process group.
func (t *tree) kill() error { return syscall.Kill(-t.pgid, syscall.SIGKILL) }

func (t *tree) release() {}
