// Package winsvc runs the node under the Windows service control manager.
package winsvc

import (
	"context"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

const (
	defaultStopTimeout = 20 * time.Second
	startFailedCode    = 1 // ServiceSpecificExitCode when start fails
)

// IsService reports whether the process was started by the SCM.
func IsService() bool {
	ok, err := svc.IsWindowsService()
	return err == nil && ok
}

// Run runs start under the SCM as service name until it is stopped. start
// brings the node up and returns the function that shuts it down. onSession,
// when non-nil, receives session change events (WTS_* event, session id).
func Run(name string, start func(ctx context.Context) (stop func() error, err error), onSession func(event uint32, sessionID uint32)) error {
	return svc.Run(name, &handler{start: start, onSession: onSession})
}

// handler is the svc.Handler; tests drive Execute with fake channels.
type handler struct {
	start       func(ctx context.Context) (func() error, error)
	onSession   func(event, sessionID uint32)
	stopTimeout time.Duration // 0 = 20 s
}

const accepted = svc.AcceptStop | svc.AcceptShutdown | svc.AcceptSessionChange

func (h *handler) Execute(_ []string, r <-chan svc.ChangeRequest, s chan<- svc.Status) (bool, uint32) {
	s <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop, err := h.start(ctx)
	if err != nil {
		s <- svc.Status{
			State:                   svc.Stopped,
			Win32ExitCode:           uint32(windows.ERROR_SERVICE_SPECIFIC_ERROR),
			ServiceSpecificExitCode: startFailedCode,
		}
		return true, startFailedCode
	}
	cur := svc.Status{State: svc.Running, Accepts: accepted}
	s <- cur
	for c := range r {
		switch c.Cmd {
		case svc.Interrogate:
			s <- cur
		case svc.SessionChange:
			if h.onSession != nil && c.EventData != 0 {
				// EventData points at a WTSSESSION_NOTIFICATION owned by the SCM
				// for the duration of this request.
				p := *(*unsafe.Pointer)(unsafe.Pointer(&c.EventData))
				h.onSession(c.EventType, (*windows.WTSSESSION_NOTIFICATION)(p).SessionID)
			}
		case svc.Stop, svc.Shutdown:
			cur = svc.Status{State: svc.StopPending, WaitHint: 25000}
			s <- cur
			cancel()
			h.runStop(stop)
			s <- svc.Status{State: svc.Stopped}
			return false, 0
		}
	}
	// The SCM closed the request channel without a stop.
	cancel()
	h.runStop(stop)
	return false, 0
}

// runStop calls stop, giving up after the stop timeout.
func (h *handler) runStop(stop func() error) {
	d := h.stopTimeout
	if d == 0 {
		d = defaultStopTimeout
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = stop() }()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	}
}
