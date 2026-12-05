//go:build windows

package acl

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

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

// UnprotectedError says why a folder is not protected. Owner is set when
// its owner is the problem, Grantee when an access entry is.
type UnprotectedError struct {
	Owner, Grantee string // account names ("DOMAIN\name", or the SID)
	Reason         string
}

func (e *UnprotectedError) Error() string { return e.Reason }

// CheckProtected reports (as *UnprotectedError) why sd lets someone other
// than SYSTEM, Administrators and TrustedInstaller change the folder or its
// entries: an owner outside them (an owner may always change the
// permissions), no DACL, or an allow entry that applies to the folder itself
// and grants one of unsafeRights. Deny and inherit-only entries are ignored.
func CheckProtected(sd *windows.SECURITY_DESCRIPTOR) error {
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return &UnprotectedError{Reason: "its owner cannot be read"}
	}
	if !trusted(owner) {
		n := accountName(owner)
		return &UnprotectedError{Owner: n, Reason: "it is owned by " + n}
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return &UnprotectedError{Grantee: "Everyone", Reason: "it has no access list (everyone has full control)"}
	}
	for i := 0; i < int(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, uint32(i), &ace); err != nil {
			return &UnprotectedError{Reason: fmt.Sprintf("access entry %d: %v", i, err)}
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		switch ace.Header.AceType {
		case windows.ACCESS_DENIED_ACE_TYPE:
			continue
		case windows.ACCESS_ALLOWED_ACE_TYPE:
		default:
			return &UnprotectedError{Reason: fmt.Sprintf("it has an access entry of an unexpected type %d", ace.Header.AceType)}
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !trusted(sid) && fileRights(ace.Mask)&unsafeRights != 0 {
			n := accountName(sid)
			return &UnprotectedError{Grantee: n, Reason: n + " may change it or its entries"}
		}
	}
	return nil
}

// accountName is "DOMAIN\name", or the SID if it has no name here.
func accountName(sid *windows.SID) string {
	if acct, dom, _, err := sid.LookupAccount(""); err == nil {
		if dom == "" {
			return acct
		}
		return dom + `\` + acct
	}
	return sid.String()
}

// ProgramFilesWarning is a warning when Program Files is not protected (see
// CheckProtected), "" when it is or cannot be found.
func ProgramFilesWarning() string {
	pf, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil || pf == "" {
		return ""
	}
	sd, err := windows.GetNamedSecurityInfo(pf, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Sprintf("could not check who may change %s: %v", pf, err)
	}
	return folderWarning(pf, CheckProtected(sd))
}

// folderWarning words problem (CheckProtected's result) for the folder dir.
func folderWarning(dir string, problem error) string {
	var u *UnprotectedError
	switch {
	case problem == nil:
		return ""
	case errors.As(problem, &u) && u.Owner != "":
		return fmt.Sprintf(`%s on this PC is owned by %s, not by Windows (TrustedInstaller). Programs running as %s could change files there, including RigControl's. To fix it, run in an admin console: icacls "%s" /setowner "NT SERVICE\TrustedInstaller"`,
			dir, u.Owner, u.Owner, dir)
	case errors.As(problem, &u) && u.Grantee != "":
		return fmt.Sprintf(`%s on this PC lets %s change its entries (%s). Programs running as %s could change files there, including RigControl's. Restore its standard permissions.`,
			dir, u.Grantee, u.Reason, u.Grantee)
	}
	return fmt.Sprintf("%s on this PC may not be protected: %v", dir, problem)
}
