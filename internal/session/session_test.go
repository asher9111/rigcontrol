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
