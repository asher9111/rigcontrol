//go:build windows

package acl

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

type ace struct {
	mask  uint32
	flags uint8
	sid   string
}

func aces(t *testing.T, sd *windows.SECURITY_DESCRIPTOR) (out []ace, protected bool) {
	t.Helper()
	ctrl, _, err := sd.Control()
	if err != nil {
		t.Fatal(err)
	}
	protected = ctrl&windows.SE_DACL_PROTECTED != 0
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if dacl == nil {
		return nil, protected
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var a *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &a); err != nil {
			t.Fatal(err)
		}
		sid := (*windows.SID)(unsafe.Pointer(&a.SidStart))
		out = append(out, ace{uint32(a.Mask), a.Header.AceFlags, sid.String()})
	}
	return out, protected
}

func find(as []ace, sid string) *ace {
	for i := range as {
		if as[i].sid == sid {
			return &as[i]
		}
	}
	return nil
}

const oici = 0x3 // OBJECT_INHERIT_ACE | CONTAINER_INHERIT_ACE
const fileAllAccess = 0x1f01ff

func TestDataDirSDDL(t *testing.T) {
	sd, err := windows.SecurityDescriptorFromString(DataDirSDDL)
	if err != nil {
		t.Fatal(err)
	}
	as, protected := aces(t, sd)
	if !protected {
		t.Error("DACL not protected")
	}
	if len(as) != 2 {
		t.Fatalf("aces = %+v, want SY and BA only", as)
	}
	for _, sid := range []string{"S-1-5-18", "S-1-5-32-544"} {
		a := find(as, sid)
		if a == nil || a.mask != fileAllAccess || a.flags&oici != oici {
			t.Errorf("%s ace = %+v", sid, a)
		}
	}
}

func TestConfigSDDL(t *testing.T) {
	sd, err := windows.SecurityDescriptorFromString(ConfigSDDL)
	if err != nil {
		t.Fatal(err)
	}
	as, protected := aces(t, sd)
	if !protected || len(as) != 3 {
		t.Fatalf("protected=%v aces=%+v", protected, as)
	}
	if a := find(as, "S-1-5-32-545"); a == nil || a.mask != windows.FILE_GENERIC_READ {
		t.Errorf("BU ace = %+v", a)
	}
	for _, sid := range []string{"S-1-5-18", "S-1-5-32-544"} {
		if a := find(as, sid); a == nil || a.mask != fileAllAccess {
			t.Errorf("%s ace = %+v", sid, a)
		}
	}
}

func userSID(t *testing.T) string {
	t.Helper()
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	return u.User.Sid.String()
}

func readSD(t *testing.T, path string) *windows.SECURITY_DESCRIPTOR {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	return sd
}

func TestSecureDataDir_TempDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "identity.key")
	cfg := filepath.Join(dir, "config.json")
	for _, p := range []string{key, cfg} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The test user is not SYSTEM/admin-elevated: keep it in, or the temp
	// dir would lock the test out.
	me := "(A;OICI;FA;;;" + userSID(t) + ")"
	meCfg := "(A;;FA;;;" + userSID(t) + ")"
	if err := applyDataDirSDDL(dir, DataDirSDDL+me, ConfigSDDL+meCfg); err != nil {
		t.Fatal(err)
	}

	as, protected := aces(t, readSD(t, dir))
	if !protected {
		t.Error("folder DACL not protected")
	}
	for _, sid := range []string{"S-1-5-18", "S-1-5-32-544"} {
		if a := find(as, sid); a == nil || a.flags&oici != oici {
			t.Errorf("folder %s ace = %+v", sid, a)
		}
	}
	if find(as, "S-1-5-32-545") != nil || find(as, "S-1-1-0") != nil {
		t.Errorf("folder grants Users/Everyone: %+v", as)
	}

	// Existing child inherited the folder's ACEs.
	cas, _ := aces(t, readSD(t, key))
	for _, sid := range []string{"S-1-5-18", "S-1-5-32-544"} {
		if a := find(cas, sid); a == nil || a.flags&0x10 == 0 { // INHERITED_ACE
			t.Errorf("child %s ace = %+v (not inherited)", sid, a)
		}
	}

	// config.json has its own protected DACL granting Users read.
	fas, fprot := aces(t, readSD(t, cfg))
	if !fprot {
		t.Error("config.json DACL not protected")
	}
	if a := find(fas, "S-1-5-32-545"); a == nil || a.mask&windows.FILE_GENERIC_READ != windows.FILE_GENERIC_READ || a.mask&windows.FILE_GENERIC_WRITE == windows.FILE_GENERIC_WRITE {
		t.Errorf("config BU ace = %+v", a)
	}

	// Idempotent.
	if err := applyDataDirSDDL(dir, DataDirSDDL+me, ConfigSDDL+meCfg); err != nil {
		t.Fatal(err)
	}
}
