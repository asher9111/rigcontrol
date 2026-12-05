//go:build windows

package setup

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"rigcontrol/internal/acl"
)

// adminOnlySDDL is the security descriptor of the setup's folders: owned by
// Administrators, with a DACL (not inherited) that lets only SYSTEM and
// Administrators in.
//
// The setup runs elevated and starts programs from its temp folders, so no
// non-elevated program may swap them. The protection is open handles, which
// work whatever the folder permissions are: from right after it is made
// until the program in it has started, the setup holds each run's folder
// and every exe it writes there open without FILE_SHARE_DELETE (holdPath;
// exes also without FILE_SHARE_WRITE). Then the folder cannot be renamed or
// deleted, nor can its parents (NTFS refuses to rename a folder with open
// handles below it), and the exes cannot be changed, renamed or deleted;
// TestHoldPath checks this. On the held handle it then checks that the
// folder is the one it made: not a link, reached without a link (its final
// path is the expected one), owned by Administrators and protected; if not,
// it stops (ErrWorkFolderChanged). Permissions are a second layer: the folders are
// made in <Program Files>\RigControl.tmp (tempRootPath, from the known-folder
// API, not the environment), which prepareTempRoot creates with this
// descriptor, or checks and resets to it; each run's folder gets it too. If
// RigControl.tmp is still not protected after the reset, the setup warns and
// carries on; Program Files itself is only checked (acl.ProgramFilesWarning)
// and never changed. What is not covered: the setup reads its own exe once,
// from where it was started (e.g. Downloads), as its first step.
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

// prepareTempRoot makes sure root (<Program Files>\RigControl.tmp) is a
// folder, protected if possible; see adminOnlySDDL. What could not be made
// protected comes back as warnings.
func prepareTempRoot(root string) ([]string, error) {
	if root == "" {
		return nil, errors.New("could not find the Program Files folder")
	}
	var warnings []string
	var err error
	// A hostile owner may have locked us out: these let the elevated setup
	// open and reset the folder anyway.
	withPrivileges([]string{"SeTakeOwnershipPrivilege", "SeRestorePrivilege"}, func() {
		warnings, err = prepareTempRootWith(root, adminOnlySDDL, acl.CheckProtected)
	})
	return warnings, err
}

// prepareTempRootWith is prepareTempRoot with the descriptor and the check
// injectable (tests use their own account, not Administrators). Everything
// after creating the folder works on one handle, opened without following a
// link, so a link swapped in cannot redirect the reset elsewhere.
func prepareTempRootWith(root, sddl string, check func(*windows.SECURITY_DESCRIPTOR) error) ([]string, error) {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, err
	}
	if err := createDir(root, sd); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return nil, fmt.Errorf("create %s: %w", root, err)
	}
	p, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.READ_CONTROL|windows.WRITE_DAC|windows.WRITE_OWNER,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", root, err)
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return nil, err
	}
	// A link would take the elevated writes somewhere else.
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return nil, fmt.Errorf("%s is a link or not a folder; delete it, then run the setup again", root)
	}
	if cur, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION); err == nil && check(cur) == nil {
		return nil, nil
	}
	// Ours, and we are elevated: put the protected descriptor back.
	owner, _, err := sd.Owner()
	if err != nil {
		return nil, err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return nil, err
	}
	if err := windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		owner, nil, dacl, nil); err != nil {
		return []string{fmt.Sprintf("could not reset the permissions of %s (%v); carrying on", root, err)}, nil
	}
	cur, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err == nil {
		err = check(cur)
	}
	if err != nil {
		return []string{fmt.Sprintf("%s is not protected even after resetting its permissions (%v); carrying on", root, err)}, nil
	}
	return nil, nil
}

// withPrivileges runs f with the named privileges of this process enabled
// (those the token has; the others are skipped), then restores them.
func withPrivileges(names []string, f func()) {
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &tok); err != nil {
		f()
		return
	}
	defer tok.Close()
	var restore []windows.LUIDAndAttributes
	for _, n := range names {
		var luid windows.LUID
		np, _ := windows.UTF16PtrFromString(n)
		if windows.LookupPrivilegeValue(nil, np, &luid) != nil {
			continue
		}
		var prev windows.Tokenprivileges
		var size uint32
		tp := windows.Tokenprivileges{PrivilegeCount: 1}
		tp.Privileges[0] = windows.LUIDAndAttributes{Luid: luid, Attributes: windows.SE_PRIVILEGE_ENABLED}
		err := windows.AdjustTokenPrivileges(tok, false, &tp, uint32(unsafe.Sizeof(prev)), &prev, &size)
		if err == nil && prev.PrivilegeCount == 1 {
			restore = append(restore, prev.Privileges[0])
		}
	}
	defer func() {
		for _, r := range restore {
			tp := windows.Tokenprivileges{PrivilegeCount: 1}
			tp.Privileges[0] = r
			_ = windows.AdjustTokenPrivileges(tok, false, &tp, 0, nil, nil)
		}
	}()
	f()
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

// holdPath opens path so that, until release, nobody can delete or rename it
// (no FILE_SHARE_DELETE) and, for a file, nobody can write it (no
// FILE_SHARE_WRITE). Reading and running it stay possible. A folder is one
// of the setup's work folders: it is opened without following a link and
// must be the folder it names, owned by Administrators and protected
// (ErrWorkFolderChanged otherwise).
func holdPath(path string, dir bool) (release func(), err error) {
	return holdPathWith(path, dir, checkWorkFolder)
}

// checkWorkFolder accepts the descriptor of a work folder the setup made:
// owned by Administrators and protected (acl.CheckProtected).
func checkWorkFolder(sd *windows.SECURITY_DESCRIPTOR) error {
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
		return errors.New("not owned by Administrators")
	}
	return acl.CheckProtected(sd)
}

// holdPathWith is holdPath with the folder's descriptor check injectable
// (nil: no check; tests use folders of their own account).
func holdPathWith(path string, dir bool, check func(*windows.SECURITY_DESCRIPTOR) error) (release func(), err error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	share, flags := uint32(windows.FILE_SHARE_READ), uint32(0)
	if dir {
		share |= windows.FILE_SHARE_WRITE
		flags = windows.FILE_FLAG_BACKUP_SEMANTICS | windows.FILE_FLAG_OPEN_REPARSE_POINT
	}
	var h windows.Handle
	// An antivirus may still be reading a file just written: retry a
	// sharing violation for about 2 s.
	for try := 0; ; try++ {
		h, err = windows.CreateFile(p, windows.GENERIC_READ, share, nil, windows.OPEN_EXISTING, flags, 0)
		if err == nil || !errors.Is(err, windows.ERROR_SHARING_VIOLATION) || try == 20 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		return nil, &os.PathError{Op: "hold", Path: path, Err: err}
	}
	release = func() { windows.CloseHandle(h) }
	if dir {
		if err := checkHeldDir(h, path, check); err != nil {
			release()
			return nil, err
		}
	}
	return release, nil
}

// checkHeldDir makes sure the folder held by h is the one at path: a real
// folder (not a link), reached without any link on the way (its final path
// is path), and accepted by check.
func checkHeldDir(h windows.Handle, path string, check func(*windows.SECURITY_DESCRIPTOR) error) error {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return ErrWorkFolderChanged
	}
	final, err := finalPath(h)
	if err != nil {
		return err
	}
	if !strings.EqualFold(final, longPath(filepath.Clean(path))) {
		return ErrWorkFolderChanged
	}
	if check == nil {
		return nil
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	if check(sd) != nil {
		return ErrWorkFolderChanged
	}
	return nil
}

// finalPath is the path Windows resolves h to, without the \\?\ prefix.
func finalPath(h windows.Handle) (string, error) {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
	if err != nil {
		return "", err
	}
	s := windows.UTF16ToString(buf[:n])
	if rest, ok := strings.CutPrefix(s, `\\?\UNC\`); ok {
		return `\\` + rest, nil
	}
	return strings.TrimPrefix(s, `\\?\`), nil
}

// longPath is path with any 8.3 short names expanded (as finalPath has
// them), or path itself if that fails.
func longPath(path string) string {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return path
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetLongPathName(p, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || int(n) > len(buf) {
		return path
	}
	return windows.UTF16ToString(buf[:n])
}
