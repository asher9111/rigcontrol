package runners_test

import (
	"bufio"
	"context"
	"encoding/json"
	"path/filepath"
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
