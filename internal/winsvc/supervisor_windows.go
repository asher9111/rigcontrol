//go:build windows

package winsvc

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// agentPipeSDDL admits SYSTEM only: the service and its agent both run as
// SYSTEM, and nobody else may read the screen or send input.
const agentPipeSDDL = "D:P(A;;GA;;;SY)"

// ListenAgentPipe opens the agent's pipe name, accessible to SYSTEM only.
func ListenAgentPipe(name string) (net.Listener, error) {
	ln, err := winio.ListenPipe(name, &winio.PipeConfig{SecurityDescriptor: agentPipeSDDL})
	if err != nil {
		return nil, fmt.Errorf("agent pipe %s: %w", name, err)
	}
	return ln, nil
}

// dialAgent connects to pipe and checks that process pid serves it, so a
// pipe created first by someone else is never sent input.
func dialAgent(ctx context.Context, pipe string, pid int) (net.Conn, error) {
	c, err := winio.DialPipeContext(ctx, pipe)
	if err != nil {
		return nil, err
	}
	f, ok := c.(interface{ Fd() uintptr })
	if !ok {
		c.Close()
		return nil, errors.New("agent pipe: no handle")
	}
	var server uint32
	if err := windows.GetNamedPipeServerProcessId(windows.Handle(f.Fd()), &server); err != nil {
		c.Close()
		return nil, fmt.Errorf("agent pipe %s: server process: %w", pipe, err)
	}
	if int(server) != pid {
		c.Close()
		return nil, fmt.Errorf("agent pipe %s is served by process %d, not the desktop helper (%d)", pipe, server, pid)
	}
	return c, nil
}

// killPID terminates process pid; a process that is already gone is not an
// error.
func killPID(pid int) error {
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return nil
		}
		return err
	}
	defer windows.CloseHandle(h)
	return windows.TerminateProcess(h, 1)
}

// WaitProcess returns nil when process pid has exited (or does not exist),
// or ctx.Err() when ctx is done first.
func WaitProcess(ctx context.Context, pid int) error {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return nil // no such process
		}
		return fmt.Errorf("watch process %d: %w", pid, err)
	}
	defer windows.CloseHandle(h)
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return fmt.Errorf("watch process %d: %w", pid, err)
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		select {
		case <-ctx.Done():
			windows.SetEvent(ev)
		case <-stop:
		}
	}()
	defer func() {
		close(stop)
		<-stopped // no SetEvent on a closed (or reused) handle
		windows.CloseHandle(ev)
	}()
	r, err := windows.WaitForMultipleObjects([]windows.Handle{h, ev}, false, windows.INFINITE)
	if err != nil {
		return fmt.Errorf("watch process %d: %w", pid, err)
	}
	if r == windows.WAIT_OBJECT_0 {
		return nil
	}
	return ctx.Err()
}
