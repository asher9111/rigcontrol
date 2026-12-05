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

const tiSID = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"

// stockProgramFiles is Program Files' descriptor on a stock Windows 11.
const stockProgramFiles = "O:" + tiSID + "G:" + tiSID + "D:PAI(A;OICIIO;GA;;;CO)(A;OICIIO;GA;;;SY)(A;;0x1301bf;;;SY)" +
	"(A;OICIIO;GA;;;BA)(A;;0x1301bf;;;BA)(A;OICIIO;GXGR;;;BU)(A;;0x1200a9;;;BU)(A;CIIO;GA;;;" + tiSID + ")" +
	"(A;;FA;;;" + tiSID + ")(A;;0x1200a9;;;AC)(A;OICIIO;GXGR;;;AC)(A;;0x1200a9;;;S-1-15-2-2)(A;OICIIO;GXGR;;;S-1-15-2-2)"

func TestCheckProtected(t *testing.T) {
	for _, tc := range []struct {
		name, sddl string
		ok         bool
	}{
		{"stock Program Files", stockProgramFiles, true},
		{"setup folder", adminOnlySDDL, true},
		{"SYSTEM owner", "O:SYD:P(A;;FA;;;SY)(A;;0x1200a9;;;BU)", true},
		{"deny entries ignored", "O:BAD:P(D;;FA;;;WD)(A;;FA;;;BA)", true},
		{"inherit-only Everyone ignored", "O:BAD:P(A;OICIIO;FA;;;WD)(A;;FA;;;BA)", true},
		{"Everyone full control", "O:SYD:AI(A;;FA;;;WD)(A;;FA;;;SY)(A;;FA;;;BA)", false},
		{"Users delete child", "O:BAD:P(A;;FA;;;BA)(A;;0x1200e9;;;BU)", false},
		{"Users add folder", "O:BAD:P(A;;FA;;;BA)(A;;0x4;;;BU)", false},
		{"Authenticated Users generic write", "O:BAD:P(A;;FA;;;BA)(A;;GW;;;AU)", false},
		{"Users delete", "O:BAD:P(A;;FA;;;BA)(A;;SD;;;BU)", false},
		{"Users write DAC", "O:BAD:P(A;;FA;;;BA)(A;;WD;;;BU)", false},
		{"non-admin owner", "O:BUD:P(A;;FA;;;BA)", false},
		{"user owner", "O:S-1-5-21-1-2-3-1002D:P(A;;FA;;;BA)", false},
		{"no DACL", "O:BA", false},
		{"NULL DACL", "O:BAD:NO_ACCESS_CONTROL", false},
	} {
		sd, err := windows.SecurityDescriptorFromString(tc.sddl)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if err := checkProtected(sd); (err == nil) != tc.ok {
			t.Errorf("%s: checkProtected = %v, want ok %v", tc.name, err, tc.ok)
		}
	}
}

// prepareTempRootWith in a temp dir, with this account in place of
// Administrators (a non-elevated test cannot give a folder away).
func TestPrepareTempRootWith(t *testing.T) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	me := u.User.Sid.String()
	sddl := "O:" + me + "D:P(A;OICI;FA;;;" + me + ")"
	var parentErr error
	verify := func(parent string) func(string) error {
		return func(p string) error {
			if p == parent {
				return parentErr
			}
			sd := mustSD(t, p)
			ctl, _, _ := sd.Control()
			if s := sd.String(); ctl&windows.SE_DACL_PROTECTED == 0 || strings.Count(s, "(A;") != 1 || !strings.Contains(s, me) {
				return errors.New("weak: " + s)
			}
			return nil
		}
	}

	// Missing: created protected.
	parent := t.TempDir()
	root := filepath.Join(parent, "RigControl.tmp")
	if err := prepareTempRootWith(root, sddl, verify(parent)); err != nil {
		t.Fatal(err)
	}
	if err := verify(parent)(root); err != nil {
		t.Fatal(err)
	}

	// Existing with inherited (weak) permissions: reset.
	parent = t.TempDir()
	root = filepath.Join(parent, "RigControl.tmp")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if verify(parent)(root) == nil {
		t.Fatal("test folder unexpectedly protected")
	}
	if err := prepareTempRootWith(root, sddl, verify(parent)); err != nil {
		t.Fatal(err)
	}

	// A link is refused, its target untouched.
	parent = t.TempDir()
	root = filepath.Join(parent, "RigControl.tmp")
	target := t.TempDir()
	junction(t, target, root)
	before := mustSD(t, target).String()
	if err := prepareTempRootWith(root, sddl, verify(parent)); err == nil || !strings.Contains(err.Error(), "link") {
		t.Fatalf("err = %v", err)
	}
	if after := mustSD(t, target).String(); after != before {
		t.Fatalf("target changed: %s -> %s", before, after)
	}

	// An unprotected parent is refused, naming it; nothing is created.
	parent = t.TempDir()
	root = filepath.Join(parent, "RigControl.tmp")
	parentErr = errors.New(`it is owned by PC\me`)
	if err := prepareTempRootWith(root, sddl, verify(parent)); err == nil || !strings.Contains(err.Error(), parent+" is not protected") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("created under an unprotected parent: %v", err)
	}
}
