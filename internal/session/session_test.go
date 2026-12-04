package session

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMergeEnv(t *testing.T) {
	base := []string{"=C:=C:\\", "A=1", "Path=base", "B=2"}
	over := []string{"PATH=over", "C=3", "=C:=D:\\"}
	got := mergeEnv(base, over)
	want := []string{"A=1", "B=2", "PATH=over", "C=3", "=C:=D:\\"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("mergeEnv = %q, want %q", got, want)
	}
}

func pids(ps []procEntry) []uint32 {
	var out []uint32
	for _, p := range ps {
		out = append(out, p.pid)
	}
	return out
}

func TestDescendants_MultiLevel(t *testing.T) {
	procs := []procEntry{
		{pid: 40, ppid: 30, created: 400}, // great-grandchild listed before its parent
		{pid: 10, ppid: 1, created: 100},  // root
		{pid: 20, ppid: 10, created: 200},
		{pid: 21, ppid: 10, created: 210},
		{pid: 30, ppid: 20, created: 300},
		{pid: 50, ppid: 2, created: 500},  // unrelated
		{pid: 10, ppid: 10, created: 100}, // self-parent loop must not matter
	}
	got := pids(descendants(procs, 10, 100))
	want := []uint32{20, 21, 30, 40} // parents before children
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("descendants = %v, want %v", got, want)
	}
	if got := descendants(procs, 99, 0); len(got) != 0 {
		t.Fatalf("descendants of a childless PID = %v", got)
	}
}

func TestDescendants_SkipsReusedPIDs(t *testing.T) {
	procs := []procEntry{
		{pid: 10, ppid: 1, created: 100},  // root
		{pid: 11, ppid: 10, created: 90},  // older than root: its real parent was an earlier PID 10
		{pid: 12, ppid: 11, created: 150}, // child of the impostor: not ours either
		{pid: 13, ppid: 10, created: 100}, // same tick as root: accepted
		{pid: 14, ppid: 13, created: 99},  // older than its named parent 13: reused PID, rejected
		{pid: 15, ppid: 13, created: 130},
	}
	got := pids(descendants(procs, 10, 100))
	want := []uint32{13, 15}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("descendants = %v, want %v", got, want)
	}
}

func TestSnapshotFilter_DropsProcessesCreatedAfterSnapshot(t *testing.T) {
	const cutoff = 1000
	procs := []procEntry{
		{pid: 10, ppid: 1, created: 100},  // root
		{pid: 20, ppid: 10, created: 200}, // real child
		// Listed child 30 exited after the snapshot and its PID went to an
		// unrelated process; the creation time read later is the new one.
		{pid: 30, ppid: 10, created: 1500},
		{pid: 31, ppid: 30, created: 1600},
		{pid: 40, ppid: 20, created: cutoff}, // same tick as the cutoff: dropped
		{pid: 41, ppid: 20, created: cutoff - 1},
	}
	kept := createdBefore(procs, cutoff)
	if got, want := pids(kept), []uint32{10, 20, 41}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("createdBefore = %v, want %v", got, want)
	}
	if got, want := pids(descendants(kept, 10, 100)), []uint32{20, 41}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("descendants = %v, want %v", got, want)
	}
	if len(procs) != 6 {
		t.Fatal("createdBefore modified its input")
	}
}

func TestSortEnv(t *testing.T) {
	env := []string{"path=x", "B=2", "=C:=C:\\", "a=1", "Path=y", "_x=3"}
	got := sortEnv(env)
	want := []string{"=C:=C:\\", "a=1", "B=2", "path=x", "Path=y", "_x=3"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("sortEnv = %q, want %q", got, want)
	}
	if env[0] != "path=x" {
		t.Fatal("sortEnv modified its input")
	}
}

func touch(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestResolveOnUserPath(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "first")
	second := filepath.Join(root, "second")
	cwd := filepath.Join(root, "cwd")
	toolCmd := touch(t, filepath.Join(second, "tool.CMD"))
	toolExe := touch(t, filepath.Join(second, "tool.EXE")) // PATHEXT order wins: .EXE before .CMD
	only := touch(t, filepath.Join(first, "only.CMD"))
	named := touch(t, filepath.Join(second, "named.txt"))
	rel := touch(t, filepath.Join(cwd, "bin", "rel.EXE"))
	os.MkdirAll(filepath.Join(first, "dir.EXE"), 0o755) // a directory never matches

	env := []string{
		`Path=` + first + `;"` + second + `";;`,
		"PATHEXT=.EXE;.CMD",
	}
	cases := []struct {
		name, cwd, want string
	}{
		{"tool", "", toolExe},
		{"only", "", only},
		{"named.txt", "", named},                           // explicit extension is tried as is
		{"tool.CMD", "", toolCmd},                          // explicit extension found on PATH
		{toolCmd, "", toolCmd},                             // absolute path with extension
		{strings.TrimSuffix(toolExe, ".EXE"), "", toolExe}, // absolute path, PATHEXT added
		{filepath.Join("bin", "rel"), cwd, rel},            // relative path: against cwd, not PATH
	}
	for _, c := range cases {
		got, err := resolveOnUserPath(c.name, c.cwd, env)
		if err != nil || got != c.want {
			t.Errorf("resolveOnUserPath(%q, %q) = %q, %v; want %q", c.name, c.cwd, got, err, c.want)
		}
	}
	for _, name := range []string{"missing", "dir", filepath.Join(root, "nope.exe")} {
		if _, err := resolveOnUserPath(name, "", env); !errors.Is(err, exec.ErrNotFound) {
			t.Errorf("resolveOnUserPath(%q) err = %v, want exec.ErrNotFound", name, err)
		}
	}
	// Without PATHEXT the Windows default list is used.
	if got, err := resolveOnUserPath("only", "", []string{"PATH=" + first}); err != nil || got != only {
		t.Errorf("default PATHEXT: got %q, %v; want %q", got, err, only)
	}
}
