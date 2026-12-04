package winsvc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

const testExe = `C:\Program Files\RigControl\rc.exe`

type spawnCall struct {
	exe     string
	args    []string
	pid     int
	session uint32
}

// fakeProcs stands in for the real processes: spawn, kill and exit-wait
// never touch the OS.
type fakeProcs struct {
	mu       sync.Mutex
	active   uint32
	attached bool
	nextPID  int
	spawnErr error
	gate     chan struct{} // when set, spawn waits for it to close
	killed   []int
	exits    map[int]chan struct{}
	spawned  chan spawnCall
}

func newFakeProcs(active uint32) *fakeProcs {
	return &fakeProcs{active: active, attached: true, nextPID: 100,
		exits: map[int]chan struct{}{}, spawned: make(chan spawnCall, 64)}
}

func (f *fakeProcs) spawn(exe string, args []string) (int, uint32, error) {
	f.mu.Lock()
	gate := f.gate
	f.mu.Unlock()
	if gate != nil {
		<-gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.spawnErr != nil {
		return 0, 0, f.spawnErr
	}
	if !f.attached {
		return 0, 0, errors.New("no session is attached to the console")
	}
	pid := f.nextPID
	f.nextPID++
	f.exits[pid] = make(chan struct{})
	c := spawnCall{exe: exe, args: append([]string(nil), args...), pid: pid, session: f.active}
	f.spawned <- c
	return pid, f.active, nil
}

func (f *fakeProcs) exitCh(pid int) chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.exits[pid]
}

// exit makes pid exit (crash or kill); it is safe to call twice.
func (f *fakeProcs) exit(pid int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	select {
	case <-f.exits[pid]:
	default:
		close(f.exits[pid])
	}
}

func (f *fakeProcs) kill(pid int) error {
	f.mu.Lock()
	f.killed = append(f.killed, pid)
	f.mu.Unlock()
	f.exit(pid)
	return nil
}

func (f *fakeProcs) killedPIDs() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int(nil), f.killed...)
}

func (f *fakeProcs) wait(ctx context.Context, pid int) error {
	select {
	case <-f.exitCh(pid):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *fakeProcs) activeSession() (uint32, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active, f.attached
}

func (f *fakeProcs) setActive(id uint32, attached bool) {
	f.mu.Lock()
	f.active, f.attached = id, attached
	f.mu.Unlock()
}

// fakeClock hands every backoff wait to the test, which fires it.
type fakeClock struct {
	mu    sync.Mutex
	t     time.Time
	waits chan timerReq
}

type timerReq struct {
	d  time.Duration
	ch chan time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC), waits: make(chan timerReq, 64)}
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func (c *fakeClock) after(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	c.waits <- timerReq{d, ch}
	return ch
}

type dialCall struct {
	pipe string
	pid  int
}

func newTestSupervisor(t *testing.T, f *fakeProcs, clk *fakeClock) (*Supervisor, chan dialCall) {
	t.Helper()
	dials := make(chan dialCall, 16)
	s := NewSupervisor(f.spawn, testExe)
	s.kill = f.kill
	s.wait = f.wait
	s.ActiveSession = f.activeSession
	s.now = clk.now
	s.after = clk.after
	s.selfPID = 4242
	s.logf = t.Logf
	s.dial = func(_ context.Context, pipe string, pid int) (net.Conn, error) {
		dials <- dialCall{pipe, pid}
		a, b := net.Pipe()
		b.Close()
		return a, nil
	}
	t.Cleanup(s.Stop)
	return s, dials
}

func recv[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

func noRecv[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case v := <-ch:
		t.Fatalf("unexpected %s: %+v", what, v)
	case <-time.After(150 * time.Millisecond):
	}
}

func agentArgs(session string) []string {
	return []string{"agent", "--pipe", `\\.\pipe\rigcontrol-agent-` + session, "--parent", "4242"}
}

func dialOnce(t *testing.T, s *Supervisor, dials chan dialCall) dialCall {
	t.Helper()
	c, err := s.Dial(context.Background())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	c.Close()
	return recv(t, dials, "dial")
}

func TestSupervisor_RespawnsOnSessionChange(t *testing.T) {
	f, clk := newFakeProcs(1), newFakeClock()
	s, dials := newTestSupervisor(t, f, clk)
	s.Start(context.Background())

	first := recv(t, f.spawned, "initial spawn")
	if first.exe != testExe || !reflect.DeepEqual(first.args, agentArgs("1")) {
		t.Fatalf("initial spawn %q %q", first.exe, first.args)
	}
	if d := dialOnce(t, s, dials); d != (dialCall{`\\.\pipe\rigcontrol-agent-1`, first.pid}) {
		t.Fatalf("Dial went to %+v", d)
	}

	// While the console already shows another session, Dial refuses: input
	// must not land on the previous session's agent.
	f.setActive(2, true)
	if _, err := s.Dial(context.Background()); err == nil {
		t.Fatal("Dial reached the previous session's agent")
	}

	// A user logs on in a new session: the old agent is killed by PID and a
	// new one starts for the new console session. OnSession never blocks.
	onSessionQuick(t, s, wtsSessionLogon, 2)
	second := recv(t, f.spawned, "spawn after logon")
	if !reflect.DeepEqual(second.args, agentArgs("2")) || second.session != 2 {
		t.Fatalf("spawn after logon %q (session %d)", second.args, second.session)
	}
	if k := f.killedPIDs(); !reflect.DeepEqual(k, []int{first.pid}) {
		t.Fatalf("killed %v, want [%d]", k, first.pid)
	}
	if d := dialOnce(t, s, dials); d != (dialCall{`\\.\pipe\rigcontrol-agent-2`, second.pid}) {
		t.Fatalf("Dial went to %+v", d)
	}

	// Events that do not move the console (lock, remote connect) are ignored.
	onSessionQuick(t, s, 0x7 /* WTS_SESSION_LOCK */, 2)
	onSessionQuick(t, s, 0x3 /* WTS_REMOTE_CONNECT */, 3)
	noRecv(t, f.spawned, "spawn after an unrelated event")

	// A burst of events while a restart is in progress never blocks the
	// SCM's request loop and coalesces into at most one more restart.
	f.setActive(3, true)
	gate := make(chan struct{})
	f.mu.Lock()
	f.gate = gate
	f.mu.Unlock()
	for i := 0; i < 20; i++ {
		onSessionQuick(t, s, wtsConsoleConnect, 3)
	}
	f.mu.Lock()
	f.gate = nil
	f.mu.Unlock()
	close(gate)
	third := recv(t, f.spawned, "spawn after console connect")
	if !reflect.DeepEqual(third.args, agentArgs("3")) {
		t.Fatalf("spawn after console connect %q", third.args)
	}

	if n := drain(f.spawned); n > 1 {
		t.Fatalf("20 events caused %d extra restarts, want them coalesced", n)
	}

	// Logon and logoff of a session that is not on the console (a remote
	// session) leave the agent alone.
	killedBefore := len(f.killedPIDs())
	onSessionQuick(t, s, wtsSessionLogon, 7)
	onSessionQuick(t, s, wtsSessionLogoff, 7)
	noRecv(t, f.spawned, "spawn after another session's logon/logoff")
	if k := f.killedPIDs(); len(k) != killedBefore {
		t.Fatalf("agent killed for another session's logon/logoff: %v", k)
	}

	// Logoff of the console session restarts the agent; Stop kills the
	// current one.
	onSessionQuick(t, s, wtsSessionLogoff, 3)
	if c := recv(t, f.spawned, "spawn after logoff"); !reflect.DeepEqual(c.args, agentArgs("3")) {
		t.Fatalf("spawn after logoff %q", c.args)
	}
	s.Stop()
	k := f.killedPIDs()
	f.mu.Lock()
	last := f.nextPID - 1
	f.mu.Unlock()
	if k[len(k)-1] != last {
		t.Fatalf("Stop killed %v, want the last agent %d", k, last)
	}
	if _, err := s.Dial(context.Background()); err == nil {
		t.Fatal("Dial succeeded after Stop")
	}
}

// drain discards values until ch stays quiet and returns how many it saw.
func drain[T any](ch <-chan T) int {
	n := 0
	for {
		select {
		case <-ch:
			n++
		case <-time.After(150 * time.Millisecond):
			return n
		}
	}
}

func onSessionQuick(t *testing.T, s *Supervisor, event, id uint32) {
	t.Helper()
	done := make(chan struct{})
	go func() { s.OnSession(event, id); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("OnSession blocked")
	}
}

// After a reboot nobody is logged in; the console session shows the logon
// screen and still gets an agent (it captures and drives the logon screen).
func TestSupervisor_NoUserSessionStillSpawnsAgent(t *testing.T) {
	f, clk := newFakeProcs(1), newFakeClock()
	s, dials := newTestSupervisor(t, f, clk)
	s.Start(context.Background())
	c := recv(t, f.spawned, "spawn at the logon screen")
	if !reflect.DeepEqual(c.args, agentArgs("1")) || c.session != 1 {
		t.Fatalf("spawn %q (session %d)", c.args, c.session)
	}
	if d := dialOnce(t, s, dials); d.pipe != `\\.\pipe\rigcontrol-agent-1` {
		t.Fatalf("Dial went to %+v", d)
	}
}

// While no session is attached to the console (a session switch in
// progress) the supervisor retries with backoff and spawns as soon as the
// console connects.
func TestSupervisor_WaitsForConsoleSession(t *testing.T) {
	f, clk := newFakeProcs(0), newFakeClock()
	f.setActive(0, false)
	s, _ := newTestSupervisor(t, f, clk)
	s.Start(context.Background())
	if w := recv(t, clk.waits, "retry wait"); w.d != time.Second {
		t.Fatalf("first retry after %s, want 1s", w.d)
	}
	if _, err := s.Dial(context.Background()); err == nil {
		t.Fatal("Dial succeeded with no agent")
	}
	f.setActive(4, true)
	onSessionQuick(t, s, wtsConsoleConnect, 4)
	c := recv(t, f.spawned, "spawn after console connect")
	if !reflect.DeepEqual(c.args, agentArgs("4")) {
		t.Fatalf("spawn %q", c.args)
	}
}

func TestSupervisor_BackoffOnCrash(t *testing.T) {
	f, clk := newFakeProcs(1), newFakeClock()
	s, _ := newTestSupervisor(t, f, clk)
	s.Start(context.Background())

	c := recv(t, f.spawned, "initial spawn")
	want := []time.Duration{1, 2, 4, 8, 16, 30, 30}
	for i, w := range want {
		f.exit(c.pid) // the agent crashes right away
		wait := recv(t, clk.waits, "backoff wait")
		if wait.d != w*time.Second {
			t.Fatalf("crash %d: respawn after %s, want %s", i+1, wait.d, w*time.Second)
		}
		noRecv(t, f.spawned, "spawn before the backoff elapsed")
		if _, err := s.Dial(context.Background()); err == nil {
			t.Fatal("Dial succeeded while the agent is down")
		}
		wait.ch <- clk.now()
		c = recv(t, f.spawned, "respawn")
		if !reflect.DeepEqual(c.args, agentArgs("1")) {
			t.Fatalf("respawn %q", c.args)
		}
	}

	// An agent that ran for a minute resets the backoff.
	clk.advance(61 * time.Second)
	f.exit(c.pid)
	wait := recv(t, clk.waits, "backoff wait after a long run")
	if wait.d != time.Second {
		t.Fatalf("respawn after %s, want 1s after a long run", wait.d)
	}
	wait.ch <- clk.now()
	c = recv(t, f.spawned, "respawn")

	// Spawn failures back off the same way.
	f.mu.Lock()
	f.spawnErr = errors.New("CreateProcessAsUser: access denied")
	f.mu.Unlock()
	f.exit(c.pid)
	if w := recv(t, clk.waits, "wait"); w.d != 2*time.Second {
		t.Fatalf("respawn after %s, want 2s", w.d)
	} else {
		w.ch <- clk.now()
	}
	if w := recv(t, clk.waits, "wait after a failed spawn"); w.d != 4*time.Second {
		t.Fatalf("retry after %s, want 4s", w.d)
	}

	// Crashed agents are never killed (their PID may already be reused).
	if k := f.killedPIDs(); len(k) != 0 {
		t.Fatalf("killed %v", k)
	}
}

// An agent the supervisor cannot watch is killed and restarted, and the
// reason is logged.
func TestSupervisor_LogsWatchError(t *testing.T) {
	f, clk := newFakeProcs(1), newFakeClock()
	s, _ := newTestSupervisor(t, f, clk)
	var mu sync.Mutex
	var logs []string
	s.logf = func(format string, args ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		mu.Unlock()
	}
	s.wait = func(ctx context.Context, pid int) error {
		if pid == 100 {
			return errors.New("OpenProcess: access denied")
		}
		return f.wait(ctx, pid)
	}
	s.Start(context.Background())
	recv(t, f.spawned, "initial spawn")
	if w := recv(t, clk.waits, "restart wait"); w.d != time.Second {
		t.Fatalf("restart after %s, want 1s", w.d)
	}
	if k := f.killedPIDs(); !reflect.DeepEqual(k, []int{100}) {
		t.Fatalf("killed %v, want the unwatched agent [100]", k)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(strings.Join(logs, "|"), "access denied") {
		t.Fatalf("watch error not logged: %q", logs)
	}
}
