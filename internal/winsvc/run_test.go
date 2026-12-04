//go:build windows

package winsvc

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

// drive runs h.Execute on fake channels and collects the reported states.
type driver struct {
	req    chan svc.ChangeRequest
	status chan svc.Status
	done   chan struct{}
	exit   uint32
	seen   []svc.Status
}

func startHandler(h *handler) *driver {
	d := &driver{req: make(chan svc.ChangeRequest), status: make(chan svc.Status, 16), done: make(chan struct{})}
	go func() {
		_, d.exit = h.Execute(nil, d.req, d.status)
		close(d.done)
	}()
	return d
}

func (d *driver) next(t *testing.T) svc.Status {
	t.Helper()
	select {
	case s := <-d.status:
		d.seen = append(d.seen, s)
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for a status")
		return svc.Status{}
	}
}

func (d *driver) wait(t *testing.T) {
	t.Helper()
	select {
	case <-d.done:
	case <-time.After(5 * time.Second):
		t.Fatal("Execute did not return")
	}
}

func TestHandler_StopCancelsAndStops(t *testing.T) {
	var ctxDone, stopped atomic.Bool
	h := &handler{start: func(ctx context.Context) (func() error, error) {
		return func() error {
			select {
			case <-ctx.Done():
				ctxDone.Store(true)
			default:
			}
			stopped.Store(true)
			return nil
		}, nil
	}}
	d := startHandler(h)
	if s := d.next(t); s.State != svc.StartPending {
		t.Fatalf("first state %v", s.State)
	}
	run := d.next(t)
	if run.State != svc.Running || run.Accepts&svc.AcceptStop == 0 || run.Accepts&svc.AcceptShutdown == 0 || run.Accepts&svc.AcceptSessionChange == 0 {
		t.Fatalf("running status %+v", run)
	}
	d.req <- svc.ChangeRequest{Cmd: svc.Interrogate, CurrentStatus: run}
	if s := d.next(t); s.State != svc.Running {
		t.Fatalf("interrogate answered %v", s.State)
	}
	d.req <- svc.ChangeRequest{Cmd: svc.Stop}
	if s := d.next(t); s.State != svc.StopPending {
		t.Fatalf("after stop: %v", s.State)
	}
	if s := d.next(t); s.State != svc.Stopped {
		t.Fatalf("final: %v", s.State)
	}
	d.wait(t)
	if !ctxDone.Load() || !stopped.Load() || d.exit != 0 {
		t.Fatalf("ctxDone=%v stopped=%v exit=%d", ctxDone.Load(), stopped.Load(), d.exit)
	}
}

func TestHandler_StopTimeoutStillReportsStopped(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	h := &handler{stopTimeout: 50 * time.Millisecond, start: func(context.Context) (func() error, error) {
		return func() error { <-block; return nil }, nil
	}}
	d := startHandler(h)
	d.next(t)
	d.next(t)
	d.req <- svc.ChangeRequest{Cmd: svc.Shutdown}
	d.next(t)
	if s := d.next(t); s.State != svc.Stopped {
		t.Fatalf("final: %v", s.State)
	}
	d.wait(t)
}

func TestHandler_StartFailure(t *testing.T) {
	h := &handler{start: func(context.Context) (func() error, error) { return nil, errors.New("boom") }}
	d := startHandler(h)
	d.next(t) // StartPending
	if s := d.next(t); s.State != svc.Stopped || s.ServiceSpecificExitCode == 0 || s.Win32ExitCode != uint32(windows.ERROR_SERVICE_SPECIFIC_ERROR) {
		t.Fatalf("status %+v", s)
	}
	d.wait(t)
	if d.exit == 0 {
		t.Fatal("exit code 0 on start failure")
	}
}

func TestHandler_SessionChangeForwarded(t *testing.T) {
	type ev struct{ event, id uint32 }
	got := make(chan ev, 4)
	h := &handler{
		start:     func(context.Context) (func() error, error) { return func() error { return nil }, nil },
		onSession: func(e, id uint32) { got <- ev{e, id} },
	}
	d := startHandler(h)
	d.next(t)
	d.next(t)
	n := windows.WTSSESSION_NOTIFICATION{Size: uint32(unsafe.Sizeof(windows.WTSSESSION_NOTIFICATION{})), SessionID: 7}
	d.req <- svc.ChangeRequest{Cmd: svc.SessionChange, EventType: 5, EventData: uintptr(unsafe.Pointer(&n))}
	d.req <- svc.ChangeRequest{Cmd: svc.SessionChange, EventType: 6} // nil EventData is ignored
	select {
	case e := <-got:
		if e != (ev{5, 7}) {
			t.Fatalf("forwarded %+v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("event not forwarded")
	}
	select {
	case e := <-got:
		t.Fatalf("nil EventData forwarded: %+v", e)
	case <-time.After(100 * time.Millisecond):
	}
	d.req <- svc.ChangeRequest{Cmd: svc.Stop}
	d.next(t)
	d.next(t)
	d.wait(t)
}

func TestHandler_NilOnSession(t *testing.T) {
	h := &handler{start: func(context.Context) (func() error, error) { return func() error { return nil }, nil }}
	d := startHandler(h)
	d.next(t)
	d.next(t)
	n := windows.WTSSESSION_NOTIFICATION{SessionID: 1}
	d.req <- svc.ChangeRequest{Cmd: svc.SessionChange, EventType: 5, EventData: uintptr(unsafe.Pointer(&n))}
	d.req <- svc.ChangeRequest{Cmd: svc.Stop}
	d.next(t)
	d.next(t)
	d.wait(t)
}
