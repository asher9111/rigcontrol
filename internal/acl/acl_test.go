//go:build windows

package acl

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"syscall"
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

func ownerOf(t *testing.T, path string) string {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	o, _, err := sd.Owner()
	if err != nil {
		t.Fatal(err)
	}
	return o.String()
}

func sorted(as []ace) []ace {
	out := append([]ace(nil), as...)
	sort.Slice(out, func(i, j int) bool { return out[i].sid < out[j].sid })
	return out
}

// setRaw applies an SDDL DACL (unprotected unless it says P) to a test path.
func setRaw(t *testing.T, path, sddl string) {
	t.Helper()
	if err := setSecurityFn(path, sddl, userSID(t)); err != nil {
		t.Fatal(err)
	}
}

func TestSecureDataDir_TempDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "identity.key")
	deep := filepath.Join(sub, "ca.key")
	cfg := filepath.Join(dir, "config.json")
	for _, p := range []string{key, deep, cfg} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	me := userSID(t)
	meDir, meCfg := "(A;OICI;FA;;;"+me+")", "(A;;FA;;;"+me+")"

	// Pre-state a hostile pre-creator could leave: an inheritable Users ACE
	// on the folder and explicit Everyone ACEs on existing children.
	setRaw(t, dir, "D:(A;OICI;FR;;;BU)(A;OICI;FA;;;"+me+")")
	setRaw(t, key, "D:(A;;FR;;;WD)")
	setRaw(t, deep, "D:(A;;FR;;;WD)")
	if as, _ := aces(t, readSD(t, key)); find(as, "S-1-1-0") == nil || find(as, "S-1-5-32-545") == nil {
		t.Fatalf("pre-state not set up: %+v", as)
	}

	apply := func() {
		if err := applyDataDirSDDL(dir, DataDirSDDL+meDir, ConfigSDDL+meCfg, me); err != nil {
			t.Fatal(err)
		}
	}
	apply()

	// Folder: exactly the SDDL's ACEs, protected.
	want, _ := aces(t, mustSD(t, DataDirSDDL+meDir))
	fas, protected := aces(t, readSD(t, dir))
	if !protected {
		t.Error("folder DACL not protected")
	}
	if !reflect.DeepEqual(sorted(fas), sorted(want)) {
		t.Errorf("folder aces = %+v, want %+v", fas, want)
	}
	// Existing children (also nested): only inherited SY, BA, me; the
	// planted BU/WD ACEs are gone.
	for _, p := range []string{key, sub, deep} {
		cas, _ := aces(t, readSD(t, p))
		if len(cas) != 3 || find(cas, "S-1-5-18") == nil || find(cas, "S-1-5-32-544") == nil || find(cas, me) == nil {
			t.Errorf("%s aces = %+v, want exactly SY, BA, me", p, cas)
		}
		for _, a := range cas {
			if a.flags&0x10 == 0 { // INHERITED_ACE
				t.Errorf("%s: explicit ace %+v", p, a)
			}
		}
	}
	for _, p := range []string{dir, key, sub, deep, cfg} {
		if o := ownerOf(t, p); o != me {
			t.Errorf("owner of %s = %s, want %s", p, o, me)
		}
	}

	// config.json: its own protected DACL granting Users read only.
	cas, cprot := aces(t, readSD(t, cfg))
	if !cprot {
		t.Error("config.json DACL not protected")
	}
	if a := find(cas, "S-1-5-32-545"); a == nil || a.mask != windows.FILE_GENERIC_READ {
		t.Errorf("config BU ace = %+v", a)
	}
	if find(cas, "S-1-1-0") != nil {
		t.Errorf("config grants Everyone: %+v", cas)
	}

	// Idempotent: a second run leaves the DACLs unchanged.
	before := [][]ace{sorted(fas), sorted(cas)}
	apply()
	fas2, _ := aces(t, readSD(t, dir))
	cas2, _ := aces(t, readSD(t, cfg))
	if !reflect.DeepEqual(before, [][]ace{sorted(fas2), sorted(cas2)}) {
		t.Errorf("second run changed DACLs:\n%+v\n%+v", before, [][]ace{fas2, cas2})
	}
}

func mustSD(t *testing.T, sddl string) *windows.SECURITY_DESCRIPTOR {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	return sd
}

// mklinkJunction makes a junction (no privilege needed) without a window.
func mklinkJunction(t *testing.T, link, target string) {
	t.Helper()
	c := exec.Command("cmd", "/c", "mklink", "/J", link, target)
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v: %s", err, out)
	}
}

func TestSecureDataDir_RefusesLinks(t *testing.T) {
	me := userSID(t)
	apply := func(dir string) error {
		return applyDataDirSDDL(dir, DataDirSDDL+"(A;OICI;FA;;;"+me+")", ConfigSDDL+"(A;;FA;;;"+me+")", me)
	}
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.Mkdir(victim, 0o700); err != nil {
		t.Fatal(err)
	}
	before, _ := aces(t, readSD(t, victim))

	// The data dir itself is a junction.
	root := t.TempDir()
	link := filepath.Join(root, "data")
	mklinkJunction(t, link, victim)
	if err := apply(link); err == nil || !strings.Contains(err.Error(), link) {
		t.Errorf("junction data dir: err = %v", err)
	}

	// config.json is a junction.
	d1 := filepath.Join(root, "d1")
	os.Mkdir(d1, 0o700)
	mklinkJunction(t, filepath.Join(d1, "config.json"), victim)
	if err := apply(d1); err == nil || !strings.Contains(err.Error(), filepath.Join(d1, "config.json")) {
		t.Errorf("junction config.json: err = %v", err)
	}

	// A nested child is a junction.
	d2 := filepath.Join(root, "d2")
	os.MkdirAll(filepath.Join(d2, "a"), 0o700)
	mklinkJunction(t, filepath.Join(d2, "a", "j"), victim)
	if err := apply(d2); err == nil || !strings.Contains(err.Error(), filepath.Join(d2, "a", "j")) {
		t.Errorf("nested junction: err = %v", err)
	}

	// A hard-linked file.
	d3 := filepath.Join(root, "d3")
	os.Mkdir(d3, 0o700)
	orig := filepath.Join(root, "orig.txt")
	os.WriteFile(orig, []byte("x"), 0o600)
	origBefore, _ := aces(t, readSD(t, orig))
	origOwner := ownerOf(t, orig)
	if err := os.Link(orig, filepath.Join(d3, "hl.key")); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if err := apply(d3); err == nil || !strings.Contains(err.Error(), filepath.Join(d3, "hl.key")) {
		t.Errorf("hard link: err = %v", err)
	}

	// Nothing was changed on the victim, and the refused trees were left alone.
	after, _ := aces(t, readSD(t, victim))
	if !reflect.DeepEqual(before, after) {
		t.Errorf("victim DACL changed: %+v -> %+v", before, after)
	}
	// Checks run before any change, so a refused tree is left untouched.
	for _, d := range []string{d2, d3} {
		if _, prot := aces(t, readSD(t, d)); prot {
			t.Errorf("%s was locked although refused", d)
		}
	}
	// The hard link's target (outside the folder) was not rewritten.
	if got, _ := aces(t, readSD(t, orig)); !reflect.DeepEqual(origBefore, got) || ownerOf(t, orig) != origOwner {
		t.Errorf("hard link target changed: %+v -> %+v", origBefore, got)
	}
	// The refused root (a junction) was not touched at all.
	if got, _ := aces(t, readSD(t, victim)); !reflect.DeepEqual(before, got) {
		t.Errorf("victim changed")
	}
}

// Setting an owner needs privileges a test lacks, so the owner is asserted at
// the seam: SecureDataDir must ask for Administrators on every path, with the
// SDDLs of the brief.
func TestSecureDataDir_RequestsAdministratorsOwner(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	os.MkdirAll(filepath.Join(dir, "sub"), 0o700)
	os.WriteFile(filepath.Join(dir, "sub", "k"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(dir, "config.json"), []byte("{}"), 0o600)
	type call struct{ path, sddl, owner string }
	var calls []call
	old := setSecurityFn
	setSecurityFn = func(path, sddl, owner string) error { calls = append(calls, call{path, sddl, owner}); return nil }
	t.Cleanup(func() { setSecurityFn = old })
	if err := SecureDataDir(dir); err != nil {
		t.Fatal(err)
	}
	got := map[string]call{}
	for _, c := range calls {
		got[c.path] = c
		if c.owner != "S-1-5-32-544" {
			t.Errorf("%s: owner %s, want Administrators", c.path, c.owner)
		}
	}
	if len(got) != 4 || got[dir].sddl != DataDirSDDL || got[filepath.Join(dir, "config.json")].sddl != ConfigSDDL ||
		got[filepath.Join(dir, "sub")].sddl != "" || got[filepath.Join(dir, "sub", "k")].sddl != "" {
		t.Errorf("calls = %+v", calls)
	}
}
