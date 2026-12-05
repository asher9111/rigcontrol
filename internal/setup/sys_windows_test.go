//go:build windows

package setup

import (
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

// The temp root comes from the API, not from %SystemRoot%, which the user
// starting the setup could have changed.
func TestSystemTempRoot(t *testing.T) {
	win, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SystemRoot", t.TempDir())
	t.Setenv("TEMP", t.TempDir())
	if got, want := systemTempRoot(), filepath.Join(win, "Temp"); !strings.EqualFold(got, want) {
		t.Fatalf("systemTempRoot() = %q, want %q", got, want)
	}
	if s := NewSystem(nil, "1"); !strings.EqualFold(s.TempRoot, filepath.Join(win, "Temp")) {
		t.Fatalf("NewSystem TempRoot %q", s.TempRoot)
	}
}
