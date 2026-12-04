//go:build !windows

package peerapi

import "os/exec"

// startDetached starts argv as the node's own account and does not wait for
// it (it is reaped in the background).
func startDetached(argv []string, cwd string) (int, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = cwd
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	go cmd.Wait()
	return cmd.Process.Pid, nil
}
