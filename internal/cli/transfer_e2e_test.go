package cli_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"rigcontrol/internal/cli"
	"rigcontrol/internal/testenv"
)

// makeTree writes 30 files (one sub-folder) and returns the root.
func makeTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for i := 0; i < 30; i++ {
		dir := root
		if i%3 == 0 {
			dir = filepath.Join(root, "sub")
			os.MkdirAll(dir, 0o755)
		}
		body := []byte(strings.Repeat(fmt.Sprintf("frame %d ", i), 500+i*37))
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%02d.fits", i)), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func hashes(t *testing.T, root string) map[string][32]byte {
	t.Helper()
	m := map[string][32]byte{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		m[rel] = sha256.Sum256(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func sameTree(t *testing.T, want, got string) {
	t.Helper()
	w, g := hashes(t, want), hashes(t, got)
	if len(w) != 30 || len(g) != len(w) {
		t.Fatalf("want 30 files, got %d (src %d)", len(g), len(w))
	}
	for k, h := range w {
		if g[k] != h {
			t.Errorf("%s differs or is missing", k)
		}
	}
}

func TestE2E_PullFolder(t *testing.T) {
	ns := testenv.Group(t, "rig", "work", "nas")
	work := ns[1]
	src, dst := makeTree(t), filepath.Join(t.TempDir(), "night")
	out, errs, code := work.RC("pull", "rig:"+src, dst)
	if code != 0 {
		t.Fatalf("pull: %d\nout=%s\nerr=%s", code, out, errs)
	}
	if !regexp.MustCompile(`(?m)^job: work/[0-9a-f]+$`).MatchString(errs) {
		t.Errorf("stderr lacks job ref: %q", errs)
	}
	if !strings.Contains(out, "30") {
		t.Errorf("stdout lacks summary: %q", out)
	}
	sameTree(t, src, dst)
	// second run skips everything
	out, _, code = work.RC("pull", "rig:"+src, dst, "--json")
	if code != 0 {
		t.Fatalf("repull: %d %s", code, out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var last struct {
		Job struct {
			State   string `json:"state"`
			Summary struct {
				Copied, Skipped int
			} `json:"summary"`
		} `json:"job"`
	}
	mustJSON(t, lines[len(lines)-1], &last)
	if last.Job.State != "done" || last.Job.Summary.Skipped != 30 || last.Job.Summary.Copied != 0 {
		t.Fatalf("final: %s", lines[len(lines)-1])
	}
	for _, l := range lines {
		var v map[string]any
		mustJSON(t, l, &v)
	}
}

func TestE2E_PushAndCpDirect(t *testing.T) {
	ns := testenv.Group(t, "rig", "work", "nas")
	rig, work, nas := ns[0], ns[1], ns[2]
	src := makeTree(t)

	// cp rig -> nas, issued from work: nas must read from rig itself.
	dst := filepath.Join(t.TempDir(), "copy")
	before := time.Now().Add(-time.Second)
	out, errs, code := work.RC("cp", "rig:"+src, "nas:"+dst)
	if code != 0 {
		t.Fatalf("cp: %d\n%s\n%s", code, out, errs)
	}
	if !regexp.MustCompile(`(?m)^job: nas/[0-9a-f]+$`).MatchString(errs) {
		t.Errorf("job should live on nas: %q", errs)
	}
	sameTree(t, src, dst)
	evs, err := rig.Peer("rig").Audit(context.Background(), before)
	if err != nil {
		t.Fatal(err)
	}
	fromNas, fromWork := 0, 0
	for _, e := range evs {
		if !strings.Contains(e.Action, "/v1/fs/file") {
			continue
		}
		switch e.Peer {
		case "nas":
			fromNas++
		case "work":
			fromWork++
		}
	}
	if fromNas == 0 || fromWork != 0 {
		t.Fatalf("file reads on rig: from nas %d, from work %d (want >0 and 0)\n%+v", fromNas, fromWork, evs)
	}
	_ = nas

	// push work -> rig (relative local source becomes absolute)
	wd, _ := os.Getwd()
	rel, err := filepath.Rel(wd, src)
	if err != nil {
		t.Skip("no relative path to the source on this volume")
	}
	dst2 := filepath.Join(t.TempDir(), "pushed")
	out, errs, code = work.RC("push", rel, "rig:"+dst2)
	if code != 0 {
		t.Fatalf("push: %d\n%s\n%s", code, out, errs)
	}
	if !regexp.MustCompile(`(?m)^job: rig/[0-9a-f]+$`).MatchString(errs) {
		t.Errorf("job should live on rig: %q", errs)
	}
	sameTree(t, src, dst2)
	_ = rig
}

func TestE2E_DetachAndWait(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	work := ns[1]
	src, dst := makeTree(t), filepath.Join(t.TempDir(), "night")
	restore := cli.SetFollowHook(func(cancel context.CancelFunc) { cancel() })
	out, errs, code := work.RC("pull", "rig:"+src, dst)
	restore()
	if code != 0 {
		t.Fatalf("detach: %d\n%s\n%s", code, out, errs)
	}
	m := regexp.MustCompile(`detached: (work/[0-9a-f]+) still running — rc wait (work/[0-9a-f]+)`).FindStringSubmatch(errs)
	if m == nil || m[1] != m[2] {
		t.Fatalf("detached line missing: %q", errs)
	}
	out, errs, code = work.RC("wait", m[1])
	if code != 0 {
		t.Fatalf("wait: %d\n%s\n%s", code, out, errs)
	}
	sameTree(t, src, dst)

	// --detach prints the ref and returns at once; JSON form is {"job":...}
	out, _, code = work.RC("pull", "rig:"+src, filepath.Join(t.TempDir(), "x"), "--detach")
	if code != 0 || !regexp.MustCompile(`^work/[0-9a-f]+\n$`).MatchString(out) {
		t.Fatalf("--detach: %d %q", code, out)
	}
	out, _, code = work.RC("pull", "rig:"+src, filepath.Join(t.TempDir(), "y"), "--detach", "--json")
	var doc struct {
		Job struct{ ID, Machine string }
	}
	mustJSON(t, out, &doc)
	if code != 0 || doc.Job.Machine != "work" || doc.Job.ID == "" {
		t.Fatalf("--detach --json: %d %s", code, out)
	}
	if _, _, code = work.RC("wait", "work/"+doc.Job.ID); code != 0 {
		t.Fatalf("wait detached: %d", code)
	}
	for _, bad := range []string{"nosep", "work/", "/abc", "work/a/b"} {
		if _, _, code := work.RC("wait", bad); code != 2 {
			t.Errorf("wait %q: code %d, want 2", bad, code)
		}
	}
}

func TestE2E_PartialExit4(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	work := ns[1]
	src, dst := makeTree(t), filepath.Join(t.TempDir(), "night")
	locked := filepath.Join(src, "f01.fits")
	lockFile(t, locked)
	out, errs, code := work.RC("pull", "rig:"+src, dst, "--json")
	if code != 4 {
		t.Fatalf("code %d, want 4\n%s\n%s", code, out, errs)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var last struct {
		Job struct {
			State    string `json:"state"`
			ExitCode *int   `json:"exit_code"`
			Summary  struct {
				Copied int      `json:"copied"`
				Locked []string `json:"locked"`
			} `json:"summary"`
		} `json:"job"`
	}
	mustJSON(t, lines[len(lines)-1], &last)
	if len(last.Job.Summary.Locked) != 1 || !strings.HasSuffix(last.Job.Summary.Locked[0], "f01.fits") || last.Job.Summary.Copied != 29 {
		t.Fatalf("summary: %s", lines[len(lines)-1])
	}
	if last.Job.ExitCode == nil || *last.Job.ExitCode != 4 {
		t.Fatalf("job exit code: %s", lines[len(lines)-1])
	}
	// table mode names the locked file
	_, errs, code = work.RC("pull", "rig:"+src, filepath.Join(t.TempDir(), "again"))
	if code != 4 || !strings.Contains(errs, "f01.fits") {
		t.Fatalf("table: %d %q", code, errs)
	}
}

func TestE2E_ExecExitCode(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("uses cmd.exe")
	}
	ns := testenv.Group(t, "rig", "work")
	work := ns[1]
	out, errs, code := work.RC("exec", "rig", "--", "cmd", "/c", "exit 5")
	if code != 5 {
		t.Fatalf("code %d, want 5\n%s\n%s", code, out, errs)
	}
	out, errs, code = work.RC("exec", "rig", "--", "cmd", "/c", "echo hello& echo oops 1>&2")
	if code != 0 || !strings.Contains(out, "hello") || strings.Contains(out, "oops") || !strings.Contains(errs, "oops") {
		t.Fatalf("passthrough: %d out=%q err=%q", code, out, errs)
	}
	if !regexp.MustCompile(`(?m)^job: rig/[0-9a-f]+$`).MatchString(errs) {
		t.Errorf("job line: %q", errs)
	}
	// a command that cannot start has no exit code: exit 1
	if _, _, code = work.RC("exec", "rig", "--", "definitely-not-a-program.exe"); code != 1 {
		t.Fatalf("start failure: code %d, want 1", code)
	}
	// usage errors
	for _, a := range [][]string{{"exec", "rig"}, {"exec", "rig", "cmd"}, {"exec", "rig", "--as", "root", "--", "x"}, {"exec", "rig", "--timeout", "soon", "--", "x"}} {
		if _, _, code := work.RC(a...); code != 2 {
			t.Errorf("%v: code %d, want 2", a, code)
		}
	}
	// --json: events as lines, then {"job": ...}
	out, _, code = work.RC("exec", "rig", "--json", "--", "cmd", "/c", "echo hi")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var last struct {
		Job struct {
			State    string `json:"state"`
			ExitCode *int   `json:"exit_code"`
		}
	}
	mustJSON(t, lines[len(lines)-1], &last)
	if code != 0 || last.Job.State != "done" || last.Job.ExitCode == nil {
		t.Fatalf("json: %d %s", code, out)
	}
	for _, l := range lines {
		var v map[string]any
		mustJSON(t, l, &v)
	}
}

func TestE2E_ExecDetachOutput(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("uses cmd.exe")
	}
	ns := testenv.Group(t, "rig", "work")
	work := ns[1]
	out, _, code := work.RC("exec", "rig", "--detach", "--", "cmd", "/c", "echo night-frames")
	ref := strings.TrimSpace(out)
	if code != 0 || !regexp.MustCompile(`^rig/[0-9a-f]+$`).MatchString(ref) {
		t.Fatalf("detach: %d %q", code, out)
	}
	out, errs, code := work.RC("output", ref, "--follow")
	if code != 0 || !strings.Contains(out, "night-frames") {
		t.Fatalf("output: %d out=%q err=%q", code, out, errs)
	}
	out, _, code = work.RC("output", ref, "--json")
	if code != 0 || !strings.Contains(out, "night-frames") || !strings.Contains(out, `"stream"`) {
		t.Fatalf("output json: %d %q", code, out)
	}
	out, _, code = work.RC("wait", ref)
	if code != 0 {
		t.Fatalf("wait: %d %q", code, out)
	}
	out, _, code = work.RC("jobs", "rig")
	if code != 0 || !strings.Contains(out, strings.TrimPrefix(ref, "rig/")) || !strings.Contains(out, "done") {
		t.Fatalf("jobs: %d %q", code, out)
	}
	out, _, code = work.RC("jobs", "rig", "--json")
	var js []map[string]any
	mustJSON(t, out, &js)
	if code != 0 || len(js) != 1 {
		t.Fatalf("jobs json: %d %s", code, out)
	}
	// cancel a long command
	out, _, _ = work.RC("exec", "rig", "--detach", "--", "cmd", "/c", "ping -n 30 127.0.0.1 >nul")
	long := strings.TrimSpace(out)
	if _, errs, code := work.RC("cancel", long); code != 0 {
		t.Fatalf("cancel: %d %s", code, errs)
	}
	if _, _, code := work.RC("wait", long); code != 1 {
		t.Fatalf("wait cancelled: code %d, want 1", code)
	}
}

func TestE2E_LogShowsCommands(t *testing.T) {
	ns := testenv.Group(t, "rig", "work")
	rig, work := ns[0], ns[1]
	dir := makeTree(t)
	if _, errs, code := work.RC("ls", "rig:"+dir); code != 0 {
		t.Fatalf("ls: %d %s", code, errs)
	}
	out, errs, code := work.RC("log", "rig", "--since", "24h")
	if code != 0 || !strings.Contains(out, "work") || !strings.Contains(out, "/v1/fs") {
		t.Fatalf("log: %d\n%s\n%s", code, out, errs)
	}
	out, _, code = work.RC("log", "rig", "--json")
	var evs []map[string]any
	mustJSON(t, out, &evs)
	if code != 0 || len(evs) == 0 {
		t.Fatalf("log json: %d %s", code, out)
	}
	if _, _, code = rig.RC("log"); code != 0 { // default machine = this node
		t.Fatalf("log default: %d", code)
	}
	if _, _, code = rig.RC("log", "--since", "yesterday"); code != 2 {
		t.Fatalf("bad since: %d", code)
	}
}

func waitRunning(t *testing.T, n *testenv.Node, machine string) {
	t.Helper()
	for i := 0; i < 100; i++ {
		js, err := n.Peer(machine).Jobs(context.Background())
		if err == nil && len(js) > 0 && js[0].State == "running" {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("job never started running")
}

func TestE2E_FollowDroppedExits3(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("uses cmd.exe")
	}
	ns := testenv.Group(t, "rig", "work")
	rig, work := ns[0], ns[1]
	type res struct {
		out, errs string
		code      int
	}
	done := make(chan res, 1)
	go func() {
		o, e, c := work.RC("exec", "rig", "--", "cmd", "/c", "ping -n 30 127.0.0.1 >nul")
		done <- res{o, e, c}
	}()
	waitRunning(t, rig, "rig")
	rig.Stop()
	r := <-done
	if r.code != 3 || !regexp.MustCompile(`detached: rig/[0-9a-f]+ .*rc wait rig/[0-9a-f]+`).MatchString(r.errs) {
		t.Fatalf("code %d, want 3 with detached line\n%s\n%s", r.code, r.out, r.errs)
	}
}

func TestE2E_WaitNodeStoppedExits3(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("uses cmd.exe")
	}
	ns := testenv.Group(t, "rig", "work")
	rig, work := ns[0], ns[1]
	out, _, _ := work.RC("exec", "rig", "--detach", "--", "cmd", "/c", "ping -n 30 127.0.0.1 >nul")
	ref := strings.TrimSpace(out)
	waitRunning(t, rig, "rig")
	done := make(chan int, 1)
	var errs string
	go func() {
		_, e, c := work.RC("wait", ref)
		errs = e
		done <- c
	}()
	time.Sleep(300 * time.Millisecond)
	rig.Stop()
	if code := <-done; code != 3 || !strings.Contains(errs, ref) {
		t.Fatalf("code %d, want 3 naming %s: %q", code, ref, errs)
	}
}

// Command output that is not UTF-8 (an OEM code page) reaches the terminal
// byte for byte, live and through rc output.
func TestE2E_ExecNonUTF8OutputByteExact(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("uses cmd.exe")
	}
	ns := testenv.Group(t, "rig", "work")
	work := ns[1]
	raw := "\x8f\xe0\xa8\xa2\xa5\xe2 caf\x82 \xe2\x9c\x93\r\n" // CP866, CP437, then UTF-8
	f := filepath.Join(t.TempDir(), "oem.txt")
	if err := os.WriteFile(f, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	out, errs, code := work.RC("exec", "rig", "--", "cmd", "/c", "type", f)
	if code != 0 || out != raw {
		t.Fatalf("exec: %d out=%q err=%q", code, out, errs)
	}
	ref := regexp.MustCompile(`rig/[0-9a-f]+`).FindString(errs)
	out, errs, code = work.RC("output", ref, "--follow")
	if code != 0 || out != raw {
		t.Fatalf("output --follow: %d out=%q want %q err=%q", code, out, raw, errs)
	}
}

// Aliases are names only the issuing PC knows: they are resolved there, and
// the source machine travels to the destination by fingerprint.
func TestE2E_TransfersWithAliases(t *testing.T) {
	ns := testenv.Group(t, "rig", "work", "nas")
	rig, work := ns[0], ns[1]
	for _, a := range [][2]string{{"rig", "obs"}, {"nas", "store"}} {
		if _, errs, code := work.RC("rename", a[0], a[1]); code != 0 {
			t.Fatalf("rename %v: %d %s", a, code, errs)
		}
	}
	src := makeTree(t)

	// cp between two aliases from a third machine: the job runs on nas,
	// which has never heard of "obs".
	dst := filepath.Join(t.TempDir(), "cp")
	out, errs, code := work.RC("cp", "obs:"+src, "store:"+dst)
	if code != 0 {
		t.Fatalf("cp: %d\n%s\n%s", code, out, errs)
	}
	if !regexp.MustCompile(`(?m)^job: nas/[0-9a-f]+$`).MatchString(errs) {
		t.Errorf("job should live on nas: %q", errs)
	}
	sameTree(t, src, dst)
	out, _, code = work.RC("jobs", "store", "--json")
	if code != 0 || !strings.Contains(out, `"source_machine": "rig"`) || !strings.Contains(out, `"source_fingerprint": "`+rig.Svc.Trust().Fingerprint()+`"`) {
		t.Fatalf("job spec should name rig by name and fingerprint: %d\n%s", code, out)
	}

	// push to an alias, pull from an alias
	dst = filepath.Join(t.TempDir(), "push")
	if out, errs, code := work.RC("push", src, "store:"+dst); code != 0 {
		t.Fatalf("push: %d\n%s\n%s", code, out, errs)
	}
	sameTree(t, src, dst)
	dst = filepath.Join(t.TempDir(), "pull")
	if out, errs, code := work.RC("pull", "obs:"+src, dst); code != 0 {
		t.Fatalf("pull: %d\n%s\n%s", code, out, errs)
	}
	sameTree(t, src, dst)

	// an unknown machine is refused before anything is submitted
	if _, errs, code := work.RC("cp", "nowhere:"+src, "store:"+dst); code != 1 || !strings.Contains(errs, "unknown machine nowhere") {
		t.Fatalf("unknown source: %d %s", code, errs)
	}
}
