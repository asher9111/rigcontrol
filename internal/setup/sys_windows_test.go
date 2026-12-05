//go:build windows

package setup

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestAdminOnlySDDL(t *testing.T) {
	sd, err := windows.SecurityDescriptorFromString(adminOnlySDDL)
	if err != nil {
		t.Fatal(err)
	}
	ctl, _, err := sd.Control()
	if err != nil || ctl&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("control %#x, %v: DACL not protected", ctl, err)
	}
	if o, _, err := sd.Owner(); err != nil || !o.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
		t.Fatalf("owner %v, %v: want Administrators", o, err)
	}
	// Only SYSTEM and Administrators.
	if s := sd.String(); strings.Contains(s, ";;;BU)") || strings.Contains(s, ";;;WD)") || strings.Contains(s, ";;;AU)") {
		t.Fatalf("sddl %s", s)
	}
}

// The folder is created with the given descriptor (here: this account only,
// so the test can clean up), and files in it inherit it.
func TestMkdirTempSD(t *testing.T) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	me := u.User.Sid.String()
	parent := t.TempDir()
	dir, err := mkdirTempSD(parent, "rigcontrol-setup-*", "D:P(A;OICI;FA;;;"+me+")")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(dir) != parent || !strings.HasPrefix(filepath.Base(dir), "rigcontrol-setup-") {
		t.Fatalf("dir %q", dir)
	}
	f := filepath.Join(dir, "rc.exe")
	if err := os.WriteFile(f, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dir, f} {
		sd, err := windows.GetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		s := sd.String()
		if !strings.Contains(s, me) || strings.Contains(s, ";;;BU)") || strings.Contains(s, ";;;AU)") {
			t.Fatalf("%s: %s", p, s)
		}
	}
	ctl, _, _ := mustSD(t, dir).Control()
	if ctl&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("%s: DACL inherits from the parent", dir)
	}
	// A second folder gets another name.
	dir2, err := mkdirTempSD(parent, "rigcontrol-setup-*", "D:P(A;OICI;FA;;;"+me+")")
	if err != nil || dir2 == dir {
		t.Fatalf("second dir %q, %v", dir2, err)
	}
}

func mustSD(t *testing.T, p string) *windows.SECURITY_DESCRIPTOR {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	return sd
}

// The temp root comes from the known-folder API, not from %ProgramFiles%,
// which the user starting the setup could have changed.
func TestTempRootPath(t *testing.T) {
	pf, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ProgramFiles", t.TempDir())
	t.Setenv("ProgramW6432", t.TempDir())
	want := filepath.Join(pf, "RigControl.tmp")
	if got := tempRootPath(); !strings.EqualFold(got, want) {
		t.Fatalf("tempRootPath() = %q, want %q", got, want)
	}
	if s := NewSystem(nil, "1"); !strings.EqualFold(s.TempRoot, want) {
		t.Fatalf("NewSystem TempRoot %q", s.TempRoot)
	}
}

// myOnly accepts a descriptor that is protected and lets only sid in (the
// test account standing in for Administrators).
func myOnly(sid string) func(*windows.SECURITY_DESCRIPTOR) error {
	return func(sd *windows.SECURITY_DESCRIPTOR) error {
		ctl, _, _ := sd.Control()
		if s := sd.String(); ctl&windows.SE_DACL_PROTECTED == 0 || strings.Count(s, "(A;") != 1 || !strings.Contains(s, sid) {
			return errors.New("weak: " + s)
		}
		return nil
	}
}

func mySID(t *testing.T) string {
	t.Helper()
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	return u.User.Sid.String()
}

// prepareTempRootWith in a temp dir, with this account in place of
// Administrators (a non-elevated test cannot give a folder away).
func TestPrepareTempRootWith(t *testing.T) {
	me := mySID(t)
	sddl := "O:" + me + "D:P(A;OICI;FA;;;" + me + ")"
	check := myOnly(me)

	// Missing: created protected.
	root := filepath.Join(t.TempDir(), "RigControl.tmp")
	if w, err := prepareTempRootWith(root, sddl, check); err != nil || len(w) != 0 {
		t.Fatal(w, err)
	}
	if err := check(mustSD(t, root)); err != nil {
		t.Fatal(err)
	}

	// Existing with inherited (weak) permissions: reset.
	root = filepath.Join(t.TempDir(), "RigControl.tmp")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if check(mustSD(t, root)) == nil {
		t.Fatal("test folder unexpectedly protected")
	}
	if w, err := prepareTempRootWith(root, sddl, check); err != nil || len(w) != 0 {
		t.Fatal(w, err)
	}
	if err := check(mustSD(t, root)); err != nil {
		t.Fatal(err)
	}

	// Still not protected after the reset: a warning, and the setup goes on.
	root = filepath.Join(t.TempDir(), "RigControl.tmp")
	never := func(*windows.SECURITY_DESCRIPTOR) error { return errors.New(`owned by PC\me`) }
	if w, err := prepareTempRootWith(root, sddl, never); err != nil || len(w) != 1 || !strings.Contains(w[0], "not protected even after resetting") {
		t.Fatalf("warnings %q, err %v", w, err)
	}

	// A junction is refused and nothing is reset through it: its target
	// (weak, so a reset would change it) is untouched.
	root = filepath.Join(t.TempDir(), "RigControl.tmp")
	target := t.TempDir()
	junction(t, target, root)
	before := mustSD(t, target).String()
	if _, err := prepareTempRootWith(root, sddl, check); err == nil || !strings.Contains(err.Error(), "link") {
		t.Fatalf("err = %v", err)
	}
	if after := mustSD(t, target).String(); after != before {
		t.Fatalf("target changed: %s -> %s", before, after)
	}
}
