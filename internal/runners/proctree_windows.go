package runners

import (
	"os/exec"
	"unsafe"

	"golang.org/x/sys/windows"
)

// prepare is called before Start.
func prepare(cmd *exec.Cmd) {}

// tree owns a Windows Job Object holding the command and everything it
// spawns. Closing the handle also kills the tree (KILL_ON_JOB_CLOSE), so
// nothing outlives the node even if the runner is abandoned.
type tree struct{ job windows.Handle }

// attach puts the started command into a new job object. A process spawned
// in the instants before the assignment escapes the job; that is accepted.
// On failure it returns nil and callers fall back to killing the process.
func attach(cmd *exec.Cmd) *tree {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(job)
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

// release closes the job handle (killing any survivors).
func (t *tree) release() { windows.CloseHandle(t.job) }
