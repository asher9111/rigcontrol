package session

import (
	"errors"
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
