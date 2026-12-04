//go:build windows

package session

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// killTree terminates the process behind h (PID pid) and its descendants.
// It is Kill's fallback when the process could not be put in a job (a job
// made in session 0 can't hold a process of the user's session). The
// snapshot is taken before anything is killed, so the tree is still intact.
// It returns the first error.
func killTree(h windows.Handle, pid int) error {
	created, err := creationTime(h)
	if err != nil {
		return err
	}
	procs, snapErr := snapshotProcesses()
	first := terminateIfRunning(h)
	if snapErr != nil {
		if first == nil {
			first = snapErr
		}
		return first
	}
	for _, d := range descendants(procs, uint32(pid), created) {
		if err := terminatePID(d); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// terminatePID terminates d unless it has exited or its PID now belongs to
// another process.
func terminatePID(d procEntry) error {
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, d.pid)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return nil // gone
	}
	if err != nil {
		return fmt.Errorf("session: open process %d: %w", d.pid, err)
	}
	defer windows.CloseHandle(h)
	// Fail closed: never kill a process we can't verify.
	if c, err := creationTime(h); err != nil || c != d.created {
		return nil // unverifiable, or PID reused since the snapshot
	}
	return terminateIfRunning(h)
}

// terminateIfRunning terminates the process unless it has already exited.
func terminateIfRunning(h windows.Handle) error {
	if ev, _ := windows.WaitForSingleObject(h, 0); ev == windows.WAIT_OBJECT_0 {
		return nil
	}
	if err := windows.TerminateProcess(h, 1); err != nil {
		return fmt.Errorf("session: terminate: %w", err)
	}
	return nil
}

// snapshotProcesses lists running processes with their creation times.
// Processes we can't query are left out (we couldn't verify them anyway).
// Creation times are read after the snapshot; a listed process may exit and
// its PID be reused in between, so anything created at or after the moment
// the snapshot was started is dropped (missing a kill is the safe side).
func snapshotProcesses() ([]procEntry, error) {
	// The coarse clock: at or behind both coarse and precise creation times
	// of anything started later, so ">= cutoff" catches every such process.
	var now windows.Filetime
	windows.GetSystemTimeAsFileTime(&now)
	cutoff := uint64(now.HighDateTime)<<32 | uint64(now.LowDateTime)
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("session: process snapshot: %w", err)
	}
	defer windows.CloseHandle(snap)
	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	var out []procEntry
	for err = windows.Process32First(snap, &pe); err == nil; err = windows.Process32Next(snap, &pe) {
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pe.ProcessID)
		if err != nil {
			continue
		}
		created, err := creationTime(h)
		windows.CloseHandle(h)
		if err != nil {
			continue
		}
		out = append(out, procEntry{pid: pe.ProcessID, ppid: pe.ParentProcessID, created: created})
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, fmt.Errorf("session: process snapshot: %w", err)
	}
	return createdBefore(out, cutoff), nil
}

// creationTime returns the process creation time as a FILETIME value.
func creationTime(h windows.Handle) (uint64, error) {
	var c, e, k, u windows.Filetime
	if err := windows.GetProcessTimes(h, &c, &e, &k, &u); err != nil {
		return 0, fmt.Errorf("session: process times: %w", err)
	}
	return uint64(c.HighDateTime)<<32 | uint64(c.LowDateTime), nil
}
