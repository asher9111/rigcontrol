package winsvc

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"strconv"
	"sync"
	"time"

	"rigcontrol/internal/session"
)

// Session change events (WTS_*) after which the console shows another
// session, or the same session with another desktop: the agent is restarted.
const (
	wtsConsoleConnect = 0x1
	wtsSessionLogon   = 0x5
	wtsSessionLogoff  = 0x6
)

const (
	minBackoff = time.Second
	maxBackoff = 30 * time.Second
	// An agent that ran this long counts as healthy: the backoff resets.
	healthyRun = time.Minute
	// How long a restart waits for a killed agent to exit (and free its pipe).
	killWait = 5 * time.Second
)

// errNoAgent is what Dial returns while no agent is running.
var errNoAgent = errors.New("the desktop helper is not running")

// AgentPipe is the pipe of the agent serving console session id.
func AgentPipe(id uint32) string {
	return `\\.\pipe\rigcontrol-agent-` + strconv.FormatUint(uint64(id), 10)
}

// Supervisor keeps one session agent (`rc agent`) running in the active
// console session: it starts it, restarts it with backoff when it exits and
// moves it when the console switches sessions.
type Supervisor struct {
	spawn func(exe string, args []string) (pid int, session uint32, err error)
	exe   string

	// Injectable for tests; nothing in tests touches real processes.
	kill          func(pid int) error
	wait          func(ctx context.Context, pid int) error // until pid exits
	dial          func(ctx context.Context, pipe string, pid int) (net.Conn, error)
	activeSession func() (uint32, bool)
	now           func() time.Time
	after         func(time.Duration) <-chan time.Time
	logf          func(format string, args ...any)
	selfPID       int

	kick chan struct{} // a session change is pending (capacity 1: coalesces)

	mu     sync.Mutex
	cur    *agentProc // nil while no agent runs
	cancel context.CancelFunc
	done   chan struct{}
}

type agentProc struct {
	pid     int
	session uint32
	pipe    string
	exited  chan struct{} // closed when the process has exited
	unwatch context.CancelFunc
}

// NewSupervisor returns a supervisor that starts exe as the agent with spawn
// (session.SpawnAgent in the service). Start runs it.
func NewSupervisor(spawn func(exe string, args []string) (pid int, session uint32, err error), exe string) *Supervisor {
	return &Supervisor{
		spawn:         spawn,
		exe:           exe,
		kill:          killPID,
		wait:          WaitProcess,
		dial:          dialAgent,
		activeSession: session.ActiveSession,
		now:           time.Now,
		after:         time.After,
		logf:          log.Printf,
		selfPID:       os.Getpid(),
		kick:          make(chan struct{}, 1),
	}
}

// Start spawns the agent for the active console session and keeps it running
// until ctx is done or Stop is called. It does not wait for the spawn.
func (s *Supervisor) Start(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done != nil {
		return
	}
	ctx, s.cancel = context.WithCancel(ctx)
	s.done = make(chan struct{})
	go s.run(ctx, s.done)
}

// Stop kills the agent and stops supervising. It is safe to call more than
// once, and before Start.
func (s *Supervisor) Stop() {
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.mu.Unlock()
	if done == nil {
		return
	}
	cancel()
	<-done
}

// OnSession receives the SCM's session change events. It never blocks: the
// SCM calls it from its request loop, and the restart happens on the
// supervisor's own goroutine.
func (s *Supervisor) OnSession(event, _ uint32) {
	switch event {
	case wtsConsoleConnect, wtsSessionLogon, wtsSessionLogoff:
		select {
		case s.kick <- struct{}{}:
		default: // a restart is already pending
		}
	}
}

// Dial connects to the running agent's pipe.
func (s *Supervisor) Dial(ctx context.Context) (net.Conn, error) {
	s.mu.Lock()
	a := s.cur
	s.mu.Unlock()
	if a == nil {
		return nil, errNoAgent
	}
	return s.dial(ctx, a.pipe, a.pid)
}

func (s *Supervisor) run(ctx context.Context, done chan struct{}) {
	defer close(done)
	backoff := minBackoff
	var delay time.Duration // before the next spawn
	lastErr := ""
	for {
		if delay > 0 {
			select {
			case <-ctx.Done():
				return
			case <-s.kick: // the console moved: try now
				backoff = minBackoff
			case <-s.after(delay):
			}
		}
		if ctx.Err() != nil {
			return
		}
		started := s.now()
		a, err := s.start()
		if err != nil {
			if msg := err.Error(); msg != lastErr {
				s.logf("rc: desktop helper: %v (retrying)", err)
				lastErr = msg
			}
			delay, backoff = backoff, nextBackoff(backoff)
			continue
		}
		lastErr = ""
		s.logf("rc: desktop helper started in session %d (pid %d)", a.session, a.pid)
		select {
		case <-ctx.Done():
			s.stopAgent(a)
			return
		case <-s.kick:
			s.logf("rc: console session changed; restarting the desktop helper")
			s.stopAgent(a)
			delay, backoff = 0, minBackoff
		case <-a.exited:
			s.forget(a)
			if s.now().Sub(started) >= healthyRun {
				backoff = minBackoff
			}
			s.logf("rc: desktop helper (pid %d) exited; restarting in %s", a.pid, backoff)
			delay, backoff = backoff, nextBackoff(backoff)
		}
	}
}

func nextBackoff(d time.Duration) time.Duration {
	return min(2*d, maxBackoff)
}

// start spawns the agent for the active console session and watches it.
func (s *Supervisor) start() (*agentProc, error) {
	id, ok := s.activeSession()
	if !ok {
		return nil, errors.New("no session is attached to the console")
	}
	pipe := AgentPipe(id)
	args := []string{"agent", "--pipe", pipe, "--parent", strconv.Itoa(s.selfPID)}
	pid, got, err := s.spawn(s.exe, args)
	if err != nil {
		return nil, err
	}
	if got != id { // the console switched between the two calls
		_ = s.kill(pid)
		return nil, fmt.Errorf("the console moved from session %d to %d while starting", id, got)
	}
	// The watcher's open process handle also keeps the PID from being reused
	// while the agent may still be killed by it.
	wctx, unwatch := context.WithCancel(context.Background())
	a := &agentProc{pid: pid, session: id, pipe: pipe, exited: make(chan struct{}), unwatch: unwatch}
	go func() {
		_ = s.wait(wctx, pid)
		close(a.exited)
	}()
	s.mu.Lock()
	s.cur = a
	s.mu.Unlock()
	return a, nil
}

// forget clears a as the current agent.
func (s *Supervisor) forget(a *agentProc) {
	s.mu.Lock()
	if s.cur == a {
		s.cur = nil
	}
	s.mu.Unlock()
	a.unwatch()
}

// stopAgent kills a unless it has already exited and waits (bounded) for it
// to go, so a successor can take over its pipe name.
func (s *Supervisor) stopAgent(a *agentProc) {
	s.mu.Lock()
	if s.cur == a {
		s.cur = nil
	}
	s.mu.Unlock()
	select {
	case <-a.exited:
	default:
		if err := s.kill(a.pid); err != nil {
			s.logf("rc: desktop helper (pid %d): kill: %v", a.pid, err)
		}
		t := time.NewTimer(killWait)
		select {
		case <-a.exited:
		case <-t.C:
		}
		t.Stop()
	}
	a.unwatch()
}
