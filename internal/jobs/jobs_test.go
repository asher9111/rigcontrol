package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRunner runs fn; started is signalled when Run begins.
type fakeRunner struct {
	fn      func(ctx context.Context, j *Job, out *Output) (int, any, error)
	started chan struct{}
	mu      sync.Mutex
	runs    int
}

func newFake(fn func(ctx context.Context, j *Job, out *Output) (int, any, error)) *fakeRunner {
	return &fakeRunner{fn: fn, started: make(chan struct{}, 64)}
}

func (f *fakeRunner) Run(ctx context.Context, j *Job, out *Output) (int, any, error) {
	f.mu.Lock()
	f.runs++
	f.mu.Unlock()
	f.started <- struct{}{}
	return f.fn(ctx, j, out)
}

func (f *fakeRunner) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs
}

func pullSpec() Spec {
	return Spec{Kind: "pull", Pull: &PullSpec{SourceMachine: "rig", SourcePath: "/a", DestPath: "/b"}}
}
func execSpec() Spec { return Spec{Kind: "exec", Exec: &ExecSpec{Argv: []string{"echo", "hi"}}} }

func newMgr(t *testing.T, dir string, rs map[string]Runner) *Manager {
	t.Helper()
	m, err := NewManager(dir, "desk", rs, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	return m
}

func wait(t *testing.T, m *Manager, id string) *Job {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	j, err := m.Wait(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestSubmitRunsAndFinishes(t *testing.T) {
	dir := t.TempDir()
	r := newFake(func(ctx context.Context, j *Job, out *Output) (int, any, error) {
		out.Event(map[string]any{"step": 1})
		io.WriteString(out.Stdout(), "hello")
		io.WriteString(out.Stderr(), "warn")
		return 0, map[string]int{"files": 3}, nil
	})
	m := newMgr(t, dir, map[string]Runner{"pull": r})
	j, err := m.Submit(pullSpec(), "claude")
	if err != nil {
		t.Fatal(err)
	}
	if len(j.ID) != 8 || j.Machine != "desk" || j.RequestedBy != "claude" {
		t.Fatalf("bad job %+v", j)
	}
	got := wait(t, m, j.ID)
	if got.State != "done" || got.ExitCode == nil || *got.ExitCode != 0 || got.Finished.IsZero() || got.Started.IsZero() {
		t.Fatalf("bad final %+v", got)
	}
	if string(got.Summary) != `{"files":3}` {
		t.Fatalf("summary %s", got.Summary)
	}
	// persisted
	b, err := os.ReadFile(filepath.Join(dir, j.ID, "job.json"))
	if err != nil {
		t.Fatal(err)
	}
	var disk Job
	if err := json.Unmarshal(b, &disk); err != nil || disk.State != "done" {
		t.Fatalf("disk %v %+v", err, disk)
	}
	// output lines
	rc, err := m.OpenOutput(j.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(rc)
	rc.Close()
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 3 {
		t.Fatalf("lines: %q", data)
	}
	var rec struct {
		T      string          `json:"t"`
		Stream string          `json:"stream"`
		Data   string          `json:"data"`
		Event  json.RawMessage `json:"event"`
	}
	json.Unmarshal([]byte(lines[0]), &rec)
	if rec.Stream != "event" || string(rec.Event) != `{"step":1}` {
		t.Fatalf("line0 %s", lines[0])
	}
	if _, err := time.Parse(time.RFC3339Nano, rec.T); err != nil {
		t.Fatalf("t: %v", err)
	}
	rec.Data = ""
	json.Unmarshal([]byte(lines[1]), &rec)
	if rec.Stream != "stdout" || rec.Data != "hello" {
		t.Fatalf("line1 %s", lines[1])
	}
	json.Unmarshal([]byte(lines[2]), &rec)
	if rec.Stream != "stderr" || rec.Data != "warn" {
		t.Fatalf("line2 %s", lines[2])
	}
}

func TestSubmitRejectsUnknownKindOrRunner(t *testing.T) {
	dir := t.TempDir()
	m := newMgr(t, dir, map[string]Runner{"pull": newFake(nil)})
	if _, err := m.Submit(Spec{Kind: "bogus"}, "x"); err == nil {
		t.Fatal("unknown kind accepted")
	}
	if _, err := m.Submit(execSpec(), "x"); err == nil {
		t.Fatal("missing runner accepted")
	}
	if _, err := m.Submit(Spec{Kind: "pull"}, "x"); err == nil {
		t.Fatal("pull without PullSpec accepted")
	}
	if len(m.List()) != 0 {
		t.Fatal("job created")
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 0 {
		t.Fatalf("dirs left: %v", ents)
	}
}

func TestFailedJob(t *testing.T) {
	r := newFake(func(ctx context.Context, j *Job, out *Output) (int, any, error) {
		return 7, nil, errors.New("boom")
	})
	m := newMgr(t, t.TempDir(), map[string]Runner{"exec": r})
	j, _ := m.Submit(execSpec(), "x")
	got := wait(t, m, j.ID)
	if got.State != "failed" || got.Error != "boom" || got.ExitCode == nil || *got.ExitCode != 7 {
		t.Fatalf("%+v", got)
	}
}

func TestWait_ReturnsExitCode(t *testing.T) {
	r := newFake(func(ctx context.Context, j *Job, out *Output) (int, any, error) {
		return 3, nil, nil
	})
	m := newMgr(t, t.TempDir(), map[string]Runner{"exec": r})
	j, _ := m.Submit(execSpec(), "x")
	got := wait(t, m, j.ID)
	if got.ExitCode == nil || *got.ExitCode != 3 {
		t.Fatalf("%+v", got)
	}
}

func TestWait_ContextDone(t *testing.T) {
	r := newFake(func(ctx context.Context, j *Job, out *Output) (int, any, error) {
		<-ctx.Done()
		return 0, nil, ctx.Err()
	})
	m := newMgr(t, t.TempDir(), map[string]Runner{"pull": r})
	j, _ := m.Submit(pullSpec(), "x")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	got, err := m.Wait(ctx, j.ID)
	if err == nil || got == nil {
		t.Fatalf("want ctx error with job, got %v %v", got, err)
	}
	if _, err := m.Wait(context.Background(), "nope"); err == nil {
		t.Fatal("unknown id")
	}
}

func TestCancelStopsRunner(t *testing.T) {
	r := newFake(func(ctx context.Context, j *Job, out *Output) (int, any, error) {
		<-ctx.Done()
		return 0, nil, ctx.Err()
	})
	m := newMgr(t, t.TempDir(), map[string]Runner{"pull": r})
	j, _ := m.Submit(pullSpec(), "x")
	<-r.started
	if err := m.Cancel(j.ID); err != nil {
		t.Fatal(err)
	}
	got := wait(t, m, j.ID)
	if got.State != "cancelled" {
		t.Fatalf("%+v", got)
	}
	if err := m.Cancel(j.ID); err == nil {
		t.Fatal("cancel of finished job should error")
	}
	if err := m.Cancel("nope"); err == nil {
		t.Fatal("unknown id")
	}
}

func TestFollowOutputStreamsUntilDone(t *testing.T) {
	release := make(chan struct{})
	r := newFake(func(ctx context.Context, j *Job, out *Output) (int, any, error) {
		io.WriteString(out.Stdout(), "one")
		<-release
		io.WriteString(out.Stdout(), "two")
		return 0, nil, nil
	})
	m := newMgr(t, t.TempDir(), map[string]Runner{"pull": r})
	j, _ := m.Submit(pullSpec(), "x")
	<-r.started
	rc, err := m.OpenOutput(j.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()

	type res struct {
		s   string
		err error
	}
	ch := make(chan res, 1)
	go func() {
		b, err := io.ReadAll(rc)
		ch <- res{string(b), err}
	}()
	select {
	case <-ch:
		t.Fatal("follow returned before job finished")
	case <-time.After(150 * time.Millisecond):
	}
	close(release)
	select {
	case r := <-ch:
		if r.err != nil || !strings.Contains(r.s, `"one"`) || !strings.Contains(r.s, `"two"`) {
			t.Fatalf("%v %q", r.err, r.s)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("follow did not end")
	}
}

func TestFollowOutputCloseStopsFollowing(t *testing.T) {
	r := newFake(func(ctx context.Context, j *Job, out *Output) (int, any, error) {
		<-ctx.Done()
		return 0, nil, ctx.Err()
	})
	m := newMgr(t, t.TempDir(), map[string]Runner{"pull": r})
	j, _ := m.Submit(pullSpec(), "x")
	<-r.started
	rc, _ := m.OpenOutput(j.ID, true)
	done := make(chan struct{})
	go func() { io.ReadAll(rc); close(done) }()
	time.Sleep(50 * time.Millisecond)
	rc.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("reader not released by Close")
	}
	m.Cancel(j.ID)
}

func TestResume_PullRequeued_ExecInterrupted(t *testing.T) {
	dir := t.TempDir()
	write := func(id, kind, state string) {
		spec := pullSpec()
		if kind == "exec" {
			spec = execSpec()
		}
		j := Job{ID: id, Machine: "desk", Spec: spec, State: state, Created: time.Now().Add(-time.Hour)}
		os.MkdirAll(filepath.Join(dir, id), 0o755)
		b, _ := json.Marshal(j)
		os.WriteFile(filepath.Join(dir, id, "job.json"), b, 0o644)
	}
	write("aaaaaaaa", "pull", "running")
	write("bbbbbbbb", "pull", "queued")
	write("cccccccc", "exec", "running")
	write("dddddddd", "pull", "done")

	pull := newFake(func(ctx context.Context, j *Job, out *Output) (int, any, error) { return 0, nil, nil })
	exec := newFake(func(ctx context.Context, j *Job, out *Output) (int, any, error) { return 0, nil, nil })
	m := newMgr(t, dir, map[string]Runner{"pull": pull, "exec": exec})
	if err := m.Resume(); err != nil {
		t.Fatal(err)
	}
	if wait(t, m, "aaaaaaaa").State != "done" || wait(t, m, "bbbbbbbb").State != "done" {
		t.Fatal("pull jobs not re-run")
	}
	c := wait(t, m, "cccccccc")
	if c.State != "interrupted" || c.Finished.IsZero() {
		t.Fatalf("%+v", c)
	}
	if exec.count() != 0 || pull.count() != 2 {
		t.Fatalf("runs pull=%d exec=%d", pull.count(), exec.count())
	}
	if d, _ := m.Get("dddddddd"); d.State != "done" {
		t.Fatal("done job changed")
	}
	if len(m.List()) != 4 {
		t.Fatalf("list %d", len(m.List()))
	}
	// idempotent
	if err := m.Resume(); err != nil || pull.count() != 2 {
		t.Fatalf("second resume reran jobs: %v", err)
	}
	// interrupted persisted
	b, _ := os.ReadFile(filepath.Join(dir, "cccccccc", "job.json"))
	if !strings.Contains(string(b), `"interrupted"`) {
		t.Fatalf("not persisted: %s", b)
	}
}

func TestCloseKeepsRunningStateOnDisk(t *testing.T) {
	dir := t.TempDir()
	r := newFake(func(ctx context.Context, j *Job, out *Output) (int, any, error) {
		<-ctx.Done()
		return 0, nil, ctx.Err()
	})
	m, err := NewManager(dir, "desk", map[string]Runner{"pull": r}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	j, _ := m.Submit(pullSpec(), "x")
	<-r.started
	m.Close() // must wait for the runner and not mark cancelled
	b, _ := os.ReadFile(filepath.Join(dir, j.ID, "job.json"))
	var disk Job
	json.Unmarshal(b, &disk)
	if disk.State != "running" {
		t.Fatalf("state after Close = %q", disk.State)
	}
	if _, err := m.Submit(pullSpec(), "x"); err == nil {
		t.Fatal("submit after close")
	}
	// next start resumes it
	r2 := newFake(func(ctx context.Context, j *Job, out *Output) (int, any, error) { return 0, nil, nil })
	m2 := newMgr(t, dir, map[string]Runner{"pull": r2})
	if err := m2.Resume(); err != nil {
		t.Fatal(err)
	}
	if wait(t, m2, j.ID).State != "done" {
		t.Fatal("not resumed")
	}
}

func TestPrune_SevenDays(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	write := func(id, state string, fin time.Time) {
		j := Job{ID: id, Machine: "desk", Spec: pullSpec(), State: state, Finished: fin, Created: fin}
		os.MkdirAll(filepath.Join(dir, id), 0o755)
		b, _ := json.Marshal(j)
		os.WriteFile(filepath.Join(dir, id, "job.json"), b, 0o644)
	}
	write("old00000", "done", now.Add(-8*24*time.Hour))
	write("oldfail0", "failed", now.Add(-8*24*time.Hour))
	write("new00000", "done", now.Add(-6*24*time.Hour))
	write("run00000", "running", time.Time{})
	m, err := NewManager(dir, "desk", map[string]Runner{"pull": newFake(nil)}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if n := m.Prune(); n != 2 {
		t.Fatalf("pruned %d", n)
	}
	if _, err := m.Get("old00000"); err == nil {
		t.Fatal("old still in memory")
	}
	if _, err := os.Stat(filepath.Join(dir, "old00000")); !os.IsNotExist(err) {
		t.Fatal("old dir remains")
	}
	for _, id := range []string{"new00000", "run00000"} {
		if _, err := m.Get(id); err != nil {
			t.Fatalf("%s pruned", id)
		}
	}
}

func TestConcurrentSubmit(t *testing.T) {
	r := newFake(func(ctx context.Context, j *Job, out *Output) (int, any, error) {
		io.WriteString(out.Stdout(), "x")
		return 0, nil, nil
	})
	m := newMgr(t, t.TempDir(), map[string]Runner{"pull": r})
	var wg sync.WaitGroup
	ids := make(chan string, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			j, err := m.Submit(pullSpec(), "x")
			if err != nil {
				t.Error(err)
				return
			}
			ids <- j.ID
		}()
	}
	wg.Wait()
	close(ids)
	seen := map[string]bool{}
	for id := range ids {
		if seen[id] {
			t.Fatal("duplicate id")
		}
		seen[id] = true
		wait(t, m, id)
		m.List()
	}
}

func TestCancelAndCloseIgnoreRunnerResult(t *testing.T) {
	// Runner returns (1, nil, nil) once killed, as an exec runner might.
	mk := func() *fakeRunner {
		return newFake(func(ctx context.Context, j *Job, out *Output) (int, any, error) {
			<-ctx.Done()
			return 1, nil, nil
		})
	}
	r := mk()
	m := newMgr(t, t.TempDir(), map[string]Runner{"exec": r})
	j, _ := m.Submit(execSpec(), "x")
	<-r.started
	m.Cancel(j.ID)
	if got := wait(t, m, j.ID); got.State != "cancelled" {
		t.Fatalf("cancel => %q", got.State)
	}

	dir := t.TempDir()
	r2 := mk()
	m2, _ := NewManager(dir, "desk", map[string]Runner{"exec": r2}, time.Now)
	j2, _ := m2.Submit(execSpec(), "x")
	<-r2.started
	m2.Close()
	b, _ := os.ReadFile(filepath.Join(dir, j2.ID, "job.json"))
	if !strings.Contains(string(b), `"state": "running"`) {
		t.Fatalf("after Close: %s", b)
	}
}

func TestRunningWriteFailureDoesNotRunRunner(t *testing.T) {
	r := newFake(func(ctx context.Context, j *Job, out *Output) (int, any, error) { return 0, nil, nil })
	m := newMgr(t, t.TempDir(), map[string]Runner{"exec": r})
	m.persistHook = func(j *Job) error {
		if j.State == StateRunning {
			return errors.New("disk full")
		}
		return nil
	}
	j, _ := m.Submit(execSpec(), "x")
	got := wait(t, m, j.ID)
	if got.State != "failed" || !strings.Contains(got.Error, "disk full") {
		t.Fatalf("%+v", got)
	}
	if r.count() != 0 {
		t.Fatal("runner ran although running state was not recorded")
	}
}

func TestFinishWriteFailureReported(t *testing.T) {
	var logged []string
	old := logf
	logf = func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }
	defer func() { logf = old }()
	r := newFake(func(ctx context.Context, j *Job, out *Output) (int, any, error) { return 0, nil, nil })
	m := newMgr(t, t.TempDir(), map[string]Runner{"exec": r})
	calls := 0
	m.persistHook = func(j *Job) error {
		if j.State == StateDone {
			calls++
			return errors.New("io error")
		}
		return nil
	}
	j, _ := m.Submit(execSpec(), "x")
	got := wait(t, m, j.ID)
	if got.State != "done" || !strings.Contains(got.Error, "state not persisted") {
		t.Fatalf("%+v", got)
	}
	if calls != 2 {
		t.Fatalf("persist attempts = %d, want 2 (one retry)", calls)
	}
	if len(logged) == 0 {
		t.Fatal("nothing logged")
	}
}

func TestLoadRecovery(t *testing.T) {
	var logged []string
	old := logf
	logf = func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }
	defer func() { logf = old }()
	dir := t.TempDir()
	good := func(id string) []byte {
		b, _ := json.Marshal(Job{ID: id, Machine: "desk", Spec: pullSpec(), State: "done", Finished: time.Now()})
		return b
	}
	mk := func(id string, files map[string][]byte) {
		os.MkdirAll(filepath.Join(dir, id), 0o755)
		for n, b := range files {
			os.WriteFile(filepath.Join(dir, id, n), b, 0o644)
		}
	}
	mk("trunc000", map[string][]byte{"job.json": []byte(`{"id":"trunc`), "job.json.tmp": good("trunc000")})
	mk("corrupt0", map[string][]byte{"job.json": []byte(`{"id":`)})
	mk("empty000", nil)
	mk("stale000", map[string][]byte{"job.json": good("stale000"), "job.json.tmp": []byte("junk")})
	mk("oldbad00", map[string][]byte{"job.json": []byte(`x`)})
	old8 := time.Now().Add(-8 * 24 * time.Hour)
	os.Chtimes(filepath.Join(dir, "oldbad00"), old8, old8)

	m := newMgr(t, dir, map[string]Runner{"pull": newFake(nil)})
	if j, err := m.Get("trunc000"); err != nil || j.State != "done" {
		t.Fatalf("tmp fallback failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "trunc000", "job.json.tmp")); !os.IsNotExist(err) {
		t.Fatal("tmp not promoted")
	}
	if _, err := m.Get("stale000"); err != nil {
		t.Fatal("good job lost")
	}
	if _, err := os.Stat(filepath.Join(dir, "stale000", "job.json.tmp")); !os.IsNotExist(err) {
		t.Fatal("stale tmp not removed")
	}
	for _, id := range []string{"corrupt0", "empty000", "oldbad00"} {
		if _, err := m.Get(id); err == nil {
			t.Fatalf("%s loaded", id)
		}
	}
	// recent unusable folders are left (and logged); old ones removed.
	if _, err := os.Stat(filepath.Join(dir, "corrupt0")); err != nil {
		t.Fatal("recent corrupt folder removed")
	}
	if _, err := os.Stat(filepath.Join(dir, "oldbad00")); !os.IsNotExist(err) {
		t.Fatal("old corrupt folder kept")
	}
	if len(logged) < 3 {
		t.Fatalf("logged %v", logged)
	}
}

func TestJobJSONFieldNames(t *testing.T) {
	b, _ := json.Marshal(Job{ID: "a", Spec: pullSpec(), State: "queued", Created: time.Now()})
	s := string(b)
	for _, k := range []string{`"id"`, `"machine"`, `"requested_by"`, `"source_machine"`, `"dest_path"`, `"limit_bps"`, `"kind"`} {
		if !strings.Contains(s, k) {
			t.Fatalf("missing %s in %s", k, s)
		}
	}
	for _, k := range []string{`"started"`, `"finished"`, `"exit_code"`, `"error"`, `"summary"`} {
		if strings.Contains(s, k) {
			t.Fatalf("unset %s present in %s", k, s)
		}
	}
	e, _ := json.Marshal(ExecSpec{Argv: []string{"a"}})
	if !strings.Contains(string(e), `"argv"`) || !strings.Contains(string(e), `"cwd"`) {
		t.Fatal(string(e))
	}
}
