//go:build windows

package setup

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// adminOnlySDDL is the security descriptor of the setup's folders: owned by
// Administrators, with a DACL (not inherited) that lets only SYSTEM and
// Administrators in.
//
// The setup runs elevated and starts programs from its temp folders, so no
// non-elevated program may swap them. They are made in
// <Program Files>\RigControl.tmp (tempRootPath, from the known-folder API,
// not the environment), which prepareTempRoot creates with this descriptor,
// or checks and, if needed, resets to it. Its parent, Program Files, is only
// checked, never changed: if anyone but SYSTEM, Administrators and
// TrustedInstaller could delete, rename or add its entries (or change its
// permissions), RigControl.tmp could be renamed away and replaced, and the
// setup refuses to run. Each run's folder gets this descriptor too, so
// nothing in it can be changed by others either. What is not covered: the
// setup reads its own exe once, from where it was started (e.g. Downloads),
// as its first step.
const adminOnlySDDL = "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"

// tempRootName is the setup's folder in Program Files.
const tempRootName = "RigControl.tmp"

// tempRootPath is <Program Files>\RigControl.tmp, or "" if Windows does not
// say where Program Files is.
func tempRootPath() string {
	pf, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil || pf == "" {
		return ""
	}
	return filepath.Join(pf, tempRootName)
}

// trustedInstallerSID is NT SERVICE\TrustedInstaller.
const trustedInstallerSID = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"

// trusted reports whether sid is SYSTEM, Administrators or TrustedInstaller.
func trusted(sid *windows.SID) bool {
	return sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) ||
		sid.String() == trustedInstallerSID
}

// Folder rights x/sys/windows does not name.
const (
	fileAddFile         = 0x0002 // FILE_ADD_FILE (= FILE_WRITE_DATA)
	fileAddSubdirectory = 0x0004 // FILE_ADD_SUBDIRECTORY (= FILE_APPEND_DATA)
	fileDeleteChild     = 0x0040 // FILE_DELETE_CHILD
	fileAllAccess       = windows.STANDARD_RIGHTS_REQUIRED | windows.SYNCHRONIZE | 0x1ff
)

// unsafeRights let someone change a folder or its entries: delete or rename
// it, change its permissions or owner, delete, rename or add entries.
const unsafeRights windows.ACCESS_MASK = windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER |
	fileDeleteChild | fileAddFile | fileAddSubdirectory

// fileRights maps generic rights in an ACE mask to the file-specific ones.
func fileRights(m windows.ACCESS_MASK) windows.ACCESS_MASK {
	if m&windows.GENERIC_ALL != 0 {
		m |= fileAllAccess
	}
	if m&windows.GENERIC_WRITE != 0 {
		m |= windows.FILE_GENERIC_WRITE
	}
	if m&windows.GENERIC_READ != 0 {
		m |= windows.FILE_GENERIC_READ
	}
	if m&windows.GENERIC_EXECUTE != 0 {
		m |= windows.FILE_GENERIC_EXECUTE
	}
	if m&windows.MAXIMUM_ALLOWED != 0 {
		m |= fileAllAccess
	}
	return m
}

// checkProtected reports why sd lets someone other than SYSTEM,
// Administrators and TrustedInstaller change the folder or its entries: an
// owner outside them (an owner may always change the permissions), no DACL,
// or an allow entry that applies to the folder itself and grants one of
// unsafeRights. Deny and inherit-only entries are ignored.
func checkProtected(sd *windows.SECURITY_DESCRIPTOR) error {
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return errors.New("its owner cannot be read")
	}
	if !trusted(owner) {
		return fmt.Errorf("it is owned by %s", sidName(owner))
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return errors.New("it has no access list (everyone has full control)")
	}
	for i := 0; i < int(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, uint32(i), &ace); err != nil {
			return fmt.Errorf("access entry %d: %v", i, err)
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		switch ace.Header.AceType {
		case windows.ACCESS_DENIED_ACE_TYPE:
			continue
		case windows.ACCESS_ALLOWED_ACE_TYPE:
		default:
			return fmt.Errorf("it has an access entry of an unexpected type %d", ace.Header.AceType)
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !trusted(sid) && fileRights(ace.Mask)&unsafeRights != 0 {
			return fmt.Errorf("%s may change it or its entries", sidName(sid))
		}
	}
	return nil
}

// sidName is "DOMAIN\name (SID)" or just the SID.
func sidName(sid *windows.SID) string {
	if acct, dom, _, err := sid.LookupAccount(""); err == nil {
		return fmt.Sprintf(`%s\%s (%s)`, dom, acct, sid)
	}
	return sid.String()
}

// verifyPath runs checkProtected on path's owner and DACL.
func verifyPath(path string) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	return checkProtected(sd)
}

// prepareTempRoot makes sure root (<Program Files>\RigControl.tmp) is a
// protected folder in a protected parent; see adminOnlySDDL.
func prepareTempRoot(root string) error {
	if root == "" {
		return errors.New("could not find the Program Files folder")
	}
	return prepareTempRootWith(root, adminOnlySDDL, verifyPath)
}

// prepareTempRootWith is prepareTempRoot with the descriptor and the check
// injectable (tests use their own account, not Administrators).
func prepareTempRootWith(root, sddl string, verify func(string) error) error {
	parent := filepath.Dir(root)
	if err := verify(parent); err != nil {
		return fmt.Errorf("%s is not protected: %v. RigControl Setup will not run programs from it; restore its standard permissions (owner TrustedInstaller, only SYSTEM, Administrators and TrustedInstaller may change it), then run the setup again", parent, err)
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	fi, err := os.Lstat(root)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := createDir(root, sd); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			return fmt.Errorf("create %s: %w", root, err)
		}
		if fi, err = os.Lstat(root); err != nil {
			return err
		}
	case err != nil:
		return err
	}
	if fi.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 || !fi.IsDir() {
		return fmt.Errorf("%s is a link or not a folder; delete it, then run the setup again", root)
	}
	if verify(root) == nil {
		return nil
	}
	// Ours, and we are elevated: put the protected descriptor back.
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(root, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		owner, nil, dacl, nil); err != nil {
		return fmt.Errorf("reset the permissions of %s: %w", root, err)
	}
	if err := verify(root); err != nil {
		return fmt.Errorf("%s is not protected even after resetting its permissions: %v", root, err)
	}
	return nil
}

// createDir makes dir with the security descriptor sd.
func createDir(dir string, sd *windows.SECURITY_DESCRIPTOR) error {
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	return windows.CreateDirectory(p, sa)
}

// mkdirTempAdminOnly makes a new folder in root with adminOnlySDDL set when
// it is created (there is no moment with an inherited DACL).
func mkdirTempAdminOnly(root, pattern string) (string, error) {
	return mkdirTempSD(root, pattern, adminOnlySDDL)
}

// mkdirTempSD makes a new folder in parent named after pattern (its last "*"
// replaced by a random string) with the security descriptor sddl.
func mkdirTempSD(parent, pattern, sddl string) (string, error) {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return "", err
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	prefix, suffix := pattern, ""
	if i := strings.LastIndex(pattern, "*"); i >= 0 {
		prefix, suffix = pattern[:i], pattern[i+1:]
	}
	for range 100 {
		var b [8]byte
		_, _ = rand.Read(b[:])
		dir := filepath.Join(parent, prefix+hex.EncodeToString(b[:])+suffix)
		p, err := windows.UTF16PtrFromString(dir)
		if err != nil {
			return "", err
		}
		err = windows.CreateDirectory(p, sa)
		if err == nil {
			return dir, nil
		}
		if !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			return "", &os.PathError{Op: "mkdir", Path: dir, Err: err}
		}
	}
	return "", errors.New("could not find a free temporary folder name in " + parent)
}

// moveFileDelayed has Windows delete path at the next restart.
func moveFileDelayed(path string) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(p, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
}

// setupMutex is the machine-wide lock one running setup holds.
const setupMutex = `Global\RigControlSetup`

func lockSetup() (func(), error) {
	name, err := windows.UTF16PtrFromString(setupMutex)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateMutex(nil, false, name)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		windows.CloseHandle(h)
		return nil, ErrAlreadyRunning
	}
	if err != nil {
		return nil, err
	}
	return func() { windows.CloseHandle(h) }, nil
}

// uninstallKey is RigControl's Installed-apps entry (winsvc writes it).
const uninstallKey = `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\RigControl`

func installedVersion() string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, uninstallKey, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	v, _, err := k.GetStringValue("DisplayVersion")
	if err != nil {
		return ""
	}
	return v
}
