package peerapi_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"rigcontrol/internal/jobs"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/peerapi/peertest"
	"rigcontrol/internal/runners"
	"rigcontrol/internal/transfer"
)

// jobNode starts a job manager on node n whose pull runner dials machines via
// the given peers.
func jobNode(t *testing.T, n *peertest.Node, peers ...*peertest.Node) {
	t.Helper()
	pull := &runners.PullRunner{Dial: func(machine, _ string) (transfer.Source, func(), error) {
		for _, p := range peers {
			if p.Name == machine {
				c := peerapi.NewClient(n.Trust, p.Addr)
				return c, c.Close, nil
			}
		}
		return nil, nil, errors.New("unknown machine " + machine)
	}, RetryWindow: 400 * time.Millisecond, Backoff: func(int) time.Duration { return 20 * time.Millisecond }}
	m, err := jobs.NewManager(t.TempDir(), n.Name, map[string]jobs.Runner{
		jobs.KindPull: pull, jobs.KindExec: runners.ExecRunner{},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	n.Server.Jobs = m
}

func sleepArgv() []string {
	if runtime.GOOS == "windows" {
		return []string{"ping", "-n", "30", "127.0.0.1"}
	}
	return []string{"sleep", "30"}
}

func printArgv() []string {
	if runtime.GOOS == "windows" {
		return []string{"cmd", "/c", "echo one & ping -n 3 127.0.0.1 >nul & echo two"}
	}
	return []string{"sh", "-c", "echo one; sleep 2; echo two"}
}

func TestPullJob_OverPeerAPI(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	a, b := g[0], g[1]
	jobNode(t, b, a)
	src, dst := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(src, "sub"), 0o755)
	os.WriteFile(filepath.Join(src, "one.fits"), []byte("11111"), 0o644)
	os.WriteFile(filepath.Join(src, "sub", "two.fits"), []byte("2222"), 0o644)

	c := a.Client(b)
	ctx := context.Background()
	j, err := c.SubmitJob(ctx, jobs.Spec{Kind: jobs.KindPull, Pull: &jobs.PullSpec{
		SourceMachine: "a", SourcePath: src, DestPath: dst, Recursive: true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if j.RequestedBy != "a" {
		t.Errorf("RequestedBy %q", j.RequestedBy)
	}
	j, err = c.WaitJob(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if j.State != jobs.StateDone || j.ExitCode == nil || *j.ExitCode != 0 {
		t.Fatalf("state=%s code=%v err=%q", j.State, j.ExitCode, j.Error)
	}
	for rel, want := range map[string]string{"one.fits": "11111", filepath.Join("sub", "two.fits"): "2222"} {
		got, err := os.ReadFile(filepath.Join(dst, rel))
		if err != nil || string(got) != want {
			t.Errorf("%s: %q %v", rel, got, err)
		}
	}
	all, err := c.Jobs(ctx)
	if err != nil || len(all) != 1 || all[0].ID != j.ID {
		t.Fatalf("Jobs: %v %v", all, err)
	}
	g1, err := c.Job(ctx, j.ID)
	if err != nil || g1.ID != j.ID {
		t.Fatalf("Job: %v %v", g1, err)
	}
}

func TestPullJob_SingleFileIntoExistingDir(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	jobNode(t, g[1], g[0])
	src, dst := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(src, "f.fits"), []byte("data"), 0o644)
	c := g[0].Client(g[1])
	j, _ := c.SubmitJob(context.Background(), jobs.Spec{Kind: jobs.KindPull, Pull: &jobs.PullSpec{
		SourceMachine: "a", SourcePath: filepath.Join(src, "f.fits"), DestPath: dst,
	}})
	j, err := c.WaitJob(context.Background(), j.ID)
	if err != nil || j.State != jobs.StateDone {
		t.Fatalf("%v %+v", err, j)
	}
	if got, _ := os.ReadFile(filepath.Join(dst, "f.fits")); string(got) != "data" {
		t.Fatalf("got %q", got)
	}
	var sum transfer.Summary
	if err := json.Unmarshal(j.Summary, &sum); err != nil || sum.Copied != 1 || sum.Bytes != 4 {
		t.Fatalf("summary %s: %+v %v", j.Summary, sum, err)
	}
	// Pulling it again skips: still a Summary.
	j, _ = c.SubmitJob(context.Background(), jobs.Spec{Kind: jobs.KindPull, Pull: &jobs.PullSpec{
		SourceMachine: "a", SourcePath: filepath.Join(src, "f.fits"), DestPath: dst,
	}})
	j, _ = c.WaitJob(context.Background(), j.ID)
	sum = transfer.Summary{}
	if err := json.Unmarshal(j.Summary, &sum); err != nil || sum.Skipped != 1 || sum.Copied != 0 {
		t.Fatalf("second summary %s: %+v %v", j.Summary, sum, err)
	}
}

func TestPullJob_ExitCodes(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	jobNode(t, g[1], g[0])
	c := g[0].Client(g[1])
	ctx := context.Background()
	run := func(p *jobs.PullSpec) *jobs.Job {
		j, err := c.SubmitJob(ctx, jobs.Spec{Kind: jobs.KindPull, Pull: p})
		if err != nil {
			t.Fatal(err)
		}
		j, err = c.WaitJob(ctx, j.ID)
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	// Source path does not exist: plain error.
	j := run(&jobs.PullSpec{SourceMachine: "a", SourcePath: filepath.Join(t.TempDir(), "nope"), DestPath: t.TempDir()})
	if j.State != jobs.StateFailed || j.ExitCode == nil || *j.ExitCode != 1 {
		t.Errorf("missing source: state=%s code=%v", j.State, j.ExitCode)
	}
	// Bad newer value.
	j = run(&jobs.PullSpec{SourceMachine: "a", SourcePath: t.TempDir(), DestPath: t.TempDir(), Newer: "x"})
	if j.State != jobs.StateFailed || !strings.Contains(j.Error, "newer") {
		t.Errorf("bad newer: %s %q", j.State, j.Error)
	}
	// Unknown machine from Dial.
	j = run(&jobs.PullSpec{SourceMachine: "zzz", SourcePath: t.TempDir(), DestPath: t.TempDir()})
	if j.State != jobs.StateFailed || *j.ExitCode != 1 {
		t.Errorf("unknown machine: %s %v", j.State, j.ExitCode)
	}
	// Peer down: exit 3.
	g[0].Close()
	j = run(&jobs.PullSpec{SourceMachine: "a", SourcePath: t.TempDir(), DestPath: t.TempDir()})
	if j.State != jobs.StateFailed || j.ExitCode == nil || *j.ExitCode != 3 {
		t.Errorf("unreachable: state=%s code=%v err=%q", j.State, j.ExitCode, j.Error)
	}
}

func TestJobOutput_FollowOverHTTP2(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	jobNode(t, g[1])
	c := g[0].Client(g[1])
	ctx := context.Background()
	j, err := c.SubmitJob(ctx, jobs.Spec{Kind: jobs.KindExec, Exec: &jobs.ExecSpec{Argv: printArgv()}})
	if err != nil {
		t.Fatal(err)
	}
	rc, err := c.JobOutput(ctx, j.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	sc := bufio.NewScanner(rc)
	start := time.Now()
	var first time.Duration
	var lines []string
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if len(lines) == 1 {
			first = time.Since(start)
		}
	}
	if sc.Err() != nil {
		t.Fatal(sc.Err())
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "one") || !strings.Contains(joined, "two") {
		t.Fatalf("output: %s", joined)
	}
	// The first line arrives while the command is still sleeping, so the
	// stream is flushed per write, not buffered until the end.
	if total := time.Since(start); first > total-time.Second {
		t.Errorf("first line after %v of %v: not streamed", first, total)
	}
	// Non-follow read of the finished job returns the same records and ends.
	rc2, err := c.JobOutput(ctx, j.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rc2.Close()
	all, _ := io.ReadAll(rc2)
	if !bytes.Contains(all, []byte("two")) {
		t.Errorf("non-follow output: %s", all)
	}
}

func TestDisconnectDoesNotCancel(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	jobNode(t, g[1])
	c := g[0].Client(g[1])
	j, err := c.SubmitJob(context.Background(), jobs.Spec{Kind: jobs.KindExec, Exec: &jobs.ExecSpec{Argv: printArgv()}})
	if err != nil {
		t.Fatal(err)
	}
	fctx, cancel := context.WithCancel(context.Background())
	rc, err := c.JobOutput(fctx, j.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	wctx, wcancel := context.WithCancel(context.Background())
	waitErr := make(chan error, 1)
	go func() { _, err := c.WaitJob(wctx, j.ID); waitErr <- err }()
	time.Sleep(200 * time.Millisecond)
	cancel()  // drop the follower
	wcancel() // and the waiter
	rc.Close()
	select {
	case err := <-waitErr:
		if err == nil {
			t.Error("wait should have been interrupted")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WaitJob did not return after its context was cancelled")
	}
	fin, err := c.WaitJob(context.Background(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fin.State != jobs.StateDone {
		t.Fatalf("job ended %s (%q), want done", fin.State, fin.Error)
	}
}

func TestJobs_ServerSideWaitReturnsOnDisconnect(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	jobNode(t, g[1])
	c := g[0].Client(g[1])
	j, _ := c.SubmitJob(context.Background(), jobs.Spec{Kind: jobs.KindExec, Exec: &jobs.ExecSpec{Argv: sleepArgv()}})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := c.WaitJob(ctx, j.ID); err == nil {
		t.Fatal("expected wait to end with the client context")
	}
	cur, err := c.Job(context.Background(), j.ID)
	if err != nil || cur.State != jobs.StateRunning {
		t.Fatalf("job should keep running: %v %+v", err, cur)
	}
	if _, err := c.CancelJob(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel2()
	fin, err := c.WaitJob(ctx2, j.ID)
	if err != nil || fin.State != jobs.StateCancelled {
		t.Fatalf("after cancel: %v %+v", err, fin)
	}
	// Cancelling a finished job is a conflict, not a crash.
	var pe *peerapi.Error
	if _, err := c.CancelJob(context.Background(), j.ID); !errors.As(err, &pe) || pe.Status != 409 {
		t.Errorf("second cancel: %v", err)
	}
}

func TestJobs_ErrorsAndAccess(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	c := g[0].Client(g[1])
	ctx := context.Background()
	var pe *peerapi.Error

	// No manager: 503 unavailable.
	_, err := c.Jobs(ctx)
	if !errors.As(err, &pe) || pe.Status != 503 || pe.Code != peerapi.CodeUnavailable {
		t.Fatalf("no manager: %v", err)
	}

	jobNode(t, g[1])
	if _, err := c.Job(ctx, "deadbeef"); !errors.As(err, &pe) || pe.Status != 404 || pe.Code != peerapi.CodeNotFound {
		t.Errorf("unknown id: %v", err)
	}
	if _, err := c.JobOutput(ctx, "deadbeef", false); !errors.As(err, &pe) || pe.Status != 404 {
		t.Errorf("unknown output: %v", err)
	}
	if _, err := c.CancelJob(ctx, "deadbeef"); !errors.As(err, &pe) || pe.Status != 404 {
		t.Errorf("unknown cancel: %v", err)
	}
	if _, err := c.WaitJob(ctx, "deadbeef"); !errors.As(err, &pe) || pe.Status != 404 {
		t.Errorf("unknown wait: %v", err)
	}
	if _, err := c.SubmitJob(ctx, jobs.Spec{Kind: "bogus"}); !errors.As(err, &pe) || pe.Status != 400 {
		t.Errorf("bad spec: %v", err)
	}

	// Non-members are refused.
	o := peertest.Outsider(t, "evil")
	if _, err := o.RawClient(g[1]).SubmitJob(ctx, jobs.Spec{Kind: jobs.KindExec, Exec: &jobs.ExecSpec{Argv: []string{"x"}}}); !errors.As(err, &pe) || pe.Status != 403 {
		t.Errorf("outsider submit: %v", err)
	}
}
