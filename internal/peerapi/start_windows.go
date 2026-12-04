package peerapi

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// startDetached starts argv as the node's own account with no console and in
// its own process group, so it outlives the request and Ctrl+C aimed at the
// node. It does not wait for the program.
func startDetached(argv []string, cwd string) (int, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = cwd
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid
	cmd.Process.Release()
	return pid, nil
}
