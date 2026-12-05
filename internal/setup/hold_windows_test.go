//go:build windows

package setup

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

// The protection the setup relies on, checked on real NTFS folders.
func TestHoldPath(t *testing.T) {
	base := t.TempDir()
	parent := filepath.Join(base, "RigControl.tmp")
	dir := filepath.Join(parent, "rigcontrol-setup-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	sys32, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "rc.exe")
	copyTestFile(t, filepath.Join(sys32, "whoami.exe"), exe)

	relDir, err := holdPathWith(dir, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	relExe, err := holdPath(exe, false)
	if err != nil {
		t.Fatal(err)
	}

	// (a) the held folder cannot be renamed or deleted.
	if err := os.Rename(dir, dir+"-moved"); err == nil {
		t.Error("(a) renamed a held folder")
	} else {
		t.Logf("(a) rename folder: %v", err)
	}
	if err := os.RemoveAll(dir); err == nil {
		t.Error("(a) deleted a held folder")
	}
	// (b) the parent of a held file cannot be renamed.
	if err := os.Rename(parent, parent+"-moved"); err == nil {
		t.Error("(b) renamed the parent of a held folder and file")
	} else {
		t.Logf("(b) rename parent: %v", err)
	}
	// (c) the held exe cannot be overwritten, renamed or deleted.
	if f, err := os.OpenFile(exe, os.O_WRONLY, 0); err == nil {
		f.Close()
		t.Error("(c) opened a held exe for writing")
	} else {
		t.Logf("(c) open for writing: %v", err)
	}
	if err := os.Rename(exe, exe+".old"); err == nil {
		t.Error("(c) renamed a held exe")
	}
	if err := os.Remove(exe); err == nil {
		t.Error("(c) deleted a held exe")
	}
	// It can still be read (rc.exe copies itself) and run.
	if f, err := os.Open(exe); err != nil {
		t.Errorf("read a held exe: %v", err)
	} else {
		f.Close()
	}
	cmd := exec.Command(exe)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	if out, err := cmd.Output(); err != nil || len(out) == 0 {
		t.Errorf("run a held exe: %v %q", err, out)
	}

	// Released: all of it is possible again.
	relExe()
	relDir()
	if err := os.Rename(exe, exe+".old"); err != nil {
		t.Errorf("rename after release: %v", err)
	}
	if err := os.Rename(parent, parent+"-moved"); err != nil {
		t.Errorf("rename the parent after release: %v", err)
	}
}

// The parent alone: a held folder inside it is enough to stop renaming it,
// even with no file open.
func TestHoldPath_ParentOfHeldFolder(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "RigControl.tmp")
	dir := filepath.Join(parent, "rigcontrol-setup-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	rel, err := holdPathWith(dir, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	if err := os.Rename(parent, parent+"-moved"); err == nil {
		t.Error("renamed the parent of a held folder")
	}
}

func copyTestFile(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

// A held work folder must be the folder it names, reached without a link,
// and (in the setup) owned by Administrators and protected.
func TestHoldPath_WorkFolderChecks(t *testing.T) {
	me := mySID(t)
	sddl := "O:" + me + "D:P(A;OICI;FA;;;" + me + ")"
	check := myOnly(me)

	// The real thing: our own protected folder is accepted.
	root := t.TempDir()
	dir, err := mkdirTempSD(root, "rigcontrol-setup-*", sddl)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := holdPathWith(dir, true, check)
	if err != nil {
		t.Fatal(err)
	}
	rel()

	// The folder itself swapped for a junction: refused.
	target := t.TempDir()
	link := filepath.Join(root, "rigcontrol-setup-link")
	junction(t, target, link)
	if _, err := holdPathWith(link, true, nil); !errors.Is(err, ErrWorkFolderChanged) {
		t.Fatalf("junction: err = %v", err)
	}

	// A parent swapped for a junction: the folder is real, but its final
	// path is elsewhere: refused.
	elsewhere := t.TempDir()
	if err := os.Mkdir(filepath.Join(elsewhere, "rigcontrol-setup-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	tmpRoot := filepath.Join(t.TempDir(), "RigControl.tmp")
	junction(t, elsewhere, tmpRoot)
	if _, err := holdPathWith(filepath.Join(tmpRoot, "rigcontrol-setup-1"), true, nil); !errors.Is(err, ErrWorkFolderChanged) {
		t.Fatalf("junction parent: err = %v", err)
	}

	// A folder the setup did not make (weak permissions): refused.
	weak := filepath.Join(t.TempDir(), "rigcontrol-setup-2")
	if err := os.Mkdir(weak, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := holdPathWith(weak, true, check); !errors.Is(err, ErrWorkFolderChanged) {
		t.Fatalf("weak folder: err = %v", err)
	}
	// The real check wants Administrators as owner.
	if _, err := holdPathWith(dir, true, checkWorkFolder); !errors.Is(err, ErrWorkFolderChanged) {
		t.Fatalf("not owned by Administrators: err = %v", err)
	}
}
