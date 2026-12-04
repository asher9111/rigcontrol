package runners_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"rigcontrol/internal/jobs"
	"rigcontrol/internal/runners"
	"rigcontrol/internal/session"
)

// fakeLauncher runs the command itself with RC_TEST_AS_USER=1 added and
// records the order of the process lifecycle calls.
type fakeLauncher struct {
	mu       sync.Mutex
	events   []string
	startErr error
	waitErr  error         // Wait returns it after Kill
	gate     chan struct{} // StartUser blocks until closed
	spec     session.UserSpec
}

func (f *fakeLauncher) note(e string) {
	f.mu.Lock()
	f.events = append(f.events, e)
	f.mu.Unlock()
}

func (f *fakeLauncher) log() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.events...)
}

func (f *fakeLauncher) StartUser(spec session.UserSpec) (session.UserProcess, error) {
	f.note("start")
	if f.gate != nil {
		<-f.gate
	}
	f.mu.Lock()
	f.spec = spec
	f.mu.Unlock()
	if f.startErr != nil {
		return nil, f.startErr
	}
	cmd := exec.Command(spec.Argv[0], spec.Argv[1:]...)
	cmd.Dir = spec.Cwd
	cmd.Env = append(os.Environ(), "RC_TEST_AS_USER=1")
	cmd.Stdout, cmd.Stderr = spec.Stdout, spec.Stderr
	noWindow(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &fakeProc{f: f, cmd: cmd}, nil
}

func (f *fakeLauncher) StartAsUser([]string, string) (int, error) { return 0, errors.New("unused") }

type fakeProc struct {
	killed bool
	f      *fakeLauncher
	cmd    *exec.Cmd
}

func (p *fakeProc) Pid() int { return p.cmd.Process.Pid }
func (p *fakeProc) Wait() (int, error) {
	err := p.cmd.Wait()
	p.f.note("wait-returned")
	if p.killed && p.f.waitErr != nil {
		return -1, p.f.waitErr
	}
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		return -1, err
	}
	return p.cmd.ProcessState.ExitCode(), nil
}
func (p *fakeProc) Kill() error { p.killed = true; p.f.note("kill"); return p.cmd.Process.Kill() }
func (p *fakeProc) Close()      { p.f.note("close") }

func echoEnv() []string {
	if runtime.GOOS == "windows" {
		return []string{"cmd", "/c", "echo %RC_TEST_AS_USER%& exit 2"}
	}
	return []string{"sh", "-c", "echo $RC_TEST_AS_USER; exit 2"}
}

func runExec(t *testing.T, r runners.ExecRunner, es *jobs.ExecSpec) (*jobs.Manager, *jobs.Job) {
	t.Helper()
	m := newMgr(t, map[string]jobs.Runner{jobs.KindExec: r})
	j, err := m.Submit(jobs.Spec{Kind: jobs.KindExec, Exec: es}, "t")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	j, err = m.Wait(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	return m, j
}

func TestExecAsUser_UsesLauncher(t *testing.T) {
	fl := &fakeLauncher{}
	for _, as := range []string{"user", ""} {
		fl.events = nil
		m, j := runExec(t, runners.ExecRunner{Launcher: fl, Machine: "rig"}, &jobs.ExecSpec{Argv: echoEnv(), As: as})
		if j.State != jobs.StateDone || j.ExitCode == nil || *j.ExitCode != 2 {
			t.Fatalf("as=%q state=%s code=%v err=%q", as, j.State, j.ExitCode, j.Error)
		}
		if got := strings.TrimSpace(stdout(t, m, j.ID)); got != "1" {
			t.Errorf("as=%q stdout %q, want 1", as, got)
		}
		want := []string{"start", "wait-returned", "close"}
		if got := fl.log(); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("as=%q events %v, want %v", as, got, want)
		}
	}
}

func TestExecAsUser_CancelKillsThenWaitsThenCloses(t *testing.T) {
	fl := &fakeLauncher{}
	m := newMgr(t, map[string]jobs.Runner{jobs.KindExec: runners.ExecRunner{Launcher: fl}})
	j, _ := m.Submit(jobs.Spec{Kind: jobs.KindExec, Exec: &jobs.ExecSpec{Argv: sleeper(), As: "user"}}, "t")
	time.Sleep(500 * time.Millisecond)
	if err := m.Cancel(j.ID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	j, err := m.Wait(ctx, j.ID)
	if err != nil || j.State != jobs.StateCancelled {
		t.Fatalf("state=%s err=%v", j.State, err)
	}
	want := "start,kill,wait-returned,close"
	if got := strings.Join(fl.log(), ","); got != want {
		t.Errorf("events %s, want %s", got, want)
	}
}

func TestExecAsUser_Timeout(t *testing.T) {
	fl := &fakeLauncher{}
	_, j := runExec(t, runners.ExecRunner{Launcher: fl}, &jobs.ExecSpec{Argv: sleeper(), Timeout: "300ms"})
	if j.State != jobs.StateFailed || !strings.Contains(j.Error, "timed out after 300ms") {
		t.Fatalf("state=%s err=%q", j.State, j.Error)
	}
	if got := strings.Join(fl.log(), ","); got != "start,kill,wait-returned,close" {
		t.Errorf("events %s", got)
	}
}

func TestExecAsUser_NoSessionError(t *testing.T) {
	fl := &fakeLauncher{startErr: session.ErrNoUserSession}
	_, j := runExec(t, runners.ExecRunner{Launcher: fl, Machine: "rig"}, &jobs.ExecSpec{Argv: echoEnv(), As: "user"})
	want := "no_user_session: nobody is logged in on rig — use --as system"
	if j.State != jobs.StateFailed || j.Error != want {
		t.Fatalf("state=%s err=%q, want %q", j.State, j.Error, want)
	}
	if j.ExitCode != nil && *j.ExitCode != -1 {
		t.Errorf("exit code %d, want -1", *j.ExitCode)
	}
}

func TestExecAsSystem_IgnoresLauncher(t *testing.T) {
	fl := &fakeLauncher{}
	m, j := runExec(t, runners.ExecRunner{Launcher: fl}, &jobs.ExecSpec{Argv: echoExit3(), As: "system"})
	if j.State != jobs.StateDone || j.ExitCode == nil || *j.ExitCode != 3 {
		t.Fatalf("state=%s code=%v err=%q", j.State, j.ExitCode, j.Error)
	}
	if got := strings.TrimSpace(stdout(t, m, j.ID)); got != "hi" {
		t.Errorf("stdout %q", got)
	}
	if ev := fl.log(); len(ev) != 0 {
		t.Errorf("launcher used: %v", ev)
	}
}

func TestExecAs_InvalidValue(t *testing.T) {
	fl := &fakeLauncher{}
	for _, r := range []runners.ExecRunner{{Launcher: fl}, {}} {
		_, j := runExec(t, r, &jobs.ExecSpec{Argv: echoExit3(), As: "root"})
		if j.State != jobs.StateFailed || !strings.Contains(j.Error, `invalid as "root"`) {
			t.Errorf("state=%s err=%q", j.State, j.Error)
		}
	}
	if ev := fl.log(); len(ev) != 0 {
		t.Errorf("launcher used: %v", ev)
	}
}

func TestExecAsUser_WaitErrorAfterKillIsStillACancel(t *testing.T) {
	fl := &fakeLauncher{waitErr: errors.New("wait failed")}
	m := newMgr(t, map[string]jobs.Runner{jobs.KindExec: runners.ExecRunner{Launcher: fl}})
	j, _ := m.Submit(jobs.Spec{Kind: jobs.KindExec, Exec: &jobs.ExecSpec{Argv: sleeper()}}, "t")
	time.Sleep(500 * time.Millisecond)
	if err := m.Cancel(j.ID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	j, err := m.Wait(ctx, j.ID)
	if err != nil || j.State != jobs.StateCancelled {
		t.Fatalf("state=%s err=%v job error %q", j.State, err, j.Error)
	}
}

func TestExecAsUser_WaitErrorAfterKillOnTimeout(t *testing.T) {
	fl := &fakeLauncher{waitErr: errors.New("wait failed")}
	_, j := runExec(t, runners.ExecRunner{Launcher: fl}, &jobs.ExecSpec{Argv: sleeper(), Timeout: "300ms"})
	if j.State != jobs.StateFailed || j.Error != "timed out after 300ms" {
		t.Fatalf("state=%s err=%q", j.State, j.Error)
	}
}

func TestExecAsUser_CancelDuringStartKillsLateProcess(t *testing.T) {
	fl := &fakeLauncher{gate: make(chan struct{})}
	m := newMgr(t, map[string]jobs.Runner{jobs.KindExec: runners.ExecRunner{Launcher: fl}})
	j, _ := m.Submit(jobs.Spec{Kind: jobs.KindExec, Exec: &jobs.ExecSpec{Argv: sleeper()}}, "t")
	time.Sleep(500 * time.Millisecond) // StartUser is blocked
	if err := m.Cancel(j.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	close(fl.gate)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	j, err := m.Wait(ctx, j.ID)
	if err != nil || j.State != jobs.StateCancelled {
		t.Fatalf("state=%s err=%v", j.State, err)
	}
	if got := strings.Join(fl.log(), ","); got != "start,kill,wait-returned,close" {
		t.Errorf("events %s", got)
	}
}
