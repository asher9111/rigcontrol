package update

import (
	"errors"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// detachedFlags start the helper with no console, in its own process group,
// so it outlives the service it stops.
const detachedFlags = windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW

// LaunchDetached starts exe with args as a detached process that is not in
// any job (when the caller is in one that allows it to break away), so
// stopping the service does not take it down.
func LaunchDetached(exe string, args []string) error {
	err := start(exe, args, detachedFlags|windows.CREATE_BREAKAWAY_FROM_JOB)
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		// In a job that forbids breaking away: the best we can do.
		err = start(exe, args, detachedFlags)
	}
	return err
}

func start(exe string, args []string, flags uint32) error {
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags, HideWindow: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
