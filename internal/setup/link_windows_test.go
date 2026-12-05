//go:build windows

package setup

import (
	"os"
	"os/exec"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

// dirLink makes link a directory junction to target (no privilege needed).
func dirLink(t *testing.T, target, link string) {
	t.Helper()
	cmd := exec.Command("cmd.exe", "/c", "mklink", "/J", link, target)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v\n%s", err, out)
	}
	t.Cleanup(func() { os.Remove(link) })
}

func junction(t *testing.T, target, link string) { t.Helper(); dirLink(t, target, link) }
