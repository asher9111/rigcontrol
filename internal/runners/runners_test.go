package runners_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"rigcontrol/internal/fsops"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/transfer"
	"runtime"
	"strings"
	"testing"
	"time"

	"rigcontrol/internal/jobs"
	"rigcontrol/internal/runners"
)

func newMgr(t *testing.T, rs map[string]jobs.Runner) *jobs.Manager {
	t.Helper()
	m, err := jobs.NewManager(t.TempDir(), "test", rs, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	return m
}

func echoExit3() []string {
	if runtime.GOOS == "windows" {
		return []string{"cmd", "/c", "echo hi & exit 3"}
	}
	return []string{"sh", "-c", "echo hi; exit 3"}
}

func sleeper() []string {
	if runtime.GOOS == "windows" {
		return []string{"ping", "-n", "30", "127.0.0.1"}
	}
	return []string{"sleep", "30"}
}

func stdout(t *testing.T, m *jobs.Manager, id string) string {
	t.Helper()
	rc, err := m.OpenOutput(id, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	var sb strings.Builder
	sc := bufio.NewScanner(rc)
	for sc.Scan() {
		var r struct {
			Stream string `json:"stream"`
			Data   string `json:"data"`
		}
		if json.Unmarshal(sc.Bytes(), &r) == nil && r.Stream == "stdout" {
			sb.WriteString(r.Data)
		}
	}
	return sb.String()
}

func TestExecRunner_ExitCodeAndOutput(t *testing.T) {
	m := newMgr(t, map[string]jobs.Runner{jobs.KindExec: runners.ExecRunner{}})
	j, err := m.Submit(jobs.Spec{Kind: jobs.KindExec, Exec: &jobs.ExecSpec{Argv: echoExit3()}}, "t")
	if err != nil {
		t.Fatal(err)
	}
	j, err = m.Wait(context.Background(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if j.State != jobs.StateDone || j.ExitCode == nil || *j.ExitCode != 3 {
		t.Fatalf("state=%s code=%v err=%q", j.State, j.ExitCode, j.Error)
	}
	if got := strings.TrimSpace(stdout(t, m, j.ID)); got != "hi" {
		t.Fatalf("stdout %q", got)
	}
}

func TestExecRunner_Timeout(t *testing.T) {
	m := newMgr(t, map[string]jobs.Runner{jobs.KindExec: runners.ExecRunner{}})
	start := time.Now()
	j, _ := m.Submit(jobs.Spec{Kind: jobs.KindExec, Exec: &jobs.ExecSpec{Argv: sleeper(), Timeout: "300ms"}}, "t")
	j, err := m.Wait(context.Background(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if j.State != jobs.StateFailed || !strings.Contains(j.Error, "timed out") {
		t.Fatalf("state=%s err=%q", j.State, j.Error)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
}

func TestExecRunner_CancelKillsProcess(t *testing.T) {
	m := newMgr(t, map[string]jobs.Runner{jobs.KindExec: runners.ExecRunner{}})
	j, _ := m.Submit(jobs.Spec{Kind: jobs.KindExec, Exec: &jobs.ExecSpec{Argv: sleeper()}}, "t")
	time.Sleep(300 * time.Millisecond)
	if err := m.Cancel(j.ID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	j, err := m.Wait(ctx, j.ID)
	if err != nil || j.State != jobs.StateCancelled {
		t.Fatalf("state=%s err=%v", j.State, err)
	}
}

func TestExecRunner_CwdAndErrors(t *testing.T) {
	m := newMgr(t, map[string]jobs.Runner{jobs.KindExec: runners.ExecRunner{}})
	dir := t.TempDir()
	argv := []string{"sh", "-c", "pwd"}
	if runtime.GOOS == "windows" {
		argv = []string{"cmd", "/c", "cd"}
	}
	j, _ := m.Submit(jobs.Spec{Kind: jobs.KindExec, Exec: &jobs.ExecSpec{Argv: argv, Cwd: dir}}, "t")
	j, _ = m.Wait(context.Background(), j.ID)
	got := strings.TrimSpace(stdout(t, m, j.ID))
	if j.State != jobs.StateDone || filepath.Base(filepath.FromSlash(got)) != filepath.Base(dir) {
		t.Fatalf("state=%s out=%q want dir %q", j.State, got, dir)
	}
	for name, es := range map[string]*jobs.ExecSpec{
		"empty argv":  {},
		"bad timeout": {Argv: echoExit3(), Timeout: "soon"},
		"no such exe": {Argv: []string{"definitely-not-a-program-xyz"}},
	} {
		j, _ := m.Submit(jobs.Spec{Kind: jobs.KindExec, Exec: es}, "t")
		j, _ = m.Wait(context.Background(), j.ID)
		if j.State != jobs.StateFailed || j.Error == "" {
			t.Errorf("%s: state=%s err=%q", name, j.State, j.Error)
		}
	}
}

// flakySource is a transfer.Source whose Stat is unreachable for the first
// failN calls (failN < 0: always), then reports an empty directory.
type flakySource struct {
	failN int
	calls int
}

func (f *flakySource) Stat(ctx context.Context, path string) (fsops.Entry, error) {
	f.calls++
	if f.failN < 0 || f.calls <= f.failN {
		return fsops.Entry{}, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	}
	return fsops.Entry{Path: path, IsDir: true}, nil
}
func (f *flakySource) List(context.Context, string, fsops.ListOptions) ([]fsops.Entry, error) {
	return nil, nil
}
func (f *flakySource) OpenFile(context.Context, string, int64, int64) (*peerapi.FileStream, error) {
	return nil, errors.New("not used")
}
func (f *flakySource) Hash(context.Context, string) (string, int64, time.Time, error) {
	return "", 0, time.Time{}, errors.New("not used")
}

func pullSpec(dst string) jobs.Spec {
	return jobs.Spec{Kind: jobs.KindPull, Pull: &jobs.PullSpec{SourceMachine: "x", SourcePath: "/src", DestPath: dst, Recursive: true}}
}

func TestPullRunner_WaitsForSourceToComeUp(t *testing.T) {
	src := &flakySource{failN: 3}
	pr := &runners.PullRunner{
		Dial:        func(string, string) (transfer.Source, func(), error) { return src, func() {}, nil },
		RetryWindow: 5 * time.Second,
		Backoff:     func(int) time.Duration { return time.Millisecond },
	}
	m := newMgr(t, map[string]jobs.Runner{jobs.KindPull: pr})
	j, _ := m.Submit(pullSpec(t.TempDir()), "t")
	j, err := m.Wait(context.Background(), j.ID)
	if err != nil || j.State != jobs.StateDone || src.calls != 4 {
		t.Fatalf("state=%s err=%v calls=%d jobErr=%q", j.State, err, src.calls, j.Error)
	}
}

func TestPullRunner_UnreachableAfterWindowIsExit3(t *testing.T) {
	src := &flakySource{failN: -1}
	pr := &runners.PullRunner{
		Dial:        func(string, string) (transfer.Source, func(), error) { return src, func() {}, nil },
		RetryWindow: 150 * time.Millisecond,
		Backoff:     func(int) time.Duration { return 10 * time.Millisecond },
	}
	m := newMgr(t, map[string]jobs.Runner{jobs.KindPull: pr})
	j, _ := m.Submit(pullSpec(t.TempDir()), "t")
	j, _ = m.Wait(context.Background(), j.ID)
	if j.State != jobs.StateFailed || j.ExitCode == nil || *j.ExitCode != 3 {
		t.Fatalf("state=%s code=%v err=%q", j.State, j.ExitCode, j.Error)
	}
}

// A grandchild must die with the job: it would write the marker file after
// the job was cancelled.
func TestExecRunner_CancelKillsGrandchildren(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker.txt")
	var argv []string
	if runtime.GOOS == "windows" {
		bat := filepath.Join(dir, "child.bat")
		body := "@echo off\r\nping -n 4 127.0.0.1 >nul\r\necho x>\"" + marker + "\"\r\n"
		os.WriteFile(bat, []byte(body), 0o644)
		argv = []string{"cmd", "/c", "cmd", "/c", bat}
	} else {
		argv = []string{"sh", "-c", "sh -c 'sleep 3; echo x > " + marker + "'; true"}
	}
	m := newMgr(t, map[string]jobs.Runner{jobs.KindExec: runners.ExecRunner{}})
	j, _ := m.Submit(jobs.Spec{Kind: jobs.KindExec, Exec: &jobs.ExecSpec{Argv: argv}}, "t")
	time.Sleep(700 * time.Millisecond)
	if err := m.Cancel(j.ID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if j, err := m.Wait(ctx, j.ID); err != nil || j.State != jobs.StateCancelled {
		t.Fatalf("state=%s err=%v", j.State, err)
	}
	time.Sleep(5 * time.Second)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("grandchild survived cancel and wrote its marker")
	}
}

// A process the command leaves running on purpose (cmd /c start app.exe) must
// outlive a normally finished job; only cancel/timeout kill the tree.
func TestExecRunner_DetachedSurvivorOutlivesJob(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "survivor.txt")
	var argv []string
	if runtime.GOOS == "windows" {
		bat := filepath.Join(dir, "child.bat")
		body := "@echo off\r\nping -n 10 127.0.0.1 >nul\r\necho x>\"" + marker + "\"\r\n"
		os.WriteFile(bat, []byte(body), 0o644)
		// /b: no new console window; the redirect keeps the survivor off
		// the job's output pipes. It exits on its own after the marker.
		argv = []string{"cmd", "/c", "start", "", "/b", "cmd", "/c", bat, ">nul", "2>&1"}
	} else {
		argv = []string{"sh", "-c", "(sleep 7; echo x > " + marker + ") >/dev/null 2>&1 &"}
	}
	m := newMgr(t, map[string]jobs.Runner{jobs.KindExec: runners.ExecRunner{}})
	j, _ := m.Submit(jobs.Spec{Kind: jobs.KindExec, Exec: &jobs.ExecSpec{Argv: argv}}, "t")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	j, err := m.Wait(ctx, j.ID)
	if err != nil || j.State != jobs.StateDone {
		t.Fatalf("state=%s err=%v %q", j.State, err, j.Error)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("survivor finished before the job did; test is not measuring anything")
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); err == nil {
			return // it ran to completion by itself, so it was not killed
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("detached process was killed when the job finished")
}
