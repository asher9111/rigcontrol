package cli_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rigcontrol/internal/cli"
	"rigcontrol/internal/service"
	"rigcontrol/internal/testenv"
	"rigcontrol/internal/update"
)

// stageLog records the order in which machines were sent an update.
type stageLog struct {
	mu    sync.Mutex
	names []string
}

func (l *stageLog) add(n string) {
	l.mu.Lock()
	l.names = append(l.names, n)
	l.mu.Unlock()
}

func (l *stageLog) got() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.names)
}

// fakeUpdater plays a node's update: "ok" comes back running the pushed exe
// after two polls but reports updating (its health window) for two more,
// "rollback" keeps running the old one, "not_service" refuses without
// reading the upload.
type fakeUpdater struct {
	name, mode string
	log        *stageLog

	mu      sync.Mutex
	sha     string // the exe this node reports running
	pending string // pushed, not yet "restarted" into
	polls   int    // version polls since the push
	window  bool   // the swap helper is still at work
}

func (f *fakeUpdater) Updating() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.window
}

// pollsAfterPush is how often the node was asked for its version since the
// last push.
func (f *fakeUpdater) pollsAfterPush() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.polls
}

func (f *fakeUpdater) Stage(_ context.Context, body io.Reader, size int64, sha, version string) (bool, error) {
	f.log.add(f.name)
	if f.mode == "not_service" {
		return false, update.ErrNotService
	}
	b, err := io.ReadAll(body)
	if err != nil {
		return false, err
	}
	if int64(len(b)) != size || hexSum(b) != sha || version == "" {
		return false, update.ErrShaMismatch
	}
	f.mu.Lock()
	f.polls, f.window = 0, true
	if f.mode == "ok" {
		f.pending = sha
	}
	f.mu.Unlock()
	return false, nil
}

func (f *fakeUpdater) exeSHA() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.window {
		f.polls++
		if f.polls > 2 && f.pending != "" {
			f.sha, f.pending = f.pending, ""
		}
		if f.polls > 4 {
			f.window = false
		}
	}
	return f.sha
}

func hexSum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// newExe makes the "rc.exe" the CLI pushes: a temp file (big enough that a
// refused upload is still being sent when the refusal comes) used in place of
// the test binary.
func newExe(t *testing.T) (sha string) {
	t.Helper()
	b := bytes.Repeat([]byte("new rc.exe "), 400_000) // ~4.4 MB
	p := filepath.Join(t.TempDir(), "rc.exe")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cli.FakeSelfExe(p))
	t.Cleanup(cli.SetUpdateTiming(10*time.Millisecond, 500*time.Millisecond))
	return hexSum(b)
}

func TestCLI_UpdateAllReportsPerMachine(t *testing.T) {
	sha := newExe(t)
	log := &stageLog{}
	modes := map[string]string{"alpha": "ok", "bravo": "ok", "charlie": "rollback", "delta": "not_service", "echo": "ok"}
	fakes := map[string]*fakeUpdater{}
	for name, mode := range modes {
		fakes[name] = &fakeUpdater{name: name, mode: mode, log: log, sha: "old-" + name}
	}
	fakes["echo"].sha = sha // already runs this build
	nodes := testenv.GroupWith(t, func(name string) []service.Option {
		if name == "foxtrot" {
			return nil
		}
		return []service.Option{service.WithUpdater(fakes[name]), service.WithExeSHA(fakes[name].exeSHA)}
	}, "alpha", "bravo", "charlie", "delta", "echo", "foxtrot")
	nodes[5].Stop() // foxtrot is offline: skipped
	alpha := nodes[0]

	out, errOut, code := alpha.RC("update", "--all")
	if code != cli.ExitPartial {
		t.Fatalf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", code, cli.ExitPartial, out, errOut)
	}
	want := map[string]string{
		"alpha":   "alpha: updated",
		"bravo":   "bravo: updated",
		"charlie": "charlie: failed: did not come back with the new version (it rolls back automatically — check update.log on charlie)",
		"delta":   "delta: failed: ",
		"echo":    "echo: up to date",
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != len(want) {
		t.Fatalf("stdout:\n%s", out)
	}
	for _, l := range lines {
		name, _, _ := strings.Cut(l, ":")
		if w, ok := want[name]; !ok || !strings.HasPrefix(l, w) {
			t.Errorf("line %q, want prefix %q", l, w)
		}
	}
	if !strings.Contains(out, "delta: failed: ") || !strings.Contains(out, "rc service install") {
		t.Errorf("delta's reason missing:\n%s", out)
	}
	// This PC goes last: its node relays the others' updates.
	if got := lines[len(lines)-1]; got != "alpha: updated" {
		t.Errorf("last line %q, want alpha", got)
	}
	sent := log.got()
	if len(sent) != 4 || sent[len(sent)-1] != "alpha" || slices.Contains(sent, "echo") {
		t.Errorf("updates sent to %v: want alpha last, nothing to echo (up to date)", sent)
	}
	// "updated" only once the helper is done (the new exe answered at poll
	// 3, the update window closed at poll 5).
	if n := fakes["bravo"].pollsAfterPush(); n < 5 {
		t.Errorf("bravo declared updated after %d polls, while still updating", n)
	}
	if !strings.Contains(errOut, "foxtrot") {
		t.Errorf("offline foxtrot not mentioned on stderr:\n%s", errOut)
	}

	// --json: one array; alpha and bravo now run the pushed build.
	out, _, code = alpha.RC("--json", "update", "--all")
	if code != cli.ExitPartial {
		t.Fatalf("--json exit %d\n%s", code, out)
	}
	var res []struct {
		Machine string `json:"machine"`
		Result  string `json:"result"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got := map[string]string{}
	for _, r := range res {
		got[r.Machine] = r.Result
		if (r.Result == "failed") != (r.Error != "") {
			t.Errorf("%+v: error must be set exactly when failed", r)
		}
	}
	wantRes := map[string]string{"alpha": "up_to_date", "bravo": "up_to_date", "charlie": "failed", "delta": "failed", "echo": "up_to_date"}
	if len(res) != 5 || !mapsEqual(got, wantRes) || res[4].Machine != "alpha" {
		t.Errorf("results %+v, want %v with alpha last", res, wantRes)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestCLI_UpdateOneMachine(t *testing.T) {
	sha := newExe(t)
	log := &stageLog{}
	f := &fakeUpdater{name: "bravo", mode: "ok", log: log, sha: "old"}
	nodes := testenv.GroupWith(t, func(name string) []service.Option {
		if name != "bravo" {
			return nil // alpha keeps the real updater
		}
		return []service.Option{service.WithUpdater(f), service.WithExeSHA(f.exeSHA)}
	}, "alpha", "bravo")
	alpha, bravo := nodes[0], nodes[1]

	out, errOut, code := alpha.RC("update", "bravo")
	if code != 0 || strings.TrimSpace(out) != "bravo: updated" {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	if f.exeSHA() != sha {
		t.Errorf("bravo runs %s", f.exeSHA())
	}
	out, _, code = alpha.RC("update", "bravo")
	if code != 0 || strings.TrimSpace(out) != "bravo: up to date" {
		t.Errorf("again: exit %d %q", code, out)
	}

	// The real updater refuses: a test node is not the installed service.
	out, _, code = alpha.RC("update", "alpha")
	if code != cli.ExitPartial || !strings.Contains(out, "alpha: failed: ") || !strings.Contains(out, "rc service install") {
		t.Errorf("console node: exit %d %q", code, out)
	}

	// Neither --all nor a machine, or both: usage.
	if _, _, code := alpha.RC("update"); code != cli.ExitUsage {
		t.Errorf("no target: exit %d", code)
	}
	if _, _, code := alpha.RC("update", "bravo", "--all"); code != cli.ExitUsage {
		t.Errorf("both: exit %d", code)
	}

	// Unreachable: exit 3.
	bravo.Stop()
	out, _, code = alpha.RC("update", "bravo")
	if code != cli.ExitUnreachable || !strings.Contains(out, "bravo: failed: ") {
		t.Errorf("offline: exit %d %q", code, out)
	}
	if got := log.got(); len(got) != 1 {
		t.Errorf("updates sent: %v, want just the first", got)
	}
}

// The swap helper, run against a fake SCM and a node whose reported exe SHA
// is faked: it swaps the files, restarts the "service", checks health over
// the control pipe and logs to update.log.
func TestServiceSwap_SwapsAndLogs(t *testing.T) {
	newSHA, oldSHA := hexSum([]byte("new")), hexSum([]byte("old"))
	var reported atomic.Value // the exe the "restarted" node reports
	reported.Store(newSHA)
	node := testenv.StartNode(t, "rig", service.WithExeSHA(func() string { return reported.Load().(string) }))
	t.Cleanup(cli.SetSwapTiming(0, 300*time.Millisecond))

	run := func(sha string) (string, int, *fakeSCM, string) {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "rc.exe"), []byte("old"), 0o644)
		os.WriteFile(filepath.Join(dir, "rc.new.exe"), []byte("new"), 0o644)
		m := &fakeSCM{exists: true, running: true}
		fakeServiceSystem(t, m, &fakeSystem{})
		var out, errb bytes.Buffer
		code := cli.Execute([]string{"--pipe", node.Cfg.Pipe, "--data-dir", node.Cfg.DataDir,
			"service", "swap", "--service", "RigControlTest", "--dir", dir, "--expect-version", "v9", "--expect-sha", sha}, &out, &errb)
		return dir, code, m, errb.String()
	}
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }

	dir, code, m, errOut := run(newSHA)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if got := strings.Join(m.calls, ","); got != "stop,start" {
		t.Errorf("SCM calls %s", got)
	}
	if read(filepath.Join(dir, "rc.exe")) != "new" || read(filepath.Join(dir, "rc.old.exe")) != "old" {
		t.Errorf("files not swapped")
	}
	if _, err := os.Stat(filepath.Join(dir, update.LockFile)); err == nil {
		t.Error("update.lock left behind")
	}
	logText := read(filepath.Join(node.Cfg.DataDir, "update.log"))
	if !strings.Contains(logText, "version v9 (sha256 "+newSHA+") is running") {
		t.Errorf("update.log:\n%s", logText)
	}

	// The node comes back with the old exe, not the pushed one: rolled
	// back, the rollback confirmed by the old SHA, and logged.
	reported.Store(oldSHA)
	dir, code, m, _ = run(newSHA)
	if code == 0 {
		t.Fatal("swap to an exe that never answers succeeded")
	}
	if got := strings.Join(m.calls, ","); got != "stop,start,stop,start" {
		t.Errorf("SCM calls %s", got)
	}
	if read(filepath.Join(dir, "rc.exe")) != "old" || read(filepath.Join(dir, "rc.failed.exe")) != "new" {
		t.Errorf("not rolled back")
	}
	logText = read(filepath.Join(node.Cfg.DataDir, "update.log"))
	if !strings.Contains(logText, "FAILED") || !strings.Contains(logText, "rolled back; the previous version ("+oldSHA+") is running") {
		t.Errorf("update.log:\n%s", logText)
	}
}
