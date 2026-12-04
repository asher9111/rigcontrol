// Package portability_test checks that the whole module still cross-compiles
// for Linux (the NAS path): Windows-only code must stay in *_windows.go files.
// (internal/ itself has no Go package, so the test lives in this sub-directory.)
package portability_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func goBinary(t *testing.T) string {
	t.Helper()
	exe := "go"
	if runtime.GOOS == "windows" {
		exe = "go.exe"
	}
	p := filepath.Join(runtime.GOROOT(), "bin", exe)
	if _, err := os.Stat(p); err == nil {
		return p
	}
	p, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go binary not found")
	}
	return p
}

func TestLinuxVet(t *testing.T) {
	if testing.Short() {
		t.Skip("cross-vet skipped with -short")
	}
	goBin := goBinary(t)
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	// vet compiles the test files too, which build does not.
	cmd := exec.Command(goBin, "vet", "./...")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("GOOS=linux go vet ./... failed: %v\n%s", err, out)
	}
}

func TestLinuxBuild(t *testing.T) {
	if testing.Short() {
		t.Skip("cross-compile skipped with -short")
	}
	goBin := goBinary(t)
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			cmd := exec.Command(goBin, "build", "./...")
			cmd.Dir = root
			cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("GOOS=linux GOARCH=%s go build ./... failed: %v\n%s", arch, err, out)
			}
		})
	}
}
