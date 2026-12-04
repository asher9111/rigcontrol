//go:build windows

// Package acl locks down the node's data folder.
package acl

import (
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	// DataDirSDDL is the data folder's DACL: protected (no inherited ACEs),
	// SYSTEM and Administrators only, inherited by every child (the private
	// keys live there).
	DataDirSDDL = "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	// ConfigSDDL is config.json's own protected DACL: it holds no secrets and
	// must stay readable by Users so a normal console finds the control pipe.
	ConfigSDDL = "D:PAI(A;;FA;;;SY)(A;;FA;;;BA)(A;;FR;;;BU)"

	// ownerSID owns the folder and everything in it. Whoever pre-created
	// C:\ProgramData\RigControl would otherwise stay owner, with implicit
	// WRITE_DAC to re-grant themselves access.
	ownerSID = "S-1-5-32-544" // Administrators

	configFile = "config.json"
)

// SecureDataDir takes ownership of dir and everything under it for
// Administrators, resets every child to inherit only, applies DataDirSDDL to
// dir and ConfigSDDL to dir\config.json if present. It is idempotent.
//
// It runs as SYSTEM or an elevated admin, so before changing anything it
// refuses (naming the path) a folder, config.json or any child that is a
// reparse point (junction, symlink) or a file with several hard links: the
// DACL rewrite must not reach something outside the folder. The same check
// runs again after the change; a link that appeared meanwhile is an error
// (the folder stays locked). Accepted residual risk: the checks are by name,
// and a hostile local user who pre-created the folder could race them or hold
// a pre-opened WRITE_DAC handle. This is defence in depth against other
// accounts on a single-owner PC, not against a hostile pre-creator.
func SecureDataDir(dir string) error {
	return applyDataDirSDDL(dir, DataDirSDDL, ConfigSDDL, ownerSID)
}

// applyDataDirSDDL is SecureDataDir with the descriptors and the owner
// injectable, so a non-elevated test can use its own SID and ACE and not lock
// itself out of a temp dir.
func applyDataDirSDDL(dir, dirSDDL, cfgSDDL, owner string) error {
	// (a) check everything before any change.
	var paths []string // every child, parents before children
	if err := checkTree(dir, true, &paths); err != nil {
		return err
	}
	// (b) lock the folder, (c) reset the children, (d) config.json below.
	if err := setSecurityFn(dir, dirSDDL, owner); err != nil {
		return fmt.Errorf("secure %s: %w", dir, err)
	}
	for _, p := range paths {
		if err := setSecurityFn(p, "", owner); err != nil {
			return fmt.Errorf("secure %s: %w", p, err)
		}
	}
	cfg := filepath.Join(dir, configFile)
	if _, err := os.Lstat(cfg); err != nil {
		if os.IsNotExist(err) {
			return checkTree(dir, true, new([]string))
		}
		return fmt.Errorf("secure %s: %w", cfg, err)
	}
	// Last, so nothing above overwrites it; it is protected, so it is not
	// re-inherited later.
	if err := setSecurityFn(cfg, cfgSDDL, owner); err != nil {
		return fmt.Errorf("secure %s: %w", cfg, err)
	}
	// (e) nothing may have turned into a link meanwhile.
	return checkTree(dir, true, new([]string))
}

// setSecurityFn is a seam for tests.
var setSecurityFn = setSecurity

// checkNode refuses a link, a multiply-linked file, or (for the root) a
// non-directory.
func checkNode(path string, isRoot bool) error {
	attrs, links, err := inspect(path)
	if err != nil {
		return fmt.Errorf("secure %s: %w", path, err)
	}
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("secure %s: refusing a link (reparse point)", path)
	}
	isDir := attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0
	if isRoot && !isDir {
		return fmt.Errorf("secure %s: not a directory", path)
	}
	if !isDir && links > 1 {
		return fmt.Errorf("secure %s: refusing a file with %d hard links", path, links)
	}
	return nil
}

// checkTree runs checkNode on path and everything under it, without following
// any link, and collects the children.
func checkTree(path string, isRoot bool, out *[]string) error {
	if err := checkNode(path, isRoot); err != nil {
		return err
	}
	attrs, _, _ := inspect(path)
	isDir := attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0
	if !isRoot {
		*out = append(*out, path)
	}
	if !isDir {
		return nil
	}
	ents, err := os.ReadDir(path)
	if err != nil {
		return fmt.Errorf("secure %s: %w", path, err)
	}
	for _, e := range ents {
		if err := checkTree(filepath.Join(path, e.Name()), false, out); err != nil {
			return err
		}
	}
	return nil
}

// inspect returns a path's attributes and hard-link count without following
// a reparse point.
func inspect(path string) (attrs, links uint32, err error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, err
	}
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return 0, 0, err
	}
	defer windows.CloseHandle(h)
	var fi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &fi); err != nil {
		return 0, 0, err
	}
	return fi.FileAttributes, fi.NumberOfLinks, nil
}

// emptyACL is a valid ACL with no ACEs.
func emptyACL() *windows.ACL {
	b := make([]byte, 8)
	b[0] = 2                              // ACL_REVISION
	*(*uint16)(unsafe.Pointer(&b[2])) = 8 // AclSize
	return (*windows.ACL)(unsafe.Pointer(&b[0]))
}

// setSecurity sets the owner and DACL of path. With sddl "" the DACL is an
// unprotected empty one: the explicit ACEs are dropped and only inherited
// ones remain.
func setSecurity(path, sddl, owner string) error {
	osid, err := windows.StringToSid(owner)
	if err != nil {
		return err
	}
	info := windows.SECURITY_INFORMATION(windows.OWNER_SECURITY_INFORMATION | windows.DACL_SECURITY_INFORMATION)
	dacl := emptyACL()
	if sddl == "" {
		info |= windows.UNPROTECTED_DACL_SECURITY_INFORMATION
	} else {
		sd, err := windows.SecurityDescriptorFromString(sddl)
		if err != nil {
			return err
		}
		if dacl, _, err = sd.DACL(); err != nil {
			return err
		}
		if ctrl, _, err := sd.Control(); err == nil && ctrl&windows.SE_DACL_PROTECTED != 0 {
			info |= windows.PROTECTED_DACL_SECURITY_INFORMATION
		} else {
			info |= windows.UNPROTECTED_DACL_SECURITY_INFORMATION
		}
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, info, osid, nil, dacl, nil)
}
