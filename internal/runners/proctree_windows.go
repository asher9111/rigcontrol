package runners

import (
	"os/exec"

	"golang.org/x/sys/windows"
)

// prepare is called before Start.
func prepare(cmd *exec.Cmd) {}

// tree owns a Windows Job Object holding the command and everything it
// spawns. It is terminated only explicitly (cancel/timeout); closing the
// handle leaves survivors running, so `cmd /c start app.exe` works.
type tree struct{ job windows.Handle }

// attach puts the started command into a new job object. A process spawned
// in the instants before the assignment escapes the job; that is accepted.
// On failure it returns nil and callers fall back to killing the process.
func attach(cmd *exec.Cmd) *tree {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		windows.CloseHandle(job)
		return nil
	}
	defer windows.CloseHandle(h)
	if err := windows.AssignProcessToJobObject(job, h); err != nil {
		windows.CloseHandle(job)
		return nil
	}
	return &tree{job: job}
}

// kill terminates the whole tree.
func (t *tree) kill() error { return windows.TerminateJobObject(t.job, 1) }

// release closes the job handle; surviving processes keep running.
func (t *tree) release() { windows.CloseHandle(t.job) }
